package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aiulian25/keeps/internal/store"
)

func seedReviewedDraft(t *testing.T, server *testServer, id string) {
	t.Helper()
	result, err := server.application.Store.Database.Exec(`INSERT INTO imports
		(id, household_id, user_id, source_url, state, expires_at, created_at, updated_at)
		SELECT ?, household_id, id, ?, 'done', '2999-01-01T00:00:00Z', ?, ? FROM users WHERE username = ?`,
		id, "https://shop.example/"+id, store.Now(), store.Now(), testUsername)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("seeding %q affected %d rows: %v", id, n, err)
	}
}

// Let all submissions reach JSON decoding before any can start saving.
// Each response must identify the same item, even if only one row exists.
func (c *testClient) keyedSaves(draft, key, name string, count int) []response {
	path := "/api/v1/items"
	input := map[string]any{"name": name}
	if draft != "" {
		path = "/api/v1/imports/" + draft + "/save"
		input = map[string]any{"candidate": -1, "item": input}
	}
	encoded := mustJSON(input)
	results := make([]response, count)
	var arrived, finished sync.WaitGroup
	arrived.Add(count)
	release := make(chan struct{})
	for i := range results {
		body := &heldBody{content: strings.NewReader(encoded), arrived: &arrived, release: release}
		req := httptest.NewRequest(http.MethodPost, testOrigin+path, body)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", c.origin)
		req.Header.Set("X-CSRF-Token", c.csrf)
		req.Header.Set("Idempotency-Key", key)
		for _, cookie := range c.client.Jar.Cookies(c.server.url(path)) {
			req.AddCookie(cookie)
		}
		finished.Go(func() {
			defer body.arrive() // Also release the barrier on early validation errors.
			recorder := httptest.NewRecorder()
			c.server.http.Config.Handler.ServeHTTP(recorder, req)
			results[i] = response{Status: recorder.Code, Body: recorder.Body.Bytes()}
		})
	}
	arrived.Wait()
	close(release)
	finished.Wait()
	return results
}

func savedID(t *testing.T, result response, name string) int64 {
	t.Helper()
	if result.Status != http.StatusCreated {
		t.Fatalf("save %q: %d %s", name, result.Status, result.Body)
	}
	var item itemResponse
	result.json(t, &item)
	if item.ID <= 0 || item.Name != name {
		t.Fatalf("save %q returned item %d %q", name, item.ID, item.Name)
	}
	return item.ID
}

func TestIdempotentOverlappingSaves(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()
	seedReviewedDraft(t, server, "draft")
	for _, draft := range []string{"", "draft"} {
		name, key := "Clock-"+draft, "retry-"+draft
		results := client.keyedSaves(draft, key, name, 8)
		var count int
		var id int64
		if err := server.application.Store.Database.QueryRow("SELECT count(*), min(id) FROM items WHERE name = ?", name).Scan(&count, &id); err != nil || count != 1 {
			t.Fatalf("saved %q %d times: %v", name, count, err)
		}
		for _, result := range results {
			if got := savedID(t, result, name); got != id {
				t.Fatalf("save returned %d, stored %d", got, id)
			}
		}
	}
}

func TestIdempotentSaveOperationScope(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()
	for _, draft := range []string{"first", "second"} {
		seedReviewedDraft(t, server, draft)
	}
	key := strings.Repeat("k", 255)
	ids := map[string]int64{}
	for _, draft := range []string{"", "first", "second"} {
		name := "Lamp-" + draft
		ids[draft] = savedID(t, client.keyedSaves(draft, key, name, 1)[0], name)
	}
	deleted, err := server.application.Store.Database.Exec("DELETE FROM imports WHERE state = 'saved'")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := deleted.RowsAffected(); err != nil || n != 2 {
		t.Fatalf("expected two saved drafts to be cleaned up, got %d: %v", n, err)
	}
	for draft, id := range ids {
		name := "Lamp-" + draft
		if got := savedID(t, client.keyedSaves(draft, key, name, 1)[0], name); got != id {
			t.Fatalf("replay of %q returned %d, want %d", draft, got, id)
		}
	}
}

func TestIdempotencyKeyLengths(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()
	prefix := strings.Repeat("a", 100)
	for _, suffix := range []string{"A", "B", "A"} {
		savedID(t, client.keyedSaves("", prefix+suffix, suffix, 1)[0], suffix)
	}
	seedReviewedDraft(t, server, "draft")
	for _, draft := range []string{"", "draft"} {
		if result := client.keyedSaves(draft, strings.Repeat("x", 256), "Rejected", 1)[0]; result.Status != http.StatusBadRequest {
			t.Fatalf("overlong key for %q: %d %s", draft, result.Status, result.Body)
		}
	}
	var count int
	if err := server.application.Store.Database.QueryRow("SELECT count(*) FROM items").Scan(&count); err != nil || count != 2 {
		t.Fatalf("expected two distinct creations, got %d: %v", count, err)
	}
}

func TestIdempotentRetryAfterPurge(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()
	client.createItem(map[string]any{"name": "Earlier"})
	// Simulate losing the response. Find the highest ID independently.
	client.keyedSaves("", "old", "Original", 1)
	var id int64
	if err := server.application.Store.Database.QueryRow("SELECT id FROM items WHERE name = 'Original' AND id = (SELECT max(id) FROM items)").Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/items/", "/api/v1/trash/"} {
		if result := client.do(http.MethodDelete, fmt.Sprintf("%s%d", path, id), nil); result.Status != http.StatusNoContent {
			t.Fatalf("delete: %d %s", result.Status, result.Body)
		}
	}
	replacement := client.createItem(map[string]any{"name": "Replacement"})
	if replacement.ID != id {
		t.Fatalf("fixture did not reuse the highest ID: got %d, want %d", replacement.ID, id)
	}
	if result := client.keyedSaves("", "old", "Original", 1)[0]; result.Status != http.StatusGone || !contains(result.Body, "idempotency_result_gone") || contains(result.Body, replacement.Name) {
		t.Fatalf("retry after purging %d and creating %d: %d %s", id, replacement.ID, result.Status, result.Body)
	}
	if itemCount(server, "Replacement") != 1 || itemCount(server, "Original") != 0 {
		t.Fatal("retry changed the replacement or created a duplicate")
	}
}
