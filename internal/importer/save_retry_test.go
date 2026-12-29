package importer

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/aiulian25/keeps/internal/httpapi"
	"github.com/aiulian25/keeps/internal/items"
	"github.com/aiulian25/keeps/internal/store"
)

func reviewedImport(t *testing.T) (*Service, *store.Store, string, items.Input) {
	t.Helper()
	service, db := newTestService(t, &fakeFetcher{})
	draft, err := service.StartFromPage(t.Context(), 1, 1, PageSnapshot{URL: "https://shop.example/clock", Title: "Clock"})
	if err != nil || !service.processNext(t.Context()) {
		t.Fatalf("prepare import: %v", err)
	}
	review, err := service.Get(t.Context(), 1, draft.ID)
	if err != nil || review.State != StateDone || len(review.Candidates) != 1 {
		t.Fatalf("review: %+v, %v", review, err)
	}
	return service, db, draft.ID, items.Input{Name: "Clock", Seller: "Clock shop"}
}

// The fixture starts empty and creates one purchase with the reviewed item.
// Count the dependent writes too, so a partial commit cannot pass as a retry.
func checkImportSaveCounts(t *testing.T, db *store.Store, want int) {
	t.Helper()
	for _, table := range []string{"items", "purchases", "listing_snapshots", "item_revisions", "items_search", "idempotency_keys"} {
		var count int
		if err := db.Database.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != want {
			t.Errorf("%s: got %d rows, want %d, error %v", table, count, want, err)
		}
	}
}

func TestImportSaveRetryAfterCleanupAndRestart(t *testing.T) {
	service, db, id, input := reviewedImport(t)
	ctx := t.Context()
	original, err := service.Save(ctx, 1, 1, id, 0, input, "lost-response")
	if err != nil || original.ID == 0 || original.Listing == nil {
		t.Fatalf("initial save: %+v, %v", original, err)
	}
	if _, err := db.Database.Exec("UPDATE imports SET updated_at = '2000-01-01T00:00:00Z' WHERE id = ?", id); err != nil {
		t.Fatal(err)
	}
	service.removeExpired(ctx)
	if _, err := service.Get(ctx, 1, id); !errors.Is(err, httpapi.ErrNotFound) {
		t.Fatalf("saved draft was not cleaned up: %v", err)
	}
	retry := func(phase string) {
		t.Helper()
		item, err := service.Save(ctx, 1, 1, id, 0, input, "lost-response")
		if err != nil || item.ID != original.ID || item.Name != input.Name || item.Listing == nil || item.Listing.SourceURL != original.Listing.SourceURL {
			t.Errorf("retry after %s: got %+v, %v, want original item %d", phase, item, err, original.ID)
		}
		checkImportSaveCounts(t, db, 1)
	}
	retry("cleanup")
	if err := db.Reopen(ctx, ""); err != nil {
		t.Fatal(err)
	}
	service = NewService(db, &fakeFetcher{}, service.attachments, items.NewService(db))
	retry("restart")
	if _, err := service.Save(ctx, 1, 1, id, 0, input, "another-key"); !errors.Is(err, httpapi.ErrNotFound) {
		t.Fatalf("unrelated retry for cleaned draft: %v", err)
	}
}

func TestConcurrentImportSaveRetries(t *testing.T) {
	service, db, id, input := reviewedImport(t)
	ctx := t.Context()
	const requests = 6
	var ready, finished sync.WaitGroup
	ready.Add(requests)
	start := make(chan struct{})
	var saved [requests]items.Item
	var errs [requests]error
	for i := range requests {
		finished.Go(func() {
			ready.Done()
			<-start
			saved[i], errs[i] = service.Save(ctx, 1, 1, id, 0, input, "same-submit")
		})
	}
	ready.Wait()
	close(start)
	finished.Wait()
	for i, item := range saved {
		if errs[i] != nil || item.ID == 0 || item.ID != saved[0].ID || item.Name != input.Name {
			t.Errorf("submission %d: got item %d, %v, want %d", i, item.ID, errs[i], saved[0].ID)
		}
	}
	checkImportSaveCounts(t, db, 1)
	// Reopening the review page may generate a different key. It must
	// never turn a completed draft into a second item.
	for _, key := range []string{"reopened-page", ""} {
		_, err := service.Save(ctx, 1, 1, id, 0, input, key)
		var problem *httpapi.Error
		if !errors.As(err, &problem) || problem.Status != http.StatusConflict || problem.Code != "import_already_saved" {
			t.Errorf("another save for a completed draft: %v", err)
		}
	}
	checkImportSaveCounts(t, db, 1)
}

func TestImportSaveStateFailureIsAtomic(t *testing.T) {
	const markSaved = "UPDATE OF state ON imports WHEN NEW.state = 'saved'"
	for _, fault := range []struct{ name, event, action string }{
		{"error", markSaved, "RAISE(ABORT, 'saved state fault')"},
		{"zero rows", markSaved, "RAISE(IGNORE)"},
		{"missing key write", "INSERT ON idempotency_keys", "RAISE(IGNORE)"},
	} {
		t.Run(fault.name, func(t *testing.T) {
			service, db, id, input := reviewedImport(t)
			ctx := t.Context()
			if _, err := db.Database.Exec("CREATE TRIGGER fail_saved BEFORE " + fault.event + " BEGIN SELECT " + fault.action + "; END"); err != nil {
				t.Fatal(err)
			}
			_, err := service.Save(ctx, 1, 1, id, 0, input, "retry-fault")
			if err == nil || (fault.name == "error" && !strings.Contains(err.Error(), "saved state fault")) {
				t.Errorf("save ignored the failed write: %v", err)
			}
			if draft, err := service.Get(ctx, 1, id); err != nil || draft.State != StateDone {
				t.Fatalf("review is no longer retryable: %s, %v", draft.State, err)
			}
			checkImportSaveCounts(t, db, 0)
			if _, err := db.Database.Exec("DROP TRIGGER fail_saved"); err != nil {
				t.Fatal(err)
			}
			item, err := service.Save(ctx, 1, 1, id, 0, input, "retry-fault")
			if err != nil || item.ID == 0 || item.Name != input.Name {
				t.Fatalf("retry failed: %+v, %v", item, err)
			}
			if draft, err := service.Get(ctx, 1, id); err != nil || draft.State != StateSaved {
				t.Fatalf("retry did not complete the draft: %s, %v", draft.State, err)
			}
			checkImportSaveCounts(t, db, 1)
		})
	}
}
