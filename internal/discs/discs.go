// Package discs makes episode files out of disc images: an admin says which
// title is which episode, the converter encodes each, and Sonarr imports them.
package discs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/arr"
	"github.com/voidgrid/voidgrid-cleaner/internal/converter"
	"github.com/voidgrid/voidgrid-cleaner/internal/storage"
)

// Converter is the converter service.
type Converter interface {
	Discs(context.Context) ([]converter.Disc, error)
	Scan(context.Context, string) (converter.Scan, error)
	Add(context.Context, converter.Job) error
	Job(context.Context, string) (converter.Status, error)
}

// Sonarr is what an import needs of Sonarr.
type Sonarr interface {
	Series(context.Context) ([]arr.Series, error)
	Episodes(context.Context, int64) ([]arr.Episode, error)
	FolderImports(context.Context, int64, string) ([]arr.DownloadFile, error)
	Command(context.Context, map[string]any) (int64, error)
	CommandStatus(context.Context, int64) (string, string, error)
}

// Manager follows disc jobs from the converter into Sonarr.
type Manager struct {
	DB        *storage.DB
	Converter Converter
	Sonarr    Sonarr
	// Wait is how often an import command is checked on.
	Wait time.Duration
}

// Pick says which episodes a title is.
type Pick struct {
	Title    int
	Episodes []int64
}

// ErrPick is a choice that can't be done, with why.
var ErrPick = errors.New("can't do that")

func pickError(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrPick}, a...)...)
}

// Discs lists the disc images the converter can see.
func (m *Manager) Discs(ctx context.Context) ([]converter.Disc, error) { return m.Converter.Discs(ctx) }

// Scan reads a disc's titles.
func (m *Manager) Scan(ctx context.Context, path string) (converter.Scan, error) {
	return m.Converter.Scan(ctx, path)
}

// Series lists Sonarr's shows.
func (m *Manager) Series(ctx context.Context) ([]arr.Series, error) { return m.Sonarr.Series(ctx) }

// Episodes lists a show's episodes.
func (m *Manager) Episodes(ctx context.Context, seriesID int64) ([]arr.Episode, error) {
	return m.Sonarr.Episodes(ctx, seriesID)
}

// Submit queues the picked titles of a disc. Nothing is queued unless every
// pick is good. replace allows episodes that already have a file.
func (m *Manager) Submit(ctx context.Context, disc string, seriesID int64, picks []Pick, set converter.Settings, replace bool) error {
	if len(picks) == 0 {
		return pickError("no title was given an episode")
	}
	scan, err := m.Converter.Scan(ctx, disc)
	if err != nil {
		return err
	}
	if scan.Scanning {
		return pickError("the disc is still being read; try again in a moment")
	}
	all, err := m.Sonarr.Series(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(all, func(s arr.Series) bool { return s.ID == seriesID })
	if i < 0 {
		return pickError("Sonarr has no such show")
	}
	eps, err := m.Sonarr.Episodes(ctx, seriesID)
	if err != nil {
		return err
	}
	byID := map[int64]arr.Episode{}
	for _, e := range eps {
		byID[e.ID] = e
	}
	used := map[int64]bool{}
	var jobs []converter.Job
	var rows []storage.DiscJob
	for _, p := range picks {
		t := slices.IndexFunc(scan.Titles, func(t converter.Title) bool { return t.Index == p.Title })
		if t < 0 {
			return pickError("the disc has no title %d", p.Title)
		}
		title := scan.Titles[t]
		label := all[i].Title + " - "
		for n, id := range p.Episodes {
			e, ok := byID[id]
			switch {
			case !ok:
				return pickError("that episode isn't in this show")
			case used[id]:
				return pickError("S%02dE%02d is picked twice", e.SeasonNumber, e.EpisodeNumber)
			case e.HasFile && !replace:
				return pickError("S%02dE%02d already has a file; tick replace to overwrite it", e.SeasonNumber, e.EpisodeNumber)
			}
			used[id] = true
			if n == 0 {
				label += fmt.Sprintf("S%02dE%02d", e.SeasonNumber, e.EpisodeNumber)
			} else {
				label += fmt.Sprintf("-E%02d", e.EpisodeNumber)
			}
		}
		// Sonarr reads the quality from the name.
		quality := "Bluray-1080p"
		if title.Height <= 576 {
			quality = "DVD"
		}
		s := set
		// A title with none of the wanted languages keeps its audio rather than going silent.
		if !slices.ContainsFunc(title.Audio, func(l string) bool { return slices.Contains(strings.Split(s.Audio, ","), l) }) {
			s.Audio = "any"
		}
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			return err
		}
		id := hex.EncodeToString(b)
		jobs = append(jobs, converter.Job{
			ID: id, Path: disc, Title: p.Title, Seconds: title.Seconds,
			Name: converter.SafeName(label+" "+quality) + ".mkv", Settings: s,
		})
		rows = append(rows, storage.DiscJob{ID: id, Disc: disc, Title: p.Title, SeriesID: seriesID, EpisodeIDs: p.Episodes, Label: label})
	}
	for n, j := range jobs {
		if err := m.DB.AddDiscJob(ctx, rows[n]); err != nil {
			return err
		}
		if err := m.Converter.Add(ctx, j); err != nil {
			if serr := m.DB.SetDiscJob(ctx, j.ID, storage.DiscFailed, 0, err.Error()); serr != nil {
				log.Printf("discs: %v", serr)
			}
			return err
		}
	}
	return nil
}

