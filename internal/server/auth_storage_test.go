package server

import (
	"encoding/json"
	"testing"
)

func requireStorageFailure(t *testing.T, r response) {
	t.Helper()
	var body map[string]any
	if r.Status != 500 || json.Unmarshal(r.Body, &body) != nil || len(body) != 2 ||
		body["code"] != "internal_error" || body["message"] != "Something went wrong on the server. Please try again." ||
		len(r.Header.Values("Set-Cookie")) != 0 || r.Header.Get("X-CSRF-Token") != "" {
		t.Fatalf("expected generic storage failure without session changes, got %d %s", r.Status, r.code())
	}
}

// Renaming a table makes reads fail without losing any fixture rows.
func (s *testServer) storageSQL(query string) {
	s.t.Helper()
	if _, err := s.application.Store.Database.Exec(query); err != nil {
		s.t.Fatal(err)
	}
}

func TestAuthStorageLogout(t *testing.T) {
	s := newTestServer(t)
	c := s.claimed()
	s.storageSQL("ALTER TABLE sessions RENAME TO unavailable")
	requireStorageFailure(t, c.do("GET", "/api/v1/items", nil))
	requireStorageFailure(t, c.do("DELETE", "/api/v1/session", nil))
	s.storageSQL("ALTER TABLE unavailable RENAME TO sessions")
	for _, trigger := range []string{"BEFORE DELETE ON sessions", "BEFORE INSERT ON audit_events WHEN NEW.kind='signed_out'"} {
		s.storageSQL("CREATE TRIGGER outage " + trigger + " BEGIN SELECT RAISE(ABORT,'private fixture detail'); END")
		requireStorageFailure(t, c.do("DELETE", "/api/v1/session", nil))
		s.storageSQL("DROP TRIGGER outage")
		if c.do("GET", "/api/v1/session", nil).Status != 200 {
			t.Fatal("failed logout lost the live session")
		}
	}
	if c.do("DELETE", "/api/v1/session", nil).Status != 204 || c.do("GET", "/api/v1/session", nil).code() != "unauthenticated" {
		t.Fatal("logout retry failed")
	}
	var n int
	if err := s.application.Store.Database.QueryRow("SELECT count(*) FROM audit_events WHERE kind='signed_out'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("logout events: %d err=%v", n, err)
	}
}

func TestAuthStoragePending(t *testing.T) {
	s, _, _, _, codes := enrolledForRemoval(t)
	c := s.newClient()
	finish := func() response {
		return c.do("POST", "/api/v1/sessions/second-factor", map[string]string{"recoveryCode": codes[0]})
	}
	if finish().code() != "second_factor_expired" {
		t.Fatal("missing pending session")
	}
	if c.do("POST", "/api/v1/sessions", map[string]string{"username": testUsername, "password": testPassword}).Status != 200 {
		t.Fatal("pending login failed")
	}
	s.storageSQL("ALTER TABLE sessions RENAME TO unavailable")
	requireStorageFailure(t, finish())
	s.storageSQL("ALTER TABLE unavailable RENAME TO sessions")
	s.storageSQL("ALTER TABLE recovery_codes RENAME TO unavailable")
	requireStorageFailure(t, finish())
	s.storageSQL("ALTER TABLE unavailable RENAME TO recovery_codes")
	var pending, total, failures int
	if err := s.application.Store.Database.QueryRow("SELECT sum(awaiting_second_factor),count(*),(SELECT count(*) FROM login_failures) FROM sessions").Scan(&pending, &total, &failures); err != nil || pending != 1 || total != 2 || failures != 0 {
		t.Fatalf("pending=%d total=%d failures=%d err=%v", pending, total, failures, err)
	}
	if finish().Status != 200 {
		t.Fatal("could not retry with original pending session and unused code")
	}
}

func TestAuthStorageRecovery(t *testing.T) {
	s, c, _, _, codes := enrolledForRemoval(t)
	regenerate := func() response { return c.do("POST", "/api/v1/account/recovery-codes", nil) }
	s.storageSQL("ALTER TABLE totp_credentials RENAME TO unavailable")
	requireStorageFailure(t, regenerate())
	s.storageSQL("ALTER TABLE unavailable RENAME TO totp_credentials")
	s.storageSQL("ALTER TABLE recovery_codes RENAME TO unavailable")
	requireStorageFailure(t, c.do("GET", "/api/v1/session", nil))
	s.storageSQL("ALTER TABLE unavailable RENAME TO recovery_codes")
	var account struct {
		RecoveryCodesRemaining int
		TOTPEnabled            bool
	}
	c.do("GET", "/api/v1/session", nil).json(t, &account)
	if !account.TOTPEnabled || account.RecoveryCodesRemaining != len(codes) {
		t.Fatal("factor or count lost")
	}
	var issued struct{ RecoveryCodes []string }
	r := regenerate()
	r.json(t, &issued)
	if len(issued.RecoveryCodes) != len(codes) || issued.RecoveryCodes[0] == codes[0] || r.Header.Get("X-CSRF-Token") == "" {
		t.Fatal("missing one-time handoff")
	}
}

func TestAuthStorageChallenge(t *testing.T) {
	s := newTestServer(t)
	s.claimed()
	c := s.newClient()
	var start struct{ ChallengeID string }
	c.do("POST", "/api/v1/sessions/passkey/begin", nil).json(t, &start)
	if start.ChallengeID == "" {
		t.Fatal("no challenge")
	}
	finish := func() response {
		return c.do("POST", "/api/v1/sessions/passkey/finish", map[string]any{"challengeId": start.ChallengeID, "credential": map[string]any{}})
	}
	s.storageSQL("CREATE TRIGGER outage BEFORE DELETE ON webauthn_challenges BEGIN SELECT RAISE(ABORT,'private fixture detail'); END")
	requireStorageFailure(t, finish())
	s.storageSQL("DROP TRIGGER outage")
	var failures int
	if err := s.application.Store.Database.QueryRow("SELECT count(*) FROM login_failures WHERE subject LIKE 'client:%'").Scan(&failures); err != nil || failures != 0 {
		t.Fatal("storage failure charged as bad proof")
	}
	if finish().code() != "passkey_rejected" || finish().code() != "passkey_challenge_expired" {
		t.Fatal("expected rejection then spent challenge")
	}
}

func TestAuthStorageSessionActivity(t *testing.T) {
	s := newTestServer(t)
	c := s.claimed()
	read := func() response { return c.do("GET", "/api/v1/session", nil) }
	// A damaged timestamp must not revoke an otherwise valid session.
	s.storageSQL("UPDATE sessions SET last_seen_at='unreadable'")
	requireStorageFailure(t, read())
	s.storageSQL("UPDATE sessions SET last_seen_at=strftime('%Y-%m-%dT%H:%M:%SZ','now','-2 minutes')")
	s.storageSQL("CREATE TRIGGER outage BEFORE UPDATE OF last_seen_at ON sessions BEGIN SELECT RAISE(ABORT,'activity unavailable'); END")
	requireStorageFailure(t, read())
	s.storageSQL("DROP TRIGGER outage")
	if read().Status != 200 {
		t.Fatal("session did not recover")
	}
	s.storageSQL("UPDATE sessions SET expires_at='2000-01-01T00:00:00Z'")
	if read().code() != "unauthenticated" {
		t.Fatal("genuine expiry must still require sign-in")
	}
}
