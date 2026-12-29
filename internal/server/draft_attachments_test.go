package server

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aiulian25/keeps/internal/httpapi"
	"github.com/aiulian25/keeps/internal/items"
)

// Decode the wire contract independently of the server's attachment type.
type draftFile struct {
	ID        int64
	Kind      string
	Filename  string
	CreatedAt string
	Token     string
}

func TestDraftAttachmentIdentitySurvivesCleanupAndIDReuse(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()
	db := server.application.Store.Database
	uploaded := func(result response) draftFile {
		t.Helper()
		var file draftFile
		result.json(t, &file)
		if result.Status != http.StatusCreated || file.ID == 0 || file.Token == "" || file.CreatedAt == "" {
			t.Fatalf("upload missing identity: HTTP %d, id %d", result.Status, file.ID)
		}
		return file
	}
	photo := uploaded(client.upload("photo", "lamp.png", "image/png", pngBytes(4, 4)))
	receipt := uploaded(client.upload("invoice", "proof.pdf", "application/pdf", []byte("%PDF-1.4\nold\n%%EOF")))
	path := fmt.Sprintf("/api/v1/attachments/%d", receipt.ID)
	metadata := func(want draftFile) {
		t.Helper()
		result := client.do(http.MethodGet, path+"/metadata", nil)
		var file draftFile
		result.json(t, &file)
		if result.Status != http.StatusOK || file != want || result.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("metadata does not describe the current upload: HTTP %d", result.Status)
		}
	}
	metadata(receipt)
	preview := fmt.Sprintf("/api/v1/attachments/%d?variant=thumbnail&token=", photo.ID)
	if result := client.do(http.MethodGet, preview+photo.Token, nil); result.Status != http.StatusOK {
		t.Fatalf("matching preview token: %d", result.Status)
	}
	if result := client.do(http.MethodGet, preview+receipt.Token, nil); result.Status != http.StatusNotFound {
		t.Fatalf("wrong preview token: %d", result.Status)
	}
	save := func(tokens []string) response {
		t.Helper()
		body := mustJSON(map[string]any{
			"name": "Lamp", "notes": "Keep my notes", "seller": "Shop",
			"attachmentIds": []int64{photo.ID, receipt.ID}, "attachmentTokens": tokens,
		})
		req := httptest.NewRequest(http.MethodPost, testOrigin+"/api/v1/items", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", client.origin)
		req.Header.Set("X-CSRF-Token", client.csrf)
		req.Header.Set("Idempotency-Key", "resumed-draft")
		for _, cookie := range client.client.Jar.Cookies(server.url("/api/v1/items")) {
			req.AddCookie(cookie)
		}
		res := httptest.NewRecorder()
		server.http.Config.Handler.ServeHTTP(res, req)
		return response{Status: res.Code, Body: res.Body.Bytes()}
	}
	reject := func(tokens []string) {
		t.Helper()
		result := save(tokens)
		var problem httpapi.Error
		result.json(t, &problem)
		if result.Status != http.StatusBadRequest || problem.Fields["attachmentIds"] == "" || problem.Code != "attachment_not_found" {
			t.Fatalf("expected an attachment error: %d %s", result.Status, result.Body)
		}
	}

	// The upload expires after the draft was checked, before save.
	if _, err := db.Exec("UPDATE attachments SET created_at = '2000-01-01T00:00:00Z' WHERE id = ?", receipt.ID); err != nil {
		t.Fatal(err)
	}
	if err := server.application.Items.PurgeAbandonedAttachments(t.Context()); err != nil {
		t.Fatal(err)
	}
	if result := client.do(http.MethodGet, path+"/metadata", nil); result.Status != http.StatusNotFound {
		t.Fatalf("expired receipt metadata: %d", result.Status)
	}
	reject([]string{photo.Token, receipt.Token})

	// Even matching ID, name, kind, size and timestamp cannot restore an old selection.
	newBytes := []byte("%PDF-1.4\nnew\n%%EOF")
	replacement := uploaded(client.upload("invoice", "proof.pdf", "application/pdf", newBytes))
	if replacement.ID != receipt.ID || replacement.Token == receipt.Token {
		t.Fatalf("expected reuse of ID %d with a distinct identity, got ID %d", receipt.ID, replacement.ID)
	}
	if _, err := db.Exec("UPDATE attachments SET created_at = ? WHERE id = ?", receipt.CreatedAt, replacement.ID); err != nil {
		t.Fatal(err)
	}
	replacement.CreatedAt = receipt.CreatedAt
	metadata(replacement)
	if file := client.do(http.MethodGet, path+"?token="+receipt.Token, nil); file.Status != http.StatusNotFound {
		t.Fatalf("stale token returned replacement: %d", file.Status)
	}
	reject([]string{photo.Token, receipt.Token})
	reject([]string{replacement.Token, photo.Token})
	reject([]string{photo.Token, ""})
	reject([]string{photo.Token})
	reject([]string{})
	reject([]string{photo.Token, replacement.Token, receipt.Token})
	var leftovers int
	err := db.QueryRow(`SELECT (SELECT count(*) FROM items) + (SELECT count(*) FROM purchases)
		+ (SELECT count(*) FROM item_attachments) + (SELECT count(*) FROM purchase_attachments)
		+ (SELECT count(*) FROM idempotency_keys)`).Scan(&leftovers)
	if err != nil || leftovers != 0 {
		t.Fatalf("failed saves left %d rows: %v", leftovers, err)
	}

	result := save([]string{photo.Token, replacement.Token})
	var item items.Item
	result.json(t, &item)
	if result.Status != http.StatusCreated || item.Notes != "Keep my notes" || item.PrimaryPhotoID != photo.ID ||
		len(item.Documents) != 1 || item.Documents[0].ID != replacement.ID || item.PurchaseID == 0 {
		t.Fatalf("retry with the replacement: %d %s", result.Status, result.Body)
	}
	if file := client.do(http.MethodGet, path, nil); file.Status != http.StatusOK || !bytes.Equal(file.Body, newBytes) {
		t.Fatal("the linked receipt did not contain the replacement bytes")
	}

	// Clients that omit the new optional field altogether still work.
	legacyID := client.uploadInvoice(t, "legacy.pdf")
	legacy := client.createItem(map[string]any{"name": "Desk", "attachmentIds": []int64{legacyID}})
	if len(legacy.Documents) != 1 {
		t.Fatal("ID-only upload did not link")
	}
}

func TestDraftAttachmentMetadataIsHouseholdScoped(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()
	id := client.uploadInvoice(t, "other.pdf")
	if id == 0 {
		t.Fatal("missing attachment fixture")
	}
	_, err := server.application.Store.Database.Exec(`INSERT INTO households (id, name, created_at) VALUES (2, 'Other', 'now');
		UPDATE attachments SET household_id = 2 WHERE id = ?`, id)
	if err != nil {
		t.Fatal(err)
	}
	result := client.do(http.MethodGet, fmt.Sprintf("/api/v1/attachments/%d/metadata", id), nil)
	if result.Status != http.StatusNotFound || contains(result.Body, "other.pdf") || contains(result.Body, "token") {
		t.Fatalf("another household's metadata was not hidden: %d", result.Status)
	}
}
