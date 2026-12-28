package converter

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Runner runs a program, giving every line it prints to stdout (split on
// newlines and carriage returns, so progress arrives as it happens) to line.
type Runner func(ctx context.Context, line func(string), name string, args ...string) error

// Run is the real Runner.
func Run(ctx context.Context, line func(string), name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: fixed programs, arguments are not a shell line
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	tail := &lastBytes{}
	cmd.Stderr = tail
	if err := cmd.Start(); err != nil {
		return err
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	sc.Split(splitLines)
	for sc.Scan() {
		line(sc.Text())
	}
	_, _ = io.Copy(io.Discard, out)
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(tail.b)))
	}
	return nil
}

func splitLines(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexAny(data, "\r\n"); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

// lastBytes keeps the end of what was written, where the reason for a failure is.
type lastBytes struct{ b []byte }

func (l *lastBytes) Write(p []byte) (int, error) {
	l.b = append(l.b, p...)
	if len(l.b) > 600 {
		l.b = l.b[len(l.b)-600:]
	}
	return len(p), nil
}

// Server reads discs under Roots and writes files into folders under Outs, the
// movie and TV libraries. It never changes a disc, and never overwrites a file.
type Server struct {
	Roots []string
	Outs  []string
	// Tag goes in each file's comment, so Tdarr leaves it alone.
	Tag string
	Run Runner

	mu    sync.Mutex
	scans map[string]*Scan
	jobs  map[string]*Status
	queue chan Job
}

// Start readies the server and runs jobs, one at a time, until ctx ends.
func (s *Server) Start(ctx context.Context) {
	s.mu.Lock()
	s.scans, s.jobs, s.queue = map[string]*Scan{}, map[string]*Status{}, make(chan Job, 500)
	s.mu.Unlock()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case j := <-s.queue:
				s.convert(ctx, j)
			}
		}
	}()
}

// Handler serves the API. It has no sign-in: it must be on a network only
// cleaner can reach.
func (s *Server) Handler(ctx context.Context) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("GET /discs", func(w http.ResponseWriter, _ *http.Request) { reply(w, s.discs()) })
	mux.HandleFunc("GET /scan", func(w http.ResponseWriter, r *http.Request) {
		p, err := s.disc(r.URL.Query().Get("path"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		reply(w, s.scan(ctx, p))
	})
	mux.HandleFunc("POST /jobs", s.addJob)
	mux.HandleFunc("GET /jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		st, ok := s.jobs[r.PathValue("id")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		reply(w, *st)
	})
	return mux
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func isImage(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".iso" || ext == ".img"
}

// isDiscFolder reports whether a folder is an unpacked disc: a DVD (VIDEO_TS,
// or its files loose) or a Blu-ray (BDMV).
func isDiscFolder(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	has := func(folder, file string) bool {
		inner, err := os.ReadDir(filepath.Join(dir, folder))
		return err == nil && slices.ContainsFunc(inner, func(e os.DirEntry) bool { return strings.EqualFold(e.Name(), file) })
	}
	for _, e := range entries {
		switch {
		case e.IsDir() && strings.EqualFold(e.Name(), "VIDEO_TS") && has(e.Name(), "VIDEO_TS.IFO"),
			e.IsDir() && strings.EqualFold(e.Name(), "BDMV") && has(e.Name(), "index.bdmv"),
			// A VIDEO_TS folder itself is found through its parent.
			!e.IsDir() && strings.EqualFold(e.Name(), "VIDEO_TS.IFO") && !strings.EqualFold(filepath.Base(dir), "VIDEO_TS"):
			return true
		}
	}
	return false
}

func isDisc(path string) bool {
	info, err := os.Stat(path) //nolint:gosec // G703: read-only check; disc() then requires the path to be under a root
	if err != nil {
		return false
	}
	if info.IsDir() {
		return isDiscFolder(path)
	}
	return info.Mode().IsRegular() && isImage(path)
}

func folderSize(dir string) int64 {
	var total int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

// disc accepts a path only if it is a disc that really is under a root.
func (s *Server) disc(path string) (string, error) {
	real, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil || !isDisc(real) {
		return "", errors.New("no such disc image")
	}
	for _, root := range s.Roots {
		r, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		if rel, err := filepath.Rel(r, real); err == nil && filepath.IsLocal(rel) {
			return real, nil
		}
	}
	return "", errors.New("no such disc image")
}

func (s *Server) discs() []Disc {
	out := []Disc{}
	for _, root := range s.Roots {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				log.Printf("converter: %v", err)
				return nil // one unreadable folder doesn't hide the rest
			}
			if d.IsDir() && isDiscFolder(p) {
				out = append(out, Disc{Path: p, Size: folderSize(p)})
				return fs.SkipDir // what's inside is this disc
			}
			if d.Type().IsRegular() && isImage(p) {
				if info, err := d.Info(); err == nil {
					out = append(out, Disc{Path: p, Size: info.Size()})
				}
			}
			return nil
		})
		if err != nil {
			log.Printf("converter: %s: %v", root, err)
		}
	}
	slices.SortFunc(out, func(a, b Disc) int { return strings.Compare(a.Path, b.Path) })
	return slices.Compact(out)
}

