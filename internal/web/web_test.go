package web

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/voidgrid/voidgrid-cleaner/internal/clients/plex"
	"github.com/voidgrid/voidgrid-cleaner/internal/clients/seerr"
	"github.com/voidgrid/voidgrid-cleaner/internal/doctor"
	"github.com/voidgrid/voidgrid-cleaner/internal/storage"
)

// Fake Seerr: user 1 "admin" (plexId 100, admin), user 2 "bob" (plexId 200).
// Local login: admin@x / pw -> 1. Fake plex.tv: pin 9 approves as plexID,
// set per test.
func newTestApp(t *testing.T, plexID int64) (app *httptest.Server, client *http.Client, srv *Server) {
	t.Helper()
	users := []map[string]any{
		{"id": 1, "displayName": "admin", "plexId": 100, "permissions": 2},
		{"id": 2, "displayName": "bob", "plexId": 200, "permissions": 32},
	}
	sm := http.NewServeMux()
	sm.HandleFunc("GET /api/v1/user", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"results": users})
	})
	sm.HandleFunc("GET /api/v1/user/1", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(users[0])
	})
	sm.HandleFunc("POST /api/v1/auth/local", func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		_ = json.NewDecoder(r.Body).Decode(&b)
		if b["email"] != "admin@x" || b["password"] != "pw" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"id":1}`))
	})
	seerrSrv := httptest.NewServer(sm)
	t.Cleanup(seerrSrv.Close)

	pm := http.NewServeMux()
	pm.HandleFunc("POST /api/v2/pins", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":9,"code":"cc"}`))
	})
	pm.HandleFunc("GET /api/v2/pins/9", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"authToken":"t"}`))
	})
	pm.HandleFunc("GET /api/v2/user", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": plexID, "username": "someone"})
	})
	plexSrv := httptest.NewServer(pm)
	t.Cleanup(plexSrv.Close)

	db, err := storage.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	s := &Server{
		DB:      db,
		Seerr:   &seerr.Client{BaseURL: seerrSrv.URL, APIKey: "k"},
		PlexTV:  &plex.TV{BaseURL: plexSrv.URL, AppURL: "https://app.example/auth", ClientID: "cid", Product: "p"},
		SyncNow: func() { syncCalls.Add(1) },
		Posters: &fakePosters{},
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	s.PosterCache = root
	app = httptest.NewTLSServer(s.Router())
	t.Cleanup(app.Close)
	jar, _ := cookiejar.New(nil)
	client = app.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return app, client, s
}

// fakePosters counts fetches; thumbs starting "/bad" fail.
type fakePosters struct{ calls atomic.Int32 }

func (f *fakePosters) Poster(_ context.Context, thumb string, _, _ int) ([]byte, error) {
	f.calls.Add(1)
	if strings.HasPrefix(thumb, "/bad") {
		return nil, errors.New("plex down")
	}
	return []byte("JPEG " + thumb), nil
}

// seedLibrary: Movies (1) holds 10 requested by bob (2) and 11 requested by
// nobody; TV (2) holds 20 requested by admin (1). Users come from login or
// are inserted here.
func seedLibrary(t *testing.T, s *Server) {
	t.Helper()
	ctx := context.Background()
	for _, u := range []storage.User{{SeerrID: 1, Name: "admin", IsAdmin: true}, {SeerrID: 2, Name: "bob"}} {
		if err := s.DB.UpsertUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	secs := []storage.Section{{Key: "1", Title: "Movies", Type: "movie"}, {Key: "2", Title: "TV", Type: "show"}}
	ms := []storage.Media{
		{RatingKey: "10", SectionKey: "1", Type: "movie", Title: "Bobs Movie", Thumb: "/t/10"},
		{RatingKey: "11", SectionKey: "1", Type: "movie", Title: "Unrequested", Thumb: "/bad/11"},
		{RatingKey: "20", SectionKey: "2", Type: "show", Title: "Admins Show", Thumb: "/t/20"},
	}
	if err := s.DB.ReplaceLibrary(ctx, secs, ms); err != nil {
		t.Fatal(err)
	}
	rk := func(k string) sql.NullString { return sql.NullString{String: k, Valid: true} }
	if err := s.DB.ReplaceRequests(ctx, []storage.Request{
		{SeerrRequestID: 1, SeerrUserID: 2, MediaType: "movie", RatingKey: rk("10")},
		{SeerrRequestID: 2, SeerrUserID: 1, MediaType: "tv", RatingKey: rk("20")},
	}); err != nil {
		t.Fatal(err)
	}
}

var syncCalls atomic.Int32

func body(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func postForm(t *testing.T, c *http.Client, u string, v url.Values) *http.Response {
	t.Helper()
	resp, err := c.PostForm(u, v)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func get(t *testing.T, c *http.Client, u string) *http.Response {
	t.Helper()
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestUnauthenticatedRedirectsToLogin(t *testing.T) {
	app, c, _ := newTestApp(t, 0)
	resp := get(t, c, app.URL+"/")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("got %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestLocalLoginAndLogout(t *testing.T) {
	app, c, _ := newTestApp(t, 0)
	if resp := postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"bad"}}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad password: %d", resp.StatusCode)
	}
	resp := postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login: %d %s", resp.StatusCode, body(t, resp))
	}
	if b := body(t, get(t, c, app.URL+"/")); !strings.Contains(b, "admin (admin)") {
		t.Fatalf("home page missing user: %s", b)
	}
	postForm(t, c, app.URL+"/logout", nil)
	if resp := get(t, c, app.URL+"/"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("after logout: %d", resp.StatusCode)
	}
}

func TestLocalLoginRateLimited(t *testing.T) {
	app, c, _ := newTestApp(t, 0)
	for i := 0; i < maxFails; i++ {
		postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"bad"}})
	}
	// Blocked even with the right password.
	if resp := postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}}); resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("got %d", resp.StatusCode)
	}
}

func TestPlexLogin(t *testing.T) {
	app, c, _ := newTestApp(t, 200)
	resp := get(t, c, app.URL+"/login/plex")
	loc := resp.Header.Get("Location")
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(loc, "https://app.example/auth#?") {
		t.Fatalf("start: %d %s", resp.StatusCode, loc)
	}
	frag, _ := url.ParseQuery(strings.TrimPrefix(loc, "https://app.example/auth#?"))
	if fwd := frag.Get("forwardUrl"); !strings.HasPrefix(fwd, "https://") {
		t.Fatalf("forwardUrl not https: %s", fwd)
	}
	resp = get(t, c, app.URL+"/login/plex/callback")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("callback: %d %s", resp.StatusCode, body(t, resp))
	}
	for _, ck := range resp.Cookies() {
		if ck.Name == sessionCookie && !ck.Secure {
			t.Fatal("session cookie not Secure")
		}
	}
	if b := body(t, get(t, c, app.URL+"/")); !strings.Contains(b, "bob") || strings.Contains(b, "(admin)") {
		t.Fatalf("home: %s", b)
	}
}

func TestPlexLoginUnknownUser(t *testing.T) {
	app, c, _ := newTestApp(t, 999)
	get(t, c, app.URL+"/login/plex")
	if resp := get(t, c, app.URL+"/login/plex/callback"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("got %d", resp.StatusCode)
	}
}

func TestPlexCallbackWithoutPinCookie(t *testing.T) {
	app, c, _ := newTestApp(t, 200)
	if resp := get(t, c, app.URL+"/login/plex/callback"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("got %d", resp.StatusCode)
	}
}

func TestCrossOriginPostRefused(t *testing.T) {
	app, c, _ := newTestApp(t, 0)
	req, _ := http.NewRequest(http.MethodPost, app.URL+"/login/local", strings.NewReader("email=admin%40x&password=pw"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("got %d", resp.StatusCode)
	}
}

func TestSyncPageAdminOnly(t *testing.T) {
	app, c, _ := newTestApp(t, 200) // bob, not an admin
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	if resp := get(t, c, app.URL+"/sync"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin GET /sync: %d", resp.StatusCode)
	}
	before := syncCalls.Load()
	if resp := postForm(t, c, app.URL+"/sync", nil); resp.StatusCode != http.StatusForbidden || syncCalls.Load() != before {
		t.Fatalf("non-admin POST /sync: %d", resp.StatusCode)
	}
	if b := body(t, get(t, c, app.URL+"/")); strings.Contains(b, `href="/sync"`) {
		t.Fatal("non-admin sees the sync link")
	}

	app, c, _ = newTestApp(t, 0)
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	if b := body(t, get(t, c, app.URL+"/sync")); !strings.Contains(b, "no sync has run yet") {
		t.Fatalf("admin sync page: %s", b)
	}
	before = syncCalls.Load()
	resp := postForm(t, c, app.URL+"/sync", nil)
	if resp.StatusCode != http.StatusSeeOther || syncCalls.Load() != before+1 {
		t.Fatalf("admin POST /sync: %d calls %d", resp.StatusCode, syncCalls.Load()-before)
	}
}

func TestLibraryTabsAndOwnership(t *testing.T) {
	app, c, s := newTestApp(t, 200) // bob
	seedLibrary(t, s)
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")

	// /library opens bob's first tab; TV holds nothing of his, so no tab.
	if resp := get(t, c, app.URL+"/library"); resp.Header.Get("Location") != "/library/1" {
		t.Fatalf("redirect %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	b := body(t, get(t, c, app.URL+"/library/1"))
	if !strings.Contains(b, "Bobs Movie") || strings.Contains(b, "Unrequested") || strings.Contains(b, `href="/library/2"`) ||
		strings.Contains(b, "managed by") {
		t.Fatalf("bob's library page: %s", b)
	}
	resp := get(t, c, app.URL+"/library/2")
	if b := body(t, resp); resp.StatusCode != http.StatusForbidden || !strings.Contains(b, "sorry Dave, I can&#39;t do that") ||
		!strings.Contains(b, `href="/library/1"`) || strings.Contains(b, "Admins Show") {
		t.Fatalf("bob opening a library with nothing of his: %d %s", resp.StatusCode, b)
	}

	app, c, s = newTestApp(t, 0) // admin
	seedLibrary(t, s)
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	b = body(t, get(t, c, app.URL+"/library/1"))
	if !strings.Contains(b, "Bobs Movie") || !strings.Contains(b, "Unrequested") || !strings.Contains(b, `href="/library/2"`) ||
		!strings.Contains(b, "plex only") || !strings.Contains(b, "bob") {
		t.Fatalf("admin's library page: %s", b)
	}
	if !strings.Contains(b, `popovertarget="item-10"`) || !strings.Contains(b, `id="item-10"`) {
		t.Fatalf("card not wired to its details: %s", b)
	}
	if i, j := strings.Index(b, `href="/library/1"`), strings.Index(b, `href="/library/2"`); i < 0 || j < i {
		t.Fatal("tabs not in Plex's order")
	}
}

func TestPosterIsCached(t *testing.T) {
	app, c, s := newTestApp(t, 200)
	seedLibrary(t, s)
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	fp := s.Posters.(*fakePosters)
	for range 2 {
		resp := get(t, c, app.URL+"/poster/10")
		if b := body(t, resp); resp.StatusCode != http.StatusOK || b != "JPEG /t/10" || resp.Header.Get("Content-Type") != "image/jpeg" {
			t.Fatalf("poster %d %q", resp.StatusCode, b)
		}
	}
	if n := fp.calls.Load(); n != 1 {
		t.Fatalf("plex fetched %d times, want 1 (cached)", n)
	}
	if resp := get(t, c, app.URL+"/poster/999"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown item: %d", resp.StatusCode)
	}
	if resp := get(t, c, app.URL+"/poster/11"); resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("plex failure: %d", resp.StatusCode)
	}
	// A new client on the same TLS transport: no cookie jar, so no session.
	// (app.Client() would return the shared client, jar included.)
	anon := &http.Client{
		Transport:     app.Client().Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if resp := get(t, anon, app.URL+"/poster/10"); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Fatalf("poster without a session: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestLibrariesPage(t *testing.T) {
	app, c, s := newTestApp(t, 200) // bob, not an admin
	seedLibrary(t, s)
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	if resp := get(t, c, app.URL+"/libraries"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin GET: %d", resp.StatusCode)
	}
	if resp := postForm(t, c, app.URL+"/libraries/1/ignore", nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin POST: %d", resp.StatusCode)
	}
	if secs, _ := s.DB.Sections(context.Background()); secs[0].Ignored {
		t.Fatal("non-admin ignored a library")
	}

	app, c, s = newTestApp(t, 0)
	seedLibrary(t, s)
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	if resp := postForm(t, c, app.URL+"/libraries/1/ignore", nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("ignore: %d", resp.StatusCode)
	}
	if b := body(t, get(t, c, app.URL+"/libraries")); !strings.Contains(b, "/libraries/1/unignore") || !strings.Contains(b, "/libraries/2/ignore") {
		t.Fatalf("libraries page: %s", b)
	}
	if resp := get(t, c, app.URL+"/library/1"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("ignored tab: %d", resp.StatusCode)
	}
	before := syncCalls.Load()
	if resp := postForm(t, c, app.URL+"/libraries/1/unignore", nil); resp.StatusCode != http.StatusSeeOther || syncCalls.Load() != before+1 {
		t.Fatalf("unignore: %d, syncs %d", resp.StatusCode, syncCalls.Load()-before)
	}
	if resp := postForm(t, c, app.URL+"/libraries/99/ignore", nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown library: %d", resp.StatusCode)
	}
}

// A movie's detail panel shows how many times it was watched and when last; a show's has no count.
func TestMovieDetailShowsWatchedCount(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	ctx := context.Background()
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	if err := s.DB.UpsertPlays(ctx, []storage.Play{
		{ReferenceID: 1, PlexUserID: 5, UserName: "pat", MediaType: "movie", RatingKey: "10", ShowRatingKey: "10", Watched: true, Stopped: 1700000000},
		{ReferenceID: 2, PlexUserID: 6, UserName: "sam", MediaType: "movie", RatingKey: "10", ShowRatingKey: "10", Watched: true, Stopped: 1700086400},
	}); err != nil {
		t.Fatal(err)
	}
	b := body(t, get(t, c, app.URL+"/library/1"))
	if !strings.Contains(b, "<dt>watched</dt><dd>2 times</dd>") || !strings.Contains(b, "<dt>last watched</dt><dd>2023-11-15</dd>") || !strings.Contains(b, "<dt>watched by</dt><dd>sam</dd>") ||
		!strings.Contains(b, "<dt>watched</dt><dd>never</dd>") {
		t.Fatalf("movie detail: %s", b)
	}
	if b := body(t, get(t, c, app.URL+"/library/2")); strings.Contains(b, "<dt>watched</dt>") {
		t.Fatalf("a show shows a watched count: %s", b)
	}
}

// The library filters combine with sorting, the people filters are for admins, and the form keeps what was chosen.
func TestLibraryFilterForm(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s) // movie 10 requested by bob, 11 by nobody
	ctx := context.Background()
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	if err := s.DB.UpsertPlays(ctx, []storage.Play{
		{ReferenceID: 1, PlexUserID: 5, UserName: "pat", MediaType: "movie", RatingKey: "10", ShowRatingKey: "10", Watched: true, Stopped: time.Now().Unix()},
	}); err != nil {
		t.Fatal(err)
	}
	titles := func(q string) (string, string) {
		b := body(t, get(t, c, app.URL+"/library/1?"+q))
		var got []string
		for _, name := range []string{"Bobs Movie", "Unrequested"} {
			if strings.Contains(b, `<span class="card-title">`+name+`</span>`) {
				got = append(got, name)
			}
		}
		return strings.Join(got, ", "), b
	}
	for q, want := range map[string]string{
		"":                             "Bobs Movie, Unrequested",
		"never=1":                      "Unrequested",
		"by=none":                      "Unrequested",
		"by=2":                         "Bobs Movie",
		"requester=others":             "Bobs Movie", // an account linked to nobody watched it, bob never has
		"requester=not":                "Bobs Movie",
		"requester=1":                  "", // the old checkbox: the requester watched it
		"size=1":                       "", // nothing in the seed has a size
		"never=1&by=none&sort=watched": "Unrequested",
		"never=1&by=2":                 "",
	} {
		if got, _ := titles(q); got != want {
			t.Errorf("?%s: got %q, want %q", q, got, want)
		}
	}
	// The form keeps what was chosen.
	_, b := titles("unwatched=3&unit=months&never=1&requester=not&by=2&wb=1&wbnot=1&size=2.5&sort=newest")
	for _, want := range []string{
		`<option value="months" selected>`, `name="never" value="1" checked`, `<option value="not" selected>hasn't watched it`,
		`<option value="2" selected>bob`, `<option value="1" selected>admin`, `name="wbnot" value="1" checked`,
		`name="size" min="0" step="any" value="2.5"`, `<option value="newest" selected>`, `<details class="filters" open>`,
	} {
		if !strings.Contains(b, want) {
			t.Errorf("form lacks %q", want)
		}
	}
	// The panel's own clear drops the filters and keeps the search and sort.
	if _, b := titles("q=bobs+%26+co&sort=newest&never=1"); !strings.Contains(b, `<a href="/library/1?q=bobs%20%26%20co&amp;sort=newest">clear</a>`) {
		t.Error("the filters panel lacks its clear link")
	}
	if _, b := titles("q=bobs"); strings.Contains(b, `?q=bobs&amp;sort=`) {
		t.Error("the filters panel offers clear with no filter set")
	}
	// An unknown unit means days.
	if _, b := titles("unwatched=3&unit=fortnights"); !strings.Contains(b, `<option value="days" selected>`) {
		t.Error("an unknown unit isn't days")
	}
	// Someone who isn't an admin gets no people filters, and their own view isn't narrowed by them.
	app, c, s = newTestApp(t, 200) // bob
	seedLibrary(t, s)
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	b = body(t, get(t, c, app.URL+"/library/1?by=none&wb=1"))
	if strings.Contains(b, `name="by"`) || strings.Contains(b, `name="wb"`) || !strings.Contains(b, `<span class="card-title">Bobs Movie</span>`) {
		t.Fatalf("bob's library: %s", b)
	}
}

