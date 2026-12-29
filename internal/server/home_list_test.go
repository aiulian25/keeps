package server

import (
	"fmt"
	"net/url"
	"testing"
)

func TestHomeListPaginationAndTotals(t *testing.T) {
	c := newTestServer(t).claimed()
	type page struct {
		Items      []itemResponse
		Total      int
		NextCursor string
	}
	list := func(cursor string) page {
		t.Helper()
		path := "/api/v1/items?sort=newest&limit=8"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		result := c.do("GET", path, nil)
		if result.Status != 200 {
			t.Fatalf("list: %d %s", result.Status, result.Body)
		}
		var p page
		result.json(t, &p)
		return p
	}
	if empty := list(""); empty.Total != 0 || empty.Items == nil || len(empty.Items) != 0 || empty.NextCursor != "" {
		t.Fatalf("empty page: %+v", empty)
	}
	var created []int64
	for i := 1; i <= 9; i++ {
		item := c.createItem(map[string]any{"name": fmt.Sprintf("Lamp %d", i), "pricePaid": map[string]string{"amount": "1.25", "currency": "GBP"}})
		created = append(created, item.ID)
	}
	first := list("")
	if first.Total != 9 || len(first.Items) != 8 || first.NextCursor == "" {
		t.Fatalf("first page: %+v", first)
	}
	for i, item := range first.Items {
		if want := created[8-i]; item.ID != want {
			t.Fatalf("position %d: got %d, want %d", i, item.ID, want)
		}
	}
	if last := list(first.NextCursor); last.Total != 9 || len(last.Items) != 1 || last.Items[0].ID != created[0] || last.NextCursor != "" {
		t.Fatalf("last page: %+v", last)
	}
	totals := c.do("GET", "/api/v1/items/totals", nil)
	var amounts map[string]string
	totals.json(t, &amounts)
	if totals.Status != 200 || amounts["GBP"] != "11.25" {
		t.Fatalf("totals: %d %s", totals.Status, totals.Body)
	}
}
