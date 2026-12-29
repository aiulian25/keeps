package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func openTemporary(t *testing.T) (*Store, string) {
	t.Helper()
	directory := t.TempDir()
	store, err := Open(context.Background(), filepath.Join(directory, "keeps.db"), filepath.Join(directory, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store, directory
}

func TestMigrationsApplyOnceAndConstraintsHold(t *testing.T) {
	store, directory := openTemporary(t)
	ctx := context.Background()

	version, err := store.SchemaVersion(ctx)
	if err != nil || version != LatestSchemaVersion() {
		t.Fatalf("version %d err %v", version, err)
	}

	store.Close()
	reopened, err := Open(ctx, filepath.Join(directory, "keeps.db"), filepath.Join(directory, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()

	database := reopened.Database
	if _, err := database.Exec(`INSERT INTO items (household_id, name, created_at, updated_at) VALUES (999, 'x', 'now', 'now')`); err == nil {
		t.Fatal("foreign key violation was accepted")
	}
	database.Exec(`INSERT INTO households (id, name, created_at) VALUES (1, 'Home', 'now')`)
	if _, err := database.Exec(`INSERT INTO items (household_id, name, paid_unit_minor, created_at, updated_at) VALUES (1, 'x', 100, 'now', 'now')`); err == nil {
		t.Fatal("price without currency was accepted")
	}
	if _, err := database.Exec(`INSERT INTO items (household_id, name, created_at, updated_at) VALUES (1, '   ', 'now', 'now')`); err == nil {
		t.Fatal("blank name was accepted")
	}
	if _, err := database.Exec(`INSERT INTO purchases (household_id, purchased_on, created_at) VALUES (1, '2024-03-12', 'now')`); err == nil {
		t.Fatal("purchase date without precision was accepted")
	}
	if _, err := database.Exec(`INSERT INTO purchases (household_id, created_at) VALUES (1, 'now')`); err != nil {
		t.Fatalf("purchase with unknown date rejected: %v", err)
	}
}

func TestNewerSchemaRefused(t *testing.T) {
	store, directory := openTemporary(t)
	store.Database.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (9999, 'now')`)
	store.Close()
	_, err := Open(context.Background(), filepath.Join(directory, "keeps.db"), "")
	if err != ErrSchemaTooNew {
		t.Fatalf("err = %v", err)
	}
}

func TestSnapshot(t *testing.T) {
	store, directory := openTemporary(t)
	destination := filepath.Join(directory, "copy.db")
	if err := store.Snapshot(context.Background(), destination); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(destination); err != nil || info.Size() == 0 {
		t.Fatalf("snapshot missing: %v", err)
	}
}

// Build the actual old schema so later migrations cannot leak into fixtures.
func priorStore(t *testing.T, version int) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "keeps.db")
	db, err := sql.Open("sqlite", path+connectionOptions)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := &Store{Database: db, path: path}
	if _, err := s.SchemaVersion(t.Context()); err != nil {
		t.Fatal(err)
	}
	migrations, err := availableMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if m.version > version {
			break
		}
		script, err := migrationFiles.ReadFile(migrationDirectory + "/" + m.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(script)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO schema_migrations(version,applied_at) VALUES (?,?)", m.version, Now()); err != nil {
			t.Fatal(err)
		}
	}
	return s, dir
}

func TestDisableProofMigrationPreservesExistingSessions(t *testing.T) {
	ctx := t.Context()
	s, dir := priorStore(t, 11)
	if _, err := s.Database.Exec(`
		INSERT INTO households(name,created_at) VALUES ('Home','now');
		INSERT INTO users(household_id,username,display_name,password_hash,webauthn_handle,created_at,updated_at)
			VALUES(1,'test','Test','test',randomblob(32),'now','now');
		INSERT INTO sessions(user_id,token_hash,csrf_token,created_at,last_seen_at,expires_at)
			VALUES(1,randomblob(32),'test','now','now','later');
		INSERT INTO totp_credentials VALUES(1,randomblob(32),1,42,'now');
		INSERT INTO recovery_codes(user_id,code_hash) VALUES(1,randomblob(32));
	`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(ctx, filepath.Join(dir, "keeps.db"), filepath.Join(dir, "backups"))
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	var kept, proofs int
	err = upgraded.Database.QueryRow(`SELECT count(*),(SELECT count(*) FROM totp_disable_proofs)
		FROM sessions JOIN totp_credentials USING(user_id) JOIN recovery_codes USING(user_id)
		WHERE enabled=1 AND last_used_step=42 AND used_at IS NULL`).Scan(&kept, &proofs)
	if err != nil || kept != 1 || proofs != 0 {
		t.Fatalf("retained %d, proofs %d, err %v", kept, proofs, err)
	}
}

func TestManagementGenerationMigration(t *testing.T) {
	old, dir := priorStore(t, 12)
	_, err := old.Database.Exec(`
 INSERT INTO households(name,created_at) VALUES ('Home','now');
 INSERT INTO users(household_id,username,display_name,password_hash,webauthn_handle,created_at,updated_at)
 VALUES(1,'test','Test','test',randomblob(32),'now','now');
 INSERT INTO sessions(id,user_id,token_hash,csrf_token,created_at,last_seen_at,expires_at) VALUES(42,1,randomblob(32),'test','now','now','later');
 INSERT INTO totp_credentials VALUES(1,randomblob(32),1,42,'now');
 INSERT INTO totp_disable_proofs SELECT token_hash,1,'now' FROM sessions;
 INSERT INTO passkeys(id,user_id,credential_id,credential_json,name,created_at) VALUES(98,1,x'00ff01','{ "id": "AP8B" }','Legacy','now');`)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(dir, "backup.db")
	if err := old.Snapshot(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{old.Path(), snapshot} {
		s, err := Open(t.Context(), path, "")
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var key, session string
		read := func() {
			t.Helper()
			err := s.Database.QueryRow(`SELECT p.generation,s.generation FROM passkeys p JOIN sessions s USING(user_id)
 JOIN totp_disable_proofs d ON d.token_hash=s.token_hash WHERE p.id=98 AND s.id=42 AND p.credential_id=x'00ff01' AND p.credential_json='{ "id": "AP8B" }'`).Scan(&key, &session)
			if err != nil || len(key) != 32 || len(session) != 32 || key == session {
				t.Fatalf("migration lost row data or generations: %v", err)
			}
		}
		read()
		k, v := key, session
		if err := s.Reopen(t.Context(), ""); err != nil {
			t.Fatal(err)
		}
		read()
		if key != k || session != v {
			t.Fatal("generation changed on reopen")
		}
	}
}
