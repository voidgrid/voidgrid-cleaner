package doctor

// Download cleanup: what qBittorrent and SABnzbd still hold that the library
// no longer needs, and what nobody's library ever held. Nothing is removed
// without an admin's approval.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/arr"
	"github.com/voidgrid/voidgrid-cleaner/internal/clients/qbittorrent"
	"github.com/voidgrid/voidgrid-cleaner/internal/clients/sabnzbd"
	"github.com/voidgrid/voidgrid-cleaner/internal/storage"
)

const (
	clientQbit = "qbit"
	clientSab  = "sab"
	// clientSabFile is something in SABnzbd's completed folder with no history entry.
	clientSabFile = "sabfile"
)

// freshFile is how new a file with no history entry can be and still be left
// alone: SABnzbd may be working on it.
const freshFile = 24 * time.Hour

// TorrentAPI is what the doctor uses of qBittorrent.
type TorrentAPI interface {
	Torrents(context.Context) ([]qbittorrent.Torrent, error)
	Delete(ctx context.Context, hash string, files bool) error
}

// UsenetAPI is what the doctor uses of SABnzbd.
type UsenetAPI interface {
	History(context.Context) ([]sabnzbd.Job, error)
	Forget(context.Context, string) error
	CategoryDirs(context.Context) ([]string, error)
}

// SabFolder is SABnzbd's completed folder.
type SabFolder struct {
	Dir    string // where it's mounted here
	Remote string // what SABnzbd calls it
}

// local turns SABnzbd's path for a job into one relative to Dir. ok is false
// for the folder itself and anything outside it.
func (f SabFolder) local(storagePath string) (rel string, ok bool) {
	rel, found := strings.CutPrefix(path.Clean(storagePath), path.Clean(f.Remote)+"/")
	if !found || !filepath.IsLocal(rel) || rel == "." {
		return "", false
	}
	return rel, true
}

// CleanupStatus is what the doctor page says about download cleanup.
type CleanupStatus struct {
	Enabled bool
	Checked int64
	Found   int
	Error   string
}

// CleanupStatus says how the last run's download check went.
func (d *Doctor) CleanupStatus() CleanupStatus {
	d.statusMu.Lock()
	defer d.statusMu.Unlock()
	s := d.cleanupLast
	s.Enabled = d.cleanupOn()
	return s
}

func (d *Doctor) cleanupOn() bool { return d.Torrents != nil || d.Usenet != nil }

// download is one torrent or finished NZB job the doctor would list.
type download struct {
	kind     string
	client   string
	id       string // hash or nzo_id
	name     string
	category string
	size     int64
	torrent  qbittorrent.Torrent // qbit only
	rel      string              // sab only: its files, relative to the folder
}

func (x download) subject() string { return x.client + ":" + x.id }

// recordGrabs copies what each download was for while Radarr and Sonarr still
// know. The first read after a start takes their whole history, later ones
// only what's new, with an hour's overlap.
func (d *Doctor) recordGrabs(ctx context.Context) error {
	started := d.now()
	d.statusMu.Lock()
	since := d.grabsSince
	d.statusMu.Unlock()
	if since.IsZero() {
		since = time.Unix(0, 0)
	}
	var grabs []storage.Grab
	for _, app := range []string{appRadarr, appSonarr} {
		records, err := d.arrFor(app).HistorySince(ctx, since)
		if err != nil {
			return fmt.Errorf("%s history: %w", app, err)
		}
		for _, r := range records {
			g := storage.Grab{DownloadID: r.DownloadID, App: app}
			switch {
			case r.DownloadID == "":
				continue
			case app == appRadarr && r.Movie != nil:
				g.ExtID = r.Movie.TmdbID
			case app == appSonarr && r.Series != nil && r.Episode != nil:
				g.ExtID, g.Season, g.Episode = r.Series.TvdbID, r.Episode.SeasonNumber, r.Episode.EpisodeNumber
			}
			if g.ExtID != 0 {
				grabs = append(grabs, g)
			}
		}
	}
	if err := d.DB.SaveGrabs(ctx, grabs); err != nil {
		return err
	}
	d.statusMu.Lock()
	d.grabsSince = started.Add(-time.Hour)
	d.statusMu.Unlock()
	return nil
}

// holdings is what Radarr and Sonarr hold now.
type holdings struct {
	movies   map[int64]arr.Movie  // by TMDB ID
	series   map[int64]arr.Series // by TVDB ID
	episodes map[int64]map[[2]int]arr.Episode
}

