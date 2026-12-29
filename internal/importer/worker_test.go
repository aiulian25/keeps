package importer

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aiulian25/keeps/internal/config"
	"github.com/aiulian25/keeps/internal/items"
	"github.com/aiulian25/keeps/internal/store"
)

// RAISE(FAIL) keeps the counter change but prevents the result update. This
// exercises SQLite write errors without replacing the worker or its clock.
func resultFaults(t *testing.T, db *store.Store, failures int) {
	t.Helper()
	if _, err := db.Database.Exec(`CREATE TABLE faults (remaining INTEGER);
        INSERT INTO faults VALUES (?);
        CREATE TRIGGER lose_result BEFORE UPDATE OF result_json ON imports
        WHEN (SELECT remaining FROM faults) > 0
        BEGIN
            UPDATE faults SET remaining = remaining - 1;
            SELECT RAISE(FAIL, 'injected result write fault');
        END`, failures); err != nil {
		t.Fatal(err)
	}
}

func runWorker(t *testing.T, service *Service) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		service.RunBackground(ctx)
	}()
	synctest.Wait()
	return func() {
		cancel()
		<-stopped
	}
}

func checkWorkerDraft(t *testing.T, service *Service, id string, state string, attempts int) Draft {
	t.Helper()
	synctest.Wait()
	draft, err := service.Get(t.Context(), 1, id)
	if err != nil || draft.ID != id || draft.State != state {
		t.Fatalf("at %s: draft %s state %q, want %q: %v", time.Now().Format(time.TimeOnly), id, draft.State, state, err)
	}
	var claimed int
	var leased bool
	err = service.store.Database.QueryRow("SELECT attempts, lease_expires_at IS NOT NULL FROM imports WHERE id = ?", id).Scan(&claimed, &leased)
	if err != nil || claimed != attempts || leased != (state == StateRunning) {
		t.Fatalf("state %s: attempts=%d (want %d), lease present=%v: %v", state, claimed, attempts, leased, err)
	}
	return draft
}

func TestWorkerTerminalStatesWinDuringRetry(t *testing.T) {
	for _, terminal := range []string{StateCancelled, StateSaved} {
		t.Run(terminal, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				s, db := newTestService(t, &fakeFetcher{})
				resultFaults(t, db, 1)
				stop := runWorker(t, s)
				defer stop()
				job, err := s.StartFromPage(ctx, 1, 1, PageSnapshot{URL: "https://shop.example/p", Title: "Draft"})
				if err != nil {
					t.Fatal(err)
				}
				checkWorkerDraft(t, s, job.ID, StateRunning, 1)
				// The first publication failed. Save or cancel before the timer fires.
				if terminal == StateSaved {
					_, err = s.Save(ctx, 1, 1, job.ID, 0, items.Input{Name: "My name"}, "save-during-retry")
				} else {
					err = s.Cancel(ctx, 1, job.ID)
				}
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(2 * time.Second)
				draft := checkWorkerDraft(t, s, job.ID, terminal, 1)
				if draft.RetrievedAt != "" || len(draft.Candidates) != 0 {
					t.Fatalf("late publication: %+v", draft)
				}
				// Even a leftover expired lease on a terminal row cannot revive it.
				if _, err := db.Database.Exec("UPDATE imports SET lease_expires_at='1999-01-01T00:00:00Z' WHERE id=?", job.ID); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Second)
				synctest.Wait()
				if got, err := s.Get(ctx, 1, job.ID); err != nil || got.State != terminal || got.RetrievedAt != "" {
					t.Fatalf("terminal draft changed: %+v, %v", got, err)
				}
				var count int
				if err := db.Database.QueryRow("SELECT count(*) FROM items WHERE name='My name'").Scan(&count); err != nil || (terminal == StateSaved && count != 1) || (terminal == StateCancelled && count != 0) {
					t.Fatalf("saved items %d: %v", count, err)
				}
			})
		})
	}
}

func TestWorkerRestartBeforeLeaseExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		s, db := newTestService(t, &fakeFetcher{})
		resultFaults(t, db, 1)
		draft, err := s.StartFromPage(ctx, 1, 1, PageSnapshot{URL: "https://shop.example/p", Title: "Desk"})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		stop := runWorker(t, s)
		stop()
		checkWorkerDraft(t, s, draft.ID, StateRunning, 1)
		if err := db.Reopen(ctx, ""); err != nil {
			t.Fatal(err)
		}
		restarted := NewService(db, &fakeFetcher{}, s.attachments, items.NewService(db))
		stop = runWorker(t, restarted)
		defer stop()
		loaded := checkWorkerDraft(t, restarted, draft.ID, StateDone, 2)
		if loaded.PageTitle != "Desk" || time.Since(now) != 0 {
			t.Fatalf("result %q after %s", loaded.PageTitle, time.Since(now))
		}
	})
}

func TestWorkerStaleAttemptCannotPublish(t *testing.T) {
	const url = "https://shop.example/lamp.png"
	s, db := newTestService(t, &fakeFetcher{pages: map[string][]byte{url: pngImage()}})
	ctx := t.Context()
	draft, err := s.Start(ctx, 1, 1, "https://shop.example/p")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Database.Exec("UPDATE imports SET state='running',attempts=2,lease_expires_at=expires_at WHERE id=?", draft.ID); err != nil {
		t.Fatal(err)
	}
	stale := importJob{id: draft.ID, householdID: 1, attempt: 1}
	if id, err := s.downloadImage(ctx, stale, url, 0); err == nil || id != 0 {
		t.Fatalf("old attempt linked %d, %v", id, err)
	}
	s.publishResult(ctx, stale, Result{PageTitle: "Old"}, "")
	var links int
	if err := db.Database.QueryRow("SELECT count(*) FROM import_images").Scan(&links); err != nil || links != 0 {
		t.Fatalf("draft links %d: %v", links, err)
	}
	if got, err := s.Get(ctx, 1, draft.ID); err != nil || got.State != StateRunning || got.PageTitle != "" {
		t.Fatalf("newer claim overwritten: %+v, %v", got, err)
	}
}

func TestWorkerRecoveryRollsBackWithImageCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		const photo = "https://shop.example/image.png"
		s, db := newTestService(t, &fakeFetcher{pages: map[string][]byte{photo: pngImage()}})
		stop := runWorker(t, s)
		defer stop()
		draft, err := s.StartFromPage(ctx, 1, 1, PageSnapshot{
			URL: "https://shop.example/p", Title: "Lamp",
			MetaTags: []MetaTag{{Key: "og:title", Value: "Lamp"}, {Key: "og:image", Value: photo}},
		})
		if err != nil {
			t.Fatal(err)
		}
		original := checkWorkerDraft(t, s, draft.ID, StateDone, 1)
		if len(original.Images) != 1 {
			t.Fatal("missing test image")
		}
		// Simulate an interrupted first attempt that already linked a photo.
		if _, err := db.Database.Exec(`UPDATE imports SET state='running', result_json='', lease_expires_at=? WHERE id=?;
			CREATE TRIGGER block_cleanup BEFORE DELETE ON import_images
			BEGIN SELECT RAISE(ABORT, 'injected image cleanup fault'); END`, store.Now(), draft.ID); err != nil {
			t.Fatal(err)
		}
		other, err := s.StartFromPage(ctx, 1, 1, PageSnapshot{URL: "https://shop.example/q", Title: "Other"})
		if err != nil {
			t.Fatal(err)
		}
		checkWorkerDraft(t, s, other.ID, StateDone, 1)
		checkWorkerDraft(t, s, draft.ID, StateRunning, 1)
		var linked int64
		if err := db.Database.QueryRow("SELECT attachment_id FROM import_images WHERE import_id=?", draft.ID).Scan(&linked); err != nil || linked != original.Images[0].ID {
			t.Fatalf("lost image on rollback: %d, %v", linked, err)
		}
		if _, err := db.Database.Exec("DROP TRIGGER block_cleanup"); err != nil {
			t.Fatal(err)
		}
		// Whole-second deadline and a fractional-second poll exercise UTC ordering.
		time.Sleep(config.ImportWorkerPollInterval)
		got := checkWorkerDraft(t, s, draft.ID, StateDone, 2)
		if len(got.Images) != 1 || got.Images[0].ID == linked {
			t.Fatalf("retried images: %+v", got.Images)
		}
	})
}

func TestWorkerRetriesIgnoredFailureResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, db := newTestService(t, &fakeFetcher{})
		if _, err := db.Database.Exec(`CREATE TABLE ignored (id TEXT PRIMARY KEY);
			CREATE TRIGGER skip_result BEFORE UPDATE OF result_json ON imports
			WHEN NOT EXISTS (SELECT 1 FROM ignored WHERE id=OLD.id)
			BEGIN INSERT INTO ignored VALUES (OLD.id); SELECT RAISE(IGNORE); END`); err != nil {
			t.Fatal(err)
		}
		stop := runWorker(t, s)
		defer stop()
		job, err := s.Start(t.Context(), 1, 1, "https://shop.example/missing")
		if err != nil {
			t.Fatal(err)
		}
		checkWorkerDraft(t, s, job.ID, StateRunning, 1)
		time.Sleep(config.ImportWorkerPollInterval)
		got := checkWorkerDraft(t, s, job.ID, StateFailed, 1)
		if got.ErrorCode != "not_found" {
			t.Fatalf("lost original failure: %q", got.ErrorCode)
		}
	})
}

func TestWorkerResultWriteRecovery(t *testing.T) {
	for _, test := range []struct {
		name     string
		failures int
	}{
		{"one write", 1},
		{"first attempt", 3},
		{"both attempts", 6},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const page = "https://shop.example/lamp"
				const image = "https://shop.example/lamp.png"
				fetcher := &fakeFetcher{pages: map[string][]byte{
					page:  []byte(`<html><head><meta property="og:title" content="Desk lamp"><meta property="og:image" content="` + image + `"></head></html>`),
					image: pngImage(),
				}}
				s, db := newTestService(t, fetcher)
				resultFaults(t, db, test.failures)
				stop := runWorker(t, s)
				defer stop()
				job, err := s.Start(t.Context(), 1, 1, page)
				if err != nil {
					t.Fatal(err)
				}
				synctest.Wait()

				// Give local publication retries time to finish. The lease
				// must not be reclaimed early, even with no other work.
				var result Draft
				const settling = 2 * time.Second
				time.Sleep(settling)
				claims := 1
				if test.failures == 1 {
					result = checkWorkerDraft(t, s, job.ID, StateDone, 1)
				} else {
					checkWorkerDraft(t, s, job.ID, StateRunning, 1)
					time.Sleep(config.ImportLeaseDuration - settling - time.Nanosecond)
					checkWorkerDraft(t, s, job.ID, StateRunning, 1)
					time.Sleep(time.Nanosecond + config.ImportWorkerPollInterval)
					claims = 2
					if test.failures == 3 {
						result = checkWorkerDraft(t, s, job.ID, StateDone, 2)
					} else {
						checkWorkerDraft(t, s, job.ID, StateRunning, 2)
						time.Sleep(config.ImportLeaseDuration)
						result = checkWorkerDraft(t, s, job.ID, StateFailed, 2)
						if result.ErrorCode != "timeout" || len(result.Candidates) != 0 {
							t.Fatalf("exhausted: %+v", result)
						}
					}
				}
				var remaining, links int
				err = db.Database.QueryRow(`SELECT remaining, (SELECT count(*) FROM import_images WHERE import_id = ?) FROM faults`, job.ID).Scan(&remaining, &links)
				if err != nil || remaining != 0 {
					t.Fatalf("unused faults=%d: %v", remaining, err)
				}
				if result.State == StateDone {
					if links != 1 || len(result.Images) != 1 || len(result.Candidates) != 1 || result.Candidates[0].Name != "Desk lamp" ||
						len(result.Candidates[0].ImageIDs) != 1 || result.Candidates[0].ImageIDs[0] != result.Images[0].ID {
						t.Fatalf("expected one linked image, got %d: %+v", links, result)
					}
				} else if links != 0 {
					t.Fatalf("exhausted job retained %d image links", links)
				}
				for _, url := range []string{page, image} {
					count := 0
					for _, request := range fetcher.requests {
						if request == url {
							count++
						}
					}
					if count != claims {
						t.Fatalf("fetched %s %d times, want %d", url, count, claims)
					}
				}
			})
		})
	}
}
