package server

import (
	"strconv"
	"testing"
)

func TestManagementMissingRename(t *testing.T) {
	owner := newTestServer(t).claimed()
	got := owner.doIfMatch("PATCH", "/api/v1/account/passkeys/99", map[string]string{"name": "Changed"}, strconv.Quote("0123456789ABCDEF0123456789ABCDEF"))
	if got.Status != 404 || got.code() != "not_found" {
		t.Fatalf("missing rename returned %d", got.Status)
	}
}

type managementEntry struct {
	ID               int
	Generation, Name string
	Current          bool
}

func TestManagementGenerations(t *testing.T) {
	server := newTestServer(t)
	owner := server.claimed()
	db := server.application.Store.Database
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(r response, status int) {
		t.Helper()
		if r.Status != status || status == 500 && r.code() != "internal_error" || status == 404 && r.code() != "not_found" {
			t.Fatalf("got %d %s want %d", r.Status, r.code(), status)
		}
	}
	key := func() managementEntry {
		t.Helper()
		var a struct{ Passkeys []managementEntry }
		owner.do("GET", "/api/v1/session", nil).json(t, &a)
		if len(a.Passkeys) != 1 || len(a.Passkeys[0].Generation) != 32 {
			t.Fatal("expected one versioned passkey")
		}
		return a.Passkeys[0]
	}
	addKey := func() {
		exec(`INSERT INTO passkeys(user_id,credential_id,credential_json,name,created_at) SELECT id,randomblob(32),'{}','Key','now' FROM users WHERE username=?`, testUsername)
	}
	addKey()
	first := key()
	path := "/api/v1/account/passkeys/" + strconv.Itoa(first.ID)
	match := strconv.Quote(first.Generation)
	body := map[string]string{"name": "Renamed"}
	check(owner.do("PATCH", path, body), 428)
	check(owner.do("DELETE", path, nil), 428)
	check(owner.doIfMatch("DELETE", path, nil, "*"), 404)
	exec(`CREATE TRIGGER stop_rename BEFORE UPDATE OF name ON passkeys BEGIN SELECT RAISE(ABORT,'storage failure'); END`)
	check(owner.doIfMatch("PATCH", path, body, match), 500)
	exec("DROP TRIGGER stop_rename")
	if key() != first {
		t.Fatal("failed rename changed the key")
	}
	check(owner.doIfMatch("PATCH", path, body, match), 200)
	if got := key(); got.Name != "Renamed" || got.Generation != first.Generation {
		t.Fatal("rename did not persist with original generation")
	}
	exec(`CREATE TRIGGER stop_remove BEFORE DELETE ON passkeys BEGIN SELECT RAISE(ABORT,'storage failure'); END`)
	check(owner.doIfMatch("DELETE", path, nil, match), 500)
	exec("DROP TRIGGER stop_remove")
	check(owner.doIfMatch("DELETE", path, nil, match), 200)
	check(owner.doIfMatch("PATCH", path, body, match), 404)
	check(owner.doIfMatch("DELETE", path, nil, match), 404)
	login := func() *testClient {
		t.Helper()
		c := server.newClient()
		check(c.do("POST", "/api/v1/sessions", map[string]string{"username": testUsername, "password": testPassword}), 200)
		return c
	}
	other := login() // password still works after final passkey removal
	addKey()
	replacement := key()
	if first.ID != replacement.ID || first.Generation == replacement.Generation {
		t.Fatal("expected recycled key ID with a new generation")
	}
	check(owner.doIfMatch("PATCH", path, body, match), 404)
	check(owner.doIfMatch("DELETE", path, nil, match), 404)
	if key() != replacement {
		t.Fatal("replacement key changed")
	}
	session := func() managementEntry {
		t.Helper()
		var entries []managementEntry
		owner.do("GET", "/api/v1/sessions", nil).json(t, &entries)
		for _, e := range entries {
			if !e.Current && len(e.Generation) == 32 {
				return e
			}
		}
		t.Fatal("missing other session")
		return managementEntry{}
	}
	old := session()
	url := "/api/v1/sessions/" + strconv.Itoa(old.ID)
	tag := strconv.Quote(old.Generation)
	check(owner.do("DELETE", url, nil), 428)
	exec(`CREATE TRIGGER stop_revoke BEFORE DELETE ON sessions BEGIN SELECT RAISE(ABORT,'storage failure'); END`)
	check(owner.doIfMatch("DELETE", url, nil, tag), 500)
	exec("DROP TRIGGER stop_revoke")
	check(other.do("GET", "/api/v1/session", nil), 200)
	check(owner.doIfMatch("DELETE", url, nil, tag), 204)
	check(other.do("GET", "/api/v1/session", nil), 401)
	fresh := login()
	next := session()
	if next.ID != old.ID || next.Generation == old.Generation {
		t.Fatal("expected recycled session ID with a new generation")
	}
	check(owner.doIfMatch("DELETE", url, nil, tag), 404)
	check(fresh.do("GET", "/api/v1/session", nil), 200)

	// Even an exact generation cannot authorize a different account.
	exec(`INSERT INTO users(household_id,username,display_name,password_hash,webauthn_handle,created_at,updated_at)
 SELECT household_id,'another','Other',password_hash,randomblob(32),created_at,updated_at FROM users WHERE username=?`, testUsername)
	stranger := server.newClient()
	check(stranger.do("POST", "/api/v1/sessions", map[string]string{"username": "another", "password": testPassword}), 200)
	stranger.refreshCSRF()
	check(stranger.doIfMatch("PATCH", path, body, strconv.Quote(replacement.Generation)), 404)
	check(stranger.doIfMatch("DELETE", path, nil, strconv.Quote(replacement.Generation)), 404)
	check(stranger.doIfMatch("DELETE", url, nil, strconv.Quote(next.Generation)), 404)
	if key() != replacement {
		t.Fatal("foreign key changed")
	}
	check(fresh.do("GET", "/api/v1/session", nil), 200)
}
