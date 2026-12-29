package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func requirePasswordField(t *testing.T, r response, code, field string) {
	t.Helper()
	var body struct{ Fields map[string]string }
	if r.Status != 400 || r.code() != code || json.Unmarshal(r.Body, &body) != nil || len(body.Fields) != 1 || body.Fields[field] == "" || r.Header.Get("Set-Cookie") != "" {
		t.Errorf("expected 400 %s on %s without cookie rotation, got %d %s (password=%t, newPassword=%t)", code, field, r.Status, r.code(), body.Fields["password"] != "", body.Fields["newPassword"] != "")
	}
}

func TestReplacementPasswordBoundaries(t *testing.T) {
	for _, flow := range []string{"change", "recover"} {
		for name, valid := range map[string]string{
			"ten code points":      strings.Repeat("🔑", 10),
			"1024 ASCII bytes":     strings.Repeat("x", 1024),
			"1024 multibyte bytes": strings.Repeat("🔑", 256),
		} {
			t.Run(flow+"/"+name, func(t *testing.T) {
				server, owner, _, _, codes := enrolledForRemoval(t)
				client, path := owner, "/api/v1/account/password"
				body := map[string]string{"password": testPassword, "recoveryCode": codes[0]}
				if flow == "recover" {
					code, err := server.application.Auth.IssueRecoveryCapability(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					client, path = server.newClient(), "/api/v1/recover"
					body = map[string]string{"code": code}
				}
				// Compare persisted state without printing password verifiers or proof values.
				type snapshot struct {
					hash                           string
					step, unused, grants, sessions int
				}
				state := func() snapshot {
					t.Helper()
					var s snapshot
					err := server.application.Store.Database.QueryRow(`SELECT password_hash,last_used_step,
                    (SELECT count(*) FROM recovery_codes WHERE used_at IS NULL),
                    (SELECT count(*) FROM recovery_capabilities WHERE used_at IS NULL),
                    (SELECT count(*) FROM sessions)
                    FROM users JOIN totp_credentials ON users.id=totp_credentials.user_id`).Scan(&s.hash, &s.step, &s.unused, &s.grants, &s.sessions)
					if err != nil {
						t.Fatal(err)
					}
					return s
				}
				before := state()
				for _, bad := range []struct{ value, code string }{
					{strings.Repeat("🔑", 9), "password_too_short"},
					{strings.Repeat("x", 1025), "password_too_long"},
					{strings.Repeat("🔑", 256) + "x", "password_too_long"},
				} {
					body["newPassword"] = bad.value
					requirePasswordField(t, client.do("POST", path, body), bad.code, "newPassword")
					if state() != before {
						t.Fatal("invalid replacement changed authentication state")
					}
				}
				// The same factor or host capability must still work on retry.
				body["newPassword"] = valid
				r := client.do("POST", path, body)
				want := 204
				if flow == "recover" {
					want = 200
				}
				if r.Status != want || r.Header.Get("Set-Cookie") == "" {
					t.Fatalf("valid replacement: %d %s", r.Status, r.code())
				}
				login := server.newClient().do("POST", "/api/v1/sessions", map[string]string{"username": testUsername, "password": valid})
				if login.Status != 200 {
					t.Fatalf("replacement password login: %d", login.Status)
				}
			})
		}
	}
}

func TestReplacementPasswordOtherFields(t *testing.T) {
	server := newTestServer(t)
	c := server.newClient()
	for _, value := range []string{"short", strings.Repeat("a", 1025)} {
		code := "password_too_short"
		if len(value) > 1024 {
			code = "password_too_long"
		}
		r := c.do("POST", "/api/v1/bootstrap", map[string]string{"setupCode": server.setupCode(), "householdName": "Home", "username": testUsername, "password": value})
		requirePasswordField(t, r, code, "password")
	}
	owner := server.claimed()
	r := owner.do("POST", "/api/v1/account/password", map[string]string{"password": "wrong current password", "newPassword": testPassword})
	requirePasswordField(t, r, "invalid_credentials", "password")
}

func TestReplacementPasswordPreservesAuthenticatorProof(t *testing.T) {
	_, owner, secret, _, _ := enrolledForRemoval(t)
	// Enrollment used the current step. The next accepted step must remain
	// usable after a rejected replacement.
	body := map[string]string{"password": testPassword, "code": currentCode(t, secret, 30*time.Second), "newPassword": strings.Repeat("a", 1025)}
	submit := func() response { return owner.do("POST", "/api/v1/account/password", body) }
	requirePasswordField(t, submit(), "password_too_long", "newPassword")
	body["newPassword"] = "ten digits"
	if r := submit(); r.Status != 204 {
		t.Fatalf("retry with same authenticator proof: %d %s", r.Status, r.code())
	}
}
