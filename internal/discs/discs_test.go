package discs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/arr"
	"github.com/voidgrid/voidgrid-cleaner/internal/converter"
	"github.com/voidgrid/voidgrid-cleaner/internal/storage"
)

type fake struct {
	jobs     []converter.Job
	status   converter.Status
	lost     bool
	imports  bool // whether Sonarr really imports
	imported bool
	command  map[string]any
	commands []string
	queue    []arr.QueueRecord
	removed  []string
	deleted  []int64
	discs    []converter.Disc
}

func (f *fake) Discs(context.Context) ([]converter.Disc, error) { return f.discs, nil }
func (f *fake) Scan(context.Context, string) (converter.Scan, error) {
	return converter.Scan{Titles: []converter.Title{
		{Index: 1, Seconds: 1300, Height: 480, Audio: []string{"eng"}},
		{Index: 2, Seconds: 1301, Height: 480, Audio: []string{"fra"}},
	}}, nil
}

func (f *fake) Add(_ context.Context, j converter.Job) error { f.jobs = append(f.jobs, j); return nil }

func (f *fake) Job(context.Context, string) (converter.Status, error) {
	if f.lost {
		return converter.Status{}, converter.ErrNoJob
	}
	return f.status, nil
}

func (f *fake) Series(context.Context) ([]arr.Series, error) {
	return []arr.Series{{ID: 5, Title: "Show: Part/Two", Path: "/tv/Show", SeasonFolder: true}}, nil
}

func (f *fake) Episodes(context.Context, int64) ([]arr.Episode, error) {
	eps := []arr.Episode{
		{ID: 1, SeasonNumber: 1, EpisodeNumber: 1},
		{ID: 2, SeasonNumber: 1, EpisodeNumber: 2},
		{ID: 3, SeasonNumber: 1, EpisodeNumber: 3, HasFile: true, EpisodeFileID: 30},
	}
	if f.imported {
		eps[0].EpisodeFileID = 10
	}
	return eps, nil
}

func (f *fake) Command(_ context.Context, c map[string]any) (int64, error) {
	f.commands = append(f.commands, c["name"].(string))
	if strings.HasPrefix(fmt.Sprint(c["name"]), "Rescan") {
		f.command, f.imported = c, f.imports
	}
	return 1, nil
}

func (f *fake) CommandStatus(context.Context, int64) (string, string, error) {
	return "completed", "", nil
}

func (f *fake) Queue(context.Context) ([]arr.QueueRecord, error) { return f.queue, nil }
func (f *fake) RemoveQueue(_ context.Context, ids []int64, blocklist, skip bool) error {
	f.removed = append(f.removed, fmt.Sprint(ids, blocklist, skip))
	return nil
}

type fakeRadarr struct{ *fake }

func (f fakeRadarr) Movies(context.Context) ([]arr.Movie, error) {
	return []arr.Movie{{ID: 3, Title: "Film", Year: 1999, Path: "/movies/Film (1999)"}}, nil
}

func (f fakeRadarr) Movie(context.Context, int64) (arr.Movie, error) {
	m := arr.Movie{ID: 3}
	if f.imported {
		_ = json.Unmarshal([]byte(`{"movieFile":{"id":9}}`), &m)
	}
	return m, nil
}

func (f fakeRadarr) DeleteMovieFile(context.Context, int64) error              { return nil }
func (f *fake) SeasonFolderFormat(context.Context) (string, error)             { return "Season {season}", nil }
func (f *fake) EpisodeFiles(context.Context, int64) ([]arr.EpisodeFile, error) { return nil, nil }
func (f *fake) DeleteEpisodeFile(_ context.Context, fileID int64) error {
	f.deleted = append(f.deleted, fileID)
	return nil
}

func (f *fake) ListFolder(context.Context, string) ([]string, []string, error) {
	return []string{f.status.Output}, nil, nil
}

func setup(t *testing.T) (*Manager, *fake) {
	t.Helper()
	db, err := storage.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	f := &fake{imports: true}
	f.queue = []arr.QueueRecord{{ID: 9, DownloadID: "D0", OutputPath: "/d.iso", TrackedDownloadState: "importBlocked"}}
	return &Manager{DB: db, Converter: f, Sonarr: f, Radarr: fakeRadarr{f}, Wait: time.Millisecond}, f
}

