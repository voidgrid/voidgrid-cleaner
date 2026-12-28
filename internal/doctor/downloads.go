package doctor

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/arr"
	"github.com/voidgrid/voidgrid-cleaner/internal/storage"
)

// KindStuck is a download Radarr or Sonarr can't finish on its own.
const KindStuck = "stuck_download"

// stuckFor is how long a download that could still sort itself out, such as
// a stalled one, stays stuck before Discord hears about it. One blocked posts
// at once: it never clears on its own. A failed one never posts: Radarr and
// Sonarr handle it.
const stuckFor = 15 * time.Minute

// What can be done about a stuck download, named as Radarr and Sonarr name them.
const (
	doImport         = "import"
	doRemoveDownload = "remove"
	doBlocklist      = "blocklist"
	doBlocklistAgain = "blocklist-search"
)

const importLabel = "Import anyway"

// ButtonLabel names a Discord button's action, or is "" if there's none such.
func ButtonLabel(action string) string {
	if action == doImport {
		return importLabel
	}
	for _, c := range DownloadChoices {
		if c.Value == action {
			return c.Label
		}
	}
	return ""
}

// DownloadChoices labels the actions, for Discord and the preview.
var DownloadChoices = []Choice{
	{Value: doRemoveDownload, Label: "Remove"},
	{Value: doBlocklist, Label: "Blocklist only"},
	{Value: doBlocklistAgain, Label: "Blocklist and search"},
}

// DownloadAlerter posts a stuck download to the tech alerts channel.
type DownloadAlerter interface {
	// DownloadAlert posts with buttons; canImport adds Import anyway.
	DownloadAlert(ctx context.Context, text string, findingID int64, canImport bool) error
	DownloadNotice(ctx context.Context, text string) error
}

func isStuck(q arr.QueueRecord) bool {
	return q.TrackedDownloadStatus == "warning" || q.TrackedDownloadStatus == "error" ||
		q.TrackedDownloadState == "importBlocked" || q.TrackedDownloadState == "failedPending" ||
		q.Status == "failed" || q.Status == "warning"
}

// isFailed is a download Radarr or Sonarr handles itself: it blocklists the
// release and searches again. Discord isn't told about these (user, 2026-11-17).
func isFailed(q arr.QueueRecord) bool {
	return q.TrackedDownloadState == "failedPending" || q.TrackedDownloadState == "failed" || q.Status == "failed"
}

// isBlocked is a download that needs someone: Radarr or Sonarr won't import it.
func isBlocked(q arr.QueueRecord) bool {
	return !isFailed(q) && (q.TrackedDownloadState == "importBlocked" || q.TrackedDownloadStatus == "error")
}

func itemName(q arr.QueueRecord) string {
	switch {
	case q.Movie != nil:
		return fmt.Sprintf("%s (%d)", q.Movie.Title, q.Movie.Year)
	case q.Series != nil && q.Episode != nil:
		return fmt.Sprintf("%s S%02dE%02d", q.Series.Title, q.Episode.SeasonNumber, q.Episode.EpisodeNumber)
	case q.Series != nil:
		return q.Series.Title
	}
	return q.Title
}

// QueueRow is a download for the downloads page.
type QueueRow struct {
	App, Item, Release, State, Reason, Client string
	Progress                                  int
	FindingID                                 int64 // set when it's stuck and can be fixed
}

func (d *Doctor) queues(ctx context.Context) (map[string][]arr.QueueRecord, error) {
	out := map[string][]arr.QueueRecord{}
	for app, a := range map[string]ArrAPI{appRadarr: d.Radarr, appSonarr: d.Sonarr} {
		q, err := a.Queue(ctx)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", app, err)
		}
		out[app] = q
	}
	return out, nil
}

// Downloads lists both queues, a row per download.
func (d *Doctor) Downloads(ctx context.Context) ([]QueueRow, error) {
	qs, err := d.queues(ctx)
	if err != nil {
		return nil, err
	}
	open, err := d.DB.Findings(ctx, "open")
	if err != nil {
		return nil, err
	}
	ids := map[string]int64{}
	for _, f := range open {
		if f.Kind == KindStuck {
			ids[f.Subject] = f.ID
		}
	}
	var rows []QueueRow
	for _, app := range []string{appRadarr, appSonarr} {
		seen := map[string]bool{}
		for _, q := range qs[app] {
			if seen[q.DownloadID] && q.DownloadID != "" {
				continue
			}
			seen[q.DownloadID] = true
			r := QueueRow{App: app, Item: itemName(q), Release: q.Title, State: q.TrackedDownloadState, Reason: q.Reason(), Client: q.DownloadClient}
			if r.State == "" {
				r.State = q.Status
			}
			if q.Size > 0 {
				r.Progress = int((q.Size - q.Sizeleft) * 100 / q.Size)
			}
			r.FindingID = ids[app+":"+q.DownloadID]
			rows = append(rows, r)
		}
	}
	return rows, nil
}

