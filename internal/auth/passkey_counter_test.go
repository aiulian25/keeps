package auth

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"testing"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
	"github.com/go-webauthn/webauthn/protocol/webauthncose"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/aiulian25/keeps/internal/store"
)

// A disposable discoverable credential. Sign each fresh server challenge
// with an ephemeral key so the library verifies the counter and flags too.
type counterFixture struct {
	s          *Service
	principal  Principal
	key        ed25519.PrivateKey
	id, handle []byte
}

func newCounterFixture(t *testing.T, eligible bool) counterFixture {
	t.Helper()
	s, p := claimedForRace(t)
	user, err := s.loadPasskeyUser(t.Context(), "id = ?", p.UserID)
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	publicKey, err := webauthncbor.Marshal(map[int]any{1: webauthncose.OctetKey, 3: webauthncose.AlgEdDSA, -1: webauthncose.Ed25519, -2: []byte(pub)})
	if err != nil {
		t.Fatal(err)
	}
	c := webauthn.Credential{ID: []byte("test-credential"), PublicKey: publicKey, Flags: webauthn.CredentialFlags{UserPresent: true, UserVerified: true, BackupEligible: eligible}}
	// Existing records need not match the current encoder's whitespace.
	encoded, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.store.Database.Exec(`INSERT INTO passkeys(user_id,credential_id,credential_json,name,created_at) VALUES (?,?,?,?,?)`, p.UserID, c.ID, string(encoded), "test", store.Now())
	if err != nil {
		t.Fatal(err)
	}
	return counterFixture{s, p, key, c.ID, user.handle}
}

func (f counterFixture) assertion(t *testing.T, count uint32, backup protocol.AuthenticatorFlags) (string, []byte) {
	t.Helper()
	return f.assertionForOrigin(t, count, backup, "http://localhost", "localhost")
}

func (f counterFixture) assertionForOrigin(t *testing.T, count uint32, backup protocol.AuthenticatorFlags, origin, rpID string) (string, []byte) {
	t.Helper()
	start, err := f.s.BeginPasskeyLogin(t.Context(), raceClient)
	if err != nil {
		t.Fatal(err)
	}
	challenge := start.Options.(*protocol.CredentialAssertion).Response.Challenge
	client, err := json.Marshal(protocol.CollectedClientData{Type: protocol.AssertCeremony, Challenge: challenge.String(), Origin: origin})
	if err != nil {
		t.Fatal(err)
	}
	rp := sha256.Sum256([]byte(rpID))
	flags := protocol.FlagUserPresent | protocol.FlagUserVerified | backup
	data := binary.BigEndian.AppendUint32(append(rp[:], byte(flags)), count)
	hash := sha256.Sum256(client)
	var response protocol.CredentialAssertionResponse
	response.RawID = f.id
	response.ID = response.RawID.String()
	response.Type = "public-key"
	response.AssertionResponse.ClientDataJSON = client
	response.AssertionResponse.AuthenticatorData = data
	response.AssertionResponse.UserHandle = f.handle
	response.AssertionResponse.Signature = ed25519.Sign(f.key, append(data, hash[:]...))
	body, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	return start.ChallengeID, body
}

func (f counterFixture) login(t *testing.T, count uint32, flags protocol.AuthenticatorFlags) (SignInResult, error) {
	t.Helper()
	id, body := f.assertion(t, count, flags)
	return f.s.FinishPasskeyLogin(t.Context(), id, body, raceUserAgent, raceClient)
}

func (f counterFixture) check(t *testing.T, count uint32, backed, warned bool, logins int) {
	t.Helper()
	user, err := f.s.loadPasskeyUser(t.Context(), "id = ?", f.principal.UserID)
	if err != nil {
		t.Fatal(err)
	}
	c := user.credentials[0]
	if c.Authenticator.SignCount != count || c.Flags.BackupState != backed || c.Authenticator.CloneWarning != warned || !bytes.Equal(c.ID, f.id) {
		t.Fatalf("stored counter=%d backup=%t warning=%t", c.Authenticator.SignCount, c.Flags.BackupState, c.Authenticator.CloneWarning)
	}
	var events, detailed, sessions int
	err = f.s.store.Database.QueryRow(`SELECT count(*),count(nullif(detail,'')),(SELECT count(*) FROM sessions) FROM audit_events WHERE kind='passkey_counter_warning' AND user_id=? AND household_id=?`, f.principal.UserID, f.principal.HouseholdID).Scan(&events, &detailed, &sessions)
	want := 0
	if warned {
		want = 1
	}
	if err != nil || events != want || detailed != 0 || sessions != 1+logins {
		t.Fatalf("warnings=%d want %d, detailed events=%d sessions=%d err=%v", events, want, detailed, sessions, err)
	}
}

