package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aiulian25/keeps/internal/store"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

func TestBootstrapRaceProducesExactlyOneAdministrator(t *testing.T) {
	server := newTestServer(t)
	code := server.setupCode()

	const contenders = 20
	var wait sync.WaitGroup
	statuses := make(chan int, contenders)
	for index := range contenders {
		wait.Add(1)
		go func() {
			defer wait.Done()
			client := server.newClient()
			result := client.do(http.MethodPost, "/api/v1/bootstrap", map[string]string{
				"setupCode": code, "householdName": "Home", "username": "admin" + string(rune('a'+index)), "password": testPassword,
			})
			statuses <- result.Status
		}()
	}
	wait.Wait()
	close(statuses)

	created := 0
	for status := range statuses {
		if status == http.StatusCreated {
			created++
		}
	}
	var administrators int
	server.application.Store.Database.QueryRow(`SELECT count(*) FROM users`).Scan(&administrators)
	if created != 1 || administrators != 1 {
		t.Fatalf("created %d responses, %d users", created, administrators)
	}

	again := server.newClient().do(http.MethodPost, "/api/v1/bootstrap", map[string]string{
		"setupCode": code, "householdName": "Home", "username": "late", "password": testPassword,
	})
	if again.Status != http.StatusGone {
		t.Fatalf("bootstrap reopened: %d %s", again.Status, again.Body)
	}
	if _, err := server.application.Auth.EnsureSetupCode(context.Background(), true); err == nil {
		t.Fatal("bootstrap-code issued a code after claim")
	}
}

func TestBootstrapRejectsWrongAndExpiredCodes(t *testing.T) {
	server := newTestServer(t)
	server.setupCode()
	client := server.newClient()
	body := map[string]string{"setupCode": "AAAA-BBBB-CCCC-DDDD", "householdName": "Home", "username": "a", "password": testPassword}
	if result := client.do(http.MethodPost, "/api/v1/bootstrap", body); result.code() != "setup_code_invalid" {
		t.Fatalf("wrong code: %s", result.Body)
	}
	code := server.setupCode()
	server.application.Store.Database.Exec(`UPDATE bootstrap_state SET code_expires_at = '2000-01-01T00:00:00Z'`)
	body["setupCode"] = code
	if result := client.do(http.MethodPost, "/api/v1/bootstrap", body); result.code() != "setup_code_expired" {
		t.Fatalf("expired code: %s", result.Body)
	}
}

func TestOriginAndCSRFProtection(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()

	if result := client.do(http.MethodPatch, "/api/v1/account", map[string]string{"theme": "light"}); result.Status != http.StatusOK {
		t.Fatalf("valid request failed: %d %s", result.Status, result.Body)
	}

	csrf := client.csrf
	client.csrf = ""
	if result := client.do(http.MethodPatch, "/api/v1/account", map[string]string{"theme": "dark"}); result.code() != "bad_csrf" {
		t.Fatalf("missing csrf accepted: %s", result.Body)
	}
	client.csrf = csrf
	client.origin = "https://evil.example"
	if result := client.do(http.MethodPatch, "/api/v1/account", map[string]string{"theme": "dark"}); result.code() != "bad_origin" {
		t.Fatalf("cross origin accepted: %s", result.Body)
	}
	client.origin = "null"
	if result := client.do(http.MethodPatch, "/api/v1/account", map[string]string{"theme": "dark"}); result.code() != "bad_origin" {
		t.Fatalf("opaque origin without same-origin fetch metadata accepted: %s", result.Body)
	}
	client.origin = testOrigin
	if result := client.do(http.MethodPatch, "/api/v1/account", map[string]any{"theme": "dark", "isAdmin": true}); result.Status != http.StatusBadRequest {
		t.Fatalf("unknown field accepted: %d", result.Status)
	}
	if result := server.newClient().do(http.MethodGet, "/api/v1/account", nil); result.Status != http.StatusUnauthorized {
		t.Fatalf("anonymous access: %d", result.Status)
	}
}