func TestLibrarySearchForm(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	b := body(t, get(t, c, app.URL+"/library/1?q=bobs&sort=newest"))
	if !strings.Contains(b, "Bobs Movie") || strings.Contains(b, "Unrequested") || !strings.Contains(b, `value="bobs"`) ||
		!strings.Contains(b, `value="newest" selected`) || !strings.Contains(b, `matching`) {
		t.Fatalf("search page: %s", b)
	}
	if b := body(t, get(t, c, app.URL+`/library/1?q=%3Cscript%3E`)); strings.Contains(b, "<script>") {
		t.Fatal("search text not escaped")
	}
}

func TestSetStatus(t *testing.T) {
	app, c, s := newTestApp(t, 200) // bob, who requested item 10
	seedLibrary(t, s)
	ctx := context.Background()
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	if b := body(t, get(t, c, app.URL+"/library/1")); strings.Contains(b, `/library/item/10/keep"`) || !strings.Contains(b, `/library/item/10/ask/keep"`) {
		t.Fatal("non-admin should see ask buttons, not admin ones")
	}
	// Refused even on his own item, and on someone else's, by direct POST.
	for _, key := range []string{"10", "20"} {
		if resp := postForm(t, c, app.URL+"/library/item/"+key+"/keep", nil); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("non-admin POST on %s: %d", key, resp.StatusCode)
		}
	}
	admin := storage.User{IsAdmin: true}
	items, _ := s.DB.LibraryItems(ctx, admin, "1", storage.LibraryFilter{Status: storage.StatusKeep})
	if len(items) != 0 {
		t.Fatalf("non-admin changed a status: %+v", items)
	}

	app, c, s = newTestApp(t, 0)
	seedLibrary(t, s)
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	req, _ := http.NewRequest(http.MethodPost, app.URL+"/library/item/10/keep", nil)
	req.Header.Set("Referer", app.URL+"/library/1?q=bobs&sort=newest")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || loc != "/library/1?q=bobs&sort=newest#card-10" {
		t.Fatalf("set status: %d %q", resp.StatusCode, loc)
	}
	b := body(t, get(t, c, app.URL+"/library/1?status=keep"))
	if !strings.Contains(b, "Bobs Movie") || strings.Contains(b, "Unrequested") || !strings.Contains(b, `class="badge"`) {
		t.Fatalf("keep filter: %s", b)
	}
	if strings.Contains(b, "/library/item/10/ephemeral") {
		t.Fatal("a movie offers ephemeral")
	}
	if b := body(t, get(t, c, app.URL+"/library/2")); !strings.Contains(b, "/library/item/20/ephemeral") {
		t.Fatal("a show doesn't offer ephemeral")
	}
	for path, want := range map[string]int{
		"/library/item/10/ephemeral": http.StatusBadRequest, // a movie
		"/library/item/10/nonsense":  http.StatusBadRequest,
		"/library/item/999/keep":     http.StatusNotFound,
		"/library/item/20/ephemeral": http.StatusSeeOther,
		"/library/item/10/normal":    http.StatusSeeOther,
	} {
		if resp := postForm(t, c, app.URL+path, nil); resp.StatusCode != want {
			t.Fatalf("%s: %d, want %d", path, resp.StatusCode, want)
		}
	}
	items, _ = s.DB.LibraryItems(ctx, storage.User{IsAdmin: true}, "1", storage.LibraryFilter{})
	if items[0].Status != storage.StatusNormal {
		t.Fatalf("back to normal: %q", items[0].Status)
	}
}