func TestPasskeyCounterHistory(t *testing.T) {
	f := newCounterFixture(t, true)
	for i, step := range []struct {
		reported, stored uint32
		backed, warned   bool
	}{
		{0, 0, false, false}, {4, 4, true, false}, {4, 4, false, true}, {2, 4, true, true}, {5, 5, true, true},
	} {
		flags := protocol.FlagBackupEligible
		if step.backed {
			flags |= protocol.FlagBackupState
		}
		result, err := f.login(t, step.reported, flags)
		if err != nil || result.Token == "" {
			t.Fatalf("step %d: %v", i, err)
		}
		f.check(t, step.stored, step.backed, step.warned, i+1)
	}
}

func TestPasskeyCounterInvalidFlags(t *testing.T) {
	f := newCounterFixture(t, false)
	for _, flags := range []protocol.AuthenticatorFlags{protocol.FlagBackupEligible, protocol.FlagBackupState} {
		result, err := f.login(t, 3, flags)
		if !errors.Is(err, ErrPasskeyRejected) || result.Token != "" {
			t.Fatalf("flags %v: %v", flags, err)
		}
		f.check(t, 0, false, false, 0)
	}
}

// Pause an actual verified assertion just before its write transaction.
func (f counterFixture) pending(t *testing.T) func() (SignInResult, error) {
	t.Helper()
	ctx := t.Context()
	id, body := f.assertion(t, 2, protocol.FlagBackupEligible)
	session, err := f.s.takeChallenge(ctx, id, ceremonyLogin, 0)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(body)
	if err != nil {
		t.Fatal(err)
	}
	user, err := f.s.loadPasskeyUser(ctx, "id = ?", f.principal.UserID)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := f.s.passkeys.webauthn.ValidateDiscoverableLogin(func([]byte, []byte) (webauthn.User, error) { return user, nil }, session, parsed)
	if err != nil {
		t.Fatal(err)
	}
	return func() (SignInResult, error) {
		return f.s.commitPasskeyLogin(ctx, user, verified, raceUserAgent, raceClient)
	}
}

func TestPasskeyCounterReversedCompletion(t *testing.T) {
	f := newCounterFixture(t, true)
	finish := f.pending(t)
	if _, err := f.login(t, 9, protocol.FlagBackupEligible|protocol.FlagBackupState); err != nil {
		t.Fatal(err)
	}
	result, err := finish()
	if !errors.Is(err, ErrPasskeyChallenge) || result.Token != "" {
		t.Errorf("stale completion: %v", err)
	}
	f.check(t, 9, true, false, 1)
}

func TestPasskeyCounterRemoved(t *testing.T) {
	f := newCounterFixture(t, true)
	finish := f.pending(t)
	if _, err := f.s.store.Database.Exec("DELETE FROM passkeys WHERE credential_id=?", f.id); err != nil {
		t.Fatal(err)
	}
	result, err := finish()
	var sessions int
	if err == nil || result.Token != "" {
		t.Fatal("issued session for removed key")
	}
	if err := f.s.store.Database.QueryRow("SELECT count(*) FROM sessions").Scan(&sessions); err != nil || sessions != 1 {
		t.Fatalf("sessions=%d err=%v", sessions, err)
	}
}

func TestPasskeyCounterWarningRollback(t *testing.T) {
	f := newCounterFixture(t, true)
	if _, err := f.login(t, 6, protocol.FlagBackupEligible); err != nil {
		t.Fatal(err)
	}
	_, err := f.s.store.Database.Exec(`CREATE TRIGGER fail_warning BEFORE INSERT ON audit_events
 WHEN NEW.kind='passkey_counter_warning' BEGIN SELECT RAISE(ABORT,'audit unavailable'); END`)
	if err != nil {
		t.Fatal(err)
	}
	result, err := f.login(t, 0, protocol.FlagBackupEligible|protocol.FlagBackupState)
	if err == nil || result.Token != "" {
		t.Fatal("warning failure did not abort login")
	}
	f.check(t, 6, false, false, 1)
	if _, err := f.s.store.Database.Exec("DROP TRIGGER fail_warning"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.login(t, 0, protocol.FlagBackupEligible|protocol.FlagBackupState); err != nil {
		t.Fatal(err)
	}
	f.check(t, 6, true, true, 2)
}
