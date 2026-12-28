package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/arr"
	"github.com/voidgrid/voidgrid-cleaner/internal/storage"
)

// pickPrefix starts the choice that carries what an admin matched by hand.
const pickPrefix = "pick|"

// importedEvent is the history event for a file Radarr or Sonarr imported.
const importedEvent = "downloadFolderImported"

// mediaExts is every kind of file that may be what was wanted, disc images
// included. A finished download with none of these is junk, so this errs wide.
const mediaExts = videoExts + " .img .webm .flv .ogm .ogv .ogg .divx .asf .rmvb .rm .m2v .evo .f4v .wtv .strm"

func isDiscImage(name string) bool {
	ext := strings.ToLower(path.Ext(name))
	return ext == ".iso" || ext == ".img"
}

// discFolder is the unpacked disc a file is part of, or "".
func discFolder(name string) string {
	parts := strings.Split(name, "/")
	for i, p := range parts[:len(parts)-1] {
		if strings.EqualFold(p, "VIDEO_TS") || strings.EqualFold(p, "BDMV") {
			return strings.Join(parts[:i], "/")
		}
	}
	if strings.EqualFold(parts[len(parts)-1], "VIDEO_TS.IFO") {
		return path.Dir(name)
	}
	return ""
}

// isDisc is a disc image, or a piece of an unpacked disc.
func isDisc(name string) bool { return isDiscImage(name) || discFolder(name) != "" }

