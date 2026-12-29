package auth

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aiulian25/keeps/internal/config"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

const (
	raceUsername  = "alex"
	racePassword  = "the first long password"
	raceClient    = "198.51.100.7"
	raceUserAgent = "race test"
)

func claimedForRace(t *testing.T) (*Service, Principal) {
	t.Helper()
	service := newAdmissionService(t)
	ctx := context.Background()
	code, err := service.EnsureSetupCode(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := service.Claim(ctx, ClaimRequest{SetupCode: code, HouseholdName: "Home", Username: raceUsername, Password: racePassword, ClientAddress: raceClient})
	if err != nil {
		t.Fatal(err)
	}
	return service, principalForToken(t, service, token)
}

func principalForToken(t *testing.T, service *Service, token string) Principal {
	t.Helper()
	session, err := service.lookupSession(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	return Principal{tokenHash: session.tokenHash, UserID: session.UserID, HouseholdID: session.HouseholdID, SessionID: session.ID, Username: session.Username}
}

// signInAround pauses a password sign-in once it has read the account and
// asks to check the password, runs change, then lets the sign-in finish.
func signInAround(t *testing.T, service *Service, change func()) (SignInResult, error) {
	t.Helper()
	// Unbuffered, so the test itself hands out and takes back the hash slot.
	service.hashSlots = make(chan struct{})
	type outcome struct {
		result SignInResult
		err    error
	}
	finished := make(chan outcome, 1)
	go func() {
		result, err := service.SignInWithPassword(context.Background(), raceUsername, racePassword, raceUserAgent, raceClient)
		finished <- outcome{result, err}
	}()
	<-service.hashSlots
	change()
	service.hashSlots <- struct{}{}
	done := <-finished
	return done.result, done.err
}

func sessionCount(t *testing.T, service *Service, userID int64) int {
	t.Helper()
	var count int
	service.store.Database.QueryRow(`SELECT count(*) FROM sessions WHERE user_id = ?`, userID).Scan(&count)
	return count
}

func protectedStatus(service *Service, token string) int {
	protected := service.Protect(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequest(http.MethodGet, "http://localhost/api/v1/items", nil)
	request.AddCookie(&http.Cookie{Name: service.cookieName(), Value: token})
	recorder := httptest.NewRecorder()
	protected.ServeHTTP(recorder, request)
	return recorder.Code
}

func TestSignInStartedBeforeAPasswordChangeGetsNoSession(t *testing.T) {
	service, principal := claimedForRace(t)
	ctx := context.Background()
	replacement, err := service.HashPassword(ctx, "the second long password")
	if err != nil {
		t.Fatal(err)
	}
	// The same writes ChangePassword commits: the new hash and signing out
	// every session.
	rotate := func() {
		err := service.store.Transaction(ctx, func(transaction *sql.Tx) error {
			if _, err := transaction.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, replacement, principal.UserID); err != nil {
				return err
			}
			return revokeSessions(ctx, transaction, principal.UserID, 0)
		})
		if err != nil {
			t.Error(err)
		}
	}
	result, err := signInAround(t, service, rotate)
	if !errors.Is(err, ErrInvalidCredentials) || result.Token != "" {
		t.Fatalf("a sign-in checked against the replaced password was let in: %v", err)
	}
	if count := sessionCount(t, service, principal.UserID); count != 0 {
		t.Fatalf("%d sessions survived the password change", count)
	}
}

func TestSignInStartedBeforeAuthenticatorEnrolmentNeedsTheCode(t *testing.T) {
	service, principal := claimedForRace(t)
	ctx := context.Background()
	setup, err := service.BeginTOTP(ctx, principal)
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCodeCustom(setup.Secret, time.Now(), totp.ValidateOpts{Period: config.TOTPPeriodSeconds, Digits: totpDigits, Algorithm: otp.AlgorithmSHA1})
	if err != nil {
		t.Fatal(err)
	}
	enrol := func() {
		if _, err := service.ConfirmTOTP(ctx, principal, code); err != nil {
			t.Error(err)
		}
	}
	result, err := signInAround(t, service, enrol)
	if err != nil {
		t.Fatal(err)
	}
	if !result.AwaitingSecondFactor {
		t.Fatal("a sign-in finished after enrolment got a full session without the code")
	}
	if status := protectedStatus(service, result.Token); status != http.StatusUnauthorized {
		t.Fatalf("the pending session reached a protected page: %d", status)
	}
}

func TestOrdinaryPasswordSignInIsUnchanged(t *testing.T) {
	service, _ := claimedForRace(t)
	result, err := signInAround(t, service, func() {})
	if err != nil || result.AwaitingSecondFactor {
		t.Fatalf("an ordinary sign-in failed: %v %+v", err, result)
	}
	if status := protectedStatus(service, result.Token); status != http.StatusNoContent {
		t.Fatalf("the new session can't reach a protected page: %d", status)
	}
}

// Resolve the pending cookie exactly as the handler does. Tests can now
// change the persisted session before handing this snapshot to completion.
func pendingForRace(t *testing.T) (*Service, sessionRecord, []string) {
	t.Helper()
	service, principal := claimedForRace(t)
	ctx := t.Context()
	setup, err := service.BeginTOTP(ctx, principal)
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCodeCustom(setup.Secret, time.Now(), totp.ValidateOpts{Period: config.TOTPPeriodSeconds, Digits: totpDigits, Algorithm: otp.AlgorithmSHA1})
	if err != nil {
		t.Fatal(err)
	}
	change, err := service.ConfirmTOTP(ctx, principal, code)
	if err != nil {
		t.Fatal(err)
	}
	result, err := service.SignInWithPassword(ctx, raceUsername, racePassword, raceUserAgent, raceClient)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := service.lookupSession(ctx, result.Token)
	if err != nil || !pending.AwaitingSecondFactor {
		t.Fatalf("expected a pending password session: %v", err)
	}
	return service, pending, change.codes
}

func TestCompleteSecondFactorPreservesReplacement(t *testing.T) {
	service, pending, codes := pendingForRace(t)
	ctx := t.Context()
	db := service.store.Database
	if _, err := db.Exec("DELETE FROM sessions WHERE id = ?", pending.ID); err != nil {
		t.Fatal(err)
	}
	token, _, err := service.createSession(ctx, db, pending.UserID, true, raceUserAgent)
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := service.lookupSession(ctx, token)
	if err != nil || replacement.ID != pending.ID {
		t.Fatalf("fixture did not reuse the pending row ID: %v", err)
	}

	result, err := service.CompleteSecondFactor(ctx, pending, "", codes[0], raceUserAgent)
	if !errors.Is(err, errNoSession) || result.Token != "" {
		t.Errorf("stale request was not rejected: %v", err)
	}
	if count, err := service.remainingRecoveryCodes(ctx, pending.UserID); err != nil || count != len(codes) {
		t.Error("stale request spent a recovery code")
	}
	current, err := service.lookupSession(ctx, token)
	if err != nil || !current.AwaitingSecondFactor || current.CSRFToken != replacement.CSRFToken {
		t.Fatalf("replacement was changed: %v", err)
	}
	if _, err := service.CompleteSecondFactor(ctx, current, "", codes[0], raceUserAgent); err != nil {
		t.Fatalf("replacement could not use the unspent code: %v", err)
	}
}

func TestCompleteSecondFactorHasOneWinner(t *testing.T) {
	service, pending, codes := pendingForRace(t)
	ctx := t.Context()
	before := sessionCount(t, service, pending.UserID)
	type outcome struct {
		result SignInResult
		err    error
	}
	// Both callers have already resolved the same cookie. Distinct valid
	// proofs ensure one-use recovery codes alone cannot serialize issuance.
	start := make(chan struct{})
	done := make(chan outcome, 2)
	for _, code := range codes[:2] {
		go func() {
			<-start
			result, err := service.CompleteSecondFactor(ctx, pending, "", code, raceUserAgent)
			done <- outcome{result, err}
		}()
	}
	close(start)
	first, second := <-done, <-done
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || !errors.Is(second.err, errNoSession) || second.result.Token != "" {
		t.Errorf("expected one winner and one stale request, got errors %v and %v", first.err, second.err)
	}
	if protectedStatus(service, first.result.Token) != http.StatusNoContent {
		t.Error("winning session lost access")
	}
	if count, err := service.remainingRecoveryCodes(ctx, pending.UserID); err != nil || sessionCount(t, service, pending.UserID) != before || count != len(codes)-1 {
		t.Error("expected one exchange and one spent recovery code")
	}
}

func TestCompleteSecondFactorRollsBackFailedIssuance(t *testing.T) {
	service, pending, codes := pendingForRace(t)
	ctx := t.Context()
	db := service.store.Database
	// Fail the last write after both the proof and the new session were saved.
	if _, err := db.Exec(`CREATE TRIGGER reject_signin BEFORE INSERT ON audit_events
		WHEN NEW.kind = 'signed_in' BEGIN SELECT RAISE(ABORT, 'test audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	result, err := service.CompleteSecondFactor(ctx, pending, "", codes[0], raceUserAgent)
	if err == nil || result.Token != "" {
		t.Errorf("failed issuance returned success or a token: %v", err)
	}
	if _, err := db.Exec("DROP TRIGGER reject_signin"); err != nil {
		t.Fatal(err)
	}
	if _, err := service.CompleteSecondFactor(ctx, pending, "", codes[0], raceUserAgent); err != nil {
		t.Fatalf("same pending session and proof could not be retried: %v", err)
	}
}

func TestReauthenticationRejectsStaleProof(t *testing.T) {
	for _, test := range []struct {
		name, change string
		want         error
	}{
		{"password", "UPDATE users SET password_hash = 'changed'", ErrInvalidCredentials},
		{"revoked", "DELETE FROM sessions", errNoSession},
		{"replacement", "UPDATE sessions SET token_hash = randomblob(32)", errNoSession},
		{"expired", "UPDATE sessions SET expires_at = '2000-01-01T00:00:00Z'", errNoSession},
		{"idle", "UPDATE sessions SET last_seen_at = '2000-01-01T00:00:00Z'", errNoSession},
		{"pending", "UPDATE sessions SET awaiting_second_factor = 1", errNoSession},
		{"enrolled", `INSERT INTO totp_credentials (user_id, encrypted_secret, enabled, last_used_step, created_at)
			SELECT id, randomblob(32), 1, 0, updated_at FROM users`, ErrInvalidCode},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, owner := claimedForRace(t)
			db := service.store.Database
			if _, err := db.Exec("UPDATE sessions SET reauthenticated_at = NULL"); err != nil {
				t.Fatal(err)
			}
			// Stop at the exact handoff between password comparison and renewal.
			verified, err := service.verifyCurrentPassword(t.Context(), owner, racePassword)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(test.change); err != nil {
				t.Fatal(err)
			}
			if err := service.renewConfirmation(t.Context(), owner, verified, "", "", false); !errors.Is(err, test.want) {
				t.Fatalf("reauthentication: %v, want %v", err, test.want)
			}
			var renewed int
			if err := db.QueryRow("SELECT count(*) FROM sessions WHERE reauthenticated_at IS NOT NULL").Scan(&renewed); err != nil || renewed != 0 {
				t.Fatalf("renewed sessions %d, error %v", renewed, err)
			}
		})
	}
}

func TestPasswordChangeHasOneWinner(t *testing.T) {
	service, owner := claimedForRace(t)
	ctx := t.Context()
	type outcome struct {
		result SignInResult
		err    error
	}
	// Each caller has its own hash gate, sharing the same SQLite store.
	// Stop both at new-password hashing, after verifying the old password.
	start := func(next string) func() outcome {
		caller := &Service{store: service.store, keys: service.keys, hashSlots: make(chan struct{})}
		done := make(chan outcome, 1)
		go func() {
			result, err := caller.ChangePassword(ctx, owner, racePassword, next, "", "", raceUserAgent)
			done <- outcome{result, err}
		}()
		<-caller.hashSlots
		caller.hashSlots <- struct{}{}
		select {
		case <-caller.hashSlots:
		case early := <-done:
			t.Fatalf("change stopped before new hash: %v", early.err)
		}
		return func() outcome {
			caller.hashSlots <- struct{}{}
			return <-done
		}
	}
	first := start("first replacement password")
	second := start("second replacement password")
	winner, loser := first(), second()
	if winner.err != nil || !errors.Is(loser.err, errNoSession) || loser.result.Token != "" {
		t.Fatalf("first change: %v, second change: %v", winner.err, loser.err)
	}
	if protectedStatus(service, winner.result.Token) != http.StatusNoContent || sessionCount(t, service, owner.UserID) != 1 {
		t.Fatal("winner did not retain the only valid session")
	}
	if _, err := service.verifyCurrentPassword(ctx, owner, "first replacement password"); err != nil {
		t.Fatalf("winning password was overwritten: %v", err)
	}
}

func TestReauthenticationRollsBackUnusedProof(t *testing.T) {
	service, owner := claimedForRace(t)
	ctx := t.Context()
	setup, err := service.BeginTOTP(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCodeCustom(setup.Secret, time.Now(), totp.ValidateOpts{Period: config.TOTPPeriodSeconds, Digits: totpDigits, Algorithm: otp.AlgorithmSHA1})
	if err != nil {
		t.Fatal(err)
	}
	change, err := service.ConfirmTOTP(ctx, owner, code)
	if err != nil {
		t.Fatal(err)
	}
	owner = principalForToken(t, service, change.token)
	db := service.store.Database
	if _, err := db.Exec(`CREATE TRIGGER skip_renewal BEFORE UPDATE OF reauthenticated_at ON sessions BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	if err := service.Reauthenticate(ctx, owner, racePassword, "", change.codes[0]); !errors.Is(err, errNoSession) {
		t.Fatalf("zero-row renewal: %v", err)
	}
	if _, err := db.Exec("DROP TRIGGER skip_renewal"); err != nil {
		t.Fatal(err)
	}
	if err := service.Reauthenticate(ctx, owner, racePassword, "", change.codes[0]); err != nil {
		t.Fatalf("proof not available for retry: %v", err)
	}
}