// scan answers from the cache, starting a scan if there is none: reading a disc
// can take longer than a page load. A failed scan is reported once, then retried.
func (s *Server) scan(ctx context.Context, path string) Scan {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sc, ok := s.scans[path]; ok {
		if sc.Error != "" {
			delete(s.scans, path)
		}
		return *sc
	}
	s.scans[path] = &Scan{Scanning: true}
	go func() {
		titles, err := s.readTitles(ctx, path)
		s.mu.Lock()
		defer s.mu.Unlock()
		if err != nil {
			log.Printf("converter: scan %q: %v", path, err) //nolint:gosec // G706: quoted, so it can't forge a line
			s.scans[path] = &Scan{Error: err.Error()}
			return
		}
		s.scans[path] = &Scan{Titles: titles}
	}()
	return Scan{Scanning: true}
}

func (s *Server) readTitles(ctx context.Context, path string) ([]Title, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	var out strings.Builder
	err := s.Run(ctx, func(l string) { out.WriteString(l + "\n") },
		"HandBrakeCLI", "--scan", "--title", "0", "--min-duration", "60", "--json", "-i", path)
	if err != nil {
		return nil, err
	}
	return parseTitles(out.String())
}

type lang struct{ LanguageCode string }

func codes(ls []lang) []string {
	var out []string
	for _, l := range ls {
		out = append(out, l.LanguageCode)
	}
	return out
}

func parseTitles(out string) ([]Title, error) {
	_, after, ok := strings.Cut(out, "JSON Title Set:")
	if !ok {
		return nil, errors.New("HandBrake listed no titles")
	}
	var set struct {
		TitleList []struct {
			Index        int
			Duration     struct{ Hours, Minutes, Seconds int }
			ChapterList  []struct{}
			Geometry     struct{ Height int }
			AudioList    []lang
			SubtitleList []lang
		}
	}
	if err := json.NewDecoder(strings.NewReader(after)).Decode(&set); err != nil {
		return nil, fmt.Errorf("HandBrake's title list: %w", err)
	}
	var titles []Title
	for _, t := range set.TitleList {
		titles = append(titles, Title{
			Index: t.Index, Seconds: t.Duration.Hours*3600 + t.Duration.Minutes*60 + t.Duration.Seconds,
			Chapters: len(t.ChapterList), Height: t.Geometry.Height, Audio: codes(t.AudioList), Subs: codes(t.SubtitleList),
		})
	}
	if len(titles) == 0 {
		return nil, errors.New("HandBrake found no titles on this disc; a copy-protected disc can't be read")
	}
	return titles, nil
}

var (
	jobID     = regexp.MustCompile(`^[a-f0-9]{8,64}$`)
	langList  = regexp.MustCompile(`^[a-z]{3}(,[a-z]{3})*$`)
	progress  = regexp.MustCompile(`Encoding: task \d+ of \d+, (\d+)\.\d+ %`)
	badInName = regexp.MustCompile(`[/\\\x00-\x1f]+`)
)

// SafeName makes s usable as a file name.
func SafeName(s string) string {
	s = strings.TrimLeft(strings.TrimSpace(badInName.ReplaceAllString(s, " ")), ".")
	if len(s) > 180 {
		s = strings.ToValidUTF8(s[:180], "")
	}
	return s
}

func (j Job) valid() error {
	switch {
	case !jobID.MatchString(j.ID):
		return errors.New("bad job ID")
	case j.Title < 1 || j.Seconds < 1:
		return errors.New("bad title")
	case j.Name == "" || j.Name != SafeName(j.Name):
		return errors.New("bad file name")
	case j.Quality < 1 || j.Quality > 51 || j.MaxHeight < 240 || j.MaxHeight > 2160:
		return errors.New("bad quality or height")
	case (j.Audio != "any" && !langList.MatchString(j.Audio)) || (j.Subs != "any" && !langList.MatchString(j.Subs)):
		return errors.New("bad language list")
	}
	return nil
}

func (s *Server) addJob(w http.ResponseWriter, r *http.Request) {
	var j Job
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&j); err != nil {
		http.Error(w, "bad job", http.StatusBadRequest)
		return
	}
	p, err := s.disc(j.Path)
	if err == nil {
		err = j.valid()
	}
	if err == nil {
		err = s.destination(j.Dir)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	j.Path = p
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.jobs[j.ID]; ok {
		http.Error(w, "job already exists", http.StatusConflict)
		return
	}
	select {
	case s.queue <- j:
		s.jobs[j.ID] = &Status{State: Queued}
		w.WriteHeader(http.StatusAccepted)
	default:
		http.Error(w, "queue is full", http.StatusServiceUnavailable)
	}
}

