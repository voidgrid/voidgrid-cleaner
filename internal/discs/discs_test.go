package discs

import (
	"context"
	"errors"
	"path/filepath"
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
}

func (f *fake) Discs(context.Context) ([]converter.Disc, error) { return nil, nil }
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
	return []arr.Series{{ID: 5, Title: "Show: Part/Two"}}, nil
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

func (f *fake) FolderImports(context.Context, int64, string) ([]arr.DownloadFile, error) {
	return []arr.DownloadFile{{Path: f.status.Output}}, nil
}

func (f *fake) Command(_ context.Context, c map[string]any) (int64, error) {
	f.command, f.imported = c, f.imports
	return 1, nil
}

func (f *fake) CommandStatus(context.Context, int64) (string, string, error) {
	return "completed", "", nil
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
	return &Manager{DB: db, Converter: f, Sonarr: f, Wait: time.Millisecond}, f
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