// gone reports whether what a grab was for has left the library: removed, or
// its file deleted and no longer wanted. One still monitored may be waiting
// for this very download.
func (d *Doctor) gone(ctx context.Context, h *holdings, g storage.Grab) (bool, error) {
	if g.App == appRadarr {
		m, ok := h.movies[g.ExtID]
		return !ok || (!m.HasFile && !m.Monitored), nil
	}
	s, ok := h.series[g.ExtID]
	if !ok {
		return true, nil
	}
	eps, read := h.episodes[s.ID]
	if !read {
		list, err := d.Sonarr.Episodes(ctx, s.ID)
		if err != nil {
			return false, err
		}
		eps = map[[2]int]arr.Episode{}
		for _, e := range list {
			eps[[2]int{e.SeasonNumber, e.EpisodeNumber}] = e
		}
		h.episodes[s.ID] = eps
	}
	e, ok := eps[[2]int{g.Season, g.Episode}]
	return !ok || (!e.HasFile && !e.Monitored), nil
}

// words is a name as lower-case words, so "The.Film.(2000)" matches "The Film".
func words(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "'", ""), "’", "")
	f := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	return " " + strings.Join(f, " ") + " "
}

// namedInLibrary reports whether a release name reads as something still in
// Radarr or Sonarr.
func (h *holdings) namedInLibrary(release string) bool {
	name := words(release)
	starts := func(title string) bool {
		t := words(title)
		return strings.TrimSpace(t) != "" && strings.HasPrefix(name, t)
	}
	alts := func(title string, more []arr.AltTitle) bool {
		return starts(title) || slices.ContainsFunc(more, func(a arr.AltTitle) bool { return starts(a.Title) })
	}
	for _, m := range h.movies {
		if strings.Contains(name, fmt.Sprintf(" %d ", m.Year)) && (alts(m.Title, m.AlternateTitles) || starts(m.OriginalTitle)) {
			return true
		}
	}
	for _, s := range h.series {
		if alts(s.Title, s.AlternateTitles) {
			return true
		}
	}
	return false
}

// downloads lists what could be removed. Any source failing fails the whole
// list: a partial one would resolve findings or call a kept download gone.
func (d *Doctor) downloads(ctx context.Context) ([]download, error) {
	if err := d.recordGrabs(ctx); err != nil {
		return nil, err
	}
	grabs, err := d.DB.Grabs(ctx)
	if err != nil {
		return nil, err
	}
	h := &holdings{movies: map[int64]arr.Movie{}, series: map[int64]arr.Series{}, episodes: map[int64]map[[2]int]arr.Episode{}}
	movies, err := d.Radarr.Movies(ctx)
	if err != nil {
		return nil, fmt.Errorf("radarr: %w", err)
	}
	series, err := d.Sonarr.Series(ctx)
	if err != nil {
		return nil, fmt.Errorf("sonarr: %w", err)
	}
	// An empty library would make every download a leftover.
	if len(movies) == 0 || len(series) == 0 {
		return nil, errors.New("radarr or sonarr lists nothing")
	}
	for _, m := range movies {
		h.movies[m.TmdbID] = m
	}
	for _, s := range series {
		h.series[s.TvdbID] = s
	}
	queues, err := d.queues(ctx)
	if err != nil {
		return nil, err
	}
	queued := map[string]bool{}
	for _, q := range queues {
		for _, r := range q {
			queued[strings.ToLower(r.DownloadID)] = true
		}
	}
	theirs := map[string]bool{} // Radarr's and Sonarr's categories
	for _, app := range []string{appRadarr, appSonarr} {
		cats, err := d.arrFor(app).DownloadCategories(ctx)
		if err != nil {
			return nil, fmt.Errorf("%s download clients: %w", app, err)
		}
		for _, c := range cats {
			theirs[strings.ToLower(c)] = true
		}
	}

	all, err := d.held(ctx)
	if err != nil {
		return nil, err
	}
	var out []download
	for _, x := range all {
		id := strings.ToLower(x.id)
		if queued[id] {
			continue
		}
		if gs := grabs[id]; len(gs) > 0 {
			x.kind = KindLeftover
			// A season pack goes only once every episode from it has.
			for _, g := range gs {
				gone, err := d.gone(ctx, h, g)
				if err != nil {
					return nil, err
				}
				if !gone {
					x.kind = ""
					break
				}
			}
		} else if x.client != clientSabFile && theirs[strings.ToLower(x.category)] && !h.namedInLibrary(x.name) {
			x.kind = KindLikelyLeftover
		} else {
			x.kind = KindManualDownload
		}
		// An unfinished download is only listed if nothing but a person added it.
		if x.client == clientQbit && x.torrent.Progress < 1 && x.kind != KindManualDownload {
			continue
		}
		if x.kind != "" {
			out = append(out, x)
		}
	}
	return out, nil
}

