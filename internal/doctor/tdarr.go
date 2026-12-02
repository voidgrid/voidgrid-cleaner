package doctor

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/tdarr"
	"github.com/voidgrid/voidgrid-cleaner/internal/storage"
)

// TdarrAPI is what the doctor reads from Tdarr.
type TdarrAPI interface {
	Failed(ctx context.Context, job string) ([]tdarr.File, error)
	Report(ctx context.Context, footprintID, job string) (string, error)
	Held(ctx context.Context) ([]tdarr.Held, error)
	// The fixes: approve a held file, put a failed one back in its queue.
	Review(ctx context.Context, path string) error
	StillHeld(ctx context.Context, path string) (bool, error)
	Requeue(ctx context.Context, job, path string) error
}

// TdarrStatus is what the doctor page says about Tdarr, so an empty page can't
// be mistaken for a check that's off or failing.
type TdarrStatus struct {
	Enabled          bool
	Checked          int64 // unix seconds; 0 until a run since the app started
	Transcodes       int   // files Tdarr listed, dismissed ones included
	HealthChecks     int
	Held             int // files waiting for review
	TranscodeError   string
	HealthCheckError string
	HeldError        string
}

// TdarrStatus says how the last run's Tdarr check went.
func (d *Doctor) TdarrStatus() TdarrStatus {
	d.statusMu.Lock()
	defer d.statusMu.Unlock()
	s := d.tdarrLast
	s.Enabled = d.Tdarr != nil
	return s
}

// checkTdarr runs both Tdarr checks. Without Tdarr set up, old findings are
// resolved.
func (d *Doctor) checkTdarr(ctx context.Context,
	tryFind func(bool, string, func() ([]storage.Finding, error)),
	save func(bool, string, func() []storage.Finding),
) {
	if d.Tdarr == nil {
		save(true, KindTranscodeFailed, func() []storage.Finding { return nil })
		save(true, KindHealthCheckFailed, func() []storage.Finding { return nil })
		save(true, KindTdarrReview, func() []storage.Finding { return nil })
		return
	}
	var s TdarrStatus
	run := func(kind, job, severity string, count *int, failed *string) {
		tryFind(true, kind, func() ([]storage.Finding, error) {
			fs, err := d.tdarrFailures(ctx, job, severity)
			*count = len(fs)
			if err != nil {
				*failed = err.Error()
			}
			return fs, err
		})
	}
	run(KindTranscodeFailed, tdarr.Transcode, check, &s.Transcodes, &s.TranscodeError)
	run(KindHealthCheckFailed, tdarr.HealthCheck, problem, &s.HealthChecks, &s.HealthCheckError)
	tryFind(true, KindTdarrReview, func() ([]storage.Finding, error) {
		fs, err := d.tdarrHeld(ctx)
		s.Held = len(fs)
		if err != nil {
			s.HeldError = err.Error()
		}
		return fs, err
	})
	s.Checked = time.Now().Unix()
	d.statusMu.Lock()
	d.tdarrLast = s
	d.statusMu.Unlock()
}

// tdarrFailures lists the files whose job failed, each with why.
func (d *Doctor) tdarrFailures(ctx context.Context, job, severity string) ([]storage.Finding, error) {
	files, err := d.Tdarr.Failed(ctx, job)
	if err != nil {
		return nil, err
	}
	out := make([]storage.Finding, 0, len(files))
	for _, f := range files {
		// shortcut: every run reads every failed file's report again; keep the
		// reason with the finding if failures ever pile up enough to be slow.
		report, err := d.Tdarr.Report(ctx, f.FootprintID, job)
		if err != nil {
			return nil, err
		}
		out = append(out, storage.Finding{Subject: f.Path, Title: f.Name, Severity: severity, Detail: tdarrReason(report)})
	}
	return out, nil
}