func TestSignInFailureRateLimitAndSessionRotation(t *testing.T) {
	server := newTestServer(t)
	first := server.claimed()

	attacker := server.newClient()
	var last response
	for range 7 {
		last = attacker.do(http.MethodPost, "/api/v1/sessions", map[string]string{"username": testUsername, "password": "wrong password!"})
	}
	if last.code() != "rate_limited" {
		t.Fatalf("no rate limit after repeated failures: %s", last.Body)
	}
	server.application.Store.Database.Exec(`DELETE FROM login_failures`)

	unknown := attacker.do(http.MethodPost, "/api/v1/sessions", map[string]string{"username": "nobody", "password": "wrong password!"})
	known := attacker.do(http.MethodPost, "/api/v1/sessions", map[string]string{"username": testUsername, "password": "wrong password!"})
	if unknown.Status != http.StatusUnauthorized || known.Status != unknown.Status || string(unknown.Body) != string(known.Body) || unknown.code() != "invalid_credentials" {
		t.Fatalf("responses reveal valid usernames: %s vs %s", unknown.Body, known.Body)
	}
	server.application.Store.Database.Exec(`DELETE FROM login_failures`)

	second := server.newClient()
	if result := second.do(http.MethodPost, "/api/v1/sessions", map[string]string{"username": testUsername, "password": testPassword}); result.Status != http.StatusOK {
		t.Fatalf("sign in: %s", result.Body)
	}
	second.refreshCSRF()

	change := first.do(http.MethodPost, "/api/v1/account/password", map[string]string{"password": testPassword, "newPassword": "a whole new passphrase"})
	if change.Status != http.StatusNoContent {
		t.Fatalf("password change: %d %s", change.Status, change.Body)
	}
	if result := second.do(http.MethodGet, "/api/v1/account", nil); result.Status != http.StatusUnauthorized {
		t.Fatalf("other session survived password change: %d", result.Status)
	}
	first.refreshCSRF()
	if result := first.do(http.MethodGet, "/api/v1/account", nil); result.Status != http.StatusOK {
		t.Fatalf("current session was not rotated into a valid one: %d", result.Status)
	}
}