func TestUsersPage(t *testing.T) {
	seedPlay := func(s *Server) {
		t.Helper()
		seedLibrary(t, s)
		if err := s.DB.ReplacePlays(context.Background(), []storage.Play{
			{ReferenceID: 1, PlexUserID: 500, UserName: "shared tv", RatingKey: "10", ShowRatingKey: "10", Watched: true, Stopped: 100},
		}); err != nil {
			t.Fatal(err)
		}
	}
	app, c, s := newTestApp(t, 200) // bob, not an admin
	seedPlay(s)
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	if resp := get(t, c, app.URL+"/users"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin GET /users: %d", resp.StatusCode)
	}
	form := url.Values{"seerr_user": {"2"}}
	if resp := postForm(t, c, app.URL+"/users/plex/500", form); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin POST: %d", resp.StatusCode)
	}

	app, c, s = newTestApp(t, 0)
	seedPlay(s)
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	if b := body(t, get(t, c, app.URL+"/users")); !strings.Contains(b, "shared tv") || strings.Contains(b, `value="2" selected`) {
		t.Fatalf("users page: %s", b)
	}
	if resp := postForm(t, c, app.URL+"/users/plex/500", form); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("link: %d", resp.StatusCode)
	}
	if b := body(t, get(t, c, app.URL+"/users")); !strings.Contains(b, `value="2" selected`) {
		t.Fatalf("link not shown: %s", b)
	}
	if b := body(t, get(t, c, app.URL+"/library/1?requester=1")); !strings.Contains(b, "Bobs Movie") {
		t.Fatalf("requester watched: %s", b)
	}
	for path, want := range map[string]int{"/users/plex/999": http.StatusNotFound, "/users/plex/x": http.StatusNotFound} {
		if resp := postForm(t, c, app.URL+path, form); resp.StatusCode != want {
			t.Fatalf("POST %s: %d", path, resp.StatusCode)
		}
	}
	if resp := postForm(t, c, app.URL+"/users/plex/500", url.Values{"seerr_user": {"x"}}); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad user: %d", resp.StatusCode)
	}
	if resp := postForm(t, c, app.URL+"/users/plex/500", url.Values{"seerr_user": {""}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("unlink: %d", resp.StatusCode)
	}
	if b := body(t, get(t, c, app.URL+"/library/1?requester=1")); strings.Contains(b, "Bobs Movie") {
		t.Fatalf("still counted after unlink: %s", b)
	}
}

func TestDeletionScreens(t *testing.T) {
	app, c, s := newTestApp(t, 200) // bob, who requested item 10 but not 20
	seedLibrary(t, s)
	ctx := context.Background()
	s.DryRun = true
	if ok, err := s.DB.ScheduleDeletion(ctx, "10", 1, true, storage.KindManual); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.DB.ScheduleDeletion(ctx, "20", 1, true, storage.KindManual); err != nil || !ok {
		t.Fatal(ok, err)
	}
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	b := body(t, get(t, c, app.URL+"/"))
	if !strings.Contains(b, "Bobs Movie") || strings.Contains(b, "Admins Show") || strings.Contains(b, "/cancel") {
		t.Fatalf("non-admin status: %s", b)
	}
	if !strings.Contains(b, "dry run: nothing") {
		t.Fatal("no dry-run notice")
	}
	admin := storage.User{IsAdmin: true}
	for _, path := range []string{"/library/item/11/delete", "/library/item/10/cancel", "/library/item/10/postpone"} {
		if resp := postForm(t, c, app.URL+path, nil); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("non-admin POST %s: %d", path, resp.StatusCode)
		}
	}
	if ds, _ := s.DB.ActiveDeletions(ctx, admin); len(ds) != 2 {
		t.Fatalf("non-admin changed deletions: %+v", ds)
	}

	app, c, s = newTestApp(t, 0)
	seedLibrary(t, s)
	s.DryRun = true
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	if b := body(t, get(t, c, app.URL+"/")); !strings.Contains(b, "nothing scheduled") {
		t.Fatalf("empty status: %s", b)
	}
	if resp := postForm(t, c, app.URL+"/library/item/10/delete", nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if resp := postForm(t, c, app.URL+"/library/item/10/delete", nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("second delete: %d", resp.StatusCode)
	}
	if resp := postForm(t, c, app.URL+"/library/item/99/delete", nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown delete: %d", resp.StatusCode)
	}
	ds, _ := s.DB.ActiveDeletions(ctx, admin)
	if len(ds) != 1 || !ds[0].DryRun {
		t.Fatalf("scheduled: %+v", ds)
	}
	cancel := "/library/item/10/cancel"
	if b := body(t, get(t, c, app.URL+"/")); !strings.Contains(b, cancel) || !strings.Contains(b, "waiting for notification") {
		t.Fatalf("status: %s", b)
	}
	if b := body(t, get(t, c, app.URL+"/library/1")); !strings.Contains(b, cancel) || !strings.Contains(b, "/library/item/11/delete") {
		t.Fatalf("library: %s", b)
	}
	// One click on the status screen keeps it and comes back there.
	req, _ := http.NewRequest(http.MethodPost, app.URL+"/library/item/10/keep", nil)
	req.Header.Set("Referer", app.URL+"/")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || loc != "/" {
		t.Fatalf("keep: %d %q", resp.StatusCode, loc)
	}
	if ds, _ := s.DB.ActiveDeletions(ctx, admin); len(ds) != 0 {
		t.Fatalf("keep didn't stop it: %+v", ds)
	}
	if b := body(t, get(t, c, app.URL+"/library/1")); strings.Contains(b, "/library/item/10/delete") {
		t.Fatal("keep item offers delete")
	}
}