// CheckDownloads records what's stuck and tells the admin channel about
// anything stuck for a while. Either queue failing to answer changes nothing.
func (d *Doctor) CheckDownloads(ctx context.Context) error {
	qs, err := d.queues(ctx)
	if err != nil {
		return err
	}
	var found []storage.Finding
	for _, app := range []string{appRadarr, appSonarr} {
		groups := map[string][]arr.QueueRecord{}
		var order []string
		for _, q := range qs[app] {
			if !isStuck(q) {
				continue
			}
			key := q.DownloadID
			if key == "" {
				key = fmt.Sprint(q.ID)
			}
			if groups[key] == nil {
				order = append(order, key)
			}
			groups[key] = append(groups[key], q)
		}
		for _, key := range order {
			g := groups[key]
			var ids []int64
			for _, q := range g {
				ids = append(ids, q.ID)
			}
			name := itemName(g[0])
			if len(g) > 1 && g[0].Series != nil {
				name = fmt.Sprintf("%s (%d episodes)", g[0].Series.Title, len(g))
			}
			reason := g[0].Reason()
			if reason == "" {
				reason = "no reason given; state " + g[0].TrackedDownloadState
			}
			found = append(found, storage.Finding{
				Subject: app + ":" + key, Title: name, Severity: problem,
				Detail: "Stuck in " + app + ": " + reason + " Release: " + g[0].Title,
				Data: encode(fixData{
					App: app, DownloadID: g[0].DownloadID, QueueIDs: ids, OldName: g[0].Title, NewName: reason, OutputPath: g[0].OutputPath, MovieID: g[0].MovieID, SeriesID: g[0].SeriesID,
					Complete: !slices.ContainsFunc(g, func(q arr.QueueRecord) bool { return q.Sizeleft > 0 }), Blocked: slices.ContainsFunc(g, isBlocked), Failed: !slices.ContainsFunc(g, func(q arr.QueueRecord) bool { return !isFailed(q) }),
				}),
			})
		}
	}
	if err := d.DB.SaveFindings(ctx, KindStuck, found); err != nil {
		return err
	}
	return d.alertStuck(ctx)
}

func (d *Doctor) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// alertStuck acts on downloads that have been stuck long enough: junk is
// removed, and the rest are posted to the admin channel once.
func (d *Doctor) alertStuck(ctx context.Context) error {
	open, err := d.DB.Findings(ctx, "open")
	if err != nil {
		return err
	}
	for _, f := range open {
		if f.Kind != KindStuck {
			continue
		}
		var data fixData
		if err := jsonDecode(f.Data, &data); err != nil {
			return err
		}
		if data.Failed {
			continue // Radarr and Sonarr deal with failed downloads themselves
		}
		if !data.Blocked && d.now().Sub(time.Unix(f.FirstSeen, 0)) < stuckFor {
			continue
		}
		if f.Alerted && d.DryRun {
			continue
		}
		why, err := d.junkReason(ctx, data)
		if err != nil {
			log.Printf("doctor: check download %q: %v", data.OldName, err) // still posted below
		}
		if why != "" && d.removeJunk(ctx, f, data, why) {
			if d.Alerts != nil {
				text := fmt.Sprintf("**Removed from %s: %s**\n%s%s. It's blocklisted and another is being searched for.\nRelease: `%s`", data.App, f.Title, strings.ToUpper(why[:1]), why[1:], data.OldName)
				if err := d.Alerts.DownloadNotice(ctx, text); err != nil {
					log.Printf("doctor: post removal: %v", err)
				}
			}
			continue
		}
		if d.Alerts == nil || f.Alerted {
			continue
		}
		text := fmt.Sprintf("**Stuck in %s: %s**\n%s\nRelease: `%s`\nManual import is on the downloads page.", data.App, f.Title, data.NewName, data.OldName)
		canImport := false
		if why != "" {
			text += "\nDry run: it would be removed, blocklisted and searched again, because " + why + "."
		} else if files, err := d.arrFor(data.App).DownloadImports(ctx, data.DownloadID); err != nil {
			log.Printf("doctor: list download %q: %v", data.OldName, err)
		} else {
			canImport, _ = importPlan(data, files)
		}
		if err := d.Alerts.DownloadAlert(ctx, text, f.ID, canImport); err != nil {
			return err
		}
		if err := d.DB.MarkFindingAlerted(ctx, f.ID); err != nil {
			return err
		}
	}
	return nil
}

