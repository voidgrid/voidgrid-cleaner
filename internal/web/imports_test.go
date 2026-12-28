package web

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/voidgrid/voidgrid-cleaner/internal/doctor"
	"github.com/voidgrid/voidgrid-cleaner/internal/storage"
)

type fakeImporter struct{}

func (fakeImporter) ImportForm(context.Context, storage.Finding, int64) (doctor.ImportForm, error) {
	return doctor.ImportForm{
		App: "Sonarr", SeriesID: 5,
		Files:    []doctor.ImportFile{{Path: "/d/a.mkv", Name: "a.mkv", Episodes: []int64{7}}, {Path: "/d/b.mkv", Name: "b.mkv", Never: "no audio"}},
		Series:   []doctor.Option{{ID: 5, Label: "Show"}},
		Episodes: []doctor.Option{{ID: 7, Label: "S01E01"}},
	}, nil
}

func TestImportPicker(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	s.Importer = fakeImporter{}
	ctx := context.Background()
	if err := s.DB.SaveFindings(ctx, doctor.KindStuck, []storage.Finding{{Subject: "Sonarr:X", Title: "Show", Severity: "problem", Data: "{}"}}); err != nil {
		t.Fatal(err)
	}
	found, err := s.DB.Findings(ctx, "open")
	if err != nil {
		t.Fatal(err)
	}
	id := strconv.FormatInt(found[0].ID, 10)
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	b := body(t, get(t, c, app.URL+"/downloads/import?id="+id))
	for _, want := range []string{`name="ep_0"`, `<option value="7" selected>S01E01`, "won&#39;t import: no audio"} {
		if !strings.Contains(strings.ReplaceAll(b, "won't", "won&#39;t"), want) {
			t.Errorf("picker lacks %q", want)
		}
	}
	resp := postForm(t, c, app.URL+"/downloads/import", url.Values{"id": {id}, "series": {"5"}, "path_0": {"/d/a.mkv"}, "ep_0": {"7"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("submit: %d", resp.StatusCode)
	}
	if resp := postForm(t, c, app.URL+"/downloads/import", url.Values{"id": {id}}); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("nothing picked: %d", resp.StatusCode)
	}
}
