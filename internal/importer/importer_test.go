package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/png"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/aiulian25/keeps/internal/attachments"
	"github.com/aiulian25/keeps/internal/blob"
	"github.com/aiulian25/keeps/internal/importer/extract"
	"github.com/aiulian25/keeps/internal/items"
	"github.com/aiulian25/keeps/internal/safefetch"
	"github.com/aiulian25/keeps/internal/store"
)

type fakeFetcher struct {
	pages    map[string][]byte
	failures map[string]error
	requests []string
}

func (f *fakeFetcher) Get(ctx context.Context, rawURL string, limits safefetch.Limits, accept string) (*safefetch.Response, error) {
	f.requests = append(f.requests, rawURL)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err, failed := f.failures[rawURL]; failed {
		return nil, err
	}
	body, found := f.pages[rawURL]
	if !found {
		return nil, &safefetch.Error{Code: safefetch.CodeNotFound}
	}
	final, _ := url.Parse(rawURL)
	return &safefetch.Response{FinalURL: final, StatusCode: 200, Body: body}, nil
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("..", "..", "testdata", "imports", name))
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func newTestService(t *testing.T, fetcher Fetcher) (*Service, *store.Store) {
	t.Helper()
	directory := t.TempDir()
	database, err := store.Open(context.Background(), filepath.Join(directory, "keeps.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	database.Database.Exec(`INSERT INTO households (id, name, created_at) VALUES (1, 'Home', 'now')`)
	database.Database.Exec(`INSERT INTO users (id, household_id, username, display_name, password_hash, webauthn_handle, created_at, updated_at) VALUES (1, 1, 'a', 'a', 'x', x'01', 'now', 'now')`)
	blobs, _ := blob.New(filepath.Join(directory, "blobs"), filepath.Join(directory, "tmp"))
	attachmentService := attachments.NewService(database, blobs, directory)
	return NewService(database, fetcher, attachmentService, items.NewService(database)), database
}

func pngImage() []byte {
	var buffer bytes.Buffer
	png.Encode(&buffer, image.NewRGBA(image.Rect(0, 0, 8, 8)))
	return buffer.Bytes()
}

func TestImportReviewAndSaveKeepsListingSeparateFromPaid(t *testing.T) {
	page := fixture(t, "jsonld-product.html")
	fetcher := &fakeFetcher{pages: map[string][]byte{"https://shop.example/p/1": page}}
	extractedImages := imageURLs(t, page, "https://shop.example/p/1")
	for _, imageURL := range extractedImages {
		fetcher.pages[imageURL] = pngImage()
	}
	service, database := newTestService(t, fetcher)
	ctx := context.Background()

	draft, err := service.Start(ctx, 1, 1, "https://shop.example/p/1#reviews")
	if err != nil || strings.Contains(draft.SourceURL, "#") {
		t.Fatalf("start: %v %s", err, draft.SourceURL)
	}
	if !service.processNext(ctx) {
		t.Fatal("job not processed")
	}
	loaded, _ := service.Get(ctx, 1, draft.ID)
	if loaded.State != StateDone || len(loaded.Candidates) == 0 || loaded.Candidates[0].ListingPrice == nil {
		t.Fatalf("draft: %+v", loaded)
	}
	candidate := loaded.Candidates[0]
	if len(extractedImages) > 0 && len(candidate.ImageIDs) == 0 {
		t.Fatal("product images not stored")
	}

	var itemCount int
	database.Database.QueryRow(`SELECT count(*) FROM items`).Scan(&itemCount)
	if itemCount != 0 {
		t.Fatal("import saved an item without review")
	}

	input := items.Input{Name: candidate.Name, Description: "My own words", PricePaid: &items.Money{Amount: "79", Currency: "GBP"}, AttachmentIDs: candidate.ImageIDs}
	saved, err := service.Save(ctx, 1, 1, draft.ID, 0, input, "")
	if err != nil {
		t.Fatal(err)
	}
	if saved.Listing == nil || saved.Listing.Price == nil || saved.PricePaid.Amount != "79.00" {
		t.Fatalf("listing/paid not separated: %+v %+v", saved.Listing, saved.PricePaid)
	}
	if saved.PurchaseDate != nil {
		t.Fatal("import time used as purchase date")
	}
	if saved.FieldSources["name"] != "import" || saved.FieldSources["description"] != "user" {
		t.Fatalf("provenance: %v", saved.FieldSources)
	}
}

func imageURLs(t *testing.T, page []byte, pageURL string) []string {
	t.Helper()
	parsed, _ := url.Parse(pageURL)
	var found []string
	for _, candidate := range mustExtract(t, parsed, page).Candidates {
		found = append(found, candidate.ImageURLs...)
	}
	return found
}

func TestImportFailuresAndFallbacks(t *testing.T) {
	login := &safefetch.Error{Code: safefetch.CodeNeedsLogin}
	fetcher := &fakeFetcher{
		pages: map[string][]byte{
			"https://shop.example/title":         fixture(t, "title-only.html"),
			"https://blocked.example/robots.txt": []byte("User-agent: *\nDisallow: /\n"),
			"https://blocked.example/p":          fixture(t, "jsonld-product.html"),
		},
		failures: map[string]error{"https://shop.example/orders/123": login},
	}
	service, _ := newTestService(t, fetcher)
	ctx := context.Background()

	run := func(link string) Draft {
		draft, err := service.Start(ctx, 1, 1, link)
		if err != nil {
			t.Fatalf("%s: %v", link, err)
		}
		service.processNext(ctx)
		loaded, _ := service.Get(ctx, 1, draft.ID)
		return loaded
	}
	if draft := run("https://shop.example/orders/123"); draft.State != StateFailed || draft.ErrorCode != "needs_login" || draft.SourceURL == "" {
		t.Fatalf("login page: %+v", draft)
	}
	if draft := run("https://blocked.example/p"); draft.ErrorCode != "blocked" {
		t.Fatalf("robots disallow ignored: %+v", draft)
	}
	if draft := run("https://shop.example/title"); draft.State != StateDone || !draft.Partial || draft.Candidates[0].Name == "" {
		t.Fatalf("title-only partial: %+v", draft)
	}

	if _, err := service.Start(ctx, 1, 1, "https://bucket.s3.example/invoice.pdf?X-Amz-Signature=abc&X-Amz-Credential=x"); err == nil || !strings.Contains(err.Error(), "private_document_link") {
		t.Fatalf("signed invoice link not refused: %v", err)
	}
	before := len(fetcher.requests)
	if _, err := service.Start(ctx, 1, 1, "http://192.168.10.1/admin"); err == nil {
		t.Fatal("private address accepted")
	}
	if len(fetcher.requests) != before {
		t.Fatal("refused link was fetched")
	}
}

func TestCancelAndRestartRecovery(t *testing.T) {
	service, database := newTestService(t, &fakeFetcher{pages: map[string][]byte{}})
	ctx := context.Background()
	draft, _ := service.Start(ctx, 1, 1, "https://shop.example/p")
	if err := service.Cancel(ctx, 1, draft.ID); err != nil {
		t.Fatal(err)
	}
	if service.processNext(ctx) {
		t.Fatal("cancelled job was processed")
	}

	interrupted, _ := service.Start(ctx, 1, 1, "https://shop.example/q")
	database.Database.Exec(`UPDATE imports SET state = 'running', attempts = 1 WHERE id = ?`, interrupted.ID)
	service.recoverInterrupted(ctx)
	if loaded, _ := service.Get(ctx, 1, interrupted.ID); loaded.State != StateQueued {
		t.Fatalf("interrupted job not retryable: %s", loaded.State)
	}
	database.Database.Exec(`UPDATE imports SET state = 'running', attempts = 2 WHERE id = ?`, interrupted.ID)
	service.recoverInterrupted(ctx)
	if loaded, _ := service.Get(ctx, 1, interrupted.ID); loaded.State != StateFailed || loaded.ErrorCode != "timeout" {
		t.Fatalf("exhausted job not failed: %+v", loaded)
	}
	if _, err := service.Get(ctx, 2, interrupted.ID); err == nil {
		t.Fatal("another household could read the import")
	}
}

func mustExtract(t *testing.T, pageURL *url.URL, page []byte) extract.Result {
	t.Helper()
	result, err := extract.Extract(pageURL, page)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestFailedImageIsNotGivenToOtherVariants(t *testing.T) {
	fetcher := &fakeFetcher{pages: map[string][]byte{"https://shop.example/good.png": pngImage(), "https://shop.example/p/2": []byte("<html></html>")}}
	service, database := newTestService(t, fetcher)
	ctx := context.Background()
	draft, err := service.Start(ctx, 1, 1, "https://shop.example/p/2")
	if err != nil {
		t.Fatal(err)
	}
	shared := []string{"https://shop.example/missing.png", "https://shop.example/good.png"}
	extracted := extract.Result{Candidates: []extract.Candidate{{ImageURLs: shared}, {ImageURLs: shared}}}
	candidates := make([]Candidate, 2)
	if _, err := database.Database.Exec("UPDATE imports SET state = 'running', attempts = 1 WHERE id = ?", draft.ID); err != nil {
		t.Fatal(err)
	}
	service.downloadImages(ctx, importJob{id: draft.ID, householdID: 1, attempt: 1}, extracted, candidates)
	for index, candidate := range candidates {
		if len(candidate.ImageIDs) != 1 || candidate.ImageIDs[0] == 0 {
			t.Fatalf("variant %d got %v", index, candidate.ImageIDs)
		}
	}
	if len(fetcher.requests) != 2 {
		t.Fatalf("each distinct image should be tried once: %v", fetcher.requests)
	}

	legacy, _ := json.Marshal(Result{Candidates: []Candidate{{Name: "Old draft", ImageIDs: []int64{0, candidates[0].ImageIDs[0]}}}})
	database.Database.Exec(`UPDATE imports SET state = ?, result_json = ? WHERE id = ?`, StateDone, string(legacy), draft.ID)
	loaded, _ := service.Get(ctx, 1, draft.ID)
	if ids := loaded.Candidates[0].ImageIDs; len(ids) != 1 || ids[0] == 0 {
		t.Fatalf("a stored draft still offers a failed image: %v", ids)
	}
	if _, err := service.Save(ctx, 1, 1, draft.ID, 0, items.Input{Name: "Second variant", AttachmentIDs: loaded.Candidates[0].ImageIDs}, ""); err != nil {
		t.Fatalf("second variant could not be saved: %v", err)
	}
}

func TestImportedPhotoWithAnOversizedExtensionStillImports(t *testing.T) {
	oddImage := "https://shop.example/photo." + strings.Repeat("a", 2*attachments.FilenameMaximumRunes)
	page := []byte(`<html><head><meta property="og:title" content="Desk lamp"><meta property="og:image" content="` + oddImage + `"></head></html>`)
	fetcher := &fakeFetcher{pages: map[string][]byte{
		"https://shop.example/p/odd":     page,
		oddImage:                         pngImage(),
		"https://shop.example/p/normal":  []byte(`<html><head><meta property="og:title" content="Chair"><meta property="og:image" content="https://shop.example/chair.png"></head></html>`),
		"https://shop.example/chair.png": pngImage(),
	}}
	service, database := newTestService(t, fetcher)
	ctx := context.Background()

	for _, pageURL := range []string{"https://shop.example/p/odd", "https://shop.example/p/normal"} {
		draft, err := service.Start(ctx, 1, 1, pageURL)
		if err != nil {
			t.Fatal(err)
		}
		if !service.processNext(ctx) {
			t.Fatalf("%s was not processed", pageURL)
		}
		loaded, _ := service.Get(ctx, 1, draft.ID)
		if loaded.State != StateDone || len(loaded.Candidates) != 1 || len(loaded.Candidates[0].ImageIDs) != 1 {
			t.Fatalf("%s: %+v", pageURL, loaded)
		}
		var filename, checksum string
		database.Database.QueryRow(`SELECT filename, sha256 FROM attachments WHERE id = ?`, loaded.Candidates[0].ImageIDs[0]).Scan(&filename, &checksum)
		original := sha256.Sum256(pngImage())
		if filename == "" || utf8.RuneCountInString(filename) > attachments.FilenameMaximumRunes || checksum != hex.EncodeToString(original[:]) {
			t.Fatalf("%s stored %q (%d runes) with checksum %s", pageURL, filename, utf8.RuneCountInString(filename), checksum)
		}
	}
}

func TestCameraOfferReviewAndSave(t *testing.T) {
	for _, tc := range []struct {
		name     string
		missing  bool
		selected int
	}{
		{"first", false, 0}, {"second", false, 1}, {"missing seller", true, 0}, {"alternative after missing seller", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			const link = "https://shop.example/camera"
			page := fixture(t, "jsonld-array-types.html")
			if tc.missing {
				page = bytes.Replace(page, []byte(`"seller": "Shop One"`), []byte(`"seller": ""`), 1)
			}
			service, db := newTestService(t, &fakeFetcher{pages: map[string][]byte{link: page, "https://cdn.example.test/camera.jpg": pngImage()}})
			draft, err := service.Start(ctx, 1, 1, link)
			if err != nil || !service.processNext(ctx) {
				t.Fatalf("start: %v", err)
			}
			review, err := service.Get(ctx, 1, draft.ID)
			if err != nil || len(review.Candidates) != 2 {
				t.Fatalf("review: %+v, %v", review.Candidates, err)
			}
			firstSeller := "Shop One"
			if tc.missing {
				firstSeller = ""
			}
			sellers := []string{firstSeller, "Shop Two"}
			amounts := []string{"499.00", "479.00"}
			for i, c := range review.Candidates {
				if c.Name != "Field Camera X1" || c.ListingPrice == nil || c.ListingPrice.Amount != amounts[i] || c.ListingPrice.Currency != "EUR" || c.Seller != sellers[i] || c.Availability != []string{"", "OutOfStock"}[i] {
					t.Fatalf("offer %d: %+v price %+v", i, c, c.ListingPrice)
				}
				if len(review.Images) != 1 || len(c.ImageIDs) != 1 || c.ImageIDs[0] != review.Images[0].ID {
					t.Fatalf("offer %d lost shared photo: %v", i, c.ImageIDs)
				}
			}
			chosen := review.Candidates[tc.selected]
			saved, err := service.Save(ctx, 1, 1, draft.ID, tc.selected, items.Input{Name: chosen.Name, Seller: chosen.Seller, AttachmentIDs: chosen.ImageIDs}, "")
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Reopen(ctx, ""); err != nil {
				t.Fatal(err)
			}
			got, err := service.items.Get(ctx, 1, saved.ID)
			if err != nil || got.Listing == nil || got.Listing.Price == nil || *got.Listing.Price != *chosen.ListingPrice || got.Seller != sellers[tc.selected] || got.PricePaid != nil || len(got.Photos) != 1 {
				t.Fatalf("saved: %+v, %v", got, err)
			}
			if got.Seller != "" && got.FieldSources["seller"] != "import" {
				t.Fatalf("seller origin: %v", got.FieldSources)
			}
		})
	}
}

func TestOffersKeepProductOrderAndMissingPrices(t *testing.T) {
	ctx := t.Context()
	service, _ := newTestService(t, &fakeFetcher{})
	draft, err := service.StartFromPage(ctx, 1, 1, PageSnapshot{
		URL: "https://shop.example/catalog",
		StructuredData: []string{`[
 {"@type":"Product","name":"Lamp","offers":[
 {"@type":"Offer","seller":"A","availability":"LimitedAvailability"},
 {"@type":"Offer","price":"12","priceCurrency":"GBP","seller":"B"}]},
 {"@type":"Product","name":"Chair","offers":[
 {"@type":"Offer","seller":"C"},
 {"@type":"Offer","seller":"D"}]},
 {"@type":"Product","name":"Desk"}
 ]`},
	})
	if err != nil || !service.processNext(ctx) {
		t.Fatalf("start: %v", err)
	}
	review, err := service.Get(ctx, 1, draft.ID)
	if err != nil || len(review.Candidates) != 5 {
		t.Fatalf("review: %+v, %v", review.Candidates, err)
	}
	for i, want := range []struct {
		product                    int
		name, seller, availability string
	}{
		{1, "Lamp", "B", ""}, {2, "Chair", "C", ""}, {3, "Desk", "", ""},
		{1, "Lamp", "A", "LimitedAvailability"}, {2, "Chair", "D", ""},
	} {
		c := review.Candidates[i]
		if c.ProductNumber != want.product || c.Name != want.name || c.Seller != want.seller || c.Availability != want.availability || (c.ListingPrice != nil) != (i == 0) {
			t.Errorf("candidate %d: %+v", i, c)
		}
	}
}
