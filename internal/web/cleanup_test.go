package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/voidgrid/voidgrid-cleaner/internal/doctor"
)

type fakeCleanupStatus doctor.CleanupStatus

func (f *fakeCleanupStatus) CleanupStatus() doctor.CleanupStatus { return doctor.CleanupStatus(*f) }

func TestDoctorCleanupLine(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	st := &fakeCleanupStatus{}
	s.Cleanup = st
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	for _, want := range []struct {
		status fakeCleanupStatus
		text   string
	}{
		{fakeCleanupStatus{}, "download cleanup: off"},
		{fakeCleanupStatus{Enabled: true}, "not checked since the app started"},
		{fakeCleanupStatus{Enabled: true, Checked: 1, Found: 3}, "listed: 3."},
		{fakeCleanupStatus{Enabled: true, Checked: 1, Error: "boom"}, "boom"},
	} {
		*st = want.status
		if b := body(t, get(t, c, app.URL+"/doctor")); !strings.Contains(b, want.text) {
			t.Errorf("%+v: no %q", want.status, want.text)
		}
	}
}
