package web

import (
	"context"
	"log"
	"net/http"
	"strconv"

	"github.com/voidgrid/voidgrid-cleaner/internal/doctor"
	"github.com/voidgrid/voidgrid-cleaner/internal/storage"
)

// Importer reads a stuck download for matching by hand.
type Importer interface {
	ImportForm(ctx context.Context, f storage.Finding, seriesID int64) (doctor.ImportForm, error)
}

// importRow gives the picker's two episode dropdowns their selections.
type importRow struct {
	doctor.ImportFile
	First, Second int64
}

type importPage struct {
	doctor.ImportForm
	ID    int64
	Files []importRow
}

func (s *Server) stuckFinding(w http.ResponseWriter, r *http.Request, id string) (storage.Finding, bool) {
	n, _ := strconv.ParseInt(id, 10, 64)
	f, found, err := s.DB.Finding(r.Context(), n)
	if err != nil {
		log.Printf("web: finding: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return f, false
	}
	if s.Importer == nil || !found || f.Kind != doctor.KindStuck || f.State != "open" {
		http.Error(w, "that download isn't stuck any more", http.StatusNotFound)
		return f, false
	}
	return f, true
}

func (s *Server) importForm(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	f, ok := s.stuckFinding(w, r, r.URL.Query().Get("id"))
	if !ok {
		return
	}
	series, _ := strconv.ParseInt(r.URL.Query().Get("series"), 10, 64)
	form, err := s.Importer.ImportForm(r.Context(), f, series)
	p := page{User: &u, Import: &importPage{ImportForm: form, ID: f.ID}}
	for _, file := range form.Files {
		row := importRow{ImportFile: file}
		if len(file.Episodes) > 0 {
			row.First = file.Episodes[0]
		}
		if len(file.Episodes) > 1 {
			row.Second = file.Episodes[1]
		}
		p.Import.Files = append(p.Import.Files, row)
	}
	if err != nil {
		log.Printf("web: import form: %v", err)
		p.Error = "Couldn't read the download: " + err.Error()
	}
	render(w, http.StatusOK, "import", p)
}

func (s *Server) importPicks(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	f, ok := s.stuckFinding(w, r, r.PostForm.Get("id"))
	if !ok {
		return
	}
	number := func(name string) int64 {
		n, _ := strconv.ParseInt(r.PostForm.Get(name), 10, 64)
		return max(n, 0)
	}
	series := number("series")
	var picks []doctor.Pick
	// Rows that can't be imported have no path, so numbers have gaps.
	for i := range 1000 {
		n := strconv.Itoa(i)
		p := doctor.Pick{Path: r.PostForm.Get("path_" + n), MovieID: number("movie_" + n)}
		if p.Path == "" {
			continue
		}
		for _, field := range []string{"ep_" + n, "also_" + n} {
			if id := number(field); id > 0 {
				p.Episodes, p.SeriesID = append(p.Episodes, id), series
			}
		}
		if p.MovieID > 0 || len(p.Episodes) > 0 {
			picks = append(picks, p)
		}
	}
	choice, err := doctor.PickChoice(picks)
	if err != nil {
		http.Error(w, err.Error()+" (go back to change it)", http.StatusBadRequest)
		return
	}
	who := userFrom(r.Context()).Name
	if err := s.DB.QueueFixes(context.WithoutCancel(r.Context()), who, []storage.QueuedFix{{FindingID: f.ID, Title: f.Title, Choice: choice}}); err != nil {
		log.Printf("web: queue import: %v", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/doctor", http.StatusSeeOther)
}