func TestDiscordInteractions(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	ctx := context.Background()
	anon := &http.Client{Transport: c.Transport}
	send := func(key ed25519.PrivateKey, payload string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, app.URL+"/discord/interactions", strings.NewReader(payload))
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set("X-Signature-Timestamp", ts)
		req.Header.Set("X-Signature-Ed25519", hex.EncodeToString(ed25519.Sign(key, []byte(ts+payload))))
		resp, err := anon.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, body(t, resp)
	}
	pub, priv, _ := ed25519.GenerateKey(nil)
	_, other, _ := ed25519.GenerateKey(nil)
	if code, _ := send(priv, `{"type":1}`); code != http.StatusNotFound {
		t.Fatalf("route without a key: %d", code)
	}
	s.DiscordKey, s.DiscordChannel = pub, "55"

	if code, b := send(priv, `{"type":1}`); code != http.StatusOK || !strings.Contains(b, `"type":1`) {
		t.Fatalf("ping: %d %s", code, b)
	}
	if ok, err := s.DB.ScheduleDeletion(ctx, "10", 1, true, storage.KindManual); err != nil || !ok {
		t.Fatal(ok, err)
	}
	admin := storage.User{IsAdmin: true}
	ds, _ := s.DB.ActiveDeletions(ctx, admin)
	press := func(channel, customID string) string {
		return fmt.Sprintf(`{"type":3,"channel_id":%q,"data":{"custom_id":%q},"member":{"user":{"id":"900","username":"u","global_name":"Display"}}}`, channel, customID)
	}
	keep := "keep:" + strconv.FormatInt(ds[0].ID, 10)

	// A forged signature changes nothing, and neither does a real one
	// from the wrong channel or for anything but Keep.
	if code, _ := send(other, press("55", keep)); code != http.StatusUnauthorized {
		t.Fatalf("forged: %d", code)
	}
	req, _ := http.NewRequest(http.MethodPost, app.URL+"/discord/interactions", strings.NewReader(press("55", keep)))
	resp, err := anon.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unsigned: %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
	for _, b := range []string{press("66", keep), press("55", "delete:1"), `{"type":2,"channel_id":"55","data":{"custom_id":"` + keep + `"}}`} {
		if code, out := send(priv, b); code != http.StatusOK || !strings.Contains(out, `"flags":64`) {
			t.Fatalf("%s: %d %s", b, code, out)
		}
	}
	if ds, _ := s.DB.ActiveDeletions(ctx, admin); len(ds) != 1 {
		t.Fatalf("refused presses changed something: %+v", ds)
	}

	code, out := send(priv, press("55", keep))
	if code != http.StatusOK || !strings.Contains(out, `"type":7`) || !strings.Contains(out, "Bobs Movie") || !strings.Contains(out, "kept by Display") {
		t.Fatalf("keep: %d %s", code, out)
	}
	if ds, _ := s.DB.ActiveDeletions(ctx, admin); len(ds) != 0 {
		t.Fatalf("still scheduled: %+v", ds)
	}
	if code, out := send(priv, press("55", keep)); code != http.StatusOK || !strings.Contains(out, "Too late") {
		t.Fatalf("second press: %d %s", code, out)
	}

	// The unlinked presser shows up for admins, and can be linked.
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	b := body(t, get(t, c, app.URL+"/users"))
	if !strings.Contains(b, "users (1)") || !strings.Contains(b, "Display") {
		t.Fatalf("users page: %s", b)
	}
	if b := body(t, get(t, c, app.URL+"/library/1")); !strings.Contains(b, "by Display, on discord") {
		t.Fatalf("library: %s", b)
	}
	if resp := postForm(t, c, app.URL+"/users/discord/900", url.Values{"seerr_user": {"2"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("link: %d", resp.StatusCode)
	}
	if resp := postForm(t, c, app.URL+"/users/discord/999", url.Values{"seerr_user": {"2"}}); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown discord user: %d", resp.StatusCode)
	}
	b = body(t, get(t, c, app.URL+"/users"))
	if strings.Contains(b, "users (1)") || !strings.Contains(b, `value="2" selected`) {
		t.Fatalf("after link: %s", b)
	}
	if b := body(t, get(t, c, app.URL+"/library/1")); !strings.Contains(b, "by bob, on discord") {
		t.Fatalf("library after link: %s", b)
	}
}

func TestDiscordUserLinkAdminOnly(t *testing.T) {
	app, c, s := newTestApp(t, 200) // bob, not an admin
	seedLibrary(t, s)
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	if resp := postForm(t, c, app.URL+"/users/discord/900", url.Values{"seerr_user": {"2"}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin link: %d", resp.StatusCode)
	}
}

func TestLibraryPaging(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	ctx := context.Background()
	secs := []storage.Section{{Key: "1", Title: "Movies", Type: "movie"}}
	var ms []storage.Media
	for i := range 40 {
		ms = append(ms, storage.Media{RatingKey: strconv.Itoa(100 + i), SectionKey: "1", Type: "movie", Title: fmt.Sprintf("Film %02d", i)})
	}
	if err := s.DB.ReplaceLibrary(ctx, secs, ms); err != nil {
		t.Fatal(err)
	}
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	cards := func(b string) int { return strings.Count(b, `<li id="card-`) }

	b := body(t, get(t, c, app.URL+"/library/1?sort=newest"))
	if cards(b) != 32 || !strings.Contains(b, ">40 movies") || !strings.Contains(b, `offset=32`) || !strings.Contains(b, `sort=newest`) {
		t.Fatalf("first page: %d cards: %s", cards(b), b)
	}
	if b := body(t, get(t, c, app.URL+"/library/1?offset=32")); cards(b) != 8 || strings.Contains(b, `id="more"`) {
		t.Fatalf("last page: %d cards", cards(b))
	}
	if b := body(t, get(t, c, app.URL+"/library/1?limit=40")); cards(b) != 40 || strings.Contains(b, `id="more"`) {
		t.Fatalf("refresh of everything loaded: %d cards", cards(b))
	}
	if b := body(t, get(t, c, app.URL+"/library/1?limit=-1&offset=x")); cards(b) != 32 {
		t.Fatalf("bad values: %d cards", cards(b))
	}
}

func TestChangesVersion(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	anon := &http.Client{Transport: c.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if resp := get(t, anon, app.URL+"/changes"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("signed out: %d", resp.StatusCode)
	}
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	version := func() int64 {
		t.Helper()
		var v struct {
			Version int64 `json:"version"`
		}
		if err := json.Unmarshal([]byte(body(t, get(t, c, app.URL+"/changes"))), &v); err != nil {
			t.Fatal(err)
		}
		return v.Version
	}
	ctx := context.Background()
	steps := []struct {
		name string
		fn   func() error
	}{
		{"status", func() error { return s.DB.SetItemStatus(ctx, "10", storage.StatusKeep, 1) }},
		{"normal", func() error { return s.DB.SetItemStatus(ctx, "10", storage.StatusNormal, 1) }},
		{"schedule", func() error { _, err := s.DB.ScheduleDeletion(ctx, "11", 1, true, storage.KindManual); return err }},
		{"keep", func() error {
			ds, _ := s.DB.ActiveDeletions(ctx, storage.User{IsAdmin: true})
			_, _, err := s.DB.KeepFromDiscord(ctx, ds[0].ID, "900", "x")
			return err
		}},
		{"link", func() error { _, err := s.DB.SetDiscordUser(ctx, "900", 2); return err }},
	}
	for _, st := range steps {
		before := version()
		if err := st.fn(); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if version() <= before {
			t.Fatalf("%s didn't bump the version", st.name)
		}
	}
}

func TestWarmPosters(t *testing.T) {
	_, _, s := newTestApp(t, 0)
	seedLibrary(t, s) // two good thumbs and one Plex can't serve
	ctx := context.Background()
	fp := s.Posters.(*fakePosters)
	if n := s.WarmPosters(ctx); n != 2 {
		t.Fatalf("fetched %d", n)
	}
	before := fp.calls.Load()
	if n := s.WarmPosters(ctx); n != 0 {
		t.Fatalf("fetched %d cached posters", n)
	}
	if got := fp.calls.Load() - before; got != 1 { // only the broken one is tried again
		t.Fatalf("%d calls, want 1", got)
	}

	// Plex down: give up rather than wait out every poster.
	var ms []storage.Media
	for i := range 20 {
		ms = append(ms, storage.Media{RatingKey: strconv.Itoa(100 + i), SectionKey: "1", Type: "movie", Title: "x", Thumb: "/bad/" + strconv.Itoa(i)})
	}
	if err := s.DB.ReplaceLibrary(ctx, []storage.Section{{Key: "1", Title: "Movies", Type: "movie"}}, ms); err != nil {
		t.Fatal(err)
	}
	before = fp.calls.Load()
	if n := s.WarmPosters(ctx); n != 0 {
		t.Fatalf("fetched %d", n)
	}
	if got := fp.calls.Load() - before; got != warmFailures {
		t.Fatalf("%d calls, want %d", got, warmFailures)
	}
}

func TestSettingsPage(t *testing.T) {
	app, c, s := newTestApp(t, 200) // bob, not an admin
	seedLibrary(t, s)
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	form := url.Values{"window_start": {"03:00"}, "window_end": {"05:00"}}
	if resp := get(t, c, app.URL+"/settings"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin GET: %d", resp.StatusCode)
	}
	if resp := postForm(t, c, app.URL+"/settings", form); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin POST: %d", resp.StatusCode)
	}
	if b := body(t, get(t, c, app.URL+"/")); strings.Contains(b, `href="/settings"`) {
		t.Fatal("non-admin sees the settings link")
	}

	app, c, s = newTestApp(t, 0)
	seedLibrary(t, s)
	ctx := context.Background()
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	if b := body(t, get(t, c, app.URL+"/settings")); !strings.Contains(b, `value="03:00"`) || !strings.Contains(b, `value="05:00"`) || !strings.Contains(b, `value="90"`) {
		t.Fatalf("defaults aren't filled in: %s", b)
	}
	if resp := postForm(t, c, app.URL+"/settings", form); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	if b := body(t, get(t, c, app.URL+"/settings?saved=1")); !strings.Contains(b, `value="03:00"`) || !strings.Contains(b, "saved.") {
		t.Fatalf("settings: %s", b)
	}
	resp := postForm(t, c, app.URL+"/settings", url.Values{"window_start": {"03:00"}})
	if b := body(t, resp); resp.StatusCode != http.StatusOK || !strings.Contains(b, "set both times") {
		t.Fatalf("half a window: %d %s", resp.StatusCode, b)
	}
	if w, _ := s.DB.DeleteWindow(ctx); w.End != "05:00" {
		t.Fatalf("a bad save changed it: %+v", w)
	}
	if resp := postForm(t, c, app.URL+"/settings", url.Values{}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("clear: %d", resp.StatusCode)
	}
	if w, _ := s.DB.DeleteWindow(ctx); w != (storage.DeleteWindow{}) {
		t.Fatalf("not cleared: %+v", w)
	}
	two := func(a, b, c, d string) url.Values {
		return url.Values{"disk": {"/a", "/b"}, "space_start": {a, c}, "space_floor": {b, d}}
	}
	if resp := postForm(t, c, app.URL+"/settings", two("85", "80", "75", "70")); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("space ranges: %d", resp.StatusCode)
	}
	resp = postForm(t, c, app.URL+"/settings", two("100", "", "", ""))
	if b := body(t, resp); resp.StatusCode != http.StatusOK || !strings.Contains(b, "/a: space used must be a percent from 1 to 99") {
		t.Fatalf("bad start: %d %s", resp.StatusCode, b)
	}
	resp = postForm(t, c, app.URL+"/settings", two("", "", "70", "70"))
	if b := body(t, resp); resp.StatusCode != http.StatusOK || !strings.Contains(b, "/b: space-based deletions must clear down to below where they start") {
		t.Fatalf("floor not below start: %d %s", resp.StatusCode, b)
	}
	// Only /a differs from the defaults, so only it is stored.
	if rs, _ := s.DB.SpaceRanges(ctx); len(rs) != 1 || rs.For("/a") != (storage.SpaceRange{Start: 85, Floor: 80}) || rs.For("/b") != storage.DefaultSpace {
		t.Fatalf("ranges %+v", rs)
	}
	postForm(t, c, app.URL+"/settings", two("", "", "", ""))
	if rs, _ := s.DB.SpaceRanges(ctx); len(rs) != 0 {
		t.Fatalf("empty didn't restore the defaults: %+v", rs)
	}
}

