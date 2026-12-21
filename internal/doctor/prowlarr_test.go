package doctor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/prowlarr"
)

type fakeProwlarr struct {
	failing []prowlarr.Failing
	err     error
}

func (f *fakeProwlarr) Failing(context.Context) ([]prowlarr.Failing, error) { return f.failing, f.err }

func TestIndexerFindings(t *testing.T) {
	now := time.Date(2026, 12, 2, 13, 0, 0, 0, time.Local)
	got := indexerFindings([]prowlarr.Failing{
		{ID: 1, Name: "Alpha", DisabledTill: now.Add(65 * time.Minute), InitialFailure: now.Add(-3 * time.Hour)},
		{ID: 2, Name: "Beta"},
		{ID: 3, Name: "Gamma", DisabledTill: now.Add(-time.Minute), InitialFailure: now.Add(-30 * time.Hour)},
	}, now)
	if len(got) != 3 {
		t.Fatalf("got %+v", got)
	}
	if got[0].Subject != "prowlarr:indexer:1" || got[0].Severity != problem ||
		got[0].Detail != "Prowlarr has switched this indexer off until 14:05 after failures. First failed 10:00." {
		t.Fatalf("switched off = %+v", got[0])
	}
	if got[1].Severity != problem || got[1].Detail != "Prowlarr has switched this indexer off after failures." {
		t.Fatalf("failing = %+v", got[1])
	}
	// A switch-off already over gives no time, and an old failure carries its date.
	if strings.Contains(got[2].Detail, "until") || !strings.HasSuffix(got[2].Detail, "First failed 1 Dec 07:00.") {
		t.Fatalf("expired = %+v", got[2])
	}
}

func TestProwlarrFindings(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	fp := &fakeProwlarr{failing: []prowlarr.Failing{{ID: 1, Name: "Alpha", DisabledTill: time.Now().Add(time.Hour)}}}
	if st := w.d.ProwlarrStatus(); st.Enabled {
		t.Fatalf("status without Prowlarr = %+v", st)
	}
	w.d.Prowlarr = fp
	if st := w.d.ProwlarrStatus(); !st.Enabled || st.Checked != 0 {
		t.Fatalf("status before a run = %+v", st)
	}
	w.d.Run(ctx)
	if st := w.d.ProwlarrStatus(); st.Checked == 0 || st.Failing != 1 || st.Error != "" {
		t.Fatalf("status = %+v", st)
	}
	if got := w.open(t, KindIndexer); len(got) != 1 || got[0].Title != "Alpha" || got[0].Severity != problem {
		t.Fatalf("findings = %+v", got)
	}
	if Fixable(KindIndexer, "") {
		t.Fatal("an indexer finding has no fix yet")
	}

	// An unreachable Prowlarr keeps what was there.
	fp.err = errors.New("down")
	w.d.Run(ctx)
	if st := w.d.ProwlarrStatus(); st.Error != "down" {
		t.Fatalf("status in an outage = %+v", st)
	}
	if got := w.open(t, KindIndexer); len(got) != 1 {
		t.Fatalf("after an outage = %+v", got)
	}

	// Recovered in Prowlarr, resolved here.
	fp.err, fp.failing = nil, nil
	w.d.Run(ctx)
	if got := w.open(t, KindIndexer); len(got) != 0 {
		t.Fatalf("after recovering = %+v", got)
	}

	// Turned off, old findings go.
	fp.failing = []prowlarr.Failing{{ID: 1, Name: "Alpha"}}
	w.d.Run(ctx)
	w.d.Prowlarr = nil
	w.d.Run(ctx)
	if got := w.open(t, KindIndexer); len(got) != 0 {
		t.Fatalf("turned off = %+v", got)
	}
}