// discsIn lists the discs among a download's files.
func discsIn(names []string) []string {
	var out []string
	for _, n := range names {
		switch dir := discFolder(n); {
		case dir != "":
			out = append(out, dir)
		case isDiscImage(n):
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// DiscLink is a disc to convert, and what it's for.
type DiscLink struct {
	Path              string
	MovieID, SeriesID int64
	Movie             bool // in a movie library, whether or not Radarr knows it
}

func isMedia(name string) bool {
	ext := strings.ToLower(path.Ext(name))
	return ext != "" && slices.Contains(strings.Fields(mediaExts), ext)
}

func saysAny(text string, words ...string) bool {
	t := strings.ToLower(text)
	return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(t, w) })
}

// The words are Radarr's and Sonarr's own.
func isDangerous(text string) bool { return saysAny(text, "dangerous file", "executable file") }
func isSilent(text string) bool    { return saysAny(text, "no audio tracks") }

// notYet is why a download can't be imported at all for now.
func notYet(data fixData) string {
	switch {
	case data.Failed:
		return "the download failed"
	case saysAny(data.NewName, "being unpacked"):
		return "it's still being unpacked"
	case saysAny(data.NewName, "locked file"):
		return "a file is locked"
	case saysAny(data.NewName, "free space"):
		return "there isn't enough free space"
	}
	return ""
}

func rejections(f arr.DownloadFile) string {
	var out []string
	for _, r := range f.Rejections {
		out = append(out, r.Reason)
	}
	return strings.Join(out, "; ")
}

// never is why a file must not be imported however it's matched.
func never(f arr.DownloadFile) string {
	r := rejections(f)
	switch {
	case !isVideoFile(f.Path):
		return "not a video"
	case isDisc(f.Path):
		return "part of a disc, which has to be converted"
	case isDangerous(r):
		return "dangerous file"
	case isSilent(r):
		return "no audio"
	}
	return ""
}

// needsPick is a doubt about which episode or movie a file is.
func needsPick(text string) bool {
	return saysAny(text, "unexpected", "thexem", "all episodes in season", "unable to parse", "unknown")
}

// targets is what a file was identified as.
func targets(app string, f arr.DownloadFile) []string {
	var out []string
	if app == appRadarr && f.Movie != nil {
		out = append(out, fmt.Sprint("m", f.Movie.ID))
	}
	if app == appSonarr && f.Series != nil {
		for _, e := range f.Episodes {
			out = append(out, fmt.Sprint("e", e.ID))
		}
	}
	return out
}

// importPlan says whether a download can be imported as it was identified,
// with one press: every file that may be is identified, no two as the same
// thing (a sample beside the real file would be), and the match isn't in
// doubt. The lines list what would happen, or why it can't.
func importPlan(data fixData, files []arr.DownloadFile) (bool, []string) {
	if why := notYet(data); why != "" {
		return false, []string{"It can't be imported: " + why + "."}
	}
	if isDangerous(data.NewName) {
		return false, []string{"It can't be imported: there's a dangerous file in it."}
	}
	var lines []string
	seen := map[string]bool{}
	ok, usable := !needsPick(data.NewName), 0
	for _, f := range files {
		if !isVideoFile(f.Path) {
			continue
		}
		if why := never(f); why != "" {
			lines = append(lines, "Won't import "+path.Base(f.Path)+": "+why+".")
			continue
		}
		usable++
		ts := targets(data.App, f)
		if len(ts) == 0 || needsPick(rejections(f)) {
			ok = false
		}
		for _, t := range ts {
			if seen[t] {
				ok = false
			}
			seen[t] = true
		}
		line := "Would import " + path.Base(f.Path)
		if r := rejections(f); r != "" {
			line += "; " + data.App + "'s concern: " + r
		}
		lines = append(lines, line)
	}
	if ok && usable > 0 && saysAny(data.NewName+" "+strings.Join(lines, " "), "upgrade") {
		lines = append(lines, "Warning: this replaces the file you have, which "+data.App+" rates as good or better.")
	}
	if ok && usable > 0 && saysAny(strings.Join(lines, " "), "concern: sample") {
		lines = append(lines, "Warning: "+data.App+" thinks this is only a sample.")
	}
	return ok && usable > 0, lines
}

func manualItem(data fixData, f arr.DownloadFile) map[string]any {
	return map[string]any{
		"path": f.Path, "folderName": f.FolderName, "quality": f.Quality, "languages": f.Languages,
		"releaseGroup": f.ReleaseGroup, "downloadId": data.DownloadID,
	}
}

func (d *Doctor) manualImport(ctx context.Context, a ArrAPI, list []map[string]any) error {
	return d.runCommand(ctx, a, map[string]any{"name": "ManualImport", "importMode": "auto", "files": list})
}

// importDownload imports a download as it was identified.
func (d *Doctor) importDownload(ctx context.Context, a ArrAPI, data fixData) error {
	files, err := a.DownloadImports(ctx, data.DownloadID)
	if err != nil {
		return err
	}
	if ok, _ := importPlan(data, files); !ok {
		return errors.New("it can't be imported as identified any more; pick the match instead")
	}
	var list []map[string]any
	for _, f := range files {
		if never(f) != "" {
			continue
		}
		item := manualItem(data, f)
		if data.App == appSonarr {
			var eps []int64
			for _, e := range f.Episodes {
				eps = append(eps, e.ID)
			}
			item["seriesId"], item["episodeIds"] = f.Series.ID, eps
		} else {
			item["movieId"] = f.Movie.ID
		}
		list = append(list, item)
	}
	return d.manualImport(ctx, a, list)
}

// Pick is what one file of a stuck download was matched to by hand.
type Pick struct {
	Path     string  `json:"path"`
	MovieID  int64   `json:"movie,omitempty"`
	SeriesID int64   `json:"series,omitempty"`
	Episodes []int64 `json:"episodes,omitempty"`
}

// ImportFile is a file of a stuck download, for the picker.
type ImportFile struct {
	Path, Name, Never, Concern string
	MovieID                    int64
	Episodes                   []int64
}

// Option is something a file can be matched to.
type Option struct {
	ID    int64
	Label string
}

// ImportForm is what the picker shows.
type ImportForm struct {
	App, Title, Release, Reason, Blocked string
	Files                                []ImportFile
	Movies, Series, Episodes             []Option
	SeriesID                             int64
}

func (d *Doctor) stuckData(f storage.Finding) (fixData, error) {
	var data fixData
	if f.Kind != KindStuck {
		return data, errors.New("not a stuck download")
	}
	return data, jsonDecode(f.Data, &data)
}

// ImportForm reads what's needed to match a stuck download by hand. seriesID
// chooses the show to list episodes of; 0 takes the one Sonarr identified.
func (d *Doctor) ImportForm(ctx context.Context, f storage.Finding, seriesID int64) (ImportForm, error) {
	data, err := d.stuckData(f)
	if err != nil {
		return ImportForm{}, err
	}
	form := ImportForm{App: data.App, Title: f.Title, Release: data.OldName, Reason: data.NewName, Blocked: notYet(data)}
	if isDangerous(data.NewName) {
		form.Blocked = "there's a dangerous file in it"
	}
	files, err := d.arrFor(data.App).DownloadImports(ctx, data.DownloadID)
	if err != nil {
		return form, err
	}
	for _, file := range files {
		if !isVideoFile(file.Path) {
			continue
		}
		row := ImportFile{Path: file.Path, Name: path.Base(file.Path), Never: never(file), Concern: rejections(file)}
		if file.Movie != nil {
			row.MovieID = file.Movie.ID
		}
		if file.Series != nil {
			if seriesID == 0 {
				seriesID = file.Series.ID
			}
			if file.Series.ID == seriesID {
				for _, e := range file.Episodes {
					row.Episodes = append(row.Episodes, e.ID)
				}
			}
		}
		form.Files = append(form.Files, row)
	}
	byLabel := func(a, b Option) int { return strings.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label)) }
	if data.App == appRadarr {
		movies, err := d.Radarr.Movies(ctx)
		if err != nil {
			return form, err
		}
		for _, m := range movies {
			form.Movies = append(form.Movies, Option{m.ID, fmt.Sprintf("%s (%d)", m.Title, m.Year)})
		}
		slices.SortFunc(form.Movies, byLabel)
		return form, nil
	}
	series, err := d.Sonarr.Series(ctx)
	if err != nil {
		return form, err
	}
	for _, s := range series {
		form.Series = append(form.Series, Option{s.ID, s.Title})
	}
	slices.SortFunc(form.Series, byLabel)
	form.SeriesID = seriesID
	if seriesID == 0 {
		return form, nil
	}
	eps, err := d.Sonarr.Episodes(ctx, seriesID)
	if err != nil {
		return form, err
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
		form.Episodes = append(form.Episodes, Option{e.ID, label})
	}
	return form, nil
}

