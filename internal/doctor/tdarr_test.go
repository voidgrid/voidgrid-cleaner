package doctor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/tdarr"
	"github.com/voidgrid/voidgrid-cleaner/internal/storage"
)

// A cut-down report from a real flow that failed.
const flowReport = `2026-09-23T20:06:29.000Z j:Node[n]:Worker[w]:[Step W03] [C5] [Flow] Running Community plugin: 2.0.0: runClassicTranscodePlugin: Exorcist: Subs
2026-09-23T20:06:30.000Z [in#0] Invalid data found when processing input
2026-09-23T20:06:31.000Z j:Node[n]:Worker[w]:[Step W03] [C8] [Flow] Running Community plugin: 2.0.0: runClassicTranscodePlugin: Fix: Audio Codec
2026-09-23T20:07:01.852Z [matroska @ 0x1] Received a packet for an attachment stream.
2026-09-23T20:07:01.852Z [aost#0:7/copy @ 0x2] Error submitting a packet to the muxer: Invalid argument
2026-09-23T20:07:01.852Z Conversion failed!
2026-09-23T20:07:01.852Z j:Node[n]:Worker[w]:[-error-]
2026-09-23T20:07:01.853Z j:Node[n]:Worker[w]:[Step W03] [C9] [Flow] Running Local plugin: 1.0.0: checkSourceCorruption: Check Source Corruption
2026-09-23T20:07:03.855Z j:Node[n]:Worker[w]:[Step W09] [-error-] Job end`