func currentCode(t *testing.T, secret string, offset time.Duration) string {
	t.Helper()
	code, err := totp.GenerateCodeCustom(secret, time.Now().Add(offset), totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func TestTOTPEnrolmentPolicyReplayAndRecoveryCodes(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()

	if result := client.do(http.MethodPost, "/api/v1/account/totp", nil); result.Status != http.StatusOK {
		t.Fatalf("fresh session should count as recently confirmed: %d %s", result.Status, result.Body)
	}
	server.application.Store.Database.Exec(`UPDATE sessions SET reauthenticated_at = '2000-01-01T00:00:00Z'`)
	if result := client.do(http.MethodPost, "/api/v1/account/totp", nil); result.code() != "reauthentication_required" {
		t.Fatalf("stale session allowed security change: %s", result.Body)
	}
	if result := client.do(http.MethodPost, "/api/v1/account/reauthenticate", map[string]string{"password": testPassword}); result.Status != http.StatusNoContent {
		t.Fatalf("reauth: %s", result.Body)
	}
	begin := client.do(http.MethodPost, "/api/v1/account/totp", nil)
	var setup struct {
		Secret string `json:"secret"`
		QRCode string `json:"qrCode"`
	}
	begin.json(t, &setup)
	if setup.Secret == "" || !contains([]byte(setup.QRCode), "data:image/png;base64,") {
		t.Fatalf("setup incomplete: %s", begin.Body)
	}

	if result := client.do(http.MethodPost, "/api/v1/account/totp/confirm", map[string]string{"code": "000000"}); result.code() != "invalid_code" {
		t.Fatalf("wrong code enabled TOTP: %s", result.Body)
	}
	enrolmentCode := currentCode(t, setup.Secret, 0)
	confirm := client.do(http.MethodPost, "/api/v1/account/totp/confirm", map[string]string{"code": enrolmentCode})
	var codes struct {
		RecoveryCodes []string `json:"recoveryCodes"`
	}
	confirm.json(t, &codes)
	if len(codes.RecoveryCodes) != 10 {
		t.Fatalf("recovery codes: %s", confirm.Body)
	}

	var stored []byte
	server.application.Store.Database.QueryRow(`SELECT encrypted_secret FROM totp_credentials`).Scan(&stored)
	if contains(stored, setup.Secret) {
		t.Fatal("TOTP secret stored in plaintext")
	}

	signIn := func() *testClient {
		visitor := server.newClient()
		result := visitor.do(http.MethodPost, "/api/v1/sessions", map[string]string{"username": testUsername, "password": testPassword})
		if !contains(result.Body, `"awaitingSecondFactor":true`) {
			t.Fatalf("second factor not required: %s", result.Body)
		}
		if blocked := visitor.do(http.MethodGet, "/api/v1/account", nil); blocked.Status != http.StatusUnauthorized {
			t.Fatalf("pending session had access: %d", blocked.Status)
		}
		return visitor
	}

	visitor := signIn()
	url := server.url("/")
	pending := visitor.client.Jar.Cookies(url)
	var pendingCSRF string
	if err := server.application.Store.Database.QueryRow(`SELECT csrf_token FROM sessions WHERE awaiting_second_factor = 1`).Scan(&pendingCSRF); err != nil {
		t.Fatal(err)
	}
	if result := visitor.do(http.MethodPost, "/api/v1/sessions/second-factor", map[string]string{"code": enrolmentCode}); result.code() != "invalid_code" || len(result.Header.Values("Set-Cookie")) != 0 {
		t.Fatalf("code already used during enrolment was accepted again: %s", result.Body)
	}
	next := currentCode(t, setup.Secret, 30*time.Second)
	if result := visitor.do(http.MethodPost, "/api/v1/sessions/second-factor", map[string]string{"code": next}); result.Status != http.StatusOK {
		t.Fatalf("next-step code rejected: %s", result.Body)
	}
	full := visitor.client.Jar.Cookies(url)
	visitor.refreshCSRF()
	if len(pending) != 1 || len(full) != 1 || full[0].Value == pending[0].Value ||
		pendingCSRF == "" || visitor.csrf == "" || visitor.csrf == pendingCSRF {
		t.Fatal("second-factor completion did not rotate both cookie and CSRF token")
	}
	stale := server.newClient()
	stale.client.Jar.SetCookies(url, pending)
	retry := stale.do(http.MethodPost, "/api/v1/sessions/second-factor", map[string]string{"recoveryCode": codes.RecoveryCodes[0]})
	if retry.Status != http.StatusUnauthorized || retry.code() != "second_factor_expired" || len(retry.Header.Values("Set-Cookie")) != 0 {
		t.Fatalf("consumed cookie: %d %s", retry.Status, retry.code())
	}
	if result := visitor.do(http.MethodGet, "/api/v1/account", nil); result.Status != http.StatusOK {
		t.Fatalf("completed session lacks access: %d", result.Status)
	}

	server.application.Store.Database.Exec(`DELETE FROM login_failures`)
	recovering := signIn()
	if result := recovering.do(http.MethodPost, "/api/v1/sessions/second-factor", map[string]string{"recoveryCode": codes.RecoveryCodes[0]}); result.Status != http.StatusOK {
		t.Fatalf("recovery code rejected: %s", result.Body)
	}
	reuse := signIn()
	if result := reuse.do(http.MethodPost, "/api/v1/sessions/second-factor", map[string]string{"recoveryCode": codes.RecoveryCodes[0]}); result.code() != "invalid_code" {
		t.Fatalf("recovery code reused: %s", result.Body)
	}
}

func TestSecondFactorSessionChangesAfterLookup(t *testing.T) {
	for _, test := range []struct{ name, change string }{
		{"expired", "UPDATE sessions SET expires_at = '2000-01-01T00:00:00Z' WHERE awaiting_second_factor = 1"},
		{"idle", "UPDATE sessions SET last_seen_at = '2000-01-01T00:00:00Z' WHERE awaiting_second_factor = 1"},
		{"revoked", "DELETE FROM sessions WHERE awaiting_second_factor = 1"},
		{"replaced", "UPDATE sessions SET token_hash = randomblob(32) WHERE awaiting_second_factor = 1"},
		{"no longer pending", "UPDATE sessions SET awaiting_second_factor = 0 WHERE awaiting_second_factor = 1"},
		{"owner changed", `INSERT INTO users (household_id, username, display_name, password_hash, webauthn_handle, created_at, updated_at)
			SELECT household_id, 'other', 'Other', password_hash, randomblob(32), created_at, updated_at FROM users;
			UPDATE sessions SET user_id = (SELECT id FROM users WHERE username = 'other') WHERE awaiting_second_factor = 1`},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := newTestServer(t)
			owner := server.claimed()
			var setup struct{ Secret string }
			owner.do(http.MethodPost, "/api/v1/account/totp", nil).json(t, &setup)
			var codes struct{ RecoveryCodes []string }
			owner.do(http.MethodPost, "/api/v1/account/totp/confirm", map[string]string{"code": currentCode(t, setup.Secret, 0)}).json(t, &codes)
			visitor := server.newClient()
			login := visitor.do(http.MethodPost, "/api/v1/sessions", map[string]string{"username": testUsername, "password": testPassword})
			if len(codes.RecoveryCodes) == 0 || !contains(login.Body, `"awaitingSecondFactor":true`) {
				t.Fatal("expected recovery codes and a pending password session")
			}

			// WAL readers see the original row while this writer holds the
			// issuance transaction back. With no idle connections, the first
			// returned connection signals completion of the cookie lookup.
			db := server.application.Store.Database
			db.SetMaxIdleConns(0)
			writer, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback()
			if _, err := writer.Exec(test.change); err != nil {
				t.Fatal(err)
			}
			before := db.Stats().MaxIdleClosed
			committed := make(chan error, 1)
			go func() {
				deadline := time.Now().Add(5 * time.Second)
				for db.Stats().MaxIdleClosed == before {
					if time.Now().After(deadline) {
						writer.Rollback()
						committed <- errors.New("request did not finish the session lookup")
						return
					}
					time.Sleep(time.Millisecond)
				}
				committed <- writer.Commit()
			}()
			result := visitor.do(http.MethodPost, "/api/v1/sessions/second-factor", map[string]string{"recoveryCode": codes.RecoveryCodes[0]})
			if err := <-committed; err != nil {
				t.Fatal(err)
			}
			if result.Status != http.StatusUnauthorized || result.code() != "second_factor_expired" || len(result.Header.Values("Set-Cookie")) != 0 {
				t.Errorf("stale completion: HTTP %d, code %q, Set-Cookie present %t", result.Status, result.code(), len(result.Header.Values("Set-Cookie")) != 0)
			}
			var used int
			if err := db.QueryRow("SELECT count(*) FROM recovery_codes WHERE used_at IS NOT NULL").Scan(&used); err != nil || used != 0 {
				t.Errorf("used recovery codes = %d, error = %v", used, err)
			}
			if owner.do(http.MethodGet, "/api/v1/account", nil).Status != http.StatusOK {
				t.Error("unrelated signed-in session lost access")
			}
		})
	}
}