func TestEphemeralPageAndAddMe(t *testing.T) {
	app, c, s := newTestApp(t, 200) // bob, who didn't request show 20
	seedLibrary(t, s)
	ctx := context.Background()
	if err := s.DB.SetItemStatus(ctx, "20", storage.StatusEphemeral, 1); err != nil {
		t.Fatal(err)
	}
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	if b := body(t, get(t, c, app.URL+"/ephemeral")); !strings.Contains(b, "Admins Show") || !strings.Contains(b, "/ephemeral/20/join") {
		t.Fatalf("list: %s", b)
	}
	if resp := postForm(t, c, app.URL+"/ephemeral/20/join", url.Values{}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("join: %d", resp.StatusCode)
	}
	if b := body(t, get(t, c, app.URL+"/ephemeral")); !strings.Contains(b, "admin, bob") || strings.Contains(b, "/ephemeral/20/join") {
		t.Fatalf("after join: %s", b)
	}
	if resp := postForm(t, c, app.URL+"/ephemeral/10/join", url.Values{}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("join a movie: %d", resp.StatusCode)
	}
	if shows, _ := s.DB.EphemeralShows(ctx, storage.User{}); len(shows) != 1 {
		t.Fatalf("%+v", shows)
	}

	pub, priv, _ := ed25519.GenerateKey(nil)
	s.DiscordKey, s.DiscordChannel = pub, "55"
	press := func(id string) string {
		payload := fmt.Sprintf(`{"type":3,"channel_id":"55","data":{"custom_id":"join:20"},"member":{"user":{"id":%q,"username":"u"}}}`, id)
		req, _ := http.NewRequest(http.MethodPost, app.URL+"/discord/interactions", strings.NewReader(payload))
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set("X-Signature-Timestamp", ts)
		req.Header.Set("X-Signature-Ed25519", hex.EncodeToString(ed25519.Sign(priv, []byte(ts+payload))))
		resp, err := (&http.Client{Transport: c.Transport}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return body(t, resp)
	}
	if b := press("900"); !strings.Contains(b, "isn't linked") || !strings.Contains(b, `"flags":64`) {
		t.Fatalf("unlinked: %s", b)
	}
	if ok, err := s.DB.SetDiscordUser(ctx, "900", 2); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if b := press("900"); !strings.Contains(b, "You're on **Admins Show**") {
		t.Fatalf("linked: %s", b)
	}
}

func TestStatusShowsWhyAndEpisodeActions(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	ctx := context.Background()
	if _, err := s.DB.ScheduleDeletion(ctx, "10", 1, true, storage.KindManual); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ScheduleDeletion(ctx, "11", 0, true, storage.KindSpace); err != nil {
		t.Fatal(err)
	}
	for i, key := range []string{"202", "203"} {
		if _, err := s.DB.ScheduleEpisode(ctx, storage.WatchedEpisode{ShowKey: "20", RatingKey: key, Title: "Admins Show", Season: 1, Episode: i + 2}, true); err != nil {
			t.Fatal(err)
		}
	}
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	b := body(t, get(t, c, app.URL+"/"))
	if strings.Contains(b, "/library/item/202/") || strings.Contains(b, "/library/item/203/") || strings.Count(b, "<td>ephemeral</td>") != 1 {
		t.Fatalf("episodes listed one by one: %s", b)
	}
	for _, want := range []string{"<td>manual</td>", "<td>space</td>", "Admins Show", "(2 episodes)", "/library/item/20/cancel"} {
		if !strings.Contains(b, want) {
			t.Fatalf("no %s: %s", want, b)
		}
	}
	if strings.Contains(b, "/library/item/20/keep") {
		t.Fatalf("keep offered on ephemeral episodes: %s", b)
	}
	if resp := postForm(t, c, app.URL+"/library/item/20/cancel", url.Values{}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("cancel: %d", resp.StatusCode)
	}
	if ds, _ := s.DB.ActiveDeletions(ctx, storage.User{IsAdmin: true}); len(ds) != 2 {
		t.Fatalf("%+v", ds)
	}
}

func TestDoctorAndLogPages(t *testing.T) {
	app, c, s := newTestApp(t, 200) // bob, not an admin
	seedLibrary(t, s)
	ctx := context.Background()
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	for _, p := range []string{"/doctor", "/log"} {
		if resp := get(t, c, app.URL+p); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("non-admin %s: %d", p, resp.StatusCode)
		}
	}
	if resp := postForm(t, c, app.URL+"/doctor/check", url.Values{}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin check: %d", resp.StatusCode)
	}

	app, c, s = newTestApp(t, 0)
	seedLibrary(t, s)
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	if err := s.DB.SaveFindings(ctx, doctor.KindWrongMatch, []storage.Finding{{Subject: "1", Title: "Bad Match", Detail: "why", Severity: "problem"}}); err != nil {
		t.Fatal(err)
	}
	b := body(t, get(t, c, app.URL+"/doctor"))
	if !strings.Contains(b, "wrong plex match") || !strings.Contains(b, "Bad Match") || !strings.Contains(b, "doctor (1)") {
		t.Fatalf("doctor: %s", b)
	}
	fs, _ := s.DB.Findings(ctx, "open")
	if resp := postForm(t, c, app.URL+"/doctor/"+strconv.FormatInt(fs[0].ID, 10)+"/dismiss", url.Values{}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("dismiss: %d", resp.StatusCode)
	}
	if b := body(t, get(t, c, app.URL+"/doctor")); strings.Contains(b, "Bad Match") || !strings.Contains(b, "1 dismissed") {
		t.Fatalf("after dismiss: %s", b)
	}
	if err := s.DB.SaveFindings(ctx, doctor.KindWrongMatch, []storage.Finding{{Subject: "1", Title: "Bad Match", Severity: "problem"}}); err != nil {
		t.Fatal(err)
	}
	if fs, _ := s.DB.Findings(ctx, "open"); len(fs) != 0 {
		t.Fatalf("a dismissed finding came back: %+v", fs)
	}
	if err := s.DB.SaveFindings(ctx, doctor.KindHealth, []storage.Finding{{Subject: "a", Title: "One", Severity: "note"}, {Subject: "b", Title: "Two", Severity: "note"}, {Subject: "c", Title: "Three", Severity: "note"}}); err != nil {
		t.Fatal(err)
	}
	b = body(t, get(t, c, app.URL+"/doctor"))
	if !strings.Contains(b, `formaction="/doctor/dismiss"`) || strings.Contains(b, "preview ticked fixes") {
		t.Fatalf("no section buttons: %s", b)
	}
	fs, _ = s.DB.Findings(ctx, "open")
	ticked := url.Values{}
	for _, f := range fs {
		if f.Title != "Three" {
			ticked.Add("id", strconv.FormatInt(f.ID, 10))
		}
	}
	if resp := postForm(t, c, app.URL+"/doctor/dismiss", ticked); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("dismiss ticked: %d", resp.StatusCode)
	}
	if fs, _ := s.DB.Findings(ctx, "open"); len(fs) != 1 || fs[0].Title != "Three" {
		t.Fatalf("dismiss ticked: %+v", fs)
	}

	if resp := postForm(t, c, app.URL+"/library/item/10/keep", url.Values{}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("keep: %d", resp.StatusCode)
	}
	b = body(t, get(t, c, app.URL+"/log"))
	if !strings.Contains(b, "set status") || !strings.Contains(b, "Bobs Movie") {
		t.Fatalf("log: %s", b)
	}
	if b := body(t, get(t, c, app.URL+"/log?q=nothing-here")); strings.Contains(b, "Bobs Movie") {
		t.Fatalf("search: %s", b)
	}
}