// PickChoice checks picks can be queued and returns the fix's choice.
func PickChoice(picks []Pick) (string, error) {
	if len(picks) == 0 {
		return "", errors.New("no file was matched to anything")
	}
	seen := map[string]bool{}
	for _, p := range picks {
		var ts []string
		if p.MovieID > 0 {
			ts = append(ts, fmt.Sprint("m", p.MovieID))
		}
		for _, e := range p.Episodes {
			ts = append(ts, fmt.Sprint("e", e))
		}
		if len(ts) == 0 {
			return "", errors.New("a file has nothing picked")
		}
		for _, t := range ts {
			if seen[t] {
				return "", errors.New("the same thing is picked twice")
			}
			seen[t] = true
		}
	}
	b, err := json.Marshal(picks)
	return pickPrefix + string(b), err
}

// importPicked imports the files an admin matched, checking each against what
// is really in the download, and that the import happened.
func (d *Doctor) importPicked(ctx context.Context, a ArrAPI, data fixData, choice string) (string, error) {
	var picks []Pick
	if err := json.Unmarshal([]byte(strings.TrimPrefix(choice, pickPrefix)), &picks); err != nil {
		return "", err
	}
	if _, err := PickChoice(picks); err != nil {
		return "", err
	}
	if why := notYet(data); why != "" || isDangerous(data.NewName) {
		return "", errors.New("this download can't be imported: " + data.NewName)
	}
	files, err := a.DownloadImports(ctx, data.DownloadID)
	if err != nil {
		return "", err
	}
	var list []map[string]any
	for _, p := range picks {
		i := slices.IndexFunc(files, func(f arr.DownloadFile) bool { return f.Path == p.Path })
		if i < 0 {
			return "", errors.New("a picked file is no longer in the download")
		}
		if why := never(files[i]); why != "" {
			return "", errors.New(path.Base(p.Path) + " can't be imported: " + why)
		}
		item := manualItem(data, files[i])
		if data.App == appSonarr {
			eps, err := d.Sonarr.Episodes(ctx, p.SeriesID)
			if err != nil {
				return "", err
			}
			for _, id := range p.Episodes {
				if !slices.ContainsFunc(eps, func(e arr.Episode) bool { return e.ID == id }) {
					return "", errors.New("a picked episode isn't in that show")
				}
			}
			item["seriesId"], item["episodeIds"] = p.SeriesID, p.Episodes
		} else {
			item["movieId"] = p.MovieID
		}
		list = append(list, item)
	}
	start := d.now().Add(-time.Minute)
	if err := d.manualImport(ctx, a, list); err != nil {
		return "", err
	}
	// The command completes even when nothing was imported, and a download with
	// files left over stays queued, so the history is what says it happened.
	for try := 0; ; try++ {
		history, err := a.HistorySince(ctx, start)
		if err != nil {
			return "", err
		}
		var n int
		for _, h := range history {
			if h.EventType == importedEvent && strings.EqualFold(h.DownloadID, data.DownloadID) {
				n++
			}
		}
		if n >= len(list) {
			return fmt.Sprintf("imported %d files: done", len(list)), nil
		}
		if try == verifyTries {
			return "", fmt.Errorf("%d of %d files show as imported; %s's log says why", n, len(list), data.App)
		}
		if err := d.sleep(ctx); err != nil {
			return "", err
		}
	}
}