func TestSignOutAndSessionList(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()
	var sessions []map[string]any
	client.do(http.MethodGet, "/api/v1/sessions", nil).json(t, &sessions)
	if len(sessions) != 1 || sessions[0]["current"] != true {
		t.Fatalf("sessions: %v", sessions)
	}
	if result := client.do(http.MethodDelete, "/api/v1/session", nil); result.Status != http.StatusNoContent {
		t.Fatalf("sign out: %d", result.Status)
	}
	if result := client.do(http.MethodGet, "/api/v1/account", nil); result.Status != http.StatusUnauthorized {
		t.Fatalf("session alive after sign out: %d", result.Status)
	}
}

func TestHealthEndpointsExposeNoData(t *testing.T) {
	server := newTestServer(t)
	client := server.newClient()
	for _, path := range []string{"/healthz", "/readyz"} {
		result := client.do(http.MethodGet, path, nil)
		if result.Status != http.StatusOK || len(result.Body) > 10 {
			t.Fatalf("%s: %d %q", path, result.Status, result.Body)
		}
	}
	if result := client.do(http.MethodGet, "/api/v1/nope", nil); result.Status != http.StatusNotFound {
		t.Fatalf("unknown api path: %d", result.Status)
	}
	if result := client.do(http.MethodGet, "/items/5", nil); result.Status != http.StatusOK || !contains(result.Body, `data-theme="dark"`) {
		t.Fatalf("client route not served: %d", result.Status)
	}
}

func TestUsernameSpellingsShareOneFailureCounter(t *testing.T) {
	server := newTestServer(t)
	server.claimed()
	attacker := server.newClient()
	for _, spelling := range []string{testUsername, testUsername + " ", "\t" + testUsername, " " + strings.ToUpper(testUsername) + " "} {
		attacker.do(http.MethodPost, "/api/v1/sessions", map[string]string{"username": spelling, "password": "wrong password!"})
	}
	var subjects, failures int
	server.application.Store.Database.QueryRow(`SELECT count(*), coalesce(max(failures), 0) FROM login_failures WHERE subject LIKE 'user:%'`).Scan(&subjects, &failures)
	if subjects != 1 || failures != 4 {
		t.Fatalf("username spellings split the account counter: %d subjects, %d failures", subjects, failures)
	}
}