func states(t *testing.T, m *Manager) []string {
	t.Helper()
	js, err := m.DB.DiscJobs(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, j := range js {
		out = append(out, j.State)
	}
	return out
}

func TestSubmitChecksEveryPick(t *testing.T) {
	m, f := setup(t)
	ctx := context.Background()
	for name, picks := range map[string][]Pick{
		"nothing":            nil,
		"an episode twice":   {{Title: 1, Episodes: []int64{1}}, {Title: 2, Episodes: []int64{1}}},
		"an existing file":   {{Title: 1, Episodes: []int64{1}}, {Title: 2, Episodes: []int64{3}}},
		"an unknown title":   {{Title: 9, Episodes: []int64{1}}},
		"an unknown episode": {{Title: 1, Episodes: []int64{99}}},
	} {
		if err := m.Submit(ctx, "/d.iso", 5, picks, converter.Defaults, false); !errors.Is(err, ErrPick) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(f.jobs) != 0 || len(states(t, m)) != 0 {
		t.Fatalf("queued something: %+v", f.jobs)
	}
	err := m.Submit(ctx, "/d.iso", 5, []Pick{{Title: 1, Episodes: []int64{1, 2}}, {Title: 2, Episodes: []int64{3}}}, converter.Defaults, true)
	if err != nil {
		t.Fatal(err)
	}
	if f.jobs[0].Name != "Show: Part Two - S01E01-E02 DVD.mkv" || f.jobs[0].Audio != converter.Defaults.Audio || f.jobs[1].Audio != "any" {
		t.Fatalf("jobs: %+v", f.jobs)
	}
}

func TestTick(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*fake)
		want   string
	}{
		"still going":       {func(f *fake) { f.status = converter.Status{State: converter.Running, Percent: 40} }, storage.DiscConverting},
		"converter failed":  {func(f *fake) { f.status = converter.Status{State: converter.Failed, Error: "bad disc"} }, storage.DiscFailed},
		"converter lost it": {func(f *fake) { f.lost = true }, storage.DiscFailed},
		"imported":          {func(f *fake) { f.status = converter.Status{State: converter.Done, Output: "/o/a/x.mkv"} }, storage.DiscDone},
		"sonarr took nothing": {func(f *fake) {
			f.status, f.imports = converter.Status{State: converter.Done, Output: "/o/a/x.mkv"}, false
		}, storage.DiscFailed},
	} {
		m, f := setup(t)
		ctx := context.Background()
		if err := m.Submit(ctx, "/d.iso", 5, []Pick{{Title: 1, Episodes: []int64{1}}}, converter.Defaults, false); err != nil {
			t.Fatal(err)
		}
		c.change(f)
		m.Tick(ctx)
		if got := states(t, m); len(got) != 1 || got[0] != c.want {
			t.Errorf("%s: %v, want %s", name, got, c.want)
		}
	}
}

// A stuck download goes once every disc in it is imported, and not before.
func TestStuckDownloadRemovedAfterEveryDisc(t *testing.T) {
	m, f := setup(t)
	ctx := context.Background()
	f.queue = []arr.QueueRecord{{ID: 4, DownloadID: "D1", OutputPath: "/dl/Film", TrackedDownloadStatus: "warning"}}
	f.discs = []converter.Disc{{Path: "/dl/Film/d1.iso"}, {Path: "/dl/Film/d2.iso"}, {Path: "/dl/Film Two/x.iso"}}
	f.status = converter.Status{State: converter.Done, Output: "/o/a/x.mkv"}
	convert := func(disc string) {
		f.imported = false
		if err := m.SubmitMovie(ctx, disc, 3, 1, converter.MovieDefaults, false); err != nil {
			t.Fatal(err)
		}
		m.Tick(ctx)
	}
	convert("/dl/Film/d1.iso")
	if len(f.removed) != 0 {
		t.Fatalf("removed with a disc left: %v", f.removed)
	}
	convert("/dl/Film/d2.iso")
	if len(f.removed) != 1 || f.removed[0] != "[4] false true" || !slices.Contains(f.commands, "RescanMovie") {
		t.Fatalf("%v %v %v", f.removed, f.commands, states(t, m))
	}
	if f.jobs[0].TenBit || f.jobs[0].Quality != 23 {
		t.Fatalf("movie settings: %+v", f.jobs[0].Settings)
	}
}

// An old file goes only when replacing was asked for.
func TestReplace(t *testing.T) {
	m, f := setup(t)
	ctx := context.Background()
	f.status = converter.Status{State: converter.Done, Output: "/tv/Show/Season 1/x.mkv"}
	if err := m.Submit(ctx, "/d.iso", 5, []Pick{{Title: 1, Episodes: []int64{3}}}, converter.Defaults, true); err != nil {
		t.Fatal(err)
	}
	if f.jobs[0].Dir != "/tv/Show/Season 1" {
		t.Fatalf("dir: %q", f.jobs[0].Dir)
	}
	m.Tick(ctx)
	if len(f.deleted) != 1 {
		t.Fatalf("deleted %v", f.deleted)
	}
}

func (f *fake) RootFolders(context.Context) ([]arr.RootFolder, error) {
	return []arr.RootFolder{{Path: "/tv"}}, nil
}

// Only a disc in a library or a finished, stuck download can be converted.
func TestOnlyDoctorDiscs(t *testing.T) {
	m, f := setup(t)
	ctx := context.Background()
	for name, queue := range map[string][]arr.QueueRecord{
		"not in the queue":  nil,
		"not stuck":         {{DownloadID: "D0", OutputPath: "/d.iso", TrackedDownloadStatus: "ok"}},
		"still downloading": {{DownloadID: "D0", OutputPath: "/d.iso", TrackedDownloadStatus: "warning", Sizeleft: 1}},
	} {
		f.queue = queue
		if _, err := m.Scan(ctx, "/d.iso"); !errors.Is(err, ErrPick) {
			t.Errorf("%s, scan: %v", name, err)
		}
		if err := m.Submit(ctx, "/d.iso", 5, []Pick{{Title: 1, Episodes: []int64{1}}}, converter.Defaults, false); !errors.Is(err, ErrPick) {
			t.Errorf("%s, submit: %v", name, err)
		}
		if err := m.SubmitMovie(ctx, "/d.iso", 3, 1, converter.MovieDefaults, false); !errors.Is(err, ErrPick) {
			t.Errorf("%s, movie: %v", name, err)
		}
	}
	if len(f.jobs) != 0 {
		t.Fatalf("queued: %+v", f.jobs)
	}
	if _, err := m.Scan(ctx, "/tv/Show/d.iso"); err != nil {
		t.Fatalf("library disc: %v", err)
	}
}
