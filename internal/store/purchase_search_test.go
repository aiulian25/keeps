package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestSellerSearchUpgradeFromSchemaTen(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "keeps.db")
	old, err := sql.Open("sqlite", path+connectionOptions)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if _, err := (&Store{Database: old}).SchemaVersion(ctx); err != nil {
		t.Fatal(err)
	}
	migrations, err := availableMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if m.version > 10 {
			break
		}
		script, err := migrationFiles.ReadFile(migrationDirectory + "/" + m.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := old.Exec(string(script)); err != nil {
			t.Fatal(err)
		}
		if _, err := old.Exec("INSERT INTO schema_migrations VALUES (?, ?)", m.version, Now()); err != nil {
			t.Fatal(err)
		}
	}
	// A kept its old indexed seller when B joined. C's joining sibling
	// has since been purged. Deleted items have no search entry.
	_, err = old.Exec(`INSERT INTO households (id, name, created_at) VALUES (1, 'Home', 'now');
		INSERT INTO purchases (id, household_id, seller, created_at) VALUES (1, 1, 'South', 'now'), (2, 1, 'West', 'now');
		INSERT INTO items (id, household_id, name, purchase_id, revision, created_at, updated_at, deleted_at)
			VALUES (1, 1, 'A', 1, 7, 'then', 'then', NULL), (2, 1, 'B', 1, 1, 'then', 'then', NULL),
			       (3, 1, 'C', 2, 2, 'then', 'then', NULL), (4, 1, 'D', 1, 3, 'then', 'then', 'later');
		INSERT INTO items_search (rowid, name, seller, groups)
			VALUES (1, 'A', 'North', 'Kitchen'), (2, 'B', 'South', 'Office'), (3, 'C', '', 'Garage')`)
	if err != nil {
		t.Fatal(err)
	}
	checkSearch := func(db *sql.DB, term, want string) {
		t.Helper()
		var ids string
		err := db.QueryRow(`SELECT coalesce(group_concat(rowid ORDER BY rowid), '')
			FROM items_search WHERE items_search MATCH ?`, term).Scan(&ids)
		if err != nil || ids != want {
			t.Errorf("search %q returned %q, want %q: %v", term, ids, want, err)
		}
	}
	checkSearch(old, "North", "1")
	checkSearch(old, "South", "2")
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(ctx, path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	checkUpgrade := func() {
		t.Helper()
		checkSearch(db.Database, "North", "")
		checkSearch(db.Database, "South", "1,2")
		checkSearch(db.Database, "West", "3")
		checkSearch(db.Database, "Kitchen", "1")
		var count int
		err := db.Database.QueryRow(`SELECT count(*) FROM items WHERE id = 1 AND revision = 7 AND updated_at = 'then'`).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("upgrade changed the original item: %v", err)
		}
	}
	checkUpgrade()
	if err := db.Reopen(ctx, ""); err != nil {
		t.Fatal(err)
	}
	checkUpgrade()
}