func TestPasswordChangeRollsBackCookieAndProof(t *testing.T) {
	server := newTestServer(t)
	owner := server.claimed()
	var setup struct{ Secret string }
	owner.do(http.MethodPost, "/api/v1/account/totp", nil).json(t, &setup)
	var codes struct{ RecoveryCodes []string }
	owner.do(http.MethodPost, "/api/v1/account/totp/confirm", map[string]string{"code": currentCode(t, setup.Secret, 0)}).json(t, &codes)
	if len(codes.RecoveryCodes) == 0 {
		t.Fatal("enrollment failed")
	}
	owner.refreshCSRF()
	url := server.url("/")
	old := server.newClient()
	old.client.Jar.SetCookies(url, owner.client.Jar.Cookies(url))
	db := server.application.Store.Database
	if _, err := db.Exec(`CREATE TRIGGER fail_change BEFORE INSERT ON audit_events
		WHEN NEW.kind = 'password_changed' BEGIN SELECT RAISE(ABORT, 'test audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	change := func() response {
		return owner.do(http.MethodPost, "/api/v1/account/password", map[string]string{
			"password": testPassword, "newPassword": "a replacement password", "recoveryCode": codes.RecoveryCodes[0],
		})
	}
	if r := change(); r.Status != http.StatusInternalServerError || len(r.Header.Values("Set-Cookie")) != 0 {
		t.Errorf("failed change: HTTP %d, cookies %d", r.Status, len(r.Header.Values("Set-Cookie")))
	}
	if owner.do(http.MethodGet, "/api/v1/account", nil).Status != http.StatusOK {
		t.Error("failed change lost the original browser session")
	}
	var spent int
	if err := db.QueryRow("SELECT count(*) FROM recovery_codes WHERE used_at IS NOT NULL").Scan(&spent); err != nil || spent != 0 {
		t.Errorf("spent codes %d, error %v", spent, err)
	}
	if _, err := db.Exec("DROP TRIGGER fail_change"); err != nil {
		t.Fatal(err)
	}
	if r := change(); r.Status != http.StatusNoContent || len(r.Header.Values("Set-Cookie")) != 1 {
		t.Fatalf("retry with original password and proof: HTTP %d", r.Status)
	}
	if old.do(http.MethodGet, "/api/v1/account", nil).Status != http.StatusUnauthorized ||
		owner.do(http.MethodGet, "/api/v1/account", nil).Status != http.StatusOK {
		t.Fatal("rotation did not invalidate the old cookie and grant access to the new one")
	}
}

func enrolledForRemoval(t *testing.T) (*testServer, *testClient, string, string, []string) {
	t.Helper()
	server := newTestServer(t)
	owner := server.claimed()
	var setup struct{ Secret string }
	owner.do(http.MethodPost, "/api/v1/account/totp", nil).json(t, &setup)
	enrolled := currentCode(t, setup.Secret, 0)
	var codes struct{ RecoveryCodes []string }
	owner.do(http.MethodPost, "/api/v1/account/totp/confirm", map[string]string{"code": enrolled}).json(t, &codes)
	if len(codes.RecoveryCodes) != 10 {
		t.Fatal("expected successful enrollment")
	}
	owner.refreshCSRF()
	return server, owner, setup.Secret, enrolled, codes.RecoveryCodes
}

func TestAuthenticatorRemovalRequiresProof(t *testing.T) {
	server, owner, _, enrolled, codes := enrolledForRemoval(t)
	const path = "/api/v1/account/totp"
	db := server.application.Store.Database
	check := func(enabled, remaining int) {
		t.Helper()
		var factors, unused int
		if err := db.QueryRow(`SELECT (SELECT count(*) FROM totp_credentials WHERE enabled = 1),
			(SELECT count(*) FROM recovery_codes WHERE used_at IS NULL)`).Scan(&factors, &unused); err != nil {
			t.Fatal(err)
		}
		if factors != enabled || unused != remaining {
			t.Fatalf("enabled factors %d, unused codes %d", factors, unused)
		}
	}
	for _, body := range []map[string]string{{}, {"code": enrolled}, {"recoveryCode": "invalid"}} {
		r := owner.do(http.MethodDelete, path, body)
		if r.code() != "invalid_code" {
			t.Errorf("missing or rejected proof returned HTTP %d, %q", r.Status, r.code())
		}
		check(1, 10)
	}
	if _, err := db.Exec("UPDATE sessions SET reauthenticated_at = NULL"); err != nil {
		t.Fatal(err)
	}
	proof := map[string]string{"recoveryCode": codes[0]}
	if r := owner.do(http.MethodDelete, path, proof); r.code() != "reauthentication_required" {
		t.Fatalf("stale session returned HTTP %d", r.Status)
	}
	check(1, 10)
	if r := owner.do(http.MethodPost, "/api/v1/account/reauthenticate", map[string]any{
		"password": testPassword, "recoveryCode": codes[0], "forTotpDisable": true,
	}); r.Status != http.StatusNoContent {
		t.Fatalf("removal confirmation: %d", r.Status)
	}
	check(1, 9)
	if r := owner.do(http.MethodDelete, path, map[string]string{}); r.Status != http.StatusNoContent {
		t.Fatalf("confirmed removal: %d", r.Status)
	}
	check(0, 0)
}

func TestAuthenticatorRemovalAfterRecoveryLogin(t *testing.T) {
	for _, last := range []bool{false, true} {
		name := "spare codes"
		if last {
			name = "last code"
		}
		t.Run(name, func(t *testing.T) {
			server, owner, _, _, codes := enrolledForRemoval(t)
			db := server.application.Store.Database
			if last {
				if _, err := db.Exec(`UPDATE recovery_codes SET used_at = '2000-01-01T00:00:00Z' WHERE id != (SELECT min(id) FROM recovery_codes)`); err != nil {
					t.Fatal(err)
				}
			}
			login := server.newClient()
			login.do(http.MethodPost, "/api/v1/sessions", map[string]string{"username": testUsername, "password": testPassword})
			if r := login.do(http.MethodPost, "/api/v1/sessions/second-factor", map[string]string{"recoveryCode": codes[0]}); r.Status != http.StatusOK {
				t.Fatalf("recovery login: %d", r.Status)
			}
			login.refreshCSRF()
			const path = "/api/v1/account/totp"
			var account struct{ TOTPDisableVerified bool }
			login.do(http.MethodGet, "/api/v1/session", nil).json(t, &account)
			if account.TOTPDisableVerified != last {
				t.Fatal("unexpected removal proof availability")
			}
			if r := owner.do(http.MethodDelete, path, map[string]string{}); r.code() != "invalid_code" {
				t.Fatalf("another session inherited proof: %d", r.Status)
			}
			body := map[string]string{}
			if !last {
				if r := login.do(http.MethodDelete, path, body); r.code() != "invalid_code" {
					t.Fatalf("recovery login alone allowed removal: %d", r.Status)
				}
				body["recoveryCode"] = codes[1]
			}
			if _, err := db.Exec(`CREATE TRIGGER abort_disable BEFORE INSERT ON audit_events WHEN NEW.kind='totp_disabled' BEGIN SELECT RAISE(ABORT,'test failure'); END`); err != nil {
				t.Fatal(err)
			}
			if r := login.do(http.MethodDelete, path, body); r.Status != http.StatusInternalServerError {
				t.Fatalf("audit failure: %d", r.Status)
			}
			if _, err := db.Exec("DROP TRIGGER abort_disable"); err != nil {
				t.Fatal(err)
			}
			if r := login.do(http.MethodDelete, path, body); r.Status != http.StatusNoContent {
				t.Fatalf("retry removal: %d", r.Status)
			}
			var remaining int
			if err := db.QueryRow(`SELECT (SELECT count(*) FROM totp_credentials)+(SELECT count(*) FROM recovery_codes)+(SELECT count(*) FROM totp_disable_proofs)`).Scan(&remaining); err != nil || remaining != 0 {
				t.Fatalf("remaining factor data: %d, %v", remaining, err)
			}
		})
	}
}

func TestAuthenticatorRemovalProofCannotOutliveConfirmation(t *testing.T) {
	server, owner, secret, _, codes := enrolledForRemoval(t)
	const path = "/api/v1/account/totp"
	if r := owner.do(http.MethodPost, "/api/v1/account/reauthenticate", map[string]any{
		"password": testPassword, "recoveryCode": codes[0], "forTotpDisable": true,
	}); r.Status != http.StatusNoContent {
		t.Fatalf("removal confirmation: %d", r.Status)
	}
	db := server.application.Store.Database
	if _, err := db.Exec(`UPDATE sessions SET reauthenticated_at = '2000-01-01T00:00:00Z';
		UPDATE totp_disable_proofs SET verified_at = '2000-01-01T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	if r := owner.do(http.MethodDelete, path, map[string]string{}); r.code() != "reauthentication_required" {
		t.Fatalf("expired confirmation: %d", r.Status)
	}
	if r := owner.do(http.MethodPost, "/api/v1/account/reauthenticate", map[string]string{
		"password": testPassword, "recoveryCode": codes[1],
	}); r.Status != http.StatusNoContent {
		t.Fatalf("ordinary confirmation: %d", r.Status)
	}
	if r := owner.do(http.MethodDelete, path, map[string]string{}); r.code() != "invalid_code" {
		t.Fatalf("ordinary confirmation revived earlier removal proof: %d", r.Status)
	}
	if r := owner.do(http.MethodDelete, path, map[string]string{"code": currentCode(t, secret, 30*time.Second)}); r.Status != http.StatusNoContent {
		t.Fatalf("fresh authenticator code rejected: %d", r.Status)
	}
	var remaining int
	if err := db.QueryRow("SELECT (SELECT count(*) FROM recovery_codes) + (SELECT count(*) FROM totp_credentials)").Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("remaining factor data: %d, %v", remaining, err)
	}
}

