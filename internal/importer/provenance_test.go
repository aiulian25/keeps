package importer

import (
	"maps"
	"strings"
	"testing"

	"github.com/aiulian25/keeps/internal/items"
)

func saveReviewedLamp(t *testing.T, service *Service, seller string, purchaseID int64) items.Item {
	t.Helper()
	ctx := t.Context()
	draft, err := service.StartFromPage(ctx, 1, 1, PageSnapshot{
		URL: "https://shop.example/lamp",
		StructuredData: []string{`{"@context":"https://schema.org","@type":"Product",
			"name":"Desk lamp","brand":"Suggested","model":"L1","offers":{"@type":"Offer",
			"seller":{"name":"North"},"price":"49.00","priceCurrency":"GBP"}}`},
	})
	if err != nil || !service.processNext(ctx) {
		t.Fatalf("prepare lamp: %v", err)
	}
	review, err := service.Get(ctx, 1, draft.ID)
	if err != nil || review.State != StateDone || len(review.Candidates) != 1 || review.RetrievedAt == "" {
		t.Fatalf("review: %+v, %v", review, err)
	}
	candidate := review.Candidates[0]
	if candidate.Name != "Desk lamp" || candidate.Brand != "Suggested" || candidate.Seller != "North" || candidate.Model != "L1" {
		t.Fatalf("unexpected suggestions: %+v", candidate)
	}
	input := items.Input{Name: candidate.Name, Brand: "Corrected", Model: candidate.Model, Seller: seller, PurchaseID: purchaseID}
	saved, err := service.Save(ctx, 1, 1, draft.ID, 0, input, "")
	if err != nil || saved.Listing == nil || saved.Listing.RetrievedAt != review.RetrievedAt {
		t.Fatalf("save: listing %+v, %v", saved.Listing, err)
	}
	return saved
}

func TestImportFieldOriginsAfterReviewAndEdit(t *testing.T) {
	ctx := t.Context()
	service, db := newTestService(t, &fakeFetcher{})
	accepted := saveReviewedLamp(t, service, "North", 0)
	changed := saveReviewedLamp(t, service, "South", 0)
	cleared := saveReviewedLamp(t, service, "", 0)
	if err := db.Reopen(ctx, ""); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		item   items.Item
		source string
	}{{accepted, "import"}, {changed, "user"}, {cleared, "user"}} {
		got, err := service.items.Get(ctx, 1, test.item.ID)
		if err != nil || got.Listing == nil || got.Listing.SourceHost != "shop.example" || got.Listing.RetrievedAt != test.item.Listing.RetrievedAt ||
			got.Listing.Price == nil || got.PricePaid != nil || got.FieldSources["pricePaid"] == "import" {
			t.Fatalf("listing and paid price after reload: %+v, %+v, %v", got.Listing, got.PricePaid, err)
		}
		want := map[string]string{"name": "import", "brand": "user", "model": "import", "seller": test.source}
		if got.Seller != test.item.Seller || !maps.Equal(got.FieldSources, want) {
			t.Fatalf("reviewed seller %q: %v, want %v", got.Seller, got.FieldSources, want)
		}
		edited, err := service.items.Update(ctx, 1, got.ID, got.Revision, items.Input{
			Name: "Reading lamp", Brand: got.Brand, Model: got.Model, Seller: got.Seller,
		})
		want["name"] = "user"
		if err != nil || !maps.Equal(edited.FieldSources, want) {
			t.Fatalf("after name edit: %v, %v", edited.FieldSources, err)
		}
	}
}

func TestImportFieldOriginsOnSharedSellerChange(t *testing.T) {
	for _, mode := range []string{"edit", "join"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			service, _ := newTestService(t, &fakeFetcher{})
			lamp := saveReviewedLamp(t, service, "North", 0)
			input := items.Input{Name: "Bulb", PurchaseID: lamp.PurchaseID, OrderReference: "Invoice A"}
			sibling, err := service.items.Create(ctx, 1, 1, "", input, nil)
			if err != nil || sibling.Seller != "North" || sibling.Listing != nil || sibling.FieldSources["seller"] == "import" {
				t.Fatalf("manual join inherited listing data: %+v, %v", sibling.FieldSources, err)
			}
			input.Seller, input.OrderReference = "North", "Invoice B"
			sibling, err = service.items.Update(ctx, 1, sibling.ID, sibling.Revision, input)
			if err != nil {
				t.Fatal(err)
			}
			got, err := service.items.Get(ctx, 1, lamp.ID)
			if err != nil || got.OrderReference != "Invoice B" || !maps.Equal(got.FieldSources, lamp.FieldSources) {
				t.Fatalf("order-only change: %v, %v", got.FieldSources, err)
			}

			input.Seller = "South"
			if mode == "edit" {
				_, err = service.items.Update(ctx, 1, sibling.ID, sibling.Revision, input)
			} else {
				input.Name = "Shade"
				_, err = service.items.Create(ctx, 1, 1, "", input, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err = service.items.Get(ctx, 1, lamp.ID)
			want := maps.Clone(lamp.FieldSources)
			want["seller"] = "user"
			if err != nil || got.Seller != "South" || !maps.Equal(got.FieldSources, want) {
				t.Fatalf("after shared seller %s: %q, %v, %v", mode, got.Seller, got.FieldSources, err)
			}
		})
	}
}

