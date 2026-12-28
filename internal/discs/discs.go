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
	"path"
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
	arrCommon
}

// Radarr is what an import needs of Radarr.
type Radarr interface {
	Movies(context.Context) ([]arr.Movie, error)
	Movie(context.Context, int64) (arr.Movie, error)
	FolderImports(context.Context, int64, string) ([]arr.DownloadFile, error)
	arrCommon
}

type arrCommon interface {
	Queue(context.Context) ([]arr.QueueRecord, error)
	RemoveQueue(ctx context.Context, ids []int64, blocklist, skipRedownload bool) error
	Command(context.Context, map[string]any) (int64, error)
	CommandStatus(context.Context, int64) (string, string, error)
}

// Manager follows disc jobs from the converter into Sonarr.
type Manager struct {
	DB        *storage.DB
	Converter Converter
	Sonarr    Sonarr
	Radarr    Radarr
	// DryRun keeps stuck downloads instead of removing them.
	DryRun bool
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
	download, err := downloadOf(ctx, m.Sonarr, disc)
	if err != nil {
		return err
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
		j, err := newJob(disc, title, label, set)
		if err != nil {
			return err
		}
		jobs = append(jobs, j)
		rows = append(rows, storage.DiscJob{ID: j.ID, Disc: disc, Title: p.Title, SeriesID: seriesID, DownloadID: download, EpisodeIDs: p.Episodes, Label: label})
	}
	return m.queue(ctx, jobs, rows)
}

func (m *Manager) queue(ctx context.Context, jobs []converter.Job, rows []storage.DiscJob) error {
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

// newJob makes the converter's job for a title. The quality goes in the name,
// which is where Radarr and Sonarr read it from.
func newJob(disc string, title converter.Title, label string, set converter.Settings) (converter.Job, error) {
	quality := "Bluray-1080p"
	if title.Height <= 576 {
		quality = "DVD"
	}
	// A title with none of the wanted languages keeps its audio rather than going silent.
	if !slices.ContainsFunc(title.Audio, func(l string) bool { return slices.Contains(strings.Split(set.Audio, ","), l) }) {
		set.Audio = "any"
	}
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return converter.Job{}, err
	}
	return converter.Job{
		ID: hex.EncodeToString(b), Path: disc, Title: title.Index, Seconds: title.Seconds,
		Name: converter.SafeName(label+" "+quality) + ".mkv", Settings: set,
	}, nil
}

// SubmitMovie queues one title of a disc as a movie.
func (m *Manager) SubmitMovie(ctx context.Context, disc string, movieID int64, title int, set converter.Settings, replace bool) error {
	scan, err := m.Converter.Scan(ctx, disc)
	if err != nil {
		return err
	}
	if scan.Scanning {
		return pickError("the disc is still being read; try again in a moment")
	}
	t := slices.IndexFunc(scan.Titles, func(t converter.Title) bool { return t.Index == title })
	if t < 0 {
		return pickError("pick a title on the disc")
	}
	movies, err := m.Radarr.Movies(ctx)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(movies, func(mv arr.Movie) bool { return mv.ID == movieID })
	if i < 0 {
		return pickError("pick the movie it is")
	}
	if movies[i].HasFile && !replace {
		return pickError("%s already has a file; tick replace to overwrite it", movies[i].Title)
	}
	download, err := downloadOf(ctx, m.Radarr, disc)
	if err != nil {
		return err
	}
	label := fmt.Sprintf("%s (%d)", movies[i].Title, movies[i].Year)
	j, err := newJob(disc, scan.Titles[t], label, set)
	if err != nil {
		return err
	}
	return m.queue(ctx, []converter.Job{j}, []storage.DiscJob{{ID: j.ID, Disc: disc, Title: title, MovieID: movieID, DownloadID: download, Label: label}})
}

// Movies lists Radarr's movies.
func (m *Manager) Movies(ctx context.Context) ([]arr.Movie, error) { return m.Radarr.Movies(ctx) }

func within(p, folder string) bool {
	folder = strings.TrimSuffix(folder, "/")
	return folder != "" && (p == folder || strings.HasPrefix(p, folder+"/"))
}

// downloadOf is the download a disc image is part of, or "" if it isn't in the queue.
func downloadOf(ctx context.Context, a arrCommon, disc string) (string, error) {
	queue, err := a.Queue(ctx)
	if err != nil {
		return "", err
	}
	for _, q := range queue {
		if q.DownloadID != "" && within(disc, q.OutputPath) {
			return q.DownloadID, nil
		}
	}
	return "", nil
}

