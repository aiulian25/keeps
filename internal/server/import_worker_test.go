package server

import (
	"net/http"
	"testing"
	"time"

	"github.com/aiulian25/keeps/internal/config"
	"github.com/aiulian25/keeps/internal/importer"
)

func TestImportLeaseRecoveryOverHTTP(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()
	app := server.application
	app.startBackground(t.Context())
	t.Cleanup(app.pauseBackground)

	waitFor := func(id, state string) importer.Draft {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			res := client.do(http.MethodGet, "/api/v1/imports/"+id, nil)
			var draft importer.Draft
			res.json(t, &draft)
			if res.Status != http.StatusOK || draft.ID != id {
				t.Fatalf("read %s: %d %s", id, res.Status, res.Body)
			}
			if draft.State == state {
				return draft
			}
			if time.Now().After(deadline) || (draft.State != "queued" && draft.State != "running") {
				t.Fatalf("import %s: got %s (%s), want %s", id, draft.State, draft.ErrorCode, state)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	// Prove startup recovery has finished before introducing interrupted work.
	start := client.do(http.MethodPost, "/api/v1/imports/page", importer.PageSnapshot{
		URL: "https://shop.example/clock", Title: "Clock",
	})
	var first importer.Draft
	start.json(t, &first)
	if start.Status != http.StatusAccepted || first.ID == "" {
		t.Fatalf("start: %d %s", start.Status, start.Body)
	}
	waitFor(first.ID, "done")

	db := app.Store.Database
	for id, attempts := range map[string]int{"retry": 1, "exhausted": config.ImportMaximumAttempts} {
		_, err := db.Exec(`INSERT INTO imports (id, household_id, user_id, source_url, state, attempts,
			lease_expires_at, expires_at, created_at, updated_at, provided_document)
			SELECT ?, household_id, user_id, source_url, 'running', ?, expires_at, expires_at,
				created_at, updated_at, '<html><head><title>Desk clock</title></head></html>'
			FROM imports WHERE id = ?`, id, attempts, first.ID)
		if err != nil {
			t.Fatal(err)
		}
		waitFor(id, "running")
	}
	if _, err := db.Exec(`UPDATE imports SET lease_expires_at = '2000-01-01T00:00:00Z' WHERE id IN ('retry', 'exhausted')`); err != nil {
		t.Fatal(err)
	}
	if draft := waitFor("retry", "done"); len(draft.Candidates) != 1 || draft.Candidates[0].Name != "Desk clock" {
		t.Fatalf("recovered result: %+v", draft)
	}
	if draft := waitFor("exhausted", "failed"); draft.ErrorCode != "timeout" {
		t.Fatalf("exhausted result: %+v", draft)
	}
}
