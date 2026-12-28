package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/voidgrid/voidgrid-cleaner/internal/storage"
)

// The users page offers Seerr's Discord IDs and links one only when confirmed.
func TestConfirmSeerrDiscord(t *testing.T) {
	const id = "123456789012345678"
	app, c, s := newTestApp(t, 0)
	seedLibrary(t, s)
	ctx := context.Background()
	if err := s.DB.ReplaceSeerrDiscord(ctx, []storage.SeerrDiscord{{SeerrID: 2, DiscordID: id, Name: "Bobby"}}); err != nil {
		t.Fatal(err)
	}
	postForm(t, c, app.URL+"/login/local", url.Values{"email": {"admin@x"}, "password": {"pw"}})
	action := `action="/users/discord/` + id + `/confirm"`
	if b := body(t, get(t, c, app.URL+"/users")); !strings.Contains(b, action) || !strings.Contains(b, "Bobby") {
		t.Fatalf("no suggestion: %s", b)
	}
	resp := postForm(t, c, app.URL+"/users/discord/"+id+"/confirm", url.Values{"seerr_user": {"2"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("confirm: %d", resp.StatusCode)
	}
	linked, err := s.DB.DiscordUsers(ctx)
	if err != nil || len(linked) != 1 || linked[0].SeerrID != 2 {
		t.Fatalf("linked: %+v, %v", linked, err)
	}
	if b := body(t, get(t, c, app.URL+"/users")); strings.Contains(b, action) {
		t.Fatal("still offered after confirming")
	}
}