// junkReason says why a finished download is worthless, or "" if it isn't, or
// if that can't be told.
func (d *Doctor) junkReason(ctx context.Context, data fixData) (string, error) {
	if data.DownloadID == "" || notYet(data) != "" || !data.Complete {
		return "", nil
	}
	if isDangerous(data.NewName) {
		return "it has a dangerous or executable file in it", nil
	}
	a := d.arrFor(data.App)
	files, err := a.DownloadImports(ctx, data.DownloadID)
	if err != nil {
		return "", err
	}
	// A disc image can't be probed, so nothing said about it makes it junk.
	if slices.ContainsFunc(files, func(f arr.DownloadFile) bool { return isDisc(f.Path) }) {
		return "", nil
	}
	videos, silent := 0, 0
	for _, f := range files {
		if !isVideoFile(f.Path) {
			continue
		}
		videos++
		if isDangerous(rejections(f)) {
			return "it has a dangerous or executable file in it", nil
		}
		if isSilent(rejections(f)) {
			silent++
		}
	}
	if videos > 0 {
		if silent == videos {
			return "it has no audio", nil
		}
		return "", nil
	}
	// No videos listed can also mean the files can't be seen, so look: only
	// files that are there, none of them media, count.
	names, complete, err := downloadFiles(ctx, a, data.OutputPath)
	if err != nil {
		return "", err
	}
	if !complete || len(names) == 0 || slices.ContainsFunc(names, func(n string) bool { return isMedia(n) || isPartial(n) }) {
		return "", nil
	}
	return "there's no video in it", nil
}

func isPartial(name string) bool {
	ext := strings.ToLower(path.Ext(name))
	return ext == ".part" || ext == ".!qb" || ext == ".!ut" || ext == ".partial"
}

// downloadFiles lists a download's files as Radarr or Sonarr sees them.
// complete is false if there was too much to look through.
func downloadFiles(ctx context.Context, a ArrAPI, output string) (names []string, complete bool, err error) {
	if output == "" || path.Clean(output) == "/" {
		return nil, false, nil
	}
	folders := []string{strings.TrimSuffix(output, "/") + "/"}
	for looked := 0; len(folders) > 0; looked++ {
		if looked == 300 {
			return names, false, nil
		}
		files, sub, err := a.ListFolder(ctx, folders[0])
		if err != nil {
			return nil, false, err
		}
		folders = append(folders[1:], sub...)
		names = append(names, files...)
	}
	if len(names) > 0 {
		return names, true, nil
	}
	// A download of one file has that file as its path.
	files, _, err := a.ListFolder(ctx, path.Dir(output)+"/")
	if err != nil {
		return nil, false, err
	}
	if slices.Contains(files, output) {
		return []string{output}, true, nil
	}
	return nil, true, nil
}

// removeJunk removes a worthless download, blocklists it and has another one
// searched for. It reports whether it did; a dry run only says it would.
func (d *Doctor) removeJunk(ctx context.Context, f storage.Finding, data fixData, why string) bool {
	if d.DryRun {
		return false
	}
	if err := d.arrFor(data.App).RemoveQueue(ctx, data.QueueIDs, true, false); err != nil {
		log.Printf("doctor: remove junk download %q: %v", data.OldName, err)
		return false
	}
	d.DB.Audit(ctx, "doctor", "removed download", f.Title, why+"; blocklisted and searching again. Release: "+data.OldName)
	return true
}
