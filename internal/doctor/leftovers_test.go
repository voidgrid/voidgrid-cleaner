package doctor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/arr"
	"github.com/voidgrid/voidgrid-cleaner/internal/clients/qbittorrent"
	"github.com/voidgrid/voidgrid-cleaner/internal/clients/sabnzbd"
	"github.com/voidgrid/voidgrid-cleaner/internal/storage"
)

type fakeTorrents struct {
	list    []qbittorrent.Torrent
	deleted []string
}

func (f *fakeTorrents) Torrents(context.Context) ([]qbittorrent.Torrent, error) { return f.list, nil }

func (f *fakeTorrents) Delete(_ context.Context, hash string, files bool) error {
	f.deleted = append(f.deleted, hash+map[bool]string{true: "+files", false: ""}[files])
	return nil
}

type fakeUsenet struct {
	jobs      []sabnzbd.Job
	forgotten []string
	dirs      []string
}

func (f *fakeUsenet) CategoryDirs(context.Context) ([]string, error) { return f.dirs, nil }

func (f *fakeUsenet) History(context.Context) ([]sabnzbd.Job, error) { return f.jobs, nil }
func (f *fakeUsenet) Forget(_ context.Context, id string) error {
	f.forgotten = append(f.forgotten, id)
	return nil
}

func record(t *testing.T, js string) arr.HistoryRecord {
	t.Helper()
	var r arr.HistoryRecord
	if err := json.Unmarshal([]byte(js), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func torrent(hash, name, category string) qbittorrent.Torrent {
	return qbittorrent.Torrent{
		Hash: hash, Name: name, Category: category, ContentPath: "/t/" + hash, Progress: 1,
		MaxRatio: 1, Ratio: 0.5, MaxSeeding: -1, MaxInactive: -1,
	}
}

func subjects(fs []storage.Finding) string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Subject)
	}
	return strings.Join(out, " ")
}

func cleanupWorld(t *testing.T) (*world, *fakeTorrents) {
	t.Helper()
	w := newWorld(t)
	w.sonarr.series = []arr.Series{{ID: 7, Title: "Show", TvdbID: 70, Path: filepath.Join(w.root, "Show")}}
	w.sonarr.eps = []arr.Episode{{SeasonNumber: 1, EpisodeNumber: 1}, {SeasonNumber: 1, EpisodeNumber: 2, HasFile: true}}
	w.radarr.categories, w.sonarr.categories = []string{"radarr"}, []string{"sonarr"}
	w.radarr.history = []arr.HistoryRecord{
		record(t, `{"downloadId":"GONE","movie":{"tmdbId":999}}`),
		record(t, `{"downloadId":"KEPT","movie":{"tmdbId":100}}`),
	}
	w.sonarr.history = []arr.HistoryRecord{
		record(t, `{"downloadId":"PACK","series":{"tvdbId":70},"episode":{"seasonNumber":1,"episodeNumber":1}}`),
		record(t, `{"downloadId":"PACK","series":{"tvdbId":70},"episode":{"seasonNumber":1,"episodeNumber":2}}`),
	}
	ts := &fakeTorrents{list: []qbittorrent.Torrent{
		torrent("gone", "Old.Film.1999", "radarr"),
		torrent("kept", "Film.2000", "radarr"),
		torrent("pack", "Show.S01", "sonarr"),
		torrent("named", "Film.2000.PROPER", "radarr"),
		torrent("likely", "Vanished.1988.1080p", "radarr"),
		torrent("mine", "linux.iso", ""),
	}}
	w.d.Torrents = ts
	return w, ts
}

func TestDownloadsAreSorted(t *testing.T) {
	w, _ := cleanupWorld(t)
	w.run(t)
	for kind, want := range map[string]string{KindLeftover: "qbit:gone", KindLikelyLeftover: "qbit:likely", KindManualDownload: "qbit:named qbit:mine"} {
		if got := subjects(w.open(t, kind)); got != want {
			t.Errorf("%s = %q, want %q", kind, got, want)
		}
	}
	// The pack goes once its last episode has, and Radarr forgetting a movie
	// doesn't lose what was copied.
	w.sonarr.eps[1].HasFile = false
	w.radarr.history = nil
	w.run(t)
	if got := w.open(t, KindLeftover); len(got) != 2 {
		t.Fatalf("leftovers = %q", subjects(got))
	}
}

