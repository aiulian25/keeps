package main

import (
	"bytes"
	"database/sql"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/aiulian25/keeps/internal/auth"
	"github.com/aiulian25/keeps/internal/config"
	"github.com/aiulian25/keeps/internal/server"
)

// Each fault travels inside a real encrypted backup. The migration marker
// makes Open replay an existing table after staging passes integrity checks.
const (
	failRestoreOpen    = "DELETE FROM schema_migrations WHERE version >= 9"
	failRestoreSignOut = "CREATE TRIGGER reject_signout BEFORE DELETE ON sessions BEGIN SELECT RAISE(ABORT, 'signout fault'); END"
	failRestoreEvent   = "CREATE TRIGGER reject_event BEFORE INSERT ON audit_events WHEN NEW.kind = 'restore_completed' BEGIN SELECT RAISE(ABORT, 'event fault'); END"
)

func TestRestoreCommand(t *testing.T) {
	// Run the actual CLI entry point in a child so we can assert the exit
	// status and messages without changing the parent process's environment.
	if os.Getenv("KEEPS_TEST_RESTORE_CLI") == "1" {
		if flag.NArg() != 3 || flag.Arg(1) != "--identity-file" {
			t.Fatal("missing restore fixture arguments")
		}
		os.Args = append([]string{os.Args[0], "restore"}, flag.Args()...)
		main()
		return
	}

	for _, test := range []struct {
		name, fault, cause string
	}{
		{"open", failRestoreOpen, "migration 0009_item_units.sql"},
		{"signout", failRestoreSignOut, "signout fault"},
		{"challenge cleanup", "CREATE TRIGGER reject_challenge BEFORE DELETE ON webauthn_challenges BEGIN SELECT RAISE(ABORT, 'challenge fault'); END", "challenge fault"},
		{"event", failRestoreEvent, "event fault"},
		{"success", "", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			source, incoming := seedRestoreInventory(t, t.TempDir(), "incoming", test.fault)
			arguments := writeRestoreArchive(t, source)

			t.Run("existing", func(t *testing.T) {
				data := t.TempDir()
				previous, original := seedRestoreInventory(t, data, "original", "")
				if err := previous.Close(); err != nil {
					t.Fatal(err)
				}
				output, rollback := runRestoreCLI(t, data, arguments, test.cause)
				if test.fault == "" {
					incoming.check(t, data, 0, 1)
					original.check(t, rollback, 2, 0)
					return
				}
				original.check(t, data, 2, 0)
				if rollback != "" || !strings.Contains(output, "put back and checked") {
					t.Fatalf("expected checked rollback, remaining directory %q: %s", rollback, output)
				}
			})

			t.Run("fresh", func(t *testing.T) {
				data := t.TempDir()
				output, rollback := runRestoreCLI(t, data, arguments, test.cause)
				if test.fault == "" {
					incoming.check(t, data, 0, 1)
					return
				}
				checkRecoveryInstructions(t, data, output, rollback)
				if !strings.Contains(output, "no previous database") {
					t.Fatalf("missing fresh target instructions: %s", output)
				}
				// No previous installation exists. Failed finalization must
				// leave the staged authentication state intact behind the gate.
				incoming.check(t, data, 2, 0)
			})
		})
	}
}