func (s *Server) set(id string, st Status) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs[id] = &st
}

// destination accepts a folder to write into only if it is below an output
// root once links are followed. It need not exist yet.
func (s *Server) destination(dir string) error {
	bad := errors.New("that folder isn't below an output folder")
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return bad
	}
	existing, rest := dir, ""
	for {
		if _, err := os.Lstat(existing); err == nil || filepath.Dir(existing) == existing {
			break
		}
		existing, rest = filepath.Dir(existing), filepath.Join(filepath.Base(existing), rest)
	}
	real, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return bad
	}
	full := filepath.Join(real, rest)
	for _, root := range s.Outs {
		r, err := filepath.EvalSymlinks(root)
		if err != nil {
			continue
		}
		if rel, err := filepath.Rel(r, full); err == nil && rel != "." && filepath.IsLocal(rel) {
			return nil
		}
	}
	return bad
}

func (s *Server) convert(ctx context.Context, j Job) {
	s.set(j.ID, Status{State: Running})
	out, err := s.encode(ctx, j)
	if err != nil {
		log.Printf("converter: %q title %d: %v", j.Path, j.Title, err) //nolint:gosec // G706: quoted
		s.set(j.ID, Status{State: Failed, Error: err.Error()})
		return
	}
	s.set(j.ID, Status{State: Done, Percent: 100, Output: out})
}

func handbrakeArgs(j Job, out string) []string {
	encoder := "qsv_h265"
	if j.TenBit {
		encoder = "qsv_h265_10bit"
	}
	args := []string{
		"-i", j.Path, "-o", out, "--title", strconv.Itoa(j.Title), "--min-duration", "0",
		"-f", "av_mkv", "-e", encoder, "-q", strconv.Itoa(j.Quality), "--encoder-preset", "quality",
		"--maxWidth", strconv.Itoa(j.MaxHeight * 16 / 9), "--maxHeight", strconv.Itoa(j.MaxHeight),
		"--comb-detect", "--decomb", "--markers", "-E", "av_aac", "-B", "192", "--mixdown", "stereo",
		"--audio-lang-list", j.Audio, "--all-audio", "--subtitle-lang-list", j.Subs, "--all-subtitles",
	}
	return args
}

// encode makes the title beside where it belongs, under names nothing else
// picks up, checks it is the whole title, then gives it its name. Only the
// job's own temporary files are ever removed: the folder is part of a library.
func (s *Server) encode(ctx context.Context, j Job) (string, error) {
	if err := os.MkdirAll(j.Dir, 0o775); err != nil { //nolint:gosec // G301: a library folder
		return "", err
	}
	out := filepath.Join(j.Dir, j.Name)
	exists := fmt.Errorf("%s already exists", out)
	if _, err := os.Lstat(out); err == nil {
		return "", exists
	}
	work := filepath.Join(j.Dir, "."+j.ID+".work.part")
	tagged := filepath.Join(j.Dir, "."+j.ID+".tagged.part")
	defer func() {
		for _, f := range []string{work, tagged} {
			if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
				log.Printf("converter: %v", err)
			}
		}
	}()
	err := s.Run(ctx, func(l string) {
		if m := progress.FindStringSubmatch(l); m != nil {
			pct, _ := strconv.Atoi(m[1])
			s.set(j.ID, Status{State: Running, Percent: min(pct, 99)})
		}
	}, "HandBrakeCLI", handbrakeArgs(j, work)...)
	if err != nil {
		return "", err
	}
	if err := s.Run(ctx, func(string) {}, "ffmpeg", "-v", "error", "-nostdin", "-i", work,
		"-map", "0", "-c", "copy", "-metadata", "comment="+s.Tag, "-f", "matroska", "-y", tagged); err != nil {
		return "", err
	}
	// HandBrake can stop early on a bad disc and still report success.
	var got string
	if err := s.Run(ctx, func(l string) { got += l }, "ffprobe", "-v", "error",
		"-show_entries", "format=duration", "-of", "default=nw=1:nk=1", tagged); err != nil {
		return "", err
	}
	secs, err := strconv.ParseFloat(strings.TrimSpace(got), 64)
	if err != nil {
		return "", fmt.Errorf("can't read the length of the new file: %q", got)
	}
	if diff, allow := secs-float64(j.Seconds), max(5, float64(j.Seconds)*0.02); diff > allow || diff < -allow {
		return "", fmt.Errorf("the new file is %.0f seconds long but the title is %d", secs, j.Seconds)
	}
	// A link, unlike a rename, fails if the name has been taken meanwhile.
	if err := os.Link(tagged, out); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return "", exists
		}
		return "", err
	}
	return out, nil
}
