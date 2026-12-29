package server

import (
	"net/http"
	"testing"
	"time"

	"github.com/aiulian25/keeps/internal/config"
	"github.com/aiulian25/keeps/internal/store"
)

func TestSessionInventoryBeforeMaintenance(t *testing.T) {
	server := newTestServer(t)
	owner := server.claimed()
	db := server.application.Store.Database
	var currentID int64
	if err := db.QueryRow("SELECT id FROM sessions WHERE csrf_token=?", owner.csrf).Scan(&currentID); err != nil {
		t.Fatal(err)
	}

	// Give each browser a real cookie, then change just the relevant state.
	now := time.Now().UTC()
	clients := map[string]*testClient{}
	for _, name := range []string{"pending", "idle", "absolute"} {
		c := server.newClient()
		login := c.do(http.MethodPost, "/api/v1/sessions", map[string]string{"username": testUsername, "password": testPassword})
		if login.Status != http.StatusOK {
			t.Fatalf("%s login: %d", name, login.Status)
		}
		c.refreshCSRF()
		clients[name] = c
		last, expires := now, now.Add(time.Hour)
		switch name {
		case "idle":
			last = now.Add(-config.SessionIdleTimeout - time.Minute)
		case "absolute":
			expires = now.Add(-time.Second)
		}
		var id int64
		err := db.QueryRow(`UPDATE sessions SET awaiting_second_factor=?,last_seen_at=?,expires_at=?
 WHERE csrf_token=? RETURNING id`, name == "pending", store.FormatTime(last), store.FormatTime(expires), c.csrf).Scan(&id)
		if err != nil || id == currentID {
			t.Fatalf("preparing %s: %v", name, err)
		}
	}
	var entries []struct {
		ID      int64
		Current bool
	}
	r := owner.do(http.MethodGet, "/api/v1/sessions", nil)
	if r.Status != http.StatusOK {
		t.Fatalf("list: %d", r.Status)
	}
	r.json(t, &entries)
	if len(entries) != 1 || entries[0].ID != currentID || !entries[0].Current {
		t.Errorf("expected only current session %d, got %+v", currentID, entries)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM sessions").Scan(&count); err != nil || count != 4 {
		t.Fatalf("listing must not clean up rows: count=%d err=%v", count, err)
	}
	for name, c := range clients {
		r := c.do(http.MethodGet, "/api/v1/account", nil)
		if r.Status != http.StatusUnauthorized || r.code() != "unauthenticated" {
			t.Errorf("%s request: %d %s", name, r.Status, r.code())
		}
	}
}
