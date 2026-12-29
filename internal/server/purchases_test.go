package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

type purchaseFacts struct {
	Revision          int64             `json:"revision"`
	Seller            string            `json:"seller"`
	OrderReference    string            `json:"orderReference"`
	PurchaseDate      map[string]string `json:"purchaseDate"`
	PurchaseID        int64             `json:"purchaseId"`
	PurchaseCreatedAt string            `json:"purchaseCreatedAt"`
}

func (c *testClient) facts(t *testing.T, itemID int64) purchaseFacts {
	t.Helper()
	var facts purchaseFacts
	c.do(http.MethodGet, fmt.Sprintf("/api/v1/items/%d", itemID), nil).json(t, &facts)
	return facts
}

func TestJoiningAPurchaseKeepsItsFacts(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()
	original := client.createItem(map[string]any{"name": "Sofa", "seller": "Shop", "orderReference": "ORDER-123",
		"purchaseDate": map[string]string{"value": "2024-03-12", "precision": "date"}})

	sibling := client.createItem(map[string]any{"name": "Footstool", "purchaseId": original.PurchaseID})
	for _, itemID := range []int64{original.ID, sibling.ID} {
		facts := client.facts(t, itemID)
		if facts.Seller != "Shop" || facts.OrderReference != "ORDER-123" || facts.PurchaseDate["value"] != "2024-03-12" || facts.PurchaseDate["precision"] != "date" {
			t.Fatalf("item %d lost purchase facts after a sibling joined: %+v", itemID, facts)
		}
	}

	client.createItem(map[string]any{"name": "Cushion", "purchaseId": original.PurchaseID, "seller": "Shop Ltd"})
	if facts := client.facts(t, original.ID); facts.Seller != "Shop Ltd" || facts.OrderReference != "ORDER-123" {
		t.Fatalf("a stated value should apply and blanks should not clear: %+v", facts)
	}

	current := client.facts(t, original.ID)
	if result := client.put(fmt.Sprintf("/api/v1/items/%d", original.ID), current.Revision, map[string]any{"name": "Sofa", "seller": "Shop Ltd", "orderReference": ""}); result.Status != http.StatusOK {
		t.Fatalf("edit: %d %s", result.Status, result.Body)
	}
	if facts := client.facts(t, sibling.ID); facts.OrderReference != "" {
		t.Fatalf("an intentional edit of the shared purchase did not clear it: %+v", facts)
	}

	if result := client.do(http.MethodPost, "/api/v1/items", map[string]any{"name": "Stranger", "purchaseId": 999999}); result.Status != http.StatusNotFound {
		t.Fatalf("an unknown purchase was accepted: %d", result.Status)
	}
}

func TestStalePurchaseJoinRejectsReusedID(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()
	source := client.createItem(map[string]any{"name": "Desk", "seller": "Original shop"})
	original := client.facts(t, source.ID)
	if original.PurchaseID == 0 || original.PurchaseCreatedAt == "" {
		t.Fatalf("missing purchase identity: %+v", original)
	}
	draft := map[string]any{
		"name": "Chair", "seller": "Original shop",
		"purchaseId": original.PurchaseID, "purchaseCreatedAt": original.PurchaseCreatedAt,
	}
	rejectDraft := func() {
		t.Helper()
		result := client.do(http.MethodPost, "/api/v1/items", draft)
		if result.Status != http.StatusNotFound || result.code() != "purchase_not_found" {
			t.Fatalf("stale purchase join: %d %s", result.Status, result.Body)
		}
		if itemCount(server, "Chair") != 0 {
			t.Fatal("rejected draft was saved as an independent item")
		}
	}

	// Losing only the ID must not turn an intended join into a new purchase.
	delete(draft, "purchaseId")
	rejectDraft()
	draft["purchaseId"] = original.PurchaseID

	for _, path := range []string{"/api/v1/items/", "/api/v1/trash/"} {
		if result := client.do(http.MethodDelete, fmt.Sprintf("%s%d", path, source.ID), nil); result.Status != http.StatusNoContent {
			t.Fatalf("delete: %d %s", result.Status, result.Body)
		}
	}
	rejectDraft()

	// SQLite can reuse the number of the last purchase after a purge.
	replacement := client.createItem(map[string]any{"name": "Lamp", "seller": "Other shop"})
	current := client.facts(t, replacement.ID)
	if current.PurchaseID != original.PurchaseID || current.PurchaseCreatedAt == "" || current.PurchaseCreatedAt == original.PurchaseCreatedAt {
		t.Fatalf("expected a new purchase with the old ID: %+v, %+v", original, current)
	}
	rejectDraft()
	if facts := client.facts(t, replacement.ID); facts.Seller != "Other shop" || facts.Revision != current.Revision {
		t.Fatalf("stale join changed the replacement: %+v", facts)
	}

	joined := client.createItem(map[string]any{
		"name": "Bulb", "purchaseId": current.PurchaseID, "purchaseCreatedAt": current.PurchaseCreatedAt,
	})
	if joined.PurchaseID != current.PurchaseID || len(joined.SharedWith) != 1 {
		t.Fatalf("current purchase did not join: %+v", joined)
	}
}