// Loop follows jobs until ctx ends.
func (m *Manager) Loop(ctx context.Context, every time.Duration) {
	// An import cut off by a restart may or may not have happened.
	m.each(ctx, storage.DiscImporting, func(j storage.DiscJob) {
		m.set(ctx, j.ID, storage.DiscFailed, 100, "interrupted while importing; check the show in Sonarr")
	})
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Tick(ctx)
		}
	}
}

// Tick moves every converting job along.
func (m *Manager) Tick(ctx context.Context) {
	m.each(ctx, storage.DiscConverting, func(j storage.DiscJob) {
		st, err := m.Converter.Job(ctx, j.ID)
		switch {
		case errors.Is(err, converter.ErrNoJob):
			m.set(ctx, j.ID, storage.DiscFailed, 0, "the converter restarted and lost this job; send it again")
		case err != nil:
			log.Printf("discs: %s: %v", j.Label, err) // asked again next time
		case st.State == converter.Failed:
			m.set(ctx, j.ID, storage.DiscFailed, 0, st.Error)
		case st.State == converter.Done:
			m.set(ctx, j.ID, storage.DiscImporting, 100, "")
			if err := m.importFile(ctx, j, st.Output); err != nil {
				log.Printf("discs: import %s: %v", j.Label, err)
				m.set(ctx, j.ID, storage.DiscFailed, 100, fmt.Sprintf("converted, but not imported: %v (the file is %s)", err, st.Output))
				return
			}
			m.set(ctx, j.ID, storage.DiscDone, 100, "")
			m.DB.Audit(ctx, "discs", "import from disc", j.Label, j.Disc)
		default:
			m.set(ctx, j.ID, storage.DiscConverting, st.Percent, "")
		}
	})
}

func (m *Manager) each(ctx context.Context, state string, f func(storage.DiscJob)) {
	jobs, err := m.DB.DiscJobs(ctx, 1000)
	if err != nil {
		log.Printf("discs: %v", err)
		return
	}
	// Oldest first: the converter works through them in the order they came.
	for _, j := range slices.Backward(jobs) {
		if j.State == state {
			f(j)
		}
	}
}

func (m *Manager) set(ctx context.Context, id, state string, percent int, msg string) {
	if err := m.DB.SetDiscJob(ctx, id, state, percent, msg); err != nil {
		log.Printf("discs: %v", err)
	}
}

// importFile has Sonarr import the file as the job's episodes, and checks that it did.
func (m *Manager) importFile(ctx context.Context, j storage.DiscJob, output string) error {
	files, err := m.Sonarr.FolderImports(ctx, j.SeriesID, output[:strings.LastIndex(output, "/")])
	if err != nil {
		return err
	}
	i := slices.IndexFunc(files, func(f arr.DownloadFile) bool { return f.Path == output })
	if i < 0 {
		return errors.New("the file isn't visible to Sonarr, which needs the converter's output folder at the same path")
	}
	before, err := m.fileIDs(ctx, j)
	if err != nil {
		return err
	}
	id, err := m.Sonarr.Command(ctx, map[string]any{"name": "ManualImport", "importMode": "move", "files": []map[string]any{{
		"path": output, "seriesId": j.SeriesID, "episodeIds": j.EpisodeIDs,
		"quality": files[i].Quality, "languages": files[i].Languages,
	}}})
	if err != nil {
		return err
	}
	for range 100 {
		status, msg, err := m.Sonarr.CommandStatus(ctx, id)
		if err != nil {
			return err
		}
		switch status {
		case "completed":
			// Sonarr calls the command completed even when it imported nothing.
			after, err := m.fileIDs(ctx, j)
			if err != nil {
				return err
			}
			for _, e := range j.EpisodeIDs {
				if after[e] == 0 || after[e] == before[e] {
					return errors.New("nothing was imported; Sonarr's log says why")
				}
			}
			return nil
		case "failed", "aborted", "cancelled", "orphaned":
			return fmt.Errorf("the import failed in Sonarr: %s", msg)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.Wait):
		}
	}
	return errors.New("the import didn't finish in Sonarr in time")
}

func (m *Manager) fileIDs(ctx context.Context, j storage.DiscJob) (map[int64]int64, error) {
	eps, err := m.Sonarr.Episodes(ctx, j.SeriesID)
	out := map[int64]int64{}
	for _, e := range eps {
		out[e.ID] = e.EpisodeFileID
	}
	return out, err
}
