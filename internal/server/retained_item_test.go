package server

import (
	"fmt"
	"testing"
)

func TestRetainedItemReadOnly(t *testing.T) {
	c := newTestServer(t).claimed()
	file := c.uploadInvoice(t, "manual.pdf")
	var photo struct{ ID int64 }
	c.upload("photo", "test.png", "image/png", pngBytes(8, 8)).json(t, &photo)
	item := c.createItem(map[string]any{"name": "Camera", "quantity": 2, "attachmentIds": []int64{file, photo.ID}})
	path := fmt.Sprintf("/api/v1/items/%d", item.ID)
	pdf := fmt.Sprintf("/api/v1/attachments/%d", file)
	check := func(method, url string, body any, status int) response {
		t.Helper()
		r := c.do(method, url, body)
		if r.Status != status {
			t.Errorf("%s %s got %d want %d", method, url, r.Status, status)
		}
		return r
	}
	bookmark := map[string]any{"page": 1, "label": "Lens"}
	var mark struct{ ID int64 }
	check("POST", pdf+"/bookmarks", bookmark, 201).json(t, &mark)
	children := map[string]map[string]string{"parts": {"name": "Lens"}, "units": {"label": "Left"}}
	ids := map[string]int64{}
	for kind, body := range children {
		var child struct{ ID int64 }
		check("POST", path+"/"+kind, body, 201).json(t, &child)
		ids[kind] = child.ID
	}
	read := func() itemResponse { var i itemResponse; check("GET", path, nil, 200).json(t, &i); return i }
	active := read()
	check("DELETE", path, nil, 204)
	deleted := read()
	update := map[string]any{"name": "Changed", "quantity": 2}
	if r := c.put(path, active.Revision, update); r.code() != "edit_conflict" {
		t.Errorf("stale edit: %d", r.Status)
	}
	if r := c.put(path, deleted.Revision, update); r.Status != 404 {
		t.Errorf("deleted edit: %d", r.Status)
	}
	for kind, body := range children {
		collection := path + "/" + kind
		child := fmt.Sprintf("%s/%d", collection, ids[kind])
		check("POST", collection, body, 404)
		check("PUT", child, body, 404)
		check("DELETE", child, nil, 404)
	}
	check("POST", path+"/attachments", map[string]any{"attachmentIds": []int64{file}}, 404)
	check("DELETE", fmt.Sprintf("%s/attachments/%d", path, file), nil, 404)
	check("PUT", path+"/primary-photo", map[string]int64{"attachmentId": photo.ID}, 404)
	rename := map[string]string{"filename": "new.pdf"}
	check("PATCH", pdf, rename, 404)
	check("POST", pdf+"/bookmarks", bookmark, 404)
	check("DELETE", fmt.Sprintf("%s/bookmarks/%d", pdf, mark.ID), nil, 404)
	check("GET", pdf, nil, 200)
	check("GET", path+"/history", nil, 200)
	if i := read(); i.Name != item.Name || i.Revision != deleted.Revision || len(i.Documents) != 1 || len(i.Photos) != 1 {
		t.Fatal("retained data changed")
	}
	check("POST", path+"/restore", nil, 204)
	check("PATCH", pdf, rename, 204)
	if r := c.put(path, read().Revision, update); r.Status != 200 {
		t.Fatalf("restore edit: %d", r.Status)
	}
	check("DELETE", path, nil, 204)
	check("DELETE", fmt.Sprintf("/api/v1/trash/%d", item.ID), nil, 204)
	check("GET", path, nil, 404)
	check("GET", pdf, nil, 404)
}

func TestRetainedItemSharedFiles(t *testing.T) {
	c := newTestServer(t).claimed()
	invoice := c.uploadInvoice(t, "shared.pdf")
	var picture struct{ ID int64 }
	c.upload("photo", "shared.png", "image/png", pngBytes(8, 8)).json(t, &picture)
	first := c.createItem(map[string]any{"name": "Camera", "attachmentIds": []int64{invoice, picture.ID}})
	purchase := c.facts(t, first.ID)
	c.createItem(map[string]any{"name": "Lens", "purchaseId": purchase.PurchaseID, "purchaseCreatedAt": purchase.PurchaseCreatedAt, "attachmentIds": []int64{picture.ID}})
	pending := c.uploadInvoice(t, "pending.pdf")
	if r := c.do("DELETE", fmt.Sprintf("/api/v1/items/%d", first.ID), nil); r.Status != 204 {
		t.Fatal(r.Status)
	}
	for _, id := range []int64{invoice, picture.ID} {
		if r := c.do("PATCH", fmt.Sprintf("/api/v1/attachments/%d", id), map[string]string{"filename": "shared-copy"}); r.Status != 204 {
			t.Fatal(r.Status)
		}
	}
	if r := c.do("DELETE", fmt.Sprintf("/api/v1/trash/%d", first.ID), nil); r.Status != 204 {
		t.Fatal(r.Status)
	}
	for _, id := range []int64{invoice, picture.ID, pending} {
		if r := c.do("GET", fmt.Sprintf("/api/v1/attachments/%d", id), nil); r.Status != 200 {
			t.Errorf("lost attachment %d: %d", id, r.Status)
		}
	}
}
