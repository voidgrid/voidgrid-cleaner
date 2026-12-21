package doctor

import (
	"context"
	"fmt"
	"time"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/prowlarr"
	"github.com/voidgrid/voidgrid-cleaner/internal/storage"
)

// ProwlarrAPI is what the doctor reads from Prowlarr.
type ProwlarrAPI interface {
	Failing(ctx context.Context) ([]prowlarr.Failing, error)
}

// ProwlarrStatus is what the doctor page says about Prowlarr, so an empty page
// can't be mistaken for a check that's off or failing.
type ProwlarrStatus struct {
	Enabled bool
	Checked int64 // unix seconds; 0 until a run since the app started
	Failing int
	Error   string
}

// ProwlarrStatus says how the last run's Prowlarr check went.
func (d *Doctor) ProwlarrStatus() ProwlarrStatus {
	d.statusMu.Lock()
	defer d.statusMu.Unlock()
	s := d.prowlarrLast
	s.Enabled = d.Prowlarr != nil
	return s
}

// checkProwlarr lists the indexers Prowlarr has switched off. Without
// Prowlarr set up, old findings are resolved.
func (d *Doctor) checkProwlarr(ctx context.Context,
	tryFind func(bool, string, func() ([]storage.Finding, error)),
	save func(bool, string, func() []storage.Finding),
) {
	if d.Prowlarr == nil {
		save(true, KindIndexer, func() []storage.Finding { return nil })
		return
	}
	var s ProwlarrStatus
	tryFind(true, KindIndexer, func() ([]storage.Finding, error) {
		failing, err := d.Prowlarr.Failing(ctx)
		if err != nil {
			s.Error = err.Error()
			return nil, err
		}
		s.Failing = len(failing)
		return indexerFindings(failing, time.Now()), nil
	})
	s.Checked = time.Now().Unix()
	d.statusMu.Lock()
	d.prowlarrLast = s
	d.statusMu.Unlock()
}

// indexerFindings makes one finding per indexer Prowlarr has switched off.
func indexerFindings(failing []prowlarr.Failing, now time.Time) []storage.Finding {
	out := make([]storage.Finding, 0, len(failing))
	for _, f := range failing {
		fd := storage.Finding{
			Subject: fmt.Sprintf("prowlarr:indexer:%d", f.ID), Title: f.Name, Severity: problem,
			Detail: "Prowlarr has switched this indexer off after failures.",
		}
		if f.DisabledTill.After(now) {
			fd.Detail = "Prowlarr has switched this indexer off until " + clock(f.DisabledTill, now) + " after failures."
		}
		if !f.InitialFailure.IsZero() {
			fd.Detail += " First failed " + clock(f.InitialFailure, now) + "."
		}
		out = append(out, fd)
	}
	return out
}

// clock writes a time of day in 24-hour time, in the app's time zone, with the date
// when it isn't today.
func clock(t, now time.Time) string {
	t, now = t.In(time.Local), now.In(time.Local)
	if t.YearDay() == now.YearDay() && t.Year() == now.Year() {
		return t.Format("15:04")
	}
	return t.Format("2 Jan 15:04")
}
