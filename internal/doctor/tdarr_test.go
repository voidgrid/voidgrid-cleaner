package doctor

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/tdarr"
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
	failed map[string][]tdarr.File
	err    error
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
