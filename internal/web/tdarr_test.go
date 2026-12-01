package web

import (
	"net/url"
	"strings"
	"testing"

	"github.com/voidgrid/voidgrid-cleaner/internal/doctor"
)

type fakeTdarrStatus doctor.TdarrStatus

func (f *fakeTdarrStatus) TdarrStatus() doctor.TdarrStatus { return doctor.TdarrStatus(*f) }

func TestDoctorTdarrLine(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	st := &fakeTdarrStatus{}
	s.Tdarr = st
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	for _, want := range []struct {
		status fakeTdarrStatus
		text   []string
	}{
		{fakeTdarrStatus{}, []string{"tdarr: off"}},
		{fakeTdarrStatus{Enabled: true}, []string{"not checked since the app started"}},
		{fakeTdarrStatus{Enabled: true, Checked: 1, Transcodes: 2}, []string{"failed transcodes: 2.", "failed health checks: 0."}},
		{fakeTdarrStatus{Enabled: true, Checked: 1, TranscodeError: "boom"}, []string{"transcodes couldn&#39;t be read: boom", "failed health checks: 0."}},
	} {
		*st = want.status
		b := body(t, get(t, c, app.URL+"/doctor"))
		for _, text := range want.text {
			if !strings.Contains(b, text) && !strings.Contains(b, strings.ReplaceAll(text, "&#39;", "'")) {
				t.Errorf("%+v: no %q in %s", want.status, text, b)
			}
		}
	}
}