// tdarrHeld lists the files whose flow waits for someone to look at the result.
func (d *Doctor) tdarrHeld(ctx context.Context) ([]storage.Finding, error) {
	held, err := d.Tdarr.Held(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]storage.Finding, 0, len(held))
	for _, h := range held {
		detail := "Waiting for review."
		if h.OldMB > 0 && h.NewMB > 0 {
			detail = fmt.Sprintf("Waiting for review: %s became %s (%.0f%% of the original).", sizeMB(h.OldMB), sizeMB(h.NewMB), 100*h.NewMB/h.OldMB)
		}
		out = append(out, storage.Finding{Subject: h.Path, Title: h.Name, Severity: check, Detail: detail})
	}
	return out, nil
}

// sizeMB writes a size Tdarr gives in megabytes.
func sizeMB(mb float64) string {
	if mb >= 1024 {
		return fmt.Sprintf("%.1f GB", mb/1024)
	}
	return fmt.Sprintf("%.0f MB", mb)
}

var (
	reportStamp  = regexp.MustCompile(`^\d{4}-\d\d-\d\dT[\d:.]+Z ?`)
	reportWorker = regexp.MustCompile(`^.*?Worker\[[^\]]*\]:`)
	reportStep   = regexp.MustCompile(`Running \w+ plugin: [^:]+: [^:]+: (.+)$`)
	reportError  = regexp.MustCompile(`(?i)error|invalid|failed|corrupt|denied|no such|not found|unsupported`)
	// reportNoise says that something failed without saying why.
	reportNoise = regexp.MustCompile(`(?i)conversion failed|running \S+ failed|task finished with error|terminating thread|error muxing a packet|exited with|error code|\[-error-\]|job end|error encountered`)
)

// reportCauses are known ffmpeg and HandBrake messages in plain words, most
// telling first: one failure usually prints several.
var reportCauses = []struct{ match, reason string }{
	{"no space left on device", "disk full"},
	{"cannot allocate memory", "out of memory"},
	{"permission denied", "permission denied"},
	{"received a packet for an attachment stream", "ffmpeg couldn't write an attachment (font or image) stream"},
	{"moov atom not found", "file is truncated or not a valid MP4"},
	{"could not find tag for codec", "the output container can't hold one of the codecs"},
	{"error while opening encoder", "the encoder wouldn't start"},
	{"invalid data found when processing input", "unreadable data in the file"},
	{"no such file or directory", "file not found"},
}

// maxReason keeps an unrecognised error line to about two lines on screen.
const maxReason = 160

// tdarrReason says in a line why a job report's job failed: the flow step, if
// it was a flow, then the cause.
func tdarrReason(report string) string {
	if report == "" {
		return "Tdarr has no job report for this."
	}
	// Only the lines of the step that failed count: earlier steps print
	// warnings they survive, and a flow's error handling runs afterwards.
	var step string
	var lines []string
	for _, l := range strings.Split(report, "\n") {
		l = reportStamp.ReplaceAllString(strings.TrimSpace(l), "")
		l = strings.TrimSpace(reportWorker.ReplaceAllString(l, ""))
		if strings.Contains(l, "[-error-]") {
			break
		}
		if m := reportStep.FindStringSubmatch(l); m != nil {
			step, lines = strings.TrimSpace(m[1]), nil
			continue
		}
		// Settings and file dumps hold words like "error" as option names.
		if l == "" || strings.HasPrefix(l, "{") || strings.HasPrefix(l, `"`) || strings.Contains(l, "JSONString:") {
			continue
		}
		lines = append(lines, l)
	}
	reason := cause(lines)
	if step != "" {
		reason = step + ": " + reason
	}
	return reason
}

func cause(lines []string) string {
	for _, c := range reportCauses {
		for _, l := range lines {
			if strings.Contains(strings.ToLower(l), c.match) {
				return c.reason
			}
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		if l := lines[i]; reportError.MatchString(l) && !reportNoise.MatchString(l) {
			if r := []rune(l); len(r) > maxReason {
				return string(r[:maxReason]) + "…"
			}
			return l
		}
	}
	return "failed without saying why; see the job report in Tdarr."
}