func TestStaleSiblingFormCannotRestoreOldSharedFacts(t *testing.T) {
	server := newTestServer(t)
	client := server.claimed()
	first := client.createItem(map[string]any{"name": "Sofa", "seller": "Shop", "orderReference": "ORDER-1"})
	second := client.createItem(map[string]any{"name": "Footstool", "purchaseId": first.PurchaseID})
	staleSecond := client.facts(t, second.ID)

	current := client.facts(t, first.ID)
	if result := client.put(fmt.Sprintf("/api/v1/items/%d", first.ID), current.Revision, map[string]any{"name": "Sofa", "notes": "only notes", "seller": "Shop", "orderReference": "ORDER-1"}); result.Status != http.StatusOK {
		t.Fatalf("no-op shared edit: %d", result.Status)
	}
	if client.facts(t, second.ID).Revision != staleSecond.Revision {
		t.Fatal("a save that left shared facts alone invalidated the sibling")
	}

	current = client.facts(t, first.ID)
	if result := client.put(fmt.Sprintf("/api/v1/items/%d", first.ID), current.Revision, map[string]any{"name": "Sofa", "seller": "New shop", "orderReference": "ORDER-1"}); result.Status != http.StatusOK {
		t.Fatalf("shared edit: %d", result.Status)
	}
	stale := client.put(fmt.Sprintf("/api/v1/items/%d", second.ID), staleSecond.Revision, map[string]any{"name": "Footstool", "notes": "draft", "seller": "Shop", "orderReference": "ORDER-1"})
	if stale.Status != http.StatusConflict {
		t.Fatalf("a stale sibling form was accepted: %d %s", stale.Status, stale.Body)
	}
	if facts := client.facts(t, first.ID); facts.Seller != "New shop" {
		t.Fatalf("the stale form restored the old seller: %+v", facts)
	}
	var notes string
	server.application.Store.Database.QueryRow(`SELECT notes FROM items WHERE id = ?`, second.ID).Scan(&notes)
	if notes != "" {
		t.Fatal("a rejected save partly changed the sibling")
	}

	reloaded := client.facts(t, second.ID)
	if retry := client.put(fmt.Sprintf("/api/v1/items/%d", second.ID), reloaded.Revision, map[string]any{"name": "Footstool", "notes": "draft", "seller": reloaded.Seller, "orderReference": reloaded.OrderReference}); retry.Status != http.StatusOK {
		t.Fatalf("a deliberate retry after reloading failed: %d", retry.Status)
	}
	if facts := client.facts(t, first.ID); facts.Seller != "New shop" {
		t.Fatalf("retry changed shared facts: %+v", facts)
	}
}

func TestJoiningAPurchaseUpdatesSellerSearch(t *testing.T) {
	for _, tc := range []struct {
		name, seller, want, absent string
	}{
		{"changed seller", "South", "South", "North"},
		{"blank seller", "", "North", "South"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newTestServer(t)
			client := server.claimed()
			checkSearch := func(stage, seller string, want ...int64) {
				t.Helper()
				result := client.do(http.MethodGet, "/api/v1/items?q="+seller, nil)
				if result.Status != http.StatusOK {
					t.Fatalf("%s search %q: %d %s", stage, seller, result.Status, result.Body)
				}
				var page struct {
					Items []itemResponse `json:"items"`
					Total int            `json:"total"`
				}
				result.json(t, &page)
				ids := make([]int64, len(page.Items))
				for i, item := range page.Items {
					ids[i] = item.ID
				}
				slices.Sort(ids)
				slices.Sort(want)
				if page.Total != len(want) || !slices.Equal(ids, want) {
					t.Errorf("%s search %q returned %v (total %d), want %v", stage, seller, ids, page.Total, want)
				}
			}

			a := client.createItem(map[string]any{"name": "A", "seller": "North"})
			checkSearch("before join", "North", a.ID)
			b := client.createItem(map[string]any{"name": "B", "purchaseId": a.PurchaseID, "seller": tc.seller})
			checkPurchase := func(stage string) {
				t.Helper()
				for _, id := range []int64{a.ID, b.ID} {
					facts := client.facts(t, id)
					if facts.PurchaseID != a.PurchaseID || facts.Seller != tc.want {
						t.Errorf("%s item %d: got purchase %d seller %q, want %d %q", stage, id, facts.PurchaseID, facts.Seller, a.PurchaseID, tc.want)
					}
				}
				checkSearch(stage, tc.want, a.ID, b.ID)
				checkSearch(stage, tc.absent)
			}
			checkPurchase("after join")

			// Stop and drain all HTTP requests before replacing the database handle.
			// newTestServer starts no background workers.
			server.http.Close()
			if err := server.application.Store.Reopen(t.Context(), ""); err != nil {
				t.Fatal(err)
			}
			server.http = httptest.NewServer(server.http.Config.Handler)
			defer server.http.Close()
			checkPurchase("after reopen")

			// A later join must move both earlier items and leave a different
			// purchase with the same seller alone.
			other := client.createItem(map[string]any{"name": "Other", "seller": tc.want})
			c := client.createItem(map[string]any{"name": "C", "purchaseId": a.PurchaseID, "seller": "West"})
			checkSearch("after second join", "West", a.ID, b.ID, c.ID)
			checkSearch("after second join", tc.want, other.ID)
		})
	}
}