// held lists the finished downloads each client has.
func (d *Doctor) held(ctx context.Context) ([]download, error) {
	var out []download
	if d.Torrents != nil {
		ts, err := d.Torrents.Torrents(ctx)
		if err != nil {
			return nil, err
		}
		for _, t := range ts {
			out = append(out, download{client: clientQbit, id: t.Hash, name: t.Name, category: t.Category, size: t.Size, torrent: t})
		}
	}
	if d.Usenet == nil {
		return out, nil
	}
	// A missing mount must not read as "no files left".
	root, err := os.OpenRoot(d.Sab.Dir)
	if err != nil {
		return nil, fmt.Errorf("sabnzbd completed folder: %w", err)
	}
	defer func() { _ = root.Close() }()
	jobs, err := d.Usenet.History(ctx)
	if err != nil {
		return nil, err
	}
	// An SABnzbd without an archive answers both reads with the same jobs.
	seen := map[string]bool{}
	jobs = slices.DeleteFunc(jobs, func(j sabnzbd.Job) bool {
		dup := seen[j.ID]
		seen[j.ID] = true
		return dup
	})
	categories := map[string]bool{}
	for _, j := range jobs {
		categories[strings.ToLower(j.Category)] = true
	}
	for _, j := range jobs {
		rel, ok := d.Sab.local(j.Storage)
		// Never a category's folder, which holds other jobs.
		if j.Status != "Completed" || !ok || categories[strings.ToLower(rel)] ||
			slices.ContainsFunc(jobs, func(o sabnzbd.Job) bool { return o.ID != j.ID && within(o.Storage, j.Storage) }) {
			continue
		}
		if _, err := root.Lstat(rel); errors.Is(err, fs.ErrNotExist) {
			continue // imported or deleted: nothing left
		} else if err != nil {
			log.Printf("doctor: sabnzbd job %s left out: %v", j.Name, err)
			continue
		}
		out = append(out, download{client: clientSab, id: j.ID, name: j.Name, size: j.Bytes, rel: rel, category: j.Category})
	}
	orphans, err := d.orphans(ctx, root, jobs)
	return append(out, orphans...), err
}

// orphans lists what's in SABnzbd's completed folder that no history entry
// accounts for. Category folders are looked into, never listed.
func (d *Doctor) orphans(ctx context.Context, root *os.Root, jobs []sabnzbd.Job) ([]download, error) {
	dirs, err := d.Usenet.CategoryDirs(ctx)
	if err != nil {
		return nil, err
	}
	for _, j := range jobs {
		dirs = append(dirs, j.Category)
	}
	folders := map[string]bool{}
	for _, dir := range dirs {
		dir = strings.TrimSuffix(dir, "*")
		if path.IsAbs(dir) {
			dir, _ = d.Sab.local(dir)
		}
		// A nested category folder makes its parents folders too.
		for dir = strings.ToLower(path.Clean(dir)); dir != "." && dir != "/"; dir = path.Dir(dir) {
			folders[dir] = true
		}
	}
	// A job still unpacking may not say where yet, so its name counts too.
	var claimed []string
	busy := map[string]bool{}
	for _, j := range jobs {
		if rel, ok := d.Sab.local(j.Storage); ok {
			claimed = append(claimed, rel)
		}
		if j.Status != "Completed" {
			busy[j.Name] = true
		}
	}
	var out []download
	var walk func(string) error
	walk = func(dir string) error {
		entries, err := fs.ReadDir(root.FS(), dir)
		if err != nil {
			return fmt.Errorf("sabnzbd completed folder: %w", err)
		}
		for _, e := range entries {
			rel, name := path.Join(dir, e.Name()), e.Name()
			if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_UNPACK_") || e.Type()&fs.ModeSymlink != 0 {
				continue
			}
			if e.IsDir() && folders[strings.ToLower(rel)] {
				if err := walk(rel); err != nil {
					return err
				}
				continue
			}
			if busy[name] || slices.ContainsFunc(claimed, func(c string) bool { return within(c, rel) || within(rel, c) }) {
				continue
			}
			size, newest := measure(root, rel)
			if d.now().Sub(newest) < freshFile {
				continue
			}
			out = append(out, download{client: clientSabFile, id: rel, name: rel, size: size, rel: rel})
		}
		return nil
	}
	return out, walk(".")
}

