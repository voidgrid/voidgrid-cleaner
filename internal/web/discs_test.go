package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/arr"
	"github.com/voidgrid/voidgrid-cleaner/internal/converter"
	"github.com/voidgrid/voidgrid-cleaner/internal/discs"
)

type fakeDiscs struct {
	scanning bool
	picks    []discs.Pick
	set      converter.Settings
}

func (f *fakeDiscs) Discs(context.Context) ([]converter.Disc, error) {
	return []converter.Disc{{Path: "/m/tv/Show & Co/d1.iso", Size: 1 << 30}}, nil
}

func (f *fakeDiscs) Scan(context.Context, string) (converter.Scan, error) {
	if f.scanning {
		return converter.Scan{Scanning: true}, nil
	}
	return converter.Scan{Titles: []converter.Title{{Index: 3, Seconds: 1325, Audio: []string{"eng"}}}}, nil
}

func (f *fakeDiscs) Series(context.Context) ([]arr.Series, error) {
	return []arr.Series{{ID: 5, Title: "Show"}}, nil
}

func (f *fakeDiscs) Episodes(context.Context, int64) ([]arr.Episode, error) {
	return []arr.Episode{{ID: 11, SeasonNumber: 1, EpisodeNumber: 2, HasFile: true}}, nil
}

func (f *fakeDiscs) Submit(_ context.Context, _ string, _ int64, p []discs.Pick, s converter.Settings, _ bool) error {
	f.picks, f.set = p, s
	return nil
}

func TestDiscPages(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	if b := body(t, get(t, c, app.URL+"/discs")); !strings.Contains(b, "no converter is set up") {
		t.Fatalf("unconfigured: %s", b)
	}
	f := &fakeDiscs{scanning: true}
	s.Discs = f
	if b := body(t, get(t, c, app.URL+"/discs")); !strings.Contains(b, `href="/discs/disc?path=%2fm%2ftv%2fShow%20%26%20Co%2fd1.iso"`) {
		t.Fatalf("list: %s", b)
	}
	if resp := get(t, c, app.URL+"/discs/disc?path=x.iso"); resp.Header.Get("Refresh") == "" {
		t.Fatal("a disc being read doesn't reload")
	}
	f.scanning = false
	b := body(t, get(t, c, app.URL+"/discs/disc?path=x.iso&series=5"))
	for _, want := range []string{`name="ep_3"`, "0:22:05", "S01E02 (has a file)", `value="24"`} {
		if !strings.Contains(b, want) {
			t.Errorf("disc page lacks %q", want)
		}
	}
	resp := postForm(t, c, app.URL+"/discs/jobs", url.Values{
		"path": {"x.iso"}, "series": {"5"}, "ep_3": {"11"}, "also_3": {""}, "ep_4": {""},
		"quality": {"22"}, "height": {"720"}, "audio": {"eng, jpn"}, "subs": {"eng"},
	})
	if resp.StatusCode != http.StatusSeeOther || len(f.picks) != 1 || f.picks[0].Title != 3 || f.picks[0].Episodes[0] != 11 ||
		f.set.Quality != 22 || f.set.MaxHeight != 720 || f.set.Audio != "eng,jpn" {
		t.Fatalf("submit: %d, %+v, %+v", resp.StatusCode, f.picks, f.set)
	}
}
