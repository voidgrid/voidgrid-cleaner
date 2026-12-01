package web

import (
	"net/url"
	"strings"
	"testing"
)

func TestMenuGroups(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	for path, want := range map[string][]string{
		"/labels": {`aria-label="library sections"`, `href="/labels" class="current"`},
		"/log":    {`aria-label="doctor sections"`, `href="/log" class="current"`},
		"/users":  {`aria-label="settings sections"`, `href="/users" class="current"`, "<h2>skips approval</h2>"},
		"/admin":  {"<h1>requests</h1>", `href="/admin" class="current"`},
	} {
		b := body(t, get(t, c, app.URL+path))
		for _, w := range want {
			if !strings.Contains(b, w) {
				t.Errorf("%s: no %q", path, w)
			}
		}
	}

	app, c, _ = newTestApp(t, 200) // bob, not an admin
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	if b := body(t, get(t, c, app.URL+"/library")); strings.Contains(b, "subnav") || strings.Contains(b, `href="/admin"`) {
		t.Errorf("non-admin got the admin menu: %s", b)
	}
}