func TestManagedPathsSurviveABadSave(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	ctx := context.Background()
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	if err := s.DB.SaveLibraryPaths(ctx, []storage.LibraryPath{{Path: "/m", UsedBy: "plex", Media: true}, {Path: "/music", UsedBy: "plex"}}); err != nil {
		t.Fatal(err)
	}
	if resp := postForm(t, c, app.URL+"/settings", url.Values{"managed": {"/m", "/music"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	ps, _ := s.DB.LibraryPaths(ctx)
	if !ps[0].Managed || ps[1].Managed {
		t.Fatalf("music must never be managed: %+v", ps)
	}
	b := body(t, postForm(t, c, app.URL+"/settings", url.Values{"log_expiry": {"0"}}))
	if !strings.Contains(b, "1 to 3650") || !strings.Contains(b, `value="/m"`) {
		t.Fatalf("error page lost the paths: %s", b)
	}
}

type fakePreviewer struct{ err error }

func (f fakePreviewer) Preview(_ context.Context, fd storage.Finding) (doctor.Preview, error) {
	return doctor.Preview{Finding: fd, Lines: []string{"will rematch"}, CanFix: true, Choices: []doctor.Choice{{Value: "plex://movie/9|Film", Label: "Film (2000)"}}}, f.err
}

func TestDoctorPreviewAndApply(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	s.Previews = fakePreviewer{}
	ctx := context.Background()
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	if err := s.DB.SaveFindings(ctx, doctor.KindWrongMatch, []storage.Finding{{Subject: "1", Title: "Bad Match", Severity: "problem"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.SaveFindings(ctx, doctor.KindNotManaged, []storage.Finding{{Subject: "2", Title: "Report Only", Severity: "note"}}); err != nil {
		t.Fatal(err)
	}
	fs, _ := s.DB.Findings(ctx, "open")
	var fixable, reportOnly string
	for _, f := range fs {
		if f.Kind == doctor.KindWrongMatch {
			fixable = strconv.FormatInt(f.ID, 10)
		} else {
			reportOnly = strconv.FormatInt(f.ID, 10)
		}
	}
	b := body(t, get(t, c, app.URL+"/doctor"))
	if !strings.Contains(b, `form="fix" name="id" value="`+fixable+`"`) || !strings.Contains(b, `form="fix" name="id" value="`+reportOnly+`"`) {
		t.Fatalf("checkboxes: %s", b)
	}
	b = body(t, get(t, c, app.URL+"/doctor/preview?id="+fixable+"&id="+reportOnly))
	if !strings.Contains(b, "will rematch") || !strings.Contains(b, "Film (2000)") || strings.Contains(b, "Report Only") {
		t.Fatalf("preview: %s", b)
	}
	if js, _ := s.DB.RecentFixes(ctx, 5); len(js) != 0 {
		t.Fatal("a preview queued something")
	}
	// "leave it as it is" queues nothing.
	postForm(t, c, app.URL+"/doctor/apply", url.Values{"id": {fixable}, "choice-" + fixable: {""}})
	if js, _ := s.DB.RecentFixes(ctx, 5); len(js) != 0 {
		t.Fatal("leaving it queued a fix")
	}
	postForm(t, c, app.URL+"/doctor/apply", url.Values{"id": {fixable, reportOnly}, "choice-" + fixable: {"plex://movie/9|Film"}, "choice-" + reportOnly: {"x"}})
	js, _ := s.DB.RecentFixes(ctx, 5)
	if len(js) != 1 || js[0].Who != "admin" || js[0].Title != "Bad Match" {
		t.Fatalf("%+v", js)
	}
	// Fixes are a line at the top, like dismissed, and a page of their own.
	b = body(t, get(t, c, app.URL+"/doctor"))
	if !strings.Contains(b, "show 1 fixes") || strings.Contains(b, "<h2>fixes") {
		t.Fatalf("fixes line: %s", b)
	}
	b = body(t, get(t, c, app.URL+"/doctor?fixes=1"))
	if !strings.Contains(b, "<h2>fixes") || !strings.Contains(b, "Bad Match") || !strings.Contains(b, "show open") {
		t.Fatalf("fixes page: %s", b)
	}
}

// fakeAssigner records what the web asked the doctor to assign.
type fakeAssigner struct {
	calls []string
	err   error
}

func (f *fakeAssigner) AssignRequester(_ context.Context, fi storage.Finding, user int64) error {
	f.calls = append(f.calls, fi.Subject+" to "+strconv.FormatInt(user, 10))
	return f.err
}

func TestAssignRequester(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	ctx := context.Background()
	fa := &fakeAssigner{}
	s.Assigner = fa
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	if err := s.DB.SaveFindings(ctx, doctor.KindNoRequester, []storage.Finding{
		{Subject: "30", Title: "Show Thirty", Severity: "note"}, {Subject: "31", Title: "Movie", Severity: "note"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.SaveFindings(ctx, doctor.KindHealth, []storage.Finding{{Subject: "h", Title: "Health", Severity: "note"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.SaveFindings(ctx, doctor.KindStaleRequest, []storage.Finding{{Subject: "9", Title: "Stale", Severity: "note"}}); err != nil {
		t.Fatal(err)
	}
	fs, _ := s.DB.Findings(ctx, "open")
	ids := map[string]string{}
	for _, f := range fs {
		ids[f.Title] = strconv.FormatInt(f.ID, 10)
	}
	b := body(t, get(t, c, app.URL+"/doctor"))
	if !strings.Contains(b, "/doctor/"+ids["Show Thirty"]+"/assign") || !strings.Contains(b, `<option value="2">bob</option>`) ||
		strings.Contains(b, "tick Show Thirty") || !strings.Contains(b, "tick Stale") {
		t.Fatalf("doctor page: %s", b)
	}
	// A fix button on each row that can be fixed, none where assign is the action.
	if !strings.Contains(b, `aria-label="fix Stale"`) || strings.Contains(b, `aria-label="fix Show Thirty"`) || strings.Contains(b, `aria-label="fix Health"`) {
		t.Fatalf("fix buttons: %s", b)
	}
	assign := func(finding, user string) int {
		return postForm(t, c, app.URL+"/doctor/"+finding+"/assign", url.Values{"user": {user}}).StatusCode
	}
	for name, got := range map[string]int{
		"not a user":      assign(ids["Show Thirty"], "99"),
		"no user":         assign(ids["Show Thirty"], ""),
		"another kind":    assign(ids["Health"], "2"),
		"unknown finding": assign("9999", "2"),
	} {
		if got < 400 {
			t.Fatalf("%s: %d", name, got)
		}
	}
	if len(fa.calls) != 0 {
		t.Fatalf("a refused assign reached the doctor: %v", fa.calls)
	}
	if got := assign(ids["Show Thirty"], "2"); got != http.StatusSeeOther || fmt.Sprint(fa.calls) != "[30 to 2]" {
		t.Fatalf("assign: %d %v", got, fa.calls)
	}
	fa.err = fmt.Errorf("%w: Sonarr doesn't have this show", doctor.ErrNotAssignable)
	if got := assign(ids["Movie"], "2"); got != http.StatusUnprocessableEntity {
		t.Fatalf("refused by the doctor: %d", got)
	}
	fa.err = errors.New("seerr down")
	if got := assign(ids["Movie"], "2"); got != http.StatusBadGateway {
		t.Fatalf("failed: %d", got)
	}

	app, c, s = newTestApp(t, 200) // bob, not an admin
	seedLibrary(t, s)
	s.Assigner = fa
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	if resp := postForm(t, c, app.URL+"/doctor/1/assign", url.Values{"user": {"2"}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin assign: %d", resp.StatusCode)
	}
}

func TestDoctorFixesAdminOnly(t *testing.T) {
	app, c, s := newTestApp(t, 200) // bob, not an admin
	seedLibrary(t, s)
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	if resp := get(t, c, app.URL+"/doctor/preview?id=1"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("preview: %d", resp.StatusCode)
	}
	if resp := postForm(t, c, app.URL+"/doctor/apply", url.Values{"id": {"1"}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("apply: %d", resp.StatusCode)
	}
}

func TestStatusShowsEphemeralWaits(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	ctx := context.Background()
	// Sign in first: signing in records the user as Seerr has them, without the Plex ID set below.
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	if err := s.DB.UpsertUser(ctx, storage.User{SeerrID: 1, Name: "admin", IsAdmin: true, PlexID: sql.NullInt64{Int64: 5, Valid: true}}); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.SetItemStatus(ctx, "20", storage.StatusEphemeral, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.AddWatcher(ctx, "20", 2); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.ReplacePlexViews(ctx, []storage.Play{{ReferenceID: -1, PlexUserID: 5, MediaType: "episode", RatingKey: "21", ShowRatingKey: "20", Season: 1, Episode: 1, Watched: true, Stopped: time.Now().Unix()}}); err != nil {
		t.Fatal(err)
	}
	b := body(t, get(t, c, app.URL+"/"))
	if !strings.Contains(b, "ephemeral shows waiting on someone") || !strings.Contains(b, "<td>Admins Show</td><td>1</td><td>bob</td>") {
		t.Fatalf("%s", b)
	}
}

type fakeDownloads struct{}

func (fakeDownloads) Downloads(context.Context) ([]doctor.QueueRow, error) {
	return []doctor.QueueRow{{App: "sonarr", Item: "Show (2 episodes)", Release: "Show.S01.1080p", State: "importBlocked", Reason: "Not an upgrade", FindingID: 5}}, nil
}

func TestDownloadsPage(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	s.Downloads = fakeDownloads{}
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	b := body(t, get(t, c, app.URL+"/downloads"))
	if !strings.Contains(b, "Show (2 episodes)") || !strings.Contains(b, "Not an upgrade") || !strings.Contains(b, `href="/doctor/preview?id=5"`) {
		t.Fatalf("%s", b)
	}
}

func TestDownloadButtonsAreForLinkedAdminsInTheAdminChannel(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	ctx := context.Background()
	pub, priv, _ := ed25519.GenerateKey(nil)
	s.DiscordKey, s.DiscordChannel, s.DiscordAdminChannel = pub, "55", "66"
	if err := s.DB.SaveFindings(ctx, doctor.KindStuck, []storage.Finding{{Subject: "sonarr:SAB1", Title: "Show", Severity: "problem"}}); err != nil {
		t.Fatal(err)
	}
	fs, _ := s.DB.Findings(ctx, "open")
	custom := fmt.Sprintf("dl:%d:blocklist-search", fs[0].ID)
	press := func(channel, user string) string {
		payload := fmt.Sprintf(`{"type":3,"channel_id":%q,"data":{"custom_id":%q},"message":{"content":"Stuck"},"member":{"user":{"id":%q,"username":"u"}}}`, channel, custom, user)
		req, _ := http.NewRequest(http.MethodPost, app.URL+"/discord/interactions", strings.NewReader(payload))
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set("X-Signature-Timestamp", ts)
		req.Header.Set("X-Signature-Ed25519", hex.EncodeToString(ed25519.Sign(priv, []byte(ts+payload))))
		resp, err := (&http.Client{Transport: c.Transport}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return body(t, resp)
	}
	queued := func() int {
		js, _ := s.DB.RecentFixes(ctx, 5)
		return len(js)
	}
	if b := press("55", "900"); !strings.Contains(b, "can't be done here") || queued() != 0 {
		t.Fatalf("main channel: %s", b)
	}
	if b := press("66", "900"); !strings.Contains(b, "Only an admin") || queued() != 0 {
		t.Fatalf("unlinked: %s", b)
	}
	if ok, err := s.DB.SetDiscordUser(ctx, "900", 2); err != nil || !ok { // bob, not an admin
		t.Fatal(ok, err)
	}
	if b := press("66", "900"); !strings.Contains(b, "Only an admin") || queued() != 0 {
		t.Fatalf("non-admin: %s", b)
	}
	if ok, err := s.DB.SetDiscordUser(ctx, "900", 1); err != nil || !ok {
		t.Fatal(ok, err)
	}
	b := press("66", "900")
	if !strings.Contains(b, `"type":7`) || !strings.Contains(b, "admin chose Blocklist and search") || queued() != 1 {
		t.Fatalf("admin: %s", b)
	}
	js, _ := s.DB.RecentFixes(ctx, 1)
	if js[0].Choice != "blocklist-search" || js[0].Who != "admin" {
		t.Fatalf("%+v", js[0])
	}
}

func TestLeaveEphemeral(t *testing.T) {
	app, c, s := newTestApp(t, 200) // bob, who didn't request show 20
	seedLibrary(t, s)
	ctx := context.Background()
	if err := s.DB.SetItemStatus(ctx, "20", storage.StatusEphemeral, 1); err != nil {
		t.Fatal(err)
	}
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	postForm(t, c, app.URL+"/ephemeral/20/join", url.Values{})
	if b := body(t, get(t, c, app.URL+"/ephemeral")); !strings.Contains(b, "/ephemeral/20/leave") {
		t.Fatalf("no leave button: %s", b)
	}
	postForm(t, c, app.URL+"/ephemeral/20/leave", url.Values{})
	b := body(t, get(t, c, app.URL+"/ephemeral"))
	if !strings.Contains(b, "/ephemeral/20/join") || strings.Contains(b, "admin, bob") {
		t.Fatalf("still on it: %s", b)
	}
	if es, _ := s.DB.AuditLog(ctx, "leave", 5, 0); len(es) != 1 {
		t.Fatalf("%+v", es)
	}
}

func TestRequesterCantLeave(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	ctx := context.Background()
	if err := s.DB.SetItemStatus(ctx, "20", storage.StatusEphemeral, 1); err != nil {
		t.Fatal(err)
	}
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}}) // admin requested 20
	postForm(t, c, app.URL+"/ephemeral/20/leave", url.Values{})
	b := body(t, get(t, c, app.URL+"/ephemeral"))
	if !strings.Contains(b, "you requested it") || strings.Contains(b, "/ephemeral/20/leave") {
		t.Fatalf("%s", b)
	}
	if shows, _ := s.DB.EphemeralShows(ctx, storage.User{SeerrID: 1}); shows[0].Watchers != "admin" {
		t.Fatalf("%+v", shows)
	}
}

func TestAskFlow(t *testing.T) {
	app, c, s := newTestApp(t, 200) // bob, who requested item 10 and not 20
	seedLibrary(t, s)
	ctx := context.Background()
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	if resp := postForm(t, c, app.URL+"/library/item/20/ask/keep", url.Values{}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("asked about someone else's item: %d", resp.StatusCode)
	}
	if resp := postForm(t, c, app.URL+"/library/item/10/ask/space_based", url.Values{}); resp.StatusCode != http.StatusConflict {
		t.Fatalf("space-based is admin only: %d", resp.StatusCode)
	}
	if resp := postForm(t, c, app.URL+"/library/item/10/ask/ephemeral", url.Values{}); resp.StatusCode != http.StatusConflict {
		t.Fatalf("a movie can't be ephemeral: %d", resp.StatusCode)
	}
	postForm(t, c, app.URL+"/library/item/10/ask/delete", url.Values{})
	postForm(t, c, app.URL+"/library/item/10/ask/keep", url.Values{}) // asking again replaces it
	reqs, _ := s.DB.PendingRequests(ctx)
	if len(reqs) != 1 || reqs[0].Kind != "keep" || reqs[0].Who != "bob" {
		t.Fatalf("%+v", reqs)
	}
	if st, _, _ := s.DB.ItemState(ctx, "10"); st != storage.StatusNormal {
		t.Fatal("applied without approval:", st)
	}
	if b := body(t, get(t, c, app.URL+"/library/1")); !strings.Contains(b, "keep requested") {
		t.Fatalf("card doesn't show the ask: %s", b)
	}
	if resp := get(t, c, app.URL+"/admin"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin admin page: %d", resp.StatusCode)
	}
}

func TestRequesterMakesShowEphemeralDirectly(t *testing.T) {
	app, c, s := newTestApp(t, 200) // bob
	seedLibrary(t, s)
	ctx := context.Background()
	if err := s.DB.ReplaceRequests(ctx, []storage.Request{
		{SeerrRequestID: 1, SeerrUserID: 2, MediaType: "movie", RatingKey: sql.NullString{String: "10", Valid: true}},
		{SeerrRequestID: 9, SeerrUserID: 2, MediaType: "tv", RatingKey: sql.NullString{String: "20", Valid: true}},
	}); err != nil {
		t.Fatal(err)
	}
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	if resp := postForm(t, c, app.URL+"/library/item/20/ask/ephemeral", url.Values{}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("%d", resp.StatusCode)
	}
	if st, _, _ := s.DB.ItemState(ctx, "20"); st != storage.StatusEphemeral {
		t.Fatal(st)
	}
	if err := s.DB.SetItemStatus(ctx, "20", storage.StatusKeep, 1); err != nil {
		t.Fatal(err)
	}
	if resp := postForm(t, c, app.URL+"/library/item/20/ask/ephemeral", url.Values{}); resp.StatusCode != http.StatusConflict {
		t.Fatalf("overrode an admin's keep: %d", resp.StatusCode)
	}
	if st, _, _ := s.DB.ItemState(ctx, "20"); st != storage.StatusKeep {
		t.Fatal(st)
	}
}

func TestAdminSettlesRequests(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	ctx := context.Background()
	if err := s.DB.UpsertUser(ctx, storage.User{SeerrID: 3, Name: "cat"}); err != nil {
		t.Fatal(err)
	}
	bob, cat := storage.User{SeerrID: 2, Name: "bob"}, storage.User{SeerrID: 3, Name: "cat"}
	if _, err := s.DB.Ask(ctx, bob, "10", storage.AskDelete, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Ask(ctx, cat, "10", storage.AskKeep, true); err != nil {
		t.Fatal(err)
	}
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	b := body(t, get(t, c, app.URL+"/admin"))
	if strings.Count(b, "conflict") < 2 || !strings.Contains(b, "requests (2)") {
		t.Fatalf("%s", b)
	}
	reqs, _ := s.DB.PendingRequests(ctx)
	var keepID int64
	for _, r := range reqs {
		if r.Kind == "keep" {
			keepID = r.ID
		}
	}
	if resp := postForm(t, c, app.URL+"/admin/requests/"+strconv.FormatInt(keepID, 10)+"/approve", url.Values{}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("%d", resp.StatusCode)
	}
	if st, _, _ := s.DB.ItemState(ctx, "10"); st != storage.StatusKeep {
		t.Fatal(st)
	}
	if reqs, _ := s.DB.PendingRequests(ctx); len(reqs) != 0 {
		t.Fatalf("the other ask wasn't settled: %+v", reqs)
	}
	if es, _ := s.DB.AuditLog(ctx, "approve request", 5, 0); len(es) != 1 {
		t.Fatalf("%+v", es)
	}
}

func TestApprovedDeleteOfAKeptItemStaysWaiting(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	ctx := context.Background()
	if _, err := s.DB.Ask(ctx, storage.User{SeerrID: 2, Name: "bob"}, "10", storage.AskDelete, true); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.SetItemStatus(ctx, "10", storage.StatusKeep, 1); err != nil {
		t.Fatal(err)
	}
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	reqs, _ := s.DB.PendingRequests(ctx)
	resp := postForm(t, c, app.URL+"/admin/requests/"+strconv.FormatInt(reqs[0].ID, 10)+"/approve", url.Values{})
	if b := body(t, resp); resp.StatusCode != http.StatusOK || !strings.Contains(b, "set to keep") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
	if reqs, _ := s.DB.PendingRequests(ctx); len(reqs) != 1 {
		t.Fatal("a failed approval dropped the request")
	}
}

func TestSkipApproval(t *testing.T) {
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	ctx := context.Background()
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	if resp := postForm(t, c, app.URL+"/admin/users/2/auto", url.Values{}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("%d", resp.StatusCode)
	}
	bob := storage.User{SeerrID: 2, Name: "bob", AutoApprove: true}
	if r, err := s.DB.Ask(ctx, bob, "10", storage.AskKeep, true); err != nil || r != storage.AskApplied {
		t.Fatal(r, err)
	}
	if st, _, _ := s.DB.ItemState(ctx, "10"); st != storage.StatusKeep {
		t.Fatal(st)
	}
	// Someone else is waiting on the item: an admin settles it, even for bob.
	if err := s.DB.SetItemStatus(ctx, "10", storage.StatusNormal, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Ask(ctx, storage.User{SeerrID: 1, Name: "admin"}, "10", storage.AskDelete, true); err != nil {
		t.Fatal(err)
	}
	if r, err := s.DB.Ask(ctx, bob, "10", storage.AskKeep, true); err != nil || r != storage.AskPending {
		t.Fatal(r, err)
	}
}

type fakeEpisodes []plex.Episode

func (f fakeEpisodes) Episodes(context.Context, string) ([]plex.Episode, error) { return f, nil }

func TestMarkEpisodeByHand(t *testing.T) {
	app, c, s := newTestApp(t, 100) // the admin
	seedLibrary(t, s)
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	ctx := context.Background()
	if err := s.DB.ReplaceLibrary(ctx, []storage.Section{{Key: "2", Title: "TV", Type: "show"}}, []storage.Media{
		{RatingKey: "20", SectionKey: "2", Type: "show", Title: "Show", TvdbID: sql.NullInt64{Int64: 5, Valid: true}, ArrID: sql.NullInt64{Int64: 8, Valid: true}},
		{RatingKey: "21", SectionKey: "2", Type: "show", Title: "Plex Only"},
	}); err != nil {
		t.Fatal(err)
	}
	s.Episodes = fakeEpisodes{{RatingKey: "201", Title: "Pilot", Season: 1, Number: 1}, {RatingKey: "202", Title: "Two", Season: 1, Number: 2}}

	if b := body(t, get(t, c, app.URL+"/library/item/20/episodes")); !strings.Contains(b, "Pilot") || !strings.Contains(b, "S01E02") {
		t.Fatalf("page: %s", b)
	}
	if resp := get(t, c, app.URL+"/library/item/21/episodes"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("a show outside sonarr: %d", resp.StatusCode)
	}
	if resp := postForm(t, c, app.URL+"/library/item/20/episodes/999/delete", url.Values{}); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("an episode plex doesn't list: %d", resp.StatusCode)
	}
	if resp := postForm(t, c, app.URL+"/library/item/20/episodes/202/delete", url.Values{}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("mark: %d", resp.StatusCode)
	}
	going, err := s.DB.EpisodeDeletions(ctx, "20")
	if d := going["202"]; err != nil || d.Title != "Show S01E02" || d.Kind != storage.KindManual || d.Season != 1 || d.Episode != 2 {
		t.Fatalf("%+v %v", going, err)
	}
	// Leaving ephemeral doesn't cancel it; keep on the show does.
	if err := s.DB.SetItemStatus(ctx, "20", storage.StatusEphemeral, 1); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.SetItemStatus(ctx, "20", storage.StatusNormal, 1); err != nil {
		t.Fatal(err)
	}
	if going, _ := s.DB.EpisodeDeletions(ctx, "20"); len(going) != 1 {
		t.Fatalf("leaving ephemeral cancelled a hand-marked episode: %+v", going)
	}
	if resp := postForm(t, c, app.URL+"/library/item/20/episodes/202/cancel", url.Values{}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("cancel: %d", resp.StatusCode)
	}
	if going, _ := s.DB.EpisodeDeletions(ctx, "20"); len(going) != 0 {
		t.Fatalf("not cancelled: %+v", going)
	}
	postForm(t, c, app.URL+"/library/item/20/episodes/201/delete", url.Values{})
	if err := s.DB.SetItemStatus(ctx, "20", storage.StatusKeep, 1); err != nil {
		t.Fatal(err)
	}
	if going, _ := s.DB.EpisodeDeletions(ctx, "20"); len(going) != 0 {
		t.Fatalf("keep didn't stop the episode: %+v", going)
	}
	if resp := postForm(t, c, app.URL+"/library/item/20/episodes/202/delete", url.Values{}); resp.StatusCode != http.StatusConflict {
		t.Fatalf("marked on a kept show: %d", resp.StatusCode)
	}
}

type fakeSpace []doctor.Disk

func (f fakeSpace) Space(context.Context) ([]doctor.Disk, []storage.SpaceItem, error) {
	return f, nil, nil
}

func TestSettingsListsEachDiskWithItsRange(t *testing.T) {
	app, c, s := newTestApp(t, 100) // the admin
	seedLibrary(t, s)
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	s.Space = fakeSpace{{Path: "/movies", Range: storage.DefaultSpace}, {Path: "/tv", Range: storage.SpaceRange{Start: 90, Floor: 85}}}
	b := body(t, get(t, c, app.URL+"/settings"))
	for _, want := range []string{`<legend>/movies</legend>`, `name="disk" value="/tv"`, `name="space_start" min="2" max="99" value="75"`, `name="space_floor" min="1" max="98" value="85"`} {
		if !strings.Contains(b, want) {
			t.Fatalf("missing %s in %s", want, b)
		}
	}
}

func TestPathMappingAndMountsCard(t *testing.T) {
	app, c, s := newTestApp(t, 100) // the admin
	seedLibrary(t, s)
	get(t, c, app.URL+"/login/plex")
	get(t, c, app.URL+"/login/plex/callback")
	ctx := context.Background()
	if err := s.DB.SaveLibraryPaths(ctx, []storage.LibraryPath{{Path: "/data/media", UsedBy: "radarr", Media: true}, {Path: "/data/tv", UsedBy: "sonarr", Media: true}}); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.SaveFindings(ctx, doctor.KindPathNotMounted, []storage.Finding{{Subject: "/data/tv", Title: "/data/tv", Severity: "problem", Detail: "sonarr uses this path"}}); err != nil {
		t.Fatal(err)
	}
	if b := body(t, get(t, c, app.URL+"/settings")); !strings.Contains(b, "aren&#39;t mounted here") && !strings.Contains(b, "aren't mounted here") || !strings.Contains(b, "sonarr uses this path") {
		t.Fatalf("no mounts warning: %s", b)
	}
	form := url.Values{"path": {"/data/media", "/data/tv"}, "local": {"/media/", "/data/tv"}}
	if resp := postForm(t, c, app.URL+"/settings", form); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	ps, _ := s.DB.LibraryPaths(ctx)
	if ps[0].Local != "/media" || ps[1].Local != "" {
		t.Fatalf("want /media mapped and the same path left unmapped: %+v", ps)
	}
	resp := postForm(t, c, app.URL+"/settings", url.Values{"path": {"/data/media", "/data/tv"}, "local": {"media", ""}})
	if b := body(t, resp); resp.StatusCode != http.StatusOK || !strings.Contains(b, "/data/media: &#34;media&#34; must be a full path") || !strings.Contains(b, `value="media"`) {
		t.Fatalf("bad mapping: %d %s", resp.StatusCode, b)
	}
	if ps, _ := s.DB.LibraryPaths(ctx); ps[0].Local != "/media" {
		t.Fatalf("a bad save changed it: %+v", ps)
	}
}
