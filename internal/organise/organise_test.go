package organise

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/aiulian25/keeps/internal/store"
)

func groupTestStore(t *testing.T) *store.Store {
	t.Helper()
	database, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "keeps.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	_, err = database.Database.Exec(`INSERT INTO households (id, name, created_at) VALUES (1, 'Home', 'then');
		INSERT INTO rooms (id, household_id, name, created_at) VALUES (1, 1, 'Kitchen', 'then'), (2, 1, 'Study', 'then');
		INSERT INTO categories (id, household_id, name, created_at) VALUES (1, 1, 'Appliances', 'then'), (2, 1, 'Tools', 'then');
		INSERT INTO items (id, household_id, name, room_id, category_id, created_at, updated_at)
			VALUES (1, 1, 'Kettle', 1, 1, 'then', 'then'), (2, 1, 'Toaster', 1, 1, 'then', 'then'),
			       (3, 1, 'Drill', 2, 2, 'then', 'then')`)
	if err != nil {
		t.Fatal(err)
	}
	return database
}

func TestFailedReindexRollsBackRenameAndDelete(t *testing.T) {
	ctx := t.Context()
	database := groupTestStore(t)
	unavailable := errors.New("index unavailable")
	failing := NewService(database, func(ctx context.Context, tx *sql.Tx, _ []int64) error {
		var bumped int
		err := tx.QueryRowContext(ctx, `SELECT count(*) FROM items WHERE id IN (1, 2) AND revision = 2 AND updated_at != 'then'`).Scan(&bumped)
		if err != nil || bumped != 2 {
			t.Errorf("before reindex: %d members advanced, want 2: %v", bumped, err)
		}
		return unavailable
	})

	err := database.Transaction(ctx, func(transaction *sql.Tx) error {
		_, err := failing.Rename(ctx, transaction, 1, "rooms", 1, "Galley")
		return err
	})
	if !errors.Is(err, unavailable) {
		t.Fatalf("rename: %v", err)
	}
	for _, to := range []int64{0, 2} {
		if err := failing.Delete(ctx, 1, "rooms", 1, to); !errors.Is(err, unavailable) {
			t.Fatalf("delete with reassignTo=%d: %v", to, err)
		}
	}
	var unchanged int
	err = database.Database.QueryRow(`SELECT count(*) FROM items i JOIN rooms r ON r.id = i.room_id
		WHERE i.id IN (1, 2) AND r.id = 1 AND r.name = 'Kitchen' AND i.revision = 1 AND i.updated_at = 'then'`).Scan(&unchanged)
	if err != nil || unchanged != 2 {
		t.Fatalf("after rollback: %d unchanged room members, want 2: %v", unchanged, err)
	}
}

func TestGroupChangesAdvanceOnlyMembersOnce(t *testing.T) {
	for _, tc := range []struct{ kind, change string }{
		{"rooms", "case-only rename"}, {"rooms", "reassign"}, {"categories", "reassign"},
	} {
		t.Run(tc.kind+"/"+tc.change, func(t *testing.T) {
			ctx := t.Context()
			db := groupTestStore(t)
			var indexed []int64
			s := NewService(db, func(_ context.Context, _ *sql.Tx, ids []int64) error {
				indexed = append(indexed, ids...)
				return nil
			})
			if tc.change == "reassign" {
				if err := s.Delete(ctx, 1, tc.kind, 1, 2); err != nil {
					t.Fatal(err)
				}
				var moved int
				err := db.Database.QueryRow("SELECT count(*) FROM items WHERE " + definitions[Kind(tc.kind)].itemColumn + " = 2").Scan(&moved)
				if err != nil || moved != 3 {
					t.Fatalf("destination now has %d items: %v", moved, err)
				}
			} else {
				rename := func(name string) error {
					return db.Transaction(ctx, func(tx *sql.Tx) error {
						_, err := s.Rename(ctx, tx, 1, tc.kind, 1, name)
						return err
					})
				}
				if err := rename(" Kitchen  "); err != nil || len(indexed) != 0 {
					t.Fatalf("unchanged name reindexed %v: %v", indexed, err)
				}
				var changed int
				err := db.Database.QueryRow(`SELECT count(*) FROM items WHERE revision != 1 OR updated_at != 'then'`).Scan(&changed)
				if err != nil || changed != 0 {
					t.Fatalf("unchanged name touched %d items: %v", changed, err)
				}
				if err := rename("KITCHEN"); err != nil {
					t.Fatal(err)
				}
				var name string
				if err := db.Database.QueryRow("SELECT name FROM rooms WHERE id = 1").Scan(&name); err != nil || name != "KITCHEN" {
					t.Fatalf("case-only rename stored %q: %v", name, err)
				}
			}
			slices.Sort(indexed)
			if !slices.Equal(indexed, []int64{1, 2}) {
				t.Fatalf("reindexed items %v", indexed)
			}
			var correct int
			err := db.Database.QueryRow(`SELECT count(*) FROM items
				WHERE (id IN (1, 2) AND revision = 2 AND updated_at != 'then')
				   OR (id = 3 AND revision = 1 AND updated_at = 'then')`).Scan(&correct)
			if err != nil || correct != 3 {
				t.Fatalf("%d items have the expected revision and timestamp, want 3: %v", correct, err)
			}
		})
	}
}
