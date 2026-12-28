package doctor

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/arr"
)

func downloadFile(t *testing.T, js string) arr.DownloadFile {
	t.Helper()
	var f arr.DownloadFile
	if err := json.Unmarshal([]byte(js), &f); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestImportPlan(t *testing.T) {
	good := downloadFile(t, `{"path":"/d/a.mkv","movie":{"id":1}}`)
	for name, c := range map[string]struct {
		reason string
		files  []arr.DownloadFile
		want   bool
	}{
		"identified":            {"Unable to determine if file is a sample", []arr.DownloadFile{good}, true},
		"judged a sample":       {"Sample", []arr.DownloadFile{good}, true},
		"two files, one movie":  {"Sample", []arr.DownloadFile{good, downloadFile(t, `{"path":"/d/s.mkv","movie":{"id":1}}`)}, false},
		"a disc image":          {"x", []arr.DownloadFile{downloadFile(t, `{"path":"/d/a.iso","movie":{"id":1}}`)}, false},
		"not identified":        {"x", []arr.DownloadFile{downloadFile(t, `{"path":"/d/a.mkv"}`)}, false},
		"match in doubt":        {"Episode was unexpected considering the folder name", []arr.DownloadFile{good}, false},
		"dangerous":             {"Caution: Found potentially dangerous file with extension: .lnk", []arr.DownloadFile{good}, false},
		"no audio":              {"x", []arr.DownloadFile{downloadFile(t, `{"path":"/d/a.mkv","movie":{"id":1},"rejections":[{"reason":"No audio tracks detected"}]}`)}, false},
		"still being unpacked":  {"File is still being unpacked", []arr.DownloadFile{good}, false},
		"not enough free space": {"Not enough free space", []arr.DownloadFile{good}, false},
	} {
		if got, lines := importPlan(fixData{App: appRadarr, NewName: c.reason}, c.files); got != c.want {
			t.Errorf("%s: %v %q", name, got, lines)
		}
	}
}

// finished is a completed download Radarr won't import.
func finished(reason string) []arr.QueueRecord {
	q := stuckPack()[0]
	q.OutputPath = "/dl/Show.S01"
	q.StatusMessages[0].Messages = []string{reason}
	return []arr.QueueRecord{q}
}

func TestJunkDownloads(t *testing.T) {
	video := downloadFile(t, `{"path":"/dl/Show.S01/a.mkv"}`)
	silent := downloadFile(t, `{"path":"/dl/Show.S01/a.mkv","rejections":[{"reason":"No audio tracks detected"}]}`)
	for name, c := range map[string]struct {
		reason  string
		imports []arr.DownloadFile
		folders map[string][]string
		removed bool
	}{
		"only an archive": {"No files found are eligible", nil, map[string][]string{"/dl/Show.S01/": {"/dl/Show.S01/x.rar"}}, true},
		"one bad file":    {"No files found are eligible", nil, map[string][]string{"/dl/": {"/dl/Show.S01"}}, true},
		"files unseen":    {"No files found are eligible", nil, nil, false},
		"a disc image":    {"No files found are eligible", nil, map[string][]string{"/dl/Show.S01/": {"/dl/Show.S01/d.iso"}}, false},
		"not finished":    {"No files found are eligible", nil, map[string][]string{"/dl/Show.S01/": {"/dl/Show.S01/x.part"}}, false},
		"has a video":     {"Sample", []arr.DownloadFile{video}, nil, false},
		"no audio":        {"No audio tracks detected", []arr.DownloadFile{silent}, nil, true},
		"one of two mute": {"x", []arr.DownloadFile{silent, video}, nil, false},
		"dangerous":       {"Caution: Found executable file with extension: '.exe'", []arr.DownloadFile{video}, nil, true},
	} {
		for _, dry := range []bool{false, true} {
			w := newWorld(t)
			alerts := &fakeAlerts{}
			w.d.Alerts, w.d.DryRun = alerts, dry
			w.sonarr.queue, w.sonarr.imports, w.sonarr.folders = finished(c.reason), c.imports, c.folders
			if err := w.d.CheckDownloads(context.Background()); err != nil {
				t.Fatal(err)
			}
			want := c.removed && !dry
			if got := len(w.sonarr.removed) == 1; got != want {
				t.Errorf("%s (dry %v): removed %q", name, dry, w.sonarr.removed)
			}
			if want && (w.sonarr.removed[0] != "[1] blocklist=true skip=false" || len(alerts.notices) != 1 || len(alerts.posted) != 0) {
				t.Errorf("%s: %q %q %q", name, w.sonarr.removed, alerts.notices, alerts.posted)
			}
			if c.removed && dry && !strings.Contains(strings.Join(alerts.posted, ""), "Dry run") {
				t.Errorf("%s: dry run didn't say: %q", name, alerts.posted)
			}
		}
	}
}

func TestImportPicked(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.sonarr.queue = finished("Unable to parse file")
	w.sonarr.imports = []arr.DownloadFile{downloadFile(t, `{"path":"/dl/Show.S01/a.mkv"}`)}
	w.sonarr.eps = []arr.Episode{{ID: 7, SeasonNumber: 1, EpisodeNumber: 1}}
	if err := w.d.CheckDownloads(ctx); err != nil {
		t.Fatal(err)
	}
	f := w.open(t, KindStuck)[0]
	choice, err := PickChoice([]Pick{{Path: "/dl/Show.S01/a.mkv", SeriesID: 5, Episodes: []int64{7}}})
	if err != nil {
		t.Fatal(err)
	}
	// No history of an import: the command completing isn't enough.
	if j := w.fix(t, f, choice); j.State == "done" {
		t.Fatalf("%+v", j)
	}
	w.sonarr.history = []arr.HistoryRecord{{DownloadID: "SAB1", EventType: importedEvent}}
	if j := w.fix(t, f, choice); j.State != "done" {
		t.Fatalf("%+v", j)
	}
	cmd, err := json.Marshal(w.sonarr.commands[0])
	if err != nil || !strings.Contains(string(cmd), `"episodeIds":[7]`) || !strings.Contains(string(cmd), `"seriesId":5`) {
		t.Fatalf("%s %v", cmd, err)
	}
	if _, err := PickChoice([]Pick{{Path: "a", Episodes: []int64{7}}, {Path: "b", Episodes: []int64{7}}}); err == nil {
		t.Fatal("accepted the same episode twice")
	}
}

func TestDiscFolderFiles(t *testing.T) {
	got := discsIn([]string{"/d/A/VIDEO_TS/VTS_01_1.VOB", "/d/A/VIDEO_TS/VIDEO_TS.IFO", "/d/B/BDMV/STREAM/1.m2ts", "/d/c.iso", "/d/e.mkv"})
	if !slices.Equal(got, []string{"/d/A", "/d/B", "/d/c.iso"}) {
		t.Fatalf("%v", got)
	}
	// A piece of a disc is never imported as a file of its own.
	piece := downloadFile(t, `{"path":"/d/B/BDMV/STREAM/1.m2ts","movie":{"id":1}}`)
	if ok, lines := importPlan(fixData{App: appRadarr}, []arr.DownloadFile{piece}); ok {
		t.Fatalf("%q", lines)
	}
}