func TestFactorChangesRotateOnlyOnCommit(t *testing.T) {
	for _, event := range []string{"totp_enabled", "totp_disabled", "recovery_codes_regenerated"} {
		t.Run(event, func(t *testing.T) {
			server := newTestServer(t)
			owner := server.claimed()
			db := server.application.Store.Database
			var setup struct{ Secret string }
			owner.do(http.MethodPost, "/api/v1/account/totp", nil).json(t, &setup)
			confirm := func() response {
				return owner.do(http.MethodPost, "/api/v1/account/totp/confirm", map[string]string{"code": currentCode(t, setup.Secret, 0)})
			}
			var codes struct{ RecoveryCodes []string }
			if event != "totp_enabled" {
				confirm().json(t, &codes)
				if len(codes.RecoveryCodes) != 10 {
					t.Fatal("enrollment failed")
				}
				owner.refreshCSRF()
			}
			signIn := func() *testClient {
				client := server.newClient()
				if r := client.do(http.MethodPost, "/api/v1/sessions", map[string]string{"username": testUsername, "password": testPassword}); r.Status != http.StatusOK {
					t.Fatal("password sign-in failed")
				}
				return client
			}
			other := signIn()
			if event != "totp_enabled" {
				if r := other.do(http.MethodPost, "/api/v1/sessions/second-factor", map[string]string{"recoveryCode": codes.RecoveryCodes[0]}); r.Status != http.StatusOK {
					t.Fatal("second login failed")
				}
			}
			other.refreshCSRF()
			pending := signIn()
			if event == "totp_enabled" {
				// A first enrollment cannot naturally start another pending
				// login. Model one left over from an earlier enrollment.
				if _, err := db.Exec("UPDATE sessions SET awaiting_second_factor=1, reauthenticated_at=NULL WHERE id=(SELECT max(id) FROM sessions)"); err != nil {
					t.Fatal(err)
				}
			}
			url := server.url("/")
			old := server.newClient()
			old.client.Jar.SetCookies(url, owner.client.Jar.Cookies(url))
			old.csrf = owner.csrf
			change := func() response {
				switch event {
				case "totp_enabled":
					return confirm()
				case "totp_disabled":
					return owner.do(http.MethodDelete, "/api/v1/account/totp", map[string]string{"recoveryCode": codes.RecoveryCodes[1]})
				default:
					return owner.do(http.MethodPost, "/api/v1/account/recovery-codes", nil)
				}
			}
			snapshot := func() string {
				var state string
				err := db.QueryRow(`SELECT
					(SELECT group_concat(hex(token_hash)||csrf_token||awaiting_second_factor ORDER BY id) FROM sessions) ||
					(SELECT hex(encrypted_secret)||enabled||last_used_step FROM totp_credentials) ||
					coalesce((SELECT group_concat(hex(code_hash)||coalesce(used_at,'') ORDER BY id) FROM recovery_codes),'')`).Scan(&state)
				if err != nil {
					t.Fatal(err)
				}
				return state
			}
			var full, waiting int
			if err := db.QueryRow("SELECT count(*)-sum(awaiting_second_factor), sum(awaiting_second_factor) FROM sessions").Scan(&full, &waiting); err != nil || full != 2 || waiting != 1 {
				t.Fatal("need two full sessions and one pending login")
			}
			var expiry, confirmed string
			if err := db.QueryRow("SELECT expires_at, reauthenticated_at FROM sessions WHERE csrf_token = ?", old.csrf).Scan(&expiry, &confirmed); err != nil {
				t.Fatal(err)
			}
			before := snapshot()
			if _, err := db.Exec("CREATE TRIGGER fail_factor BEFORE INSERT ON audit_events WHEN NEW.kind='" + event + "' BEGIN SELECT RAISE(ABORT,'test failure'); END"); err != nil {
				t.Fatal(err)
			}
			failed := change()
			if failed.Status != 500 || failed.Header.Get("Set-Cookie") != "" || failed.Header.Get("X-CSRF-Token") != "" || contains(failed.Body, "recoveryCodes") || snapshot() != before {
				t.Fatal("failed transaction changed state or published credentials")
			}
			if _, err := db.Exec("DROP TRIGGER fail_factor"); err != nil {
				t.Fatal(err)
			}
			r := change()
			if event == "totp_disabled" {
				if r.Status != 204 {
					t.Fatalf("disable: HTTP %d", r.Status)
				}
			} else {
				var issued struct{ RecoveryCodes []string }
				r.json(t, &issued)
				if r.Status != 200 || len(issued.RecoveryCodes) != 10 {
					t.Fatal("expected one set of ten codes")
				}
			}
			csrf := r.Header.Get("X-CSRF-Token")
			if csrf == "" || csrf == old.csrf || len(r.Header.Values("Set-Cookie")) != 1 {
				t.Error("missing cookie or CSRF rotation")
			}
			var total, matching int
			err := db.QueryRow(`SELECT count(*), sum(csrf_token = ? AND expires_at = ? AND reauthenticated_at = ?
				AND awaiting_second_factor = 0) FROM sessions`, csrf, expiry, confirmed).Scan(&total, &matching)
			if err != nil || total != 1 || matching != 1 {
				t.Fatalf("expected one replacement with unchanged deadlines, got %d sessions, %d matches: %v", total, matching, err)
			}
			for _, client := range []*testClient{old, other} {
				if client.do(http.MethodGet, "/api/v1/account", nil).Status != 401 {
					t.Error("old full session retained access")
				}
				owner.csrf = client.csrf
				if owner.do(http.MethodPatch, "/api/v1/account", map[string]string{"theme": "dark"}).Status != 403 {
					t.Error("old CSRF still works")
				}
			}
			if pending.do(http.MethodPost, "/api/v1/sessions/second-factor", map[string]string{}).code() != "second_factor_expired" {
				t.Error("pending session survived")
			}
			owner.csrf = csrf
			if owner.do(http.MethodPatch, "/api/v1/account", map[string]string{"theme": "dark"}).Status != 200 {
				t.Error("replacement credentials failed")
			}
			if r := owner.do(http.MethodGet, "/api/v1/session", nil); r.Status != 200 || contains(r.Body, `"recoveryCodes":`) {
				t.Fatal("invalid refresh or repeated codes")
			}
		})
	}
}

