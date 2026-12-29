package importer

import (
	"bytes"
	"testing"

	"github.com/aiulian25/keeps/internal/attachments"
	"github.com/aiulian25/keeps/internal/blob"
)

func TestDraftImagesRequireLiveImportLinks(t *testing.T) {
	ctx := t.Context()
	const photoURL = "https://shop.example/lamp.png"
	service, db := newTestService(t, &fakeFetcher{pages: map[string][]byte{photoURL: pngImage()}})
	draft, err := service.StartFromPage(ctx, 1, 1, PageSnapshot{
		URL: "https://shop.example/lamp", Title: "Lamp",
		MetaTags: []MetaTag{{Key: "og:title", Value: "Lamp"}, {Key: "og:image", Value: photoURL}},
	})
	if err != nil || !service.processNext(ctx) {
		t.Fatalf("prepare import: %v", err)
	}
	review, err := service.Get(ctx, 1, draft.ID)
	if err != nil || len(review.Candidates) != 1 || len(review.Candidates[0].ImageIDs) != 1 || len(review.Images) != 1 {
		t.Fatalf("expected one candidate and one linked photo: %+v, %v", review, err)
	}
	photo := review.Images[0]
	var key string
	if err := db.Database.QueryRow("SELECT storage_key FROM attachments WHERE id = ?", photo.ID).Scan(&key); err != nil {
		t.Fatal(err)
	}
	if photo.ID != review.Candidates[0].ImageIDs[0] || photo.Kind != attachments.KindPhoto || photo.Filename != "lamp.png" ||
		!photo.HasPreview || photo.Token == "" || photo.Token != blob.AttachmentToken(key) {
		t.Fatalf("incorrect draft photo metadata for ID %d", photo.ID)
	}

	// Leave the old numeric ID in result_json. Once the live link is gone,
	// cleanup can release that ID to another upload with the same filename.
	if _, err := db.Database.Exec("DELETE FROM import_images WHERE import_id = ?", draft.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Database.Exec("UPDATE attachments SET created_at = '2000-01-01T00:00:00Z' WHERE id = ?", photo.ID); err != nil {
		t.Fatal(err)
	}
	if err := service.items.PurgeAbandonedAttachments(ctx); err != nil {
		t.Fatal(err)
	}
	replacement, err := service.attachments.Save(ctx, 1, attachments.KindPhoto, photo.Filename, photo.MediaType, bytes.NewReader(pngImage()))
	if err != nil || replacement.ID != photo.ID || replacement.Token == photo.Token {
		t.Fatalf("expected a distinct upload reusing ID %d: %v", photo.ID, err)
	}
	reloaded, err := service.Get(ctx, 1, draft.ID)
	if err != nil || len(reloaded.Candidates) != 1 || len(reloaded.Candidates[0].ImageIDs) != 0 || len(reloaded.Images) != 0 {
		t.Fatalf("old draft offered a replacement image: %+v, %v", reloaded, err)
	}
}