// measure adds up a file or folder and says when anything in it last changed.
// What can't be read counts as just changed, so it's left alone.
func measure(root *os.Root, rel string) (size int64, newest time.Time) {
	err := fs.WalkDir(root.FS(), rel, func(_ string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if !e.IsDir() {
			size += info.Size()
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		return nil
	})
	if err != nil {
		return size, time.Now().Add(freshFile)
	}
	return size, newest
}

// within reports whether p is dir or somewhere in it.
func within(p, dir string) bool {
	if p == "" || dir == "" {
		return false
	}
	p, dir = path.Clean(p), path.Clean(dir)
	return p == dir || strings.HasPrefix(p, dir+"/")
}

// checkDownloads lists leftovers and manual downloads.
func (d *Doctor) checkDownloads(ctx context.Context,
	tryFind func(bool, string, func() ([]storage.Finding, error)),
	save func(bool, string, func() []storage.Finding),
) {
	kinds := []string{KindLeftover, KindLikelyLeftover, KindManualDownload}
	if !d.cleanupOn() {
		for _, k := range kinds {
			save(true, k, func() []storage.Finding { return nil })
		}
		return
	}
	s := CleanupStatus{Checked: d.now().Unix()}
	list, err := d.downloads(ctx)
	var approved map[string]string
	if err == nil {
		approved, err = d.DB.DownloadApprovals(ctx)
	}
	if err != nil {
		s.Error = err.Error()
		log.Printf("doctor: downloads cleanup: %v", err)
	}
	s.Found = len(list)
	for _, k := range kinds {
		tryFind(err == nil, k, func() ([]storage.Finding, error) { return downloadFindings(k, list, approved, d.now()), nil })
	}
	d.statusMu.Lock()
	d.cleanupLast = s
	d.statusMu.Unlock()
}

func downloadFindings(kind string, list []download, approved map[string]string, now time.Time) []storage.Finding {
	var out []storage.Finding
	for _, x := range list {
		if x.kind != kind {
			continue
		}
		f := storage.Finding{
			Subject: x.subject(), Title: x.name, Severity: note,
			Data: encode(fixData{Client: x.client, DownloadID: x.id}),
		}
		app := "SABnzbd"
		if x.client == clientQbit {
			app = "qBittorrent"
		}
		size := fmt.Sprintf("%.1f GB in %s.", float64(x.size)/1e9, app)
		switch kind {
		case KindLeftover:
			f.Severity = check
			f.Detail = size + " What it was downloaded for is no longer in the library."
		case KindLikelyLeftover:
			f.Detail = size + " In a Radarr or Sonarr category, but its name matches nothing in either. Check before removing."
		default:
			f.Detail = size + " No record of Radarr or Sonarr grabbing it."
			if x.category != "" && x.category != "*" {
				f.Detail += " Category: " + x.category + "."
			}
		}
		if x.client == clientSabFile {
			f.Detail = fmt.Sprintf("%.1f GB in SABnzbd's completed folder, with no history entry.", float64(x.size)/1e9)
		}
		if x.client == clientQbit {
			switch {
			case x.torrent.Progress < 1:
				f.Detail += fmt.Sprintf(" Only %.0f%% downloaded; approving removes it now.", 100*x.torrent.Progress)
			case x.torrent.Unlimited():
				f.Detail += " No share limit, so an approved removal waits until it has one."
			case x.torrent.LimitReached(now):
				f.Detail += " Share limit reached."
			default:
				f.Detail += " Still under its share limit."
			}
		}
		if approved[f.Subject] != "" {
			f.Detail += " Removal approved; waiting for the limit. Dismiss to cancel."
		}
		out = append(out, f)
	}
	return out
}

func isDownloadKind(kind string) bool {
	return kind == KindLeftover || kind == KindLikelyLeftover || kind == KindManualDownload
}

func (d *Doctor) previewDownload(p *Preview) {
	p.CanFix = true
	line := "Delete its files from SABnzbd's completed folder, then remove it from the history."
	if strings.HasPrefix(p.Finding.Subject, clientSabFile+":") {
		line = "Delete it from SABnzbd's completed folder."
	}
	if strings.HasPrefix(p.Finding.Subject, clientQbit+":") {
		line = "Remove the torrent and its files from qBittorrent once it reaches its share limit, or now if it already has."
	}
	p.Lines = []string{p.Finding.Detail, line}
	if d.DryRun {
		p.Lines = append(p.Lines, "Dry run: nothing will really be removed.")
	}
}

// find looks a download up again, so nothing is removed on a stale finding.
func (d *Doctor) find(ctx context.Context, subject string) (download, bool, error) {
	list, err := d.downloads(ctx)
	if err != nil {
		return download{}, false, err
	}
	i := slices.IndexFunc(list, func(x download) bool { return x.subject() == subject })
	if i < 0 {
		return download{}, false, nil
	}
	return list[i], true, nil
}

func (d *Doctor) applyDownload(ctx context.Context, f storage.Finding, who string) (string, error) {
	x, found, err := d.find(ctx, f.Subject)
	switch {
	case err != nil:
		return "", err
	case !found || x.kind != f.Kind:
		return "", errors.New("it's changed since it was listed; check again")
	case d.DryRun:
		return "dry run: would remove it", nil
	case x.client == clientQbit && x.torrent.Progress >= 1 && !x.torrent.LimitReached(d.now()):
		if err := d.DB.ApproveDownload(ctx, f.Subject, who); err != nil {
			return "", err
		}
		return "approved; it goes once it reaches its share limit", nil
	}
	return d.remove(ctx, x)
}

func (d *Doctor) remove(ctx context.Context, x download) (string, error) {
	if x.client != clientQbit {
		// os.Root refuses anything that leads out of the folder, symlinks included.
		root, err := os.OpenRoot(d.Sab.Dir)
		if err != nil {
			return "", err
		}
		defer func() { _ = root.Close() }()
		if err := root.RemoveAll(x.rel); err != nil {
			return "", err
		}
		if x.client == clientSabFile {
			return "deleted", nil
		}
		if err := d.Usenet.Forget(ctx, x.id); err != nil {
			return "", fmt.Errorf("files deleted, but the history entry stayed: %w", err)
		}
		return "files deleted and removed from SABnzbd's history", nil
	}
	ts, err := d.Torrents.Torrents(ctx)
	if err != nil {
		return "", err
	}
	// A cross-seed shares files: deleting them would break the other torrent.
	files := !slices.ContainsFunc(ts, func(t qbittorrent.Torrent) bool {
		return t.Hash != x.id && (within(t.ContentPath, x.torrent.ContentPath) || within(x.torrent.ContentPath, t.ContentPath))
	})
	if err := d.Torrents.Delete(ctx, x.id, files); err != nil {
		return "", err
	}
	if !files {
		return "torrent removed; its files stay, because another torrent uses them", nil
	}
	return "torrent and files removed", nil
}

// removeApproved removes approved torrents that have reached their limit.
// Dismissing the finding, or the download being wanted again, cancels.
func (d *Doctor) removeApproved(ctx context.Context) error {
	if d.Torrents == nil || d.DryRun {
		return nil
	}
	approved, err := d.DB.DownloadApprovals(ctx)
	if err != nil || len(approved) == 0 {
		return err
	}
	open, err := d.DB.Findings(ctx, "open")
	if err != nil {
		return err
	}
	ts, err := d.Torrents.Torrents(ctx)
	if err != nil {
		return err
	}
	for subject, who := range approved {
		f := slices.IndexFunc(open, func(f storage.Finding) bool { return f.Subject == subject && isDownloadKind(f.Kind) })
		t := slices.IndexFunc(ts, func(t qbittorrent.Torrent) bool { return clientQbit+":"+t.Hash == subject })
		if f < 0 || t < 0 {
			if err := d.DB.ForgetDownloadApproval(ctx, subject); err != nil {
				return err
			}
			continue
		}
		if !ts[t].LimitReached(d.now()) {
			continue
		}
		x, found, err := d.find(ctx, subject)
		if err != nil {
			return err
		}
		if !found || x.kind != open[f].Kind {
			if err := d.DB.ForgetDownloadApproval(ctx, subject); err != nil {
				return err
			}
			continue
		}
		detail, err := d.remove(d.recording(ctx, x.name), x)
		if err != nil {
			return err
		}
		d.DB.Audit(ctx, who, "download removed", x.name, detail)
		if err := d.DB.ForgetDownloadApproval(ctx, subject); err != nil {
			return err
		}
	}
	return nil
}
