package doctor

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/tdarr"
	"github.com/voidgrid/voidgrid-cleaner/internal/storage"
)

func isTdarrKind(kind string) bool {
	return kind == KindTranscodeFailed || kind == KindHealthCheckFailed || kind == KindTdarrReview
}

// tdarrJob is the job a failed file's finding is about.
func tdarrJob(kind string) string {
	if kind == KindHealthCheckFailed {
		return tdarr.HealthCheck
	}
	return tdarr.Transcode
}

func (d *Doctor) previewTdarr(p *Preview) error {
	if d.Tdarr == nil {
		return errors.New("tdarr isn't set up")
	}
	p.CanFix = true
	if p.Finding.Kind == KindTdarrReview {
		p.Lines = []string{
			p.Finding.Detail,
			"Approve to let Tdarr's flow carry on from the review step. What it does next is up to the flow; usually the new file replaces the original.",
		}
		return nil
	}
	p.Lines = []string{
		p.Finding.Detail,
		"Put the file back in Tdarr's queue, so it runs again with the flows as they are now.",
		"If it fails again it comes back here with the new reason.",
	}
	return nil
}

// applyTdarr approves a held file or requeues a failed one, then reads Tdarr
// again to prove it took.
func (d *Doctor) applyTdarr(ctx context.Context, f storage.Finding) (string, error) {
	if d.Tdarr == nil {
		return "", errors.New("tdarr isn't set up")
	}
	if f.Kind == KindTdarrReview {
		if err := d.Tdarr.Review(ctx, f.Subject); err != nil {
			return "", err
		}
		err := d.settle(ctx, func() (bool, error) {
			held, err := d.Tdarr.StillHeld(ctx, f.Subject)
			return !held, err
		})
		if err != nil {
			return "", errors.New("tdarr accepted the approval, but the file is still waiting for review")
		}
		return "approved; Tdarr's flow is carrying on", nil
	}
	job := tdarrJob(f.Kind)
	if err := d.Tdarr.Requeue(ctx, job, f.Subject); err != nil {
		return "", err
	}
	err := d.settle(ctx, func() (bool, error) {
		failed, err := d.Tdarr.Failed(ctx, job)
		return !slices.ContainsFunc(failed, func(x tdarr.File) bool { return x.Path == f.Subject }), err
	})
	if err != nil {
		return "", errors.New("tdarr accepted the requeue, but the file is still listed as failed")
	}
	return "requeued; if it fails again it comes back here", nil
}

// settle polls until done says yes, as Plex fixes do while Plex catches up.
func (d *Doctor) settle(ctx context.Context, done func() (bool, error)) error {
	for try := 0; ; try++ {
		if ok, err := done(); err == nil && ok {
			return nil
		}
		if try == verifyTries {
			return errors.New("not settled")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(d.FixWait):
		}
	}
}
