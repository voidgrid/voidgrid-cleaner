package converter

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const scanOutput = `Version: {"x":1}
JSON Title Set: {"MainFeature":1,"TitleList":[{"Index":1,"Duration":{"Hours":0,"Minutes":22,"Seconds":5},
"ChapterList":[{},{}],"Geometry":{"Height":480},"AudioList":[{"LanguageCode":"eng"}],"SubtitleList":[]}]}
`

// fakeRun stands in for HandBrake, ffmpeg and ffprobe; length is what ffprobe reports.
func fakeRun(length string, tagged *[]string) Runner {
	return func(_ context.Context, line func(string), name string, args ...string) error {
		switch {
		case name == "HandBrakeCLI" && slices.Contains(args, "--scan"):
			for _, l := range strings.Split(scanOutput, "\n") {
				line(l)
			}
		case name == "HandBrakeCLI":
			line("Encoding: task 1 of 1, 45.50 %")
			return os.WriteFile(args[slices.Index(args, "-o")+1], nil, 0o600) //nolint:gosec // G703: a temp folder
		case name == "ffmpeg":
			*tagged = args
			return os.WriteFile(args[len(args)-1], nil, 0o600) //nolint:gosec // G703: a temp folder
		case name == "ffprobe":
			line(length)
		default:
			return errors.New("unexpected " + name)
		}
		return nil
	}
}

func setup(t *testing.T, length string, tagged *[]string) (*Client, *Server, string) {
	t.Helper()
	root, out := t.TempDir(), t.TempDir()
	disc := filepath.Join(root, "show", "disc1.iso")
	if err := os.MkdirAll(filepath.Dir(disc), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(disc, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Server{Roots: []string{root}, Outs: []string{out}, Tag: "skip-me", Run: fakeRun(length, tagged)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.Start(ctx)
	srv := httptest.NewServer(s.Handler(ctx))
	t.Cleanup(srv.Close)
	return &Client{BaseURL: srv.URL}, s, disc
}

func wait(t *testing.T, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}

func job(disc, out string) Job {
	return Job{Dir: filepath.Join(out, "Show", "Season 1"), ID: "0123456789abcdef", Path: disc, Title: 1, Seconds: 1325, Name: "Show - S01E01 DVD.mkv", Settings: Defaults}
}

func TestScanAndConvert(t *testing.T) {
	var tagged []string
	c, s, disc := setup(t, "1325.4", &tagged)
	ctx := context.Background()
	if ds, err := c.Discs(ctx); err != nil || len(ds) != 1 || ds[0].Path != disc {
		t.Fatalf("discs: %+v, %v", ds, err)
	}
	var sc Scan
	wait(t, func() bool { sc, _ = c.Scan(ctx, disc); return !sc.Scanning })
	if len(sc.Titles) != 1 || sc.Titles[0].Seconds != 1325 || sc.Titles[0].Chapters != 2 || sc.Titles[0].Audio[0] != "eng" {
		t.Fatalf("scan: %+v", sc)
	}
	if err := c.Add(ctx, job(disc, s.Outs[0])); err != nil {
		t.Fatal(err)
	}
	var st Status
	wait(t, func() bool {
		st, _ = c.Job(ctx, job(disc, s.Outs[0]).ID)
		return st.State == Done || st.State == Failed
	})
	if st.State != Done || st.Output != filepath.Join(job(disc, s.Outs[0]).Dir, "Show - S01E01 DVD.mkv") {
		t.Fatalf("job: %+v", st)
	}
	if !slices.Contains(tagged, "comment=skip-me") {
		t.Fatalf("not tagged: %v", tagged)
	}
	if _, err := c.Job(ctx, "ffffffffffffffff"); !errors.Is(err, ErrNoJob) {
		t.Fatalf("unknown job: %v", err)
	}
}

// A failed job leaves the library folder as it was: nothing of its own, and
// nothing else touched.
func TestShortFileFails(t *testing.T) {
	var tagged []string
	c, s, disc := setup(t, "200", &tagged)
	ctx := context.Background()
	j := job(disc, s.Outs[0])
	if err := os.MkdirAll(j.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(j.Dir, "other.mkv"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Add(ctx, j); err != nil {
		t.Fatal(err)
	}
	var st Status
	wait(t, func() bool { st, _ = c.Job(ctx, j.ID); return st.State == Done || st.State == Failed })
	if st.State != Failed {
		t.Fatalf("job: %+v", st)
	}
	left, err := os.ReadDir(j.Dir)
	if err != nil || len(left) != 1 || left[0].Name() != "other.mkv" {
		t.Fatalf("folder: %v %v", left, err)
	}
}

// A file that's already there is never written over.
func TestNeverOverwrites(t *testing.T) {
	var tagged []string
	c, s, disc := setup(t, "1325", &tagged)
	ctx := context.Background()
	j := job(disc, s.Outs[0])
	if err := os.MkdirAll(j.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(j.Dir, j.Name), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Add(ctx, j); err != nil {
		t.Fatal(err)
	}
	var st Status
	wait(t, func() bool { st, _ = c.Job(ctx, j.ID); return st.State == Done || st.State == Failed })
	got, err := os.ReadFile(filepath.Join(j.Dir, j.Name))
	if st.State != Failed || err != nil || string(got) != "keep" {
		t.Fatalf("%+v %q %v", st, got, err)
	}
}

func TestRefuses(t *testing.T) {
	var tagged []string
	c, s, disc := setup(t, "1", &tagged)
	ctx := context.Background()
	outside := filepath.Join(t.TempDir(), "other.iso")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(filepath.Dir(disc), "link.iso")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Job){
		"a destination outside":  func(j *Job) { j.Dir = t.TempDir() },
		"the output root itself": func(j *Job) { j.Dir = s.Outs[0] },
		"outside the roots":      func(j *Job) { j.Path = outside },
		"a link out of a root":   func(j *Job) { j.Path = link },
		"a path in the name":     func(j *Job) { j.Name = "../x.mkv" },
		"a path in the job ID":   func(j *Job) { j.ID = "../x" },
		"arguments as language":  func(j *Job) { j.Audio = "--help" },
	} {
		j := job(disc, s.Outs[0])
		change(&j)
		if err := c.Add(ctx, j); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

// Unpacked DVDs and Blu-rays are discs too: the folder is the disc.
func TestDiscFolders(t *testing.T) {
	var tagged []string
	c, s, disc := setup(t, "1", &tagged)
	root := s.Roots[0]
	for _, f := range []string{"dvd/VIDEO_TS/VIDEO_TS.IFO", "dvd/VIDEO_TS/VTS_01_1.VOB", "bd/BDMV/index.bdmv", "loose/VIDEO_TS.IFO", "not/VIDEO_TS/readme.txt"} {
		p := filepath.Join(root, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ds, err := c.Discs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range ds {
		got = append(got, d.Path)
	}
	want := []string{filepath.Join(root, "bd"), filepath.Join(root, "dvd"), filepath.Join(root, "loose"), disc}
	if !slices.Equal(got, want) {
		t.Fatalf("%v, want %v", got, want)
	}
	for _, p := range want[:3] {
		if _, err := s.disc(p); err != nil {
			t.Errorf("%s refused: %v", p, err)
		}
	}
	if _, err := s.disc(filepath.Join(root, "not")); err == nil {
		t.Error("accepted a folder that isn't a disc")
	}
}
