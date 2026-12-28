package web

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/arr"
	"github.com/voidgrid/voidgrid-cleaner/internal/converter"
	"github.com/voidgrid/voidgrid-cleaner/internal/discs"
	"github.com/voidgrid/voidgrid-cleaner/internal/storage"
)

// DiscManager reads disc images and turns their titles into episodes.
type DiscManager interface {
	Discs(context.Context) ([]converter.Disc, error)
	Scan(context.Context, string) (converter.Scan, error)
	Series(context.Context) ([]arr.Series, error)
	Episodes(context.Context, int64) ([]arr.Episode, error)
	Submit(ctx context.Context, disc string, seriesID int64, picks []discs.Pick, set converter.Settings, replace bool) error
	Movies(context.Context) ([]arr.Movie, error)
	SubmitMovie(ctx context.Context, disc string, movieID int64, title int, set converter.Settings, replace bool) error
}

type discsPage struct {
	Off   bool // no converter is configured
	Discs []converter.Disc
	Jobs  []storage.DiscJob
}

type discPage struct {
	Path     string
	Scanning bool
	Titles   []discTitle
	Series   []arr.Series
	SeriesID int64
	Episodes []discEpisode
	Defaults converter.Settings
	Movie    bool
	MovieID  int64
	Movies   []arr.Movie
	Main     int // the longest title, preselected for a movie
}

type discTitle struct {
	converter.Title
	Length string
}

type discEpisode struct {
	ID    int64
	Label string
}

const discJobsShown = 100

func (s *Server) discsList(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	p := page{User: &u, Discs: &discsPage{Off: s.Discs == nil}}
	if s.Discs != nil {
		var err error
		if p.Discs.Jobs, err = s.DB.DiscJobs(r.Context(), discJobsShown); err != nil {
			log.Printf("web: disc jobs: %v", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if p.Discs.Discs, err = s.Discs.Discs(r.Context()); err != nil {
			log.Printf("web: discs: %v", err)
			p.Error = "Couldn't reach the converter: " + err.Error()
		}
	}
	render(w, http.StatusOK, "discs", p)
}

func (s *Server) disc(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	if s.Discs == nil {
		http.NotFound(w, r)
		return
	}
	d := &discPage{Path: r.URL.Query().Get("path"), Defaults: converter.Defaults}
	d.SeriesID, _ = strconv.ParseInt(r.URL.Query().Get("series"), 10, 64)
	d.MovieID, _ = strconv.ParseInt(r.URL.Query().Get("movie"), 10, 64)
	if d.Movie = d.MovieID > 0 || r.URL.Query().Get("kind") == "movie"; d.Movie {
		d.Defaults = converter.MovieDefaults
	}
	p := page{User: &u, Disc: d}
	fail := func(what string, err error) {
		log.Printf("web: disc: %s: %v", what, err)
		p.Error = what + ": " + err.Error()
		render(w, http.StatusOK, "disc", p)
	}
	scan, err := s.Discs.Scan(r.Context(), d.Path)
	switch {
	case err != nil:
		fail("Couldn't read the disc", err)
		return
	case scan.Error != "":
		fail("Couldn't read the disc", errors.New(scan.Error))
		return
	case scan.Scanning:
		d.Scanning = true
		w.Header().Set("Refresh", "3")
		render(w, http.StatusOK, "disc", p)
		return
	}
	for _, t := range scan.Titles {
		d.Titles = append(d.Titles, discTitle{t, fmt.Sprintf("%d:%02d:%02d", t.Seconds/3600, t.Seconds/60%60, t.Seconds%60)})
	}
	if d.Movie {
		longest := 0
		for _, t := range scan.Titles {
			if t.Seconds > longest {
				longest, d.Main = t.Seconds, t.Index
			}
		}
		if d.Movies, err = s.Discs.Movies(r.Context()); err != nil {
			fail("Couldn't list Radarr's movies", err)
			return
		}
		slices.SortFunc(d.Movies, func(a, b arr.Movie) int { return strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)) })
		render(w, http.StatusOK, "disc", p)
		return
	}
	if d.Series, err = s.Discs.Series(r.Context()); err != nil {
		fail("Couldn't list Sonarr's shows", err)
		return
	}
	slices.SortFunc(d.Series, func(a, b arr.Series) int { return strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)) })
	if d.SeriesID > 0 {
		eps, err := s.Discs.Episodes(r.Context(), d.SeriesID)
		if err != nil {
			fail("Couldn't list the episodes", err)
			return
		}
		// Specials, season 0, go last.
		order := func(e arr.Episode) int {
			if e.SeasonNumber == 0 {
				return 1<<30 + e.EpisodeNumber
			}
			return e.SeasonNumber<<16 + e.EpisodeNumber
		}
		slices.SortFunc(eps, func(a, b arr.Episode) int { return order(a) - order(b) })
		for _, e := range eps {
			label := fmt.Sprintf("S%02dE%02d", e.SeasonNumber, e.EpisodeNumber)
			if e.HasFile {
				label += " (has a file)"
			}
			d.Episodes = append(d.Episodes, discEpisode{e.ID, label})
		}
	}
	render(w, http.StatusOK, "disc", p)
}

func (s *Server) convertDisc(w http.ResponseWriter, r *http.Request) {
	if s.Discs == nil {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	path := r.PostForm.Get("path")
	seriesID, _ := strconv.ParseInt(r.PostForm.Get("series"), 10, 64)
	movieID, _ := strconv.ParseInt(r.PostForm.Get("movie"), 10, 64)
	movie := r.PostForm.Get("kind") == "movie"
	set := converter.Defaults
	if movie {
		set = converter.MovieDefaults
	}
	set.Quality, _ = strconv.Atoi(r.PostForm.Get("quality"))
	set.MaxHeight, _ = strconv.Atoi(r.PostForm.Get("height"))
	set.Audio = strings.ReplaceAll(r.PostForm.Get("audio"), " ", "")
	set.Subs = strings.ReplaceAll(r.PostForm.Get("subs"), " ", "")
	var picks []discs.Pick
	for name := range r.PostForm {
		n, ok := strings.CutPrefix(name, "ep_")
		title, err := strconv.Atoi(n)
		if !ok || err != nil {
			continue
		}
		p := discs.Pick{Title: title}
		for _, field := range []string{name, "also_" + n} {
			if id, err := strconv.ParseInt(r.PostForm.Get(field), 10, 64); err == nil && id > 0 {
				p.Episodes = append(p.Episodes, id)
			}
		}
		if len(p.Episodes) > 0 {
			picks = append(picks, p)
		}
	}
	slices.SortFunc(picks, func(a, b discs.Pick) int { return a.Title - b.Title })
	replace := r.PostForm.Get("replace") == "1"
	var err error
	titles := len(picks)
	if movie {
		title, _ := strconv.Atoi(r.PostForm.Get("title"))
		titles = 1
		err = s.Discs.SubmitMovie(r.Context(), path, movieID, title, set, replace)
	} else {
		err = s.Discs.Submit(r.Context(), path, seriesID, picks, set, replace)
	}
	if err != nil {
		if errors.Is(err, discs.ErrPick) {
			http.Error(w, err.Error()+" (go back to change it)", http.StatusBadRequest)
			return
		}
		log.Printf("web: convert disc: %v", err)
		http.Error(w, "couldn't send it to the converter: "+err.Error(), http.StatusBadGateway)
		return
	}
	s.DB.Audit(r.Context(), userFrom(r.Context()).Name, "convert disc", path, strconv.Itoa(titles)+" titles")
	http.Redirect(w, r, "/discs", http.StatusSeeOther)
}