func TestImportFieldOriginsOnPurchaseJoin(t *testing.T) {
	ctx := t.Context()
	service, _ := newTestService(t, &fakeFetcher{})
	original := saveReviewedLamp(t, service, "South", 0)
	inherited := saveReviewedLamp(t, service, "", original.PurchaseID)
	if inherited.Seller != "South" || inherited.FieldSources["seller"] != "" {
		t.Fatalf("inherited seller %q: %v", inherited.Seller, inherited.FieldSources)
	}
	if err := service.items.Trash(ctx, 1, inherited.ID); err != nil {
		t.Fatal(err)
	}
	accepted := saveReviewedLamp(t, service, "North", original.PurchaseID)
	if accepted.FieldSources["seller"] != "import" {
		t.Fatalf("joining item's sources: %v", accepted.FieldSources)
	}
	if err := service.items.Restore(ctx, 1, inherited.ID); err != nil {
		t.Fatal(err)
	}
	for _, sibling := range []items.Item{original, inherited} {
		got, err := service.items.Get(ctx, 1, sibling.ID)
		if err != nil || got.Seller != "North" || got.FieldSources["seller"] != "user" || got.FieldSources["name"] != "import" {
			t.Fatalf("sibling %d borrowed the joining listing: %q, %v, %v", sibling.ID, got.Seller, got.FieldSources, err)
		}
	}

	// Joining an existing purchase through PUT may also inherit a seller.
	other := saveReviewedLamp(t, service, "South", 0)
	moved, err := service.items.Update(ctx, 1, accepted.ID, accepted.Revision, items.Input{
		Name: accepted.Name, Model: accepted.Model, Brand: accepted.Brand, PurchaseID: other.PurchaseID,
	})
	if err != nil || moved.Seller != "South" || moved.FieldSources["seller"] != "" || moved.FieldSources["name"] != "import" {
		t.Fatalf("moved item inherited %q: %v, %v", moved.Seller, moved.FieldSources, err)
	}
}

func TestImportFieldOriginsFailureRollsBackPurchase(t *testing.T) {
	ctx := t.Context()
	service, db := newTestService(t, &fakeFetcher{})
	lamp := saveReviewedLamp(t, service, "North", 0)
	if _, err := db.Database.Exec(`CREATE TRIGGER reject_origin BEFORE UPDATE ON field_provenance
		WHEN OLD.field = 'seller' BEGIN SELECT RAISE(ABORT, 'seller origin failed'); END`); err != nil {
		t.Fatal(err)
	}
	input := items.Input{Name: "Shade", PurchaseID: lamp.PurchaseID, Seller: "South"}
	_, err := service.items.Create(ctx, 1, 1, "", input, nil)
	if err == nil || !strings.Contains(err.Error(), "seller origin failed") {
		t.Fatalf("expected the seller origin write to fail, got %v", err)
	}
	got, err := service.items.Get(ctx, 1, lamp.ID)
	if err != nil || got.Revision != lamp.Revision || got.Seller != lamp.Seller ||
		len(got.SharedWith) != 0 || !maps.Equal(got.FieldSources, lamp.FieldSources) {
		t.Fatalf("after failed join: seller %q, revision %d, siblings %v, sources %v, %v", got.Seller, got.Revision, got.SharedWith, got.FieldSources, err)
	}
}

func TestImportFieldOriginsLeaveUnknownHistoryUnspecified(t *testing.T) {
	ctx := t.Context()
	service, db := newTestService(t, &fakeFetcher{})
	lamp := saveReviewedLamp(t, service, "North", 0)
	// A listing snapshot alone cannot establish which suggestions were accepted.
	if _, err := db.Database.Exec("DELETE FROM field_provenance WHERE item_id = ?", lamp.ID); err != nil {
		t.Fatal(err)
	}
	legacy, err := service.items.Get(ctx, 1, lamp.ID)
	if err != nil || legacy.Listing == nil || len(legacy.FieldSources) != 0 {
		t.Fatalf("legacy sources: %v, %v", legacy.FieldSources, err)
	}
	edited, err := service.items.Update(ctx, 1, lamp.ID, legacy.Revision, items.Input{
		Name: lamp.Name, Brand: lamp.Brand, Model: lamp.Model, Seller: lamp.Seller, Notes: "Spare",
	})
	if err != nil || len(edited.FieldSources) != 1 || edited.FieldSources["notes"] != "user" {
		t.Fatalf("unrelated edit inferred sources: %v, %v", edited.FieldSources, err)
	}
}
