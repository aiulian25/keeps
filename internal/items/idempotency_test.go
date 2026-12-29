package items

import (
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aiulian25/keeps/internal/httpapi"
	"github.com/aiulian25/keeps/internal/store"
)

func TestSaveLookupErrorIsNotAMiss(t *testing.T) {
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "keeps.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Database.Exec("ALTER TABLE idempotency_keys RENAME TO unavailable"); err != nil {
		t.Fatal(err)
	}
	// A missed lookup would continue to validation and mask the database error.
	_, err = NewService(db).Create(t.Context(), 1, 1, "retry", Input{}, nil)
	if err == nil || !strings.Contains(err.Error(), "idempotency_keys") {
		t.Fatalf("expected a failed replay lookup, got %v", err)
	}
}

func TestSaveRetryAcrossSchemaNineUpgrade(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "keeps.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err := (&store.Store{Database: old}).SchemaVersion(ctx); err != nil {
		t.Fatal(err)
	}
	scripts, err := filepath.Glob("../store/migrations/000[1-9]_*.sql")
	if err != nil || len(scripts) != 9 {
		t.Fatalf("schema 9 migrations: %v, %v", scripts, err)
	}
	for i, name := range scripts {
		script, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := old.Exec(string(script)); err != nil {
			t.Fatal(err)
		}
		if _, err := old.Exec("INSERT INTO schema_migrations VALUES (?, ?)", i+1, store.Now()); err != nil {
			t.Fatal(err)
		}
	}
	// The old table had no operation scope. One ID was reused, and the
	// manual handler stored only the first 100 bytes of the other key.
	prefix := strings.Repeat("x", 100)
	_, err = old.Exec(`INSERT INTO households (id, name, created_at) VALUES (1, 'Home', 'now');
		INSERT INTO users (id, household_id, username, display_name, password_hash, webauthn_handle, created_at, updated_at)
			VALUES (1, 1, 'a', 'A', 'x', X'01', 'now', 'now'), (2, 1, 'b', 'B', 'x', X'02', 'now', 'now');
		INSERT INTO items (id, household_id, name, created_at, updated_at)
			VALUES (1, 1, 'Lamp', 'now', 'now'), (2, 1, 'Clock', 'now', 'now');
		INSERT INTO idempotency_keys VALUES (1, 'legacy', 2, 'now'), (1, ?, 1, 'now');
		DELETE FROM items WHERE id = 2;
		INSERT INTO items (household_id, name, created_at, updated_at) VALUES (1, 'Replacement', 'now', 'now')`, prefix)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := store.Open(ctx, path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	service := NewService(db)
	for _, key := range []string{"legacy", prefix, prefix + "-full"} {
		item, err := service.Create(ctx, 1, 1, key, Input{Name: "Retry"}, nil)
		var problem *httpapi.Error
		if !errors.As(err, &problem) || problem.Status != http.StatusGone || item.ID != 0 {
			t.Errorf("ambiguous legacy key %q returned item %d, %v", key, item.ID, err)
		}
	}
	input := Input{Name: "Desk"}
	first, err := service.Create(ctx, 1, 2, "legacy", input, nil)
	if err != nil || first.Name != input.Name {
		t.Fatalf("independent user: %q, %v", first.Name, err)
	}
	result, err := db.Database.Exec("UPDATE idempotency_keys SET created_at = ? WHERE user_id = 2", store.FormatTime(time.Now().Add(-48*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("backdated %d keys, want one: %v", n, err)
	}
	again, err := service.Create(ctx, 1, 2, "legacy", input, nil)
	if err != nil || again.ID != first.ID {
		t.Fatalf("48-hour replay returned %d, want %d: %v", again.ID, first.ID, err)
	}
	var count int
	if err := db.Database.QueryRow("SELECT count(*) FROM items").Scan(&count); err != nil || count != 3 {
		t.Fatalf("expected two existing items and one new one, got %d: %v", count, err)
	}
}
