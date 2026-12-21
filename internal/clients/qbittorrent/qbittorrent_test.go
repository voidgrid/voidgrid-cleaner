package qbittorrent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSignsInAndDeletes(t *testing.T) {
	session, deleted := "one", ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/auth/login" {
			if r.PostFormValue("password") != "p" {
				_, _ = w.Write([]byte("Fails."))
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: session, Path: "/"}) //nolint:gosec // a test server over plain HTTP
			return
		}
		if c, err := r.Cookie("SID"); err != nil || c.Value != session {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.URL.Path == "/api/v2/torrents/delete" {
			deleted = r.PostFormValue("hashes") + " " + r.PostFormValue("deleteFiles")
			return
		}
		_, _ = w.Write([]byte(`[{"hash":"abc","name":"A"}]`))
	}))
	defer srv.Close()
	ctx := context.Background()
	c := &Client{BaseURL: srv.URL, Username: "u", Password: "p"}
	if got, err := c.Torrents(ctx); err != nil || len(got) != 1 || got[0].Hash != "abc" {
		t.Fatal(got, err)
	}
	session = "two" // the old session expired
	if err := c.Delete(ctx, "abc", true); err != nil || deleted != "abc true" {
		t.Fatal(deleted, err)
	}
	for _, bad := range []string{"", "all", "abc|def"} {
		if c.Delete(ctx, bad, true) == nil {
			t.Fatalf("deleted %q", bad)
		}
	}
	if _, err := (&Client{BaseURL: srv.URL, Password: "no"}).Torrents(ctx); err == nil {
		t.Fatal("a refused sign-in passed")
	}
}

func TestLimitReached(t *testing.T) {
	now := time.Unix(100000, 0)
	base := Torrent{Progress: 1, MaxRatio: -1, MaxSeeding: -1, MaxInactive: -1}
	with := func(f func(*Torrent)) Torrent { x := base; f(&x); return x }
	for name, tc := range map[string]struct {
		t    Torrent
		want bool
	}{
		"no limit":        {with(func(x *Torrent) { x.Ratio = 99 }), false},
		"ratio short":     {with(func(x *Torrent) { x.MaxRatio, x.Ratio = 2, 1.9 }), false},
		"ratio met":       {with(func(x *Torrent) { x.MaxRatio, x.Ratio = 2, 2 }), true},
		"ratio uncounted": {with(func(x *Torrent) { x.MaxRatio, x.Ratio = 2, -1 }), true},
		"time met":        {with(func(x *Torrent) { x.MaxSeeding, x.SeedingTime = 10, 600 }), true},
		"idle met":        {with(func(x *Torrent) { x.MaxInactive, x.LastActivity = 10, 99000 }), true},
		"any of two":      {with(func(x *Torrent) { x.MaxRatio, x.Ratio, x.MaxSeeding = 2, 3, 100 }), true},
		"all of two":      {with(func(x *Torrent) { x.MaxRatio, x.Ratio, x.MaxSeeding, x.LimitsMode = 2, 3, 100, "MatchAll" }), false},
		"unfinished":      {with(func(x *Torrent) { x.MaxRatio, x.Ratio, x.Progress = 1, 3, 0.5 }), false},
	} {
		if got := tc.t.LimitReached(now); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
