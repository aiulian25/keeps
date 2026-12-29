package server

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/aiulian25/keeps/internal/items"
	"github.com/aiulian25/keeps/internal/organise"
)

func TestGroupChangesRejectStaleItemForms(t *testing.T) {
	for _, group := range []struct{ kind, field string }{
		{"rooms", "room"}, {"categories", "category"}, {"tags", "tags"}, {"collections", "collections"},
	} {
		for _, action := range []string{"rename", "delete"} {
			t.Run(group.kind+"/"+action, func(t *testing.T) {
				testStaleGroupForm(t, group.kind, group.field, action)
			})
		}
	}
}

func testStaleGroupForm(t *testing.T, kind, field, action string) {
	client := newTestServer(t).claimed()
	const oldName, newName, note = "Pinewood", "Stonebridge", "Check batteries"
	form := func(name, notes string) map[string]any {
		var value any = name
		if field == "tags" || field == "collections" {
			value = []string{}
			if name != "" {
				value = []string{name}
			}
		}
		return map[string]any{"name": "Torch", field: value, "notes": notes}
	}
	created := client.createItem(form(oldName, ""))
	path := fmt.Sprintf("/api/v1/items/%d", created.ID)
	groupsPath := "/api/v1/groups/" + kind
	get := func(url string, dest any) {
		t.Helper()
		result := client.do(http.MethodGet, url, nil)
		if result.Status != http.StatusOK {
			t.Fatalf("GET %s: %d %s", url, result.Status, result.Body)
		}
		result.json(t, dest)
	}
	type snapshot struct {
		Revision  int64
		UpdatedAt time.Time
		Notes     string
		Group     items.Reference
	}
	load := func() snapshot {
		t.Helper()
		var item struct {
			snapshot
			Room, Category    *items.Reference
			Tags, Collections []items.Reference
		}
		get(path, &item)
		// The fixture has exactly one editable group before the change.
		refs := append(item.Tags, item.Collections...)
		for _, ref := range []*items.Reference{item.Room, item.Category} {
			if ref != nil {
				refs = append(refs, *ref)
			}
		}
		if len(refs) > 1 {
			t.Fatalf("unexpected memberships: %v", refs)
		}
		if len(refs) == 1 {
			item.Group = refs[0]
		}
		return item.snapshot
	}

	open := load()
	if open.Group.Name != oldName || open.Group.ID == 0 || open.UpdatedAt.IsZero() {
		t.Fatalf("initial item: %+v", open)
	}
	stale := form(open.Group.Name, note)
	groupPath := fmt.Sprintf("%s/%d", groupsPath, open.Group.ID)
	want := items.Reference{}
	if action == "rename" {
		want = items.Reference{ID: open.Group.ID, Name: newName}
		if result := client.do(http.MethodPatch, groupPath, map[string]string{"name": newName}); result.Status != http.StatusOK {
			t.Fatalf("rename: %d %s", result.Status, result.Body)
		}
	} else if result := client.do(http.MethodDelete, groupPath, nil); result.Status != http.StatusNoContent {
		t.Fatalf("delete: %d %s", result.Status, result.Body)
	}
	changed := load()
	if result := client.put(path, open.Revision, stale); result.Status != http.StatusConflict || result.code() != "edit_conflict" {
		t.Fatalf("stale save: %d %s", result.Status, result.Body)
	}
	reloaded := load()
	if changed.Revision != open.Revision+1 || !changed.UpdatedAt.After(open.UpdatedAt) || changed.Group != want {
		t.Fatalf("%s changed %+v to %+v, want group %+v and one revision", action, open, changed, want)
	}
	if reloaded != changed || reloaded.Notes != "" {
		t.Fatalf("stale save changed %+v to %+v", changed, reloaded)
	}
	var groups []organise.Group
	get(groupsPath, &groups)
	if action == "delete" {
		if len(groups) != 0 {
			t.Fatalf("deleted group recreated: %+v", groups)
		}
	} else if len(groups) != 1 || groups[0].ID != want.ID || groups[0].Name != newName || groups[0].ItemCount != 1 {
		t.Fatalf("groups after rename and stale save: %+v", groups)
	}
	for _, query := range []string{oldName, newName} {
		var page items.Page
		get("/api/v1/items?q="+query, &page)
		if query == want.Name {
			if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != created.ID {
				t.Fatalf("missing renamed group match: %+v", page)
			}
		} else if page.Total != 0 || len(page.Items) != 0 {
			t.Fatalf("unexpected match for %q: %+v", query, page)
		}
	}

	retry := client.put(path, reloaded.Revision, form(reloaded.Group.Name, note))
	if retry.Status != http.StatusOK {
		t.Fatalf("save after reload: %d %s", retry.Status, retry.Body)
	}
	if saved := load(); saved.Revision != reloaded.Revision+1 || saved.Notes != note || saved.Group != want {
		t.Fatalf("reapplied notes: %+v", saved)
	}
}
