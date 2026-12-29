package items

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/aiulian25/keeps/internal/store"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestSiblingIndexFailureRollsBackJoin(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "keeps.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Database.Exec(`INSERT INTO households (id, name, created_at) VALUES (1, 'Home', 'now');
		INSERT INTO users (id, household_id, username, display_name, password_hash, webauthn_handle, created_at, updated_at)
			VALUES (1, 1, 'a', 'A', 'x', X'01', 'now', 'now')`); err != nil {
		t.Fatal(err)
	}
	service := NewService(db)
	a, err := service.Create(ctx, 1, 1, "", Input{Name: "A", Seller: "North"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	input := Input{Name: "B", PurchaseID: a.PurchaseID, Seller: "South"}
	// Reject A's replacement in the FTS5 content table, then reject B's
	// insertion after A has already been refreshed. Both must roll back.
	for _, target := range []struct{ name, comparison string }{{"sibling", "="}, {"joining item", "!="}} {
		trigger := fmt.Sprintf(`CREATE TRIGGER reject_index BEFORE INSERT ON items_search_content
			WHEN NEW.id %s %d BEGIN SELECT RAISE(ABORT, 'index failure'); END`, target.comparison, a.ID)
		if _, err := db.Database.Exec(trigger); err != nil {
			t.Fatal(err)
		}
		_, err := service.Create(ctx, 1, 1, "join", input, nil)
		var sqlErr *sqlite.Error
		if !errors.As(err, &sqlErr) || sqlErr.Code() != sqlite3.SQLITE_CONSTRAINT_TRIGGER {
			t.Fatalf("expected an indexing error for %s, got %v", target.name, err)
		}
		original, err := service.Get(ctx, 1, a.ID)
		if err != nil || original.Seller != "North" || original.Revision != a.Revision || len(original.SharedWith) != 0 {
			t.Fatalf("failed join changed A: seller %q, revision %d, siblings %v, err %v", original.Seller, original.Revision, original.SharedWith, err)
		}
		var count, keys, north, south int
		err = db.Database.QueryRow(`SELECT (SELECT count(*) FROM items), (SELECT count(*) FROM idempotency_keys),
			(SELECT count(*) FROM items_search WHERE items_search MATCH 'North' AND rowid = ?),
			(SELECT count(*) FROM items_search WHERE items_search MATCH 'South')`, a.ID).Scan(&count, &keys, &north, &south)
		if err != nil || count != 1 || keys != 0 || north != 1 || south != 0 {
			t.Fatalf("after rollback: items %d, keys %d, North %d, South %d, err %v", count, keys, north, south, err)
		}
		if _, err := db.Database.Exec("DROP TRIGGER reject_index"); err != nil {
			t.Fatal(err)
		}
	}
	b, err := service.Create(ctx, 1, 1, "join", input, nil)
	if err != nil || b.PurchaseID != a.PurchaseID || b.Seller != "South" {
		t.Fatalf("retry: purchase %d, seller %q, err %v", b.PurchaseID, b.Seller, err)
	}
}
