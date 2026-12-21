package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/voidgrid/voidgrid-cleaner/internal/doctor"
)

type fakeProwlarrStatus doctor.ProwlarrStatus

func (f *fakeProwlarrStatus) ProwlarrStatus() doctor.ProwlarrStatus {
	return doctor.ProwlarrStatus(*f)
}

func TestDoctorProwlarrLine(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	st := &fakeProwlarrStatus{}
	s.Prowlarr = st
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	for _, want := range []struct {
		status fakeProwlarrStatus
		text   []string
	}{
		{fakeProwlarrStatus{}, []string{"prowlarr: off"}},
		{fakeProwlarrStatus{Enabled: true}, []string{"not checked since the app started"}},
		{fakeProwlarrStatus{Enabled: true, Checked: 1, Failing: 2}, []string{"failing indexers: 2."}},
		{fakeProwlarrStatus{Enabled: true, Checked: 1, Error: "boom"}, []string{"indexers couldn't be read: boom"}},
	} {
		*st = want.status
		b := body(t, get(t, c, app.URL+"/doctor"))
		for _, text := range want.text {
			if !strings.Contains(b, text) && !strings.Contains(b, strings.ReplaceAll(text, "'", "&#39;")) {
				t.Errorf("%+v: no %q in %s", want.status, text, b)
			}
		}
	}
}