func TestSharedClientFailureHistory(t *testing.T) {
	server := newTestServer(t)
	server.claimed()
	db := server.application.Store.Database
	if _, err := db.Exec(`INSERT INTO users(household_id,username,display_name,password_hash,webauthn_handle,created_at,updated_at)
	SELECT household_id,'other','Other',password_hash,randomblob(32),created_at,updated_at FROM users WHERE username=?`, testUsername); err != nil {
		t.Fatal(err)
	}
	login := func(name, password string, want int) {
		t.Helper()
		res := server.newClient().do(http.MethodPost, "/api/v1/sessions", map[string]string{"username": name, "password": password})
		if res.Status != want {
			t.Fatalf("got %d want %d", res.Status, want)
		}
	}
	login("other", "wrong password!", 401)
	login(testUsername, "wrong password!", 401)
	login(testUsername, testPassword, 200)
	var total, other, client int
	if err := db.QueryRow(`SELECT count(*),sum(CASE WHEN subject='user:other' THEN failures END),sum(CASE WHEN subject LIKE 'client:%' THEN failures END) FROM login_failures`).Scan(&total, &other, &client); err != nil || total != 2 || other != 1 || client != 2 {
		t.Fatalf("total=%d other=%d client=%d err=%v", total, other, client, err)
	}
	login("other", testPassword, 200)
	if _, err := db.Exec(`UPDATE login_failures SET blocked_until=? WHERE subject LIKE 'client:%'`, store.FormatTime(time.Now().Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	login(testUsername, testPassword, 429)
	login("other", testPassword, 429)
}

func TestFailureStorageErrors(t *testing.T) {
	server := newTestServer(t)
	server.claimed()
	db := server.application.Store.Database
	login := func(name, password string) response {
		return server.newClient().do(http.MethodPost, "/api/v1/sessions", map[string]string{"username": name, "password": password})
	}
	if _, err := db.Exec(`CREATE TRIGGER fail_client BEFORE INSERT ON login_failures WHEN NEW.subject LIKE 'client:%'
	BEGIN SELECT RAISE(ABORT,'counter unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	a, b := login("nobody", "wrong password!"), login(testUsername, "wrong password!")
	if a.Status != 500 || b.Status != 500 || string(a.Body) != string(b.Body) || contains(a.Body, "counter unavailable") {
		t.Fatalf("unexpected storage responses %d and %d", a.Status, b.Status)
	}
	var rows int
	if err := db.QueryRow("SELECT count(*) FROM login_failures").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("partial updates=%d err=%v", rows, err)
	}
	if _, err := db.Exec(`DROP TRIGGER fail_client; CREATE TRIGGER fail_clear BEFORE DELETE ON login_failures BEGIN SELECT RAISE(ABORT,'clear unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if login(testUsername, "wrong password!").Status != 401 || login(testUsername, testPassword).Status != 500 {
		t.Fatal("expected clear failure")
	}
	if err := db.QueryRow("SELECT count(*) FROM sessions").Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("sessions=%d err=%v", rows, err)
	}
}
