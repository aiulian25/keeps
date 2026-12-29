package server

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestHistoryRestoreAndFiles(t *testing.T) {
	server := newTestServer(t)
	c := server.claimed()
	a := c.createItem(map[string]any{"name": "A", "seller": "North"})
	b := c.createItem(map[string]any{"name": "B", "purchaseId": a.PurchaseID})
	path := fmt.Sprintf("/api/v1/items/%d", a.ID)
	check := func(id int64, want ...string) {
		t.Helper()
		var history []struct {
			Source  string
			Changes map[string]any
		}
		c.do("GET", fmt.Sprintf("/api/v1/items/%d/history", id), nil).json(t, &history)
		var got []string
		for _, h := range history {
			got = append(got, h.Source+" "+strings.TrimSpace(mustJSON(h.Changes)))
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("item %d: %v, want %v", id, got, want)
		}
	}
	const created = "user " + `{"created":true}`
	const restored = "restore " + `{"restored":true}`
	const added = "user " + `{"attachments":{"from":"0","to":"1"}}`
	const removed = "user " + `{"attachments":{"from":"1","to":"0"}}`
	c.do("DELETE", path, nil)
	db := server.application.Store.Database
	if _, err := db.Exec(`CREATE TRIGGER reject_restore BEFORE INSERT ON item_revisions WHEN NEW.source='restore' BEGIN SELECT RAISE(ABORT,'restore failed'); END`); err != nil {
		t.Fatal(err)
	}
	if c.do("POST", path+"/restore", nil).Status != http.StatusInternalServerError {
		t.Fatal("failed restore did not stay in trash")
	}
	var trashed struct{ DeletedAt string }
	c.do("GET", path, nil).json(t, &trashed)
	if trashed.DeletedAt == "" {
		t.Fatal("item left trash after failed restore")
	}
	check(a.ID, created)
	if _, err := db.Exec("DROP TRIGGER reject_restore"); err != nil {
		t.Fatal(err)
	}
	c.do("POST", path+"/restore", nil)
	c.do("POST", path+"/restore", nil)
	check(a.ID, restored, created)
	receipt := c.uploadInvoice(t, "private.pdf")
	link := func(ids ...int64) int {
		return c.do("POST", path+"/attachments", map[string]any{"attachmentIds": ids}).Status
	}
	if link(receipt, 999999) == http.StatusNoContent {
		t.Fatal("accepted invalid batch")
	}
	check(b.ID, created)
	for range 2 {
		if link(receipt, receipt) != http.StatusNoContent {
			t.Fatal("link failed")
		}
	}
	check(a.ID, added, restored, created)
	check(b.ID, added, created)
	file := fmt.Sprintf("%s/attachments/%d", path, receipt)
	if _, err := db.Exec(fmt.Sprintf(`CREATE TRIGGER reject_history BEFORE INSERT ON item_revisions WHEN NEW.item_id=%d BEGIN SELECT RAISE(ABORT,'history failed'); END`, b.ID)); err != nil {
		t.Fatal(err)
	}
	if c.do("DELETE", file, nil).Status != http.StatusInternalServerError {
		t.Error("history write failure did not abort unlink")
	}
	check(a.ID, added, restored, created)
	if _, err := db.Exec("DROP TRIGGER reject_history"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		c.do("DELETE", file, nil)
	}
	check(a.ID, removed, added, restored, created)
	check(b.ID, removed, added, created)
	var current itemResponse
	c.do("GET", path, nil).json(t, &current)
	if c.put(path, current.Revision, map[string]any{"name": "A", "seller": "North", "attachmentIds": []int64{receipt}}).Status != http.StatusOK {
		t.Fatal("PUT failed")
	}
	check(a.ID, added, removed, added, restored, created)
	check(b.ID, added, removed, added, created)

	// A private photo changes only its own item's total, including the shared invoice.
	var photo struct{ ID int64 }
	c.upload("photo", "private.png", "image/png", pngBytes(10, 10)).json(t, &photo)
	if link(photo.ID, photo.ID) != http.StatusNoContent {
		t.Fatal("photo link failed")
	}
	const two = "user " + `{"attachments":{"from":"1","to":"2"}}`
	check(a.ID, two, added, removed, added, restored, created)
	check(b.ID, added, removed, added, created)
	if c.do("DELETE", fmt.Sprintf("%s/attachments/%d", path, photo.ID), nil).Status != http.StatusNoContent {
		t.Fatal("photo unlink failed")
	}
	const one = "user " + `{"attachments":{"from":"2","to":"1"}}`
	check(a.ID, one, two, added, removed, added, restored, created)
	check(b.ID, added, removed, added, created)
}