func TestTdarrReason(t *testing.T) {
	for _, c := range []struct{ name, report, want string }{
		{"flow", flowReport, "Fix: Audio Codec: ffmpeg couldn't write an attachment (font or image) stream"},
		{"unknown error", "2026-01-01T00:00:00.000Z something odd: Invalid argument\n2026-01-01T00:00:01.000Z Conversion failed!", "something odd: Invalid argument"},
		{"nothing said", "2026-01-01T00:00:00.000Z j:Node[n]:Worker[w]:{\"error\":1}\n2026-01-01T00:00:01.000Z Conversion failed!", "failed without saying why; see the job report in Tdarr."},
		{"no report", "", "Tdarr has no job report for this."},
	} {
		if got := tdarrReason(c.report); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if got := tdarrReason("error " + strings.Repeat("é", 500)); len([]rune(got)) != maxReason+1 {
		t.Errorf("long line kept %d runes", len([]rune(got)))
	}
}

type fakeTdarr struct {
	failed   map[string][]tdarr.File
	held     []tdarr.Held
	err      error
	reviewed []string
	requeued []string
	stuck    bool // an approval or requeue that Tdarr accepts and doesn't act on
}

func (f *fakeTdarr) Held(context.Context) ([]tdarr.Held, error) { return f.held, f.err }

func (f *fakeTdarr) Review(_ context.Context, path string) error {
	f.reviewed = append(f.reviewed, path)
	if !f.stuck {
		f.held = nil
	}
	return f.err
}

func (f *fakeTdarr) StillHeld(context.Context, string) (bool, error) { return len(f.held) > 0, f.err }

func (f *fakeTdarr) Requeue(_ context.Context, job, path string) error {
	f.requeued = append(f.requeued, job+" "+path)
	if !f.stuck {
		f.failed = map[string][]tdarr.File{}
	}
	return f.err
}

func (f *fakeTdarr) Failed(_ context.Context, job string) ([]tdarr.File, error) {
	return f.failed[job], f.err
}

func (f *fakeTdarr) Report(context.Context, string, string) (string, error) { return flowReport, f.err }

func TestTdarrFindings(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	ft := &fakeTdarr{failed: map[string][]tdarr.File{
		tdarr.Transcode:   {{Path: "/m/a.mkv", Name: "a"}},
		tdarr.HealthCheck: {{Path: "/m/b.mkv", Name: "b"}},
	}}
	if st := w.d.TdarrStatus(); st.Enabled {
		t.Fatalf("status without Tdarr = %+v", st)
	}
	w.d.Tdarr = ft
	if st := w.d.TdarrStatus(); !st.Enabled || st.Checked != 0 {
		t.Fatalf("status before a run = %+v", st)
	}
	w.d.Run(ctx)
	if st := w.d.TdarrStatus(); st.Checked == 0 || st.Transcodes != 1 || st.HealthChecks != 1 || st.TranscodeError != "" {
		t.Fatalf("status = %+v", st)
	}
	got := w.open(t, KindTranscodeFailed)
	if len(got) != 1 || got[0].Title != "a" || !strings.HasPrefix(got[0].Detail, "Fix: Audio Codec: ") {
		t.Fatalf("transcode = %+v", got)
	}
	if got = w.open(t, KindHealthCheckFailed); len(got) != 1 || got[0].Subject != "/m/b.mkv" {
		t.Fatalf("health check = %+v", got)
	}

	// An unreachable Tdarr keeps what was there.
	ft.err = errors.New("down")
	w.d.Run(ctx)
	if st := w.d.TdarrStatus(); st.TranscodeError != "down" || st.HealthCheckError != "down" {
		t.Fatalf("status in an outage = %+v", st)
	}
	if got = w.open(t, KindTranscodeFailed); len(got) != 1 {
		t.Fatalf("after an outage = %+v", got)
	}

	// Cleared in Tdarr, resolved here.
	ft.err, ft.failed = nil, nil
	w.d.Run(ctx)
	if got = w.open(t, KindTranscodeFailed); len(got) != 0 {
		t.Fatalf("after clearing = %+v", got)
	}

	// Turned off, old findings go.
	ft.failed = map[string][]tdarr.File{tdarr.Transcode: {{Path: "/m/a.mkv", Name: "a"}}}
	w.d.Run(ctx)
	w.d.Tdarr = nil
	w.d.Run(ctx)
	if got = w.open(t, KindTranscodeFailed); len(got) != 0 {
		t.Fatalf("turned off = %+v", got)
	}
}

func TestTdarrReviewAndRequeue(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	ft := &fakeTdarr{
		failed: map[string][]tdarr.File{tdarr.Transcode: {{Path: "/m/a.mkv", Name: "a"}}},
		held:   []tdarr.Held{{Path: "/m/c.mkv", Name: "c", OldMB: 7900, NewMB: 430}},
	}
	w.d.Tdarr, w.d.FixWait = ft, time.Millisecond
	w.d.Run(ctx)
	rev := w.open(t, KindTdarrReview)
	if len(rev) != 1 || rev[0].Subject != "/m/c.mkv" || rev[0].Detail != "Waiting for review: 7.7 GB became 430 MB (5% of the original)." {
		t.Fatalf("held = %+v", rev)
	}
	if st := w.d.TdarrStatus(); st.Held != 1 || st.HeldError != "" {
		t.Fatalf("status = %+v", st)
	}
	if !Fixable(KindTdarrReview, "") || !Fixable(KindTranscodeFailed, "") || !Fixable(KindHealthCheckFailed, "") || NeedsChoice(KindTdarrReview) {
		t.Fatal("tdarr findings should be fixable without a choice")
	}
	pv, err := w.d.Preview(ctx, rev[0])
	if err != nil || !pv.CanFix || len(pv.Lines) != 2 {
		t.Fatalf("preview = %+v, %v", pv, err)
	}

	// Approving proves the file left review.
	if got, err := w.d.apply(ctx, rev[0], ""); err != nil || !strings.HasPrefix(got, "approved") || len(ft.reviewed) != 1 || ft.reviewed[0] != "/m/c.mkv" {
		t.Fatalf("approve = %q, %v, %v", got, err, ft.reviewed)
	}
	w.d.Run(ctx)
	if got := w.open(t, KindTdarrReview); len(got) != 0 {
		t.Fatalf("after approving = %+v", got)
	}

	// Requeuing proves the file left the failed list.
	fail := w.open(t, KindTranscodeFailed)
	if len(fail) != 1 {
		t.Fatalf("failed = %+v", fail)
	}
	job := storage.FixJob{FindingID: fail[0].ID, Title: fail[0].Title}
	if state, detail := w.d.fixOutcome(ctx, job); state != "done" || len(ft.requeued) != 1 || ft.requeued[0] != "transcode /m/a.mkv" {
		t.Fatalf("requeue = %s %s %v", state, detail, ft.requeued)
	}

	// Tdarr accepting a call and doing nothing is a failed fix, not a done one.
	ft.stuck = true
	ft.failed = map[string][]tdarr.File{tdarr.HealthCheck: {{Path: "/m/b.mkv", Name: "b"}}}
	ft.held = []tdarr.Held{{Path: "/m/c.mkv", Name: "c"}}
	w.d.Run(ctx)
	for _, kind := range []string{KindHealthCheckFailed, KindTdarrReview} {
		f := w.open(t, kind)
		if len(f) != 1 {
			t.Fatalf("%s = %+v", kind, f)
		}
		if _, err := w.d.apply(ctx, f[0], ""); err == nil {
			t.Fatalf("%s: a stuck file counted as fixed", kind)
		}
	}
	if ft.requeued[len(ft.requeued)-1] != "healthcheck /m/b.mkv" {
		t.Fatalf("requeued = %v", ft.requeued)
	}

	// Without Tdarr there's nothing to fix with.
	w.d.Tdarr = nil
	if _, err := w.d.apply(ctx, rev[0], ""); err == nil {
		t.Fatal("applied without Tdarr")
	}
}