func TestRestoreCommandUnconfirmed(t *testing.T) {
	source, incoming := seedRestoreInventory(t, t.TempDir(), "incoming", failRestoreEvent)
	arguments := writeRestoreArchive(t, source)

	t.Run("missing previous key", func(t *testing.T) {
		data := t.TempDir()
		previous, _ := seedRestoreInventory(t, data, "original", "")
		if err := previous.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(restoreKeyPath(data)); err != nil {
			t.Fatal(err)
		}
		output, rollback := runRestoreCLI(t, data, arguments, "event fault")
		checkRecoveryInstructions(t, data, output, rollback)
		incoming.check(t, data, 2, 0)
		if _, err := os.Stat(filepath.Join(rollback, config.DatabaseFileName)); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("reopen failed", func(t *testing.T) {
		data := t.TempDir()
		previous, original := seedRestoreInventory(t, data, "original", "UPDATE schema_migrations SET version = 999999 WHERE version = 1")
		if err := previous.Close(); err != nil {
			t.Fatal(err)
		}
		output, rollback := runRestoreCLI(t, data, arguments, "event fault")
		checkRecoveryInstructions(t, data, output, rollback)
		original.check(t, data, 2, 0)
		if !strings.Contains(output, "newer version") || strings.Contains(output, "a copy is kept") {
			t.Fatalf("misleading reopen failure: %s", output)
		}
	})
}

func runRestoreCLI(t *testing.T, data string, arguments []string, failure string) (output, rollback string) {
	t.Helper()
	args := append([]string{"-test.run=^TestRestoreCommand$", "--"}, arguments...)
	cmd := exec.CommandContext(t.Context(), os.Args[0], args...)
	cmd.Env = []string{"KEEPS_TEST_RESTORE_CLI=1", "APP_ORIGIN=https://keeps.example.com", "KEEPS_DATA_DIR=" + data, "TMPDIR=" + t.TempDir()}
	result, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	output = string(result)
	dirs, err := filepath.Glob(filepath.Join(data, "rollback-*"))
	if err != nil || len(dirs) > 1 {
		t.Fatalf("rollback directories %v: %v", dirs, err)
	}
	if len(dirs) == 1 {
		rollback = dirs[0]
	}
	code := cmd.ProcessState.ExitCode()
	signedOut := strings.Contains(output, "Everyone has been signed out")
	if failure == "" {
		if code != 0 || !signedOut || rollback == "" || !strings.Contains(output, rollback) {
			t.Fatalf("expected success and rollback path, exit %d: %s", code, output)
		}
	} else if code != 1 || signedOut || !strings.Contains(output, failure) {
		t.Fatalf("expected %s, exit %d: %s", failure, code, output)
	}
	return output, rollback
}

func checkRecoveryInstructions(t *testing.T, data, output, rollback string) {
	t.Helper()
	if rollback == "" || !strings.Contains(output, rollback) || !strings.Contains(output, "data directory "+data) ||
		!strings.Contains(output, "Do not start Keeps") || !strings.Contains(output, "docs/recovery.md") || strings.Contains(output, "put back and checked") {
		t.Fatalf("need explicit live and rollback locations, got %q: %s", rollback, output)
	}
}

type restoreInventory struct {
	name     string
	key      []byte
	document string
}

func restoreKeyPath(dir string) string {
	return filepath.Join(dir, config.KeyDirectoryName, config.InstanceKeyFileName)
}

func openRestoreApp(t *testing.T, dir string) *server.Application {
	t.Helper()
	cfg, err := config.Load(func(key string) (string, bool) {
		value, ok := map[string]string{config.EnvironmentOrigin: "https://keeps.example.com", config.EnvironmentDataDirectory: dir}[key]
		return value, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	app, err := server.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close() })
	return app
}

func seedRestoreInventory(t *testing.T, dir, name, fault string) (*server.Application, restoreInventory) {
	t.Helper()
	app := openRestoreApp(t, dir)
	db := app.Store.Database
	_, err := db.Exec(`INSERT INTO households (id,name,created_at) VALUES (1,'Test','now');
		INSERT INTO users (id, household_id, username, display_name, password_hash, webauthn_handle, created_at, updated_at)
			VALUES (1,1,'test','Test','unused',X'01','now','now');
		INSERT INTO sessions (user_id,token_hash,csrf_token,created_at,last_seen_at,expires_at)
			VALUES (1,X'01','one','now','now','later'), (1,X'02','two','now','now','later');
		INSERT INTO recovery_capabilities(code_hash,expires_at) VALUES(randomblob(32),'2099-01-01T00:00:00Z');
		INSERT INTO webauthn_challenges(id,user_id,ceremony,session_json,expires_at) VALUES
			('login',NULL,'login','{}','2099-01-01T00:00:00Z'),
			('registration',1,'registration','{}','2099-01-01T00:00:00Z');
		INSERT INTO totp_credentials(user_id,encrypted_secret,enabled,last_used_step,created_at)
			VALUES(1,X'1234',1,42,'now');
		INSERT INTO recovery_codes(user_id,code_hash,used_at) VALUES(1,X'01',NULL),(1,X'02','used');
		INSERT INTO passkeys(user_id,credential_id,credential_json,name,created_at) VALUES(1,X'03','{"id":"Aw=="}','fixture','now');
		INSERT INTO items (id,household_id,name,created_at,updated_at) VALUES (1,1,?,'now','now')`, name)
	if err != nil {
		t.Fatal(err)
	}
	document := "%PDF-1.4\n" + name + "\n%%EOF"
	file, err := app.Attachments.Save(t.Context(), 1, "document", "proof.pdf", "application/pdf", strings.NewReader(document))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO item_attachments (item_id, attachment_id) VALUES (1,?)", file.ID); err != nil {
		t.Fatal(err)
	}
	if fault != "" {
		if _, err := db.Exec(fault); err != nil {
			t.Fatal(err)
		}
	}
	key, err := os.ReadFile(restoreKeyPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	return app, restoreInventory{name, key, document}
}

func writeRestoreArchive(t *testing.T, source *server.Application) []string {
	t.Helper()
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	key := filepath.Join(dir, "identity.txt")
	if err := os.WriteFile(key, []byte(identity.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	manifest, err := source.WriteBackup(t.Context(), &archive, identity.Recipient())
	if err != nil || !manifest.Complete() {
		t.Fatalf("incomplete test backup: %v", err)
	}
	path := filepath.Join(dir, "backup.age")
	if err := os.WriteFile(path, archive.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{path, "--identity-file", key}
}

func (want restoreInventory) check(t *testing.T, dir string, sessions, events int) {
	t.Helper()
	// Read-only mode prevents validation from silently creating a database or key.
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, config.DatabaseFileName)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var name, blob string
	var gotSessions, gotEvents int
	err = db.QueryRow(`SELECT name, storage_key, (SELECT count(*) FROM sessions),
		(SELECT count(*) FROM audit_events WHERE kind='restore_completed')
		FROM items JOIN item_attachments x ON x.item_id=items.id JOIN attachments a ON a.id=x.attachment_id`).Scan(&name, &blob, &gotSessions, &gotEvents)
	if err != nil {
		t.Fatal(err)
	}
	if name != want.name || gotSessions != sessions || gotEvents != events {
		t.Fatalf("got item %q, %d sessions, %d events, want %q, %d, %d", name, gotSessions, gotEvents, want.name, sessions, events)
	}
	var resets, challenges, durable int
	err = db.QueryRow(`SELECT (SELECT count(*) FROM recovery_capabilities),
		(SELECT count(*) FROM webauthn_challenges),
		(SELECT count(*) FROM users WHERE password_hash='unused') +
		(SELECT count(*) FROM totp_credentials WHERE encrypted_secret=X'1234' AND enabled=1 AND last_used_step=42) +
		(SELECT count(*) FROM passkeys WHERE credential_id=X'03' AND credential_json='{"id":"Aw=="}') +
		(SELECT count(*) FROM recovery_codes WHERE (code_hash=X'01' AND used_at IS NULL) OR (code_hash=X'02' AND used_at='used'))`).Scan(&resets, &challenges, &durable)
	wantResets, wantChallenges := 1, 2
	if events == 1 {
		wantResets, wantChallenges = 0, 0
	}
	if err != nil || resets != wantResets || challenges != wantChallenges || durable != 5 {
		t.Fatalf("reset grants %d, challenges %d, durable records %d, restore events %d: %v", resets, challenges, durable, events, err)
	}
	key, err := os.ReadFile(restoreKeyPath(dir))
	if err != nil || !bytes.Equal(key, want.key) {
		t.Fatalf("%s instance key missing or changed: %v", want.name, err)
	}
	document, err := os.ReadFile(filepath.Join(dir, config.BlobDirectoryName, blob[:2], blob))
	if err != nil || string(document) != want.document {
		t.Fatalf("%s document missing or wrong: %v", want.name, err)
	}
}

func TestRestoreCommandRequiresFreshAuthentication(t *testing.T) {
	ctx := t.Context()
	source := openRestoreApp(t, t.TempDir())
	setup, err := source.Auth.EnsureSetupCode(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	const password = "a disposable test password"
	if _, _, err := source.Auth.Claim(ctx, auth.ClaimRequest{SetupCode: setup, HouseholdName: "Home", Username: "alex", Password: password, ClientAddress: "localhost"}); err != nil {
		t.Fatal(err)
	}
	reset, err := source.Auth.IssueRecoveryCapability(ctx)
	if err != nil {
		t.Fatal(err)
	}
	signIn := func(app *server.Application) string {
		t.Helper()
		result, err := app.Auth.SignInWithPassword(ctx, "alex", password, "restore test", "localhost")
		if err != nil {
			t.Fatal(err)
		}
		return result.Token
	}
	status := func(app *server.Application, token string) int {
		t.Helper()
		handler, err := app.Handler()
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodGet, "https://keeps.example.com/api/v1/account", nil)
		request.AddCookie(&http.Cookie{Name: "__Host-keeps_session", Value: token})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request)
		return w.Code
	}
	token := signIn(source)
	if status(source, token) != http.StatusOK {
		t.Fatal("fixture session was not valid before backup")
	}
	var owner auth.Principal
	if err := source.Store.Database.QueryRow("SELECT id FROM users WHERE username='alex'").Scan(&owner.UserID); err != nil {
		t.Fatal(err)
	}
	start, err := source.Auth.BeginPasskeyLogin(ctx, "localhost")
	if err != nil {
		t.Fatal(err)
	}
	reg, err := source.Auth.BeginPasskeyRegistration(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	runRestoreCLI(t, data, writeRestoreArchive(t, source), "")
	app := openRestoreApp(t, data)
	if status(app, token) != http.StatusUnauthorized {
		t.Fatal("archived session retained access")
	}
	if _, err := app.Auth.RecoverAdministrator(ctx, reset, "a new disposable test password", "test", "localhost"); !errors.Is(err, auth.ErrRecoveryInvalid) {
		t.Fatalf("archived reset: %v", err)
	}
	if status(app, signIn(app)) != http.StatusOK {
		t.Fatal("fresh password login failed")
	}
	if _, err := app.Auth.FinishPasskeyLogin(ctx, start.ChallengeID, nil, "", "localhost"); !errors.Is(err, auth.ErrPasskeyChallenge) {
		t.Fatalf("old login challenge: %v", err)
	}
	if err := app.Auth.FinishPasskeyRegistration(ctx, owner, reg.ChallengeID, "test", nil); !errors.Is(err, auth.ErrPasskeyChallenge) {
		t.Fatalf("old registration challenge: %v", err)
	}
	if _, err := app.Auth.BeginPasskeyLogin(ctx, "localhost"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.Auth.BeginPasskeyRegistration(ctx, owner); err != nil {
		t.Fatal(err)
	}
}