// WatchDownloads checks the queues until ctx ends.
func (d *Doctor) WatchDownloads(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := d.CheckDownloads(ctx); err != nil {
				log.Printf("doctor: downloads: %v", err)
			}
			if err := d.removeApproved(ctx); err != nil {
				log.Printf("doctor: approved downloads: %v", err)
			}
		}
	}
}

func (d *Doctor) previewStuck(ctx context.Context, p *Preview, data fixData) error {
	p.CanFix = true
	p.Lines = []string{"Release: " + data.OldName, "Why it's stuck: " + data.NewName}
	files, err := d.arrFor(data.App).DownloadImports(ctx, data.DownloadID)
	if err != nil {
		return err
	}
	importable, lines := importPlan(data, files)
	p.Lines = append(p.Lines, lines...)
	if importable {
		p.Choices = append(p.Choices, Choice{Value: doImport, Label: "import anyway, as " + data.App + " identified it"})
	}
	// Not finding them only means no link; the rest of the preview stands.
	names, _, err := downloadFiles(ctx, d.arrFor(data.App), data.OutputPath)
	if err != nil {
		log.Printf("doctor: list download %q: %v", data.OldName, err)
	}
	for _, n := range discsIn(names) {
		if notYet(data) == "" {
			p.Discs = append(p.Discs, DiscLink{Path: n, MovieID: data.MovieID, SeriesID: data.SeriesID})
		}
	}
	p.Picker = len(files) > 0 && notYet(data) == "" && !isDangerous(data.NewName)
	p.Choices = append(p.Choices, DownloadChoices...)
	p.Lines = append(p.Lines, "Blocklist stops this release being grabbed again; blocklist and search then looks for another.")
	return nil
}

func (d *Doctor) arrFor(app string) ArrAPI {
	if app == appSonarr {
		return d.Sonarr
	}
	return d.Radarr
}

func (d *Doctor) applyStuck(ctx context.Context, data fixData, choice string) (string, error) {
	a := d.arrFor(data.App)
	if strings.HasPrefix(choice, pickPrefix) {
		return d.importPicked(ctx, a, data, choice)
	}
	var err error
	switch choice {
	case doRemoveDownload:
		err = a.RemoveQueue(ctx, data.QueueIDs, false, true)
	case doBlocklist:
		err = a.RemoveQueue(ctx, data.QueueIDs, true, true)
	case doBlocklistAgain:
		err = a.RemoveQueue(ctx, data.QueueIDs, true, false)
	case doImport:
		err = d.importDownload(ctx, a, data)
	default:
		return "", errors.New("nothing chosen")
	}
	if err != nil {
		return "", err
	}
	// Done means gone from the queue, not merely asked.
	for try := 0; ; try++ {
		q, err := a.Queue(ctx)
		if err != nil {
			return "", err
		}
		if !inQueue(q, data) {
			break
		}
		if try == verifyTries {
			return "", errors.New("it's still in the queue")
		}
		if err := d.sleep(ctx); err != nil {
			return "", err
		}
	}
	for _, c := range append([]Choice{{Value: doImport, Label: "imported"}}, DownloadChoices...) {
		if c.Value == choice {
			return strings.ToLower(c.Label) + ": done", nil
		}
	}
	return "done", nil
}

// inQueue reports whether a finding's download is still queued. One with no
// download ID is matched by its queue entries: an empty ID would match every
// other download that has none.
func inQueue(q []arr.QueueRecord, data fixData) bool {
	for _, r := range q {
		if (data.DownloadID != "" && r.DownloadID == data.DownloadID) || (data.DownloadID == "" && slices.Contains(data.QueueIDs, r.ID)) {
			return true
		}
	}
	return false
}