// finishDownload removes the stuck download a job's disc came from, without a
// blocklist or a search, once every disc in it has been imported and nothing
// from it is waiting or failed. It returns what to say about it.
func (m *Manager) finishDownload(ctx context.Context, j storage.DiscJob) (string, error) {
	if j.DownloadID == "" {
		return "", nil
	}
	var a arrCommon = m.Sonarr
	if j.MovieID > 0 {
		a = m.Radarr
	}
	jobs, err := m.DB.DiscJobs(ctx, 1000)
	if err != nil {
		return "", err
	}
	// A title tried again counts by its newest try.
	latest := map[string]storage.DiscJob{}
	for _, o := range jobs {
		if o.DownloadID != j.DownloadID {
			continue
		}
		key := fmt.Sprint(o.Disc, "|", o.Title)
		if prev, ok := latest[key]; !ok || o.CreatedAt > prev.CreatedAt || (o.CreatedAt == prev.CreatedAt && o.State == storage.DiscDone) {
			latest[key] = o
		}
	}
	imported := map[string]bool{}
	for _, o := range latest {
		if o.State != storage.DiscDone {
			return "download kept: not everything picked from it is imported", nil
		}
		imported[o.Disc] = true
	}
	queue, err := a.Queue(ctx)
	if err != nil {
		return "", err
	}
	var ids []int64
	var output string
	for _, q := range queue {
		if q.DownloadID == j.DownloadID {
			ids, output = append(ids, q.ID), q.OutputPath
		}
	}
	if len(ids) == 0 {
		return "", nil
	}
	discs, err := m.Converter.Discs(ctx)
	if err != nil {
		return "", err
	}
	for _, d := range discs {
		if within(d.Path, output) && !imported[d.Path] {
			return "download kept: it has a disc with nothing imported yet", nil
		}
	}
	if m.DryRun {
		return "dry run: the download would be removed", nil
	}
	if err := a.RemoveQueue(ctx, ids, false, true); err != nil {
		return "", err
	}
	m.DB.Audit(ctx, "discs", "removed download", j.Label, "imported from its disc images; no blocklist, no search")
	return "download removed", nil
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
			note, err := m.afterImport(ctx, j)
			if err != nil {
				log.Printf("discs: after import of %s: %v", j.Label, err)
				note = "imported; the download was left: " + err.Error()
			}
			m.set(ctx, j.ID, storage.DiscDone, 100, note)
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

// afterImport has the movie or show rescanned, then finishes the download.
func (m *Manager) afterImport(ctx context.Context, j storage.DiscJob) (string, error) {
	a, rescan := arrCommon(m.Sonarr), map[string]any{"name": "RescanSeries", "seriesId": j.SeriesID}
	if j.MovieID > 0 {
		a, rescan = m.Radarr, map[string]any{"name": "RescanMovie", "movieId": j.MovieID}
	}
	if err := m.run(ctx, a, rescan); err != nil {
		return "", err
	}
	return m.finishDownload(ctx, j)
}

// run starts a command and waits for it to complete.
func (m *Manager) run(ctx context.Context, a arrCommon, body map[string]any) error {
	id, err := a.Command(ctx, body)
	if err != nil {
		return err
	}
	for range 100 {
		status, msg, err := a.CommandStatus(ctx, id)
		if err != nil {
			return err
		}
		switch status {
		case "completed":
			return nil
		case "failed", "aborted", "cancelled", "orphaned":
			return fmt.Errorf("%v failed: %s", body["name"], msg)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(m.Wait):
		}
	}
	return fmt.Errorf("%v didn't finish in time", body["name"])
}

// importFile has Radarr or Sonarr import the file, and checks that it did: the
// command completes even when nothing was imported.
func (m *Manager) importFile(ctx context.Context, j storage.DiscJob, output string) error {
	folder := path.Dir(output)
	var a arrCommon = m.Sonarr
	var files []arr.DownloadFile
	var err error
	if j.MovieID > 0 {
		a = m.Radarr
		files, err = m.Radarr.FolderImports(ctx, j.MovieID, folder)
	} else {
		files, err = m.Sonarr.FolderImports(ctx, j.SeriesID, folder)
	}
	if err != nil {
		return err
	}
	i := slices.IndexFunc(files, func(f arr.DownloadFile) bool { return f.Path == output })
	if i < 0 {
		return errors.New("the file isn't visible to the importer, which needs the converter's output folder at the same path")
	}
	before, err := m.fileIDs(ctx, j)
	if err != nil {
		return err
	}
	item := map[string]any{"path": output, "quality": files[i].Quality, "languages": files[i].Languages}
	if j.MovieID > 0 {
		item["movieId"] = j.MovieID
	} else {
		item["seriesId"], item["episodeIds"] = j.SeriesID, j.EpisodeIDs
	}
	if err := m.run(ctx, a, map[string]any{"name": "ManualImport", "importMode": "move", "files": []map[string]any{item}}); err != nil {
		return err
	}
	after, err := m.fileIDs(ctx, j)
	if err != nil {
		return err
	}
	for key := range after {
		if after[key] == 0 || after[key] == before[key] {
			return errors.New("nothing was imported; the log in Radarr or Sonarr says why")
		}
	}
	return nil
}

// fileIDs is the file each thing the job is for has now: 0 for none.
func (m *Manager) fileIDs(ctx context.Context, j storage.DiscJob) (map[int64]int64, error) {
	out := map[int64]int64{}
	if j.MovieID > 0 {
		mv, err := m.Radarr.Movie(ctx, j.MovieID)
		out[j.MovieID] = 0
		if mv.MovieFile != nil {
			out[j.MovieID] = mv.MovieFile.ID
		}
		return out, err
	}
	eps, err := m.Sonarr.Episodes(ctx, j.SeriesID)
	all := map[int64]int64{}
	for _, e := range eps {
		all[e.ID] = e.EpisodeFileID
	}
	for _, id := range j.EpisodeIDs {
		out[id] = all[id]
	}
	return out, err
}