func TestApprovedTorrentWaitsForItsLimit(t *testing.T) {
	w, ts := cleanupWorld(t)
	ctx := context.Background()
	w.run(t)
	f := w.open(t, KindLeftover)[0]
	msg, err := w.d.applyDownload(ctx, f, "admin")
	if err != nil || len(ts.deleted) != 0 || !strings.Contains(msg, "share limit") {
		t.Fatal(msg, err, ts.deleted)
	}
	if err := w.d.removeApproved(ctx); err != nil || len(ts.deleted) != 0 {
		t.Fatal(err, ts.deleted)
	}
	ts.list[0].Ratio = 1
	if err := w.d.removeApproved(ctx); err != nil || len(ts.deleted) != 1 || ts.deleted[0] != "gone+files" {
		t.Fatal(err, ts.deleted)
	}
	if a, _ := w.d.DB.DownloadApprovals(ctx); len(a) != 0 {
		t.Fatal("still approved", a)
	}
}

func TestDismissingCancelsAndCrossSeedsKeepFiles(t *testing.T) {
	w, ts := cleanupWorld(t)
	ctx := context.Background()
	w.run(t)
	f := w.open(t, KindLeftover)[0]
	if _, err := w.d.applyDownload(ctx, f, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := w.d.DB.SetFindingState(ctx, f.ID, "dismissed"); err != nil {
		t.Fatal(err)
	}
	ts.list[0].Ratio = 1
	if err := w.d.removeApproved(ctx); err != nil || len(ts.deleted) != 0 {
		t.Fatal(err, ts.deleted)
	}
	ts.list[1].ContentPath = ts.list[0].ContentPath
	if _, err := w.d.applyDownload(ctx, f, "admin"); err != nil || len(ts.deleted) != 1 || ts.deleted[0] != "gone" {
		t.Fatal(err, ts.deleted)
	}
}

func TestSabRemovalStaysInItsFolder(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.sonarr.series = []arr.Series{{ID: 7, Title: "Show", TvdbID: 70, Path: filepath.Join(w.root, "Show")}}
	dir, outside := t.TempDir(), t.TempDir()
	for _, p := range []string{filepath.Join(dir, "tv", "job"), filepath.Join(outside, "keep")} {
		if err := os.MkdirAll(p, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	job := func(id, storage string) sabnzbd.Job {
		return sabnzbd.Job{ID: id, Name: id, Category: "tv", Status: "Completed", Storage: storage}
	}
	sab := &fakeUsenet{jobs: []sabnzbd.Job{
		job("good", "/sab/tv/job"), job("gone", "/sab/tv/imported"), job("root", "/sab"), job("category", "/sab/tv"),
		job("outside", "/elsewhere/x"), job("dots", "/sab/../etc"), job("escape", "/sab/link/keep"), job("good", "/sab/tv/job"),
	}}
	w.d.Usenet, w.d.Sab = sab, SabFolder{Dir: dir, Remote: "/sab"}
	w.run(t)
	got := w.open(t, KindManualDownload)
	if subjects(got) != "sab:good" {
		t.Fatalf("listed %q %+v", subjects(got), w.d.CleanupStatus())
	}
	if _, err := w.d.applyDownload(ctx, got[0], "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "tv", "job")); !os.IsNotExist(err) {
		t.Fatal("still there", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "keep")); err != nil || len(sab.forgotten) != 1 {
		t.Fatal(err, sab.forgotten)
	}
	// A missing mount lists nothing rather than saying it's all gone.
	w.d.Sab.Dir = filepath.Join(dir, "missing")
	w.run(t)
	if w.d.CleanupStatus().Error == "" {
		t.Fatal("a missing folder read as empty")
	}
}

func TestDryRunRemovesNothing(t *testing.T) {
	w, ts := cleanupWorld(t)
	w.d.DryRun = true
	w.run(t)
	msg, err := w.d.applyDownload(context.Background(), w.open(t, KindLeftover)[0], "admin")
	if err != nil || !strings.HasPrefix(msg, "dry run") || len(ts.deleted) != 0 {
		t.Fatal(msg, err, ts.deleted)
	}
}

func TestFilesWithNoHistoryAreListed(t *testing.T) {
	w := newWorld(t)
	w.sonarr.series = []arr.Series{{ID: 7, Title: "Show", TvdbID: 70, Path: filepath.Join(w.root, "Show")}}
	dir := t.TempDir()
	for _, p := range []string{"tv/known/a", "tv/stray/a", "loose/a", "_UNPACK_x/a", "tv/unpacking/a", "tv/new/a"} {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w.d.Usenet = &fakeUsenet{dirs: []string{"tv", "tv*"}, jobs: []sabnzbd.Job{
		{ID: "k", Name: "known", Category: "tv", Status: "Completed", Storage: "/sab/tv/known"},
		{ID: "u", Name: "unpacking", Category: "tv", Status: "Extracting"},
	}}
	w.d.Sab = SabFolder{Dir: dir, Remote: "/sab"}
	// Everything but tv/new is older than a day.
	old := time.Now().Add(-48 * time.Hour)
	if err := filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		if err != nil || strings.Contains(p, "new") {
			return err
		}
		return os.Chtimes(p, old, old) //nolint:gosec // the test's own temp folder
	}); err != nil {
		t.Fatal(err)
	}
	w.run(t)
	got := w.open(t, KindManualDownload)
	if s := subjects(got); s != "sab:k sabfile:loose sabfile:tv/stray" && s != "sabfile:loose sab:k sabfile:tv/stray" {
		t.Fatalf("listed %q %+v", s, w.d.CleanupStatus())
	}
	for _, f := range got {
		if f.Subject == "sabfile:loose" {
			if _, err := w.d.applyDownload(context.Background(), f, "admin"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "loose")); !os.IsNotExist(err) {
		t.Fatal("still there", err)
	}
}

func TestUnfinishedManualTorrentIsRemovedNow(t *testing.T) {
	w, ts := cleanupWorld(t)
	ts.list = []qbittorrent.Torrent{torrent("half", "linux.iso", ""), torrent("grab", "Old.Film.1999", "radarr")}
	ts.list[0].Progress, ts.list[1].Progress = 0.4, 0.4
	ts.list[1].Hash = "gone"
	w.run(t)
	got := w.open(t, KindManualDownload)
	if subjects(got) != "qbit:half" || len(w.open(t, KindLeftover)) != 0 {
		t.Fatalf("listed %q", subjects(got))
	}
	if _, err := w.d.applyDownload(context.Background(), got[0], "admin"); err != nil || len(ts.deleted) != 1 {
		t.Fatal(err, ts.deleted)
	}
}

func TestProwlarrDownloadsAreListedAsManual(t *testing.T) {
	w, ts := cleanupWorld(t)
	ts.list = []qbittorrent.Torrent{torrent("p", "Film.2000", "prowlarr")}
	dir := t.TempDir()
	old := time.Now().Add(-48 * time.Hour)
	for _, job := range []string{"known", "stray"} {
		full := filepath.Join(dir, "prowlarr", job)
		if err := os.MkdirAll(full, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(full, old, old); err != nil {
			t.Fatal(err)
		}
	}
	w.d.Usenet = &fakeUsenet{dirs: []string{"prowlarr", "prowlarr"}, jobs: []sabnzbd.Job{
		{ID: "k", Name: "known", Category: "prowlarr", Status: "Completed", Storage: "/sab/prowlarr/known"},
	}}
	w.d.Sab = SabFolder{Dir: dir, Remote: "/sab"}
	w.run(t)
	got := w.open(t, KindManualDownload)
	listed := map[string]string{}
	for _, f := range got {
		listed[f.Subject] = f.Detail
	}
	if len(listed) != 3 || listed["sabfile:prowlarr/stray"] == "" ||
		!strings.Contains(listed["qbit:p"], "Category: prowlarr.") || !strings.Contains(listed["sab:k"], "Category: prowlarr.") {
		t.Fatalf("listed %v %+v", listed, w.d.CleanupStatus())
	}
}
