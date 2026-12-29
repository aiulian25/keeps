package server

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
)

func TestRestorePreparedDownloads(t *testing.T) {
	replacement := newTestServer(t).claimed()
	replacement.createItem(map[string]any{"name": "Replacement marker"})
	archive := replacement.fetchDownload("/api/v1/backups", map[string]string{"passphrase": backupPassphrase})
	s := newTestServer(t)
	original := s.claimed()
	id, path := prepareText(t, s.application)
	url := downloadPathPrefix + id
	if r := original.do("GET", url+"/status", nil); r.Status != http.StatusNoContent {
		t.Fatalf("initial status %d", r.Status)
	}
	if r := original.restore(archive.Body, backupPassphrase); r.Status != http.StatusOK {
		t.Fatalf("restore %d %s", r.Status, r.code())
	}
	d := &s.application.downloads
	d.mutex.Lock()
	_, ready := d.entries[id]
	owned := d.owned[path]
	d.mutex.Unlock()
	if ready || owned {
		t.Fatalf("old download retained after restore: ready=%t owned=%t", ready, owned)
	}
	checkDownloadPath(t, path, false)

	c := s.newClient()
	if r := c.do("POST", "/api/v1/sessions", map[string]string{"username": testUsername, "password": testPassword}); r.Status/100 != 2 {
		t.Fatalf("sign in %d", r.Status)
	}
	c.refreshCSRF()
	gone := func(p string) {
		t.Helper()
		if r := c.do("GET", p, nil); r.Status != 404 || r.code() != "download_expired" {
			t.Fatalf("expected expired download, got %d", r.Status)
		}
	}
	gone(url + "/status")
	gone(url)
	var fresh preparedFile
	c.do("POST", "/api/v1/exports", map[string]string{"format": "csv"}).json(t, &fresh)
	d.mutex.Lock()
	owner := d.entries[strings.TrimPrefix(fresh.DownloadURL, downloadPathPrefix)].userID
	d.mutex.Unlock()
	if owner != 1 {
		t.Fatalf("expected same numeric owner ID 1, got %d", owner)
	}
	if r := c.do("GET", fresh.DownloadURL+"/status", nil); r.Status != 204 {
		t.Fatalf("fresh status %d", r.Status)
	}
	if r := c.do("GET", fresh.DownloadURL, nil); r.Status != 200 || !bytes.Contains(r.Body, []byte("Replacement marker")) {
		t.Fatalf("expected replacement CSV, got status %d", r.Status)
	}
	gone(fresh.DownloadURL)
}
