package server

import (
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aiulian25/keeps/internal/auth"
	"github.com/aiulian25/keeps/internal/httpapi"
)

func withDownloadWorkers(t *testing.T, check func(*testing.T, *Application)) {
	app := newTestServer(t).application
	app.modules = nil
	synctest.Test(t, func(t *testing.T) {
		app.startBackground(t.Context())
		defer app.pauseBackground()
		synctest.Wait()
		check(t, app)
	})
}

func prepareText(t *testing.T, a *Application) (string, string) {
	t.Helper()
	var path string
	url, _, err := a.downloads.prepare(a.temporaryDirectory(), 1, "test.txt", "text/plain", func(w io.Writer) error {
		path = w.(*os.File).Name()
		_, err := io.WriteString(w, "hello")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimPrefix(url, downloadPathPrefix), path
}

func checkDownloadPath(t *testing.T, path string, want bool) {
	t.Helper()
	if _, err := os.Stat(path); (want && err != nil) || (!want && !os.IsNotExist(err)) {
		t.Errorf("%s expected present=%v, stat returned %v", path, want, err)
	}
}

func TestDownloadIdleExpiry(t *testing.T) {
	withDownloadWorkers(t, func(t *testing.T, a *Application) {
		time.Sleep(time.Second)
		id, path := prepareText(t, a)
		time.Sleep(15*time.Minute - time.Second)
		synctest.Wait()
		checkDownloadPath(t, path, true)
		time.Sleep(time.Second)
		if _, ok := a.downloads.take(id, 1); ok {
			t.Error("accepted at expiry")
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		a.downloads.mutex.Lock()
		_, present := a.downloads.entries[id]
		a.downloads.mutex.Unlock()
		if present {
			t.Error("expired entry retained")
		}
		checkDownloadPath(t, path, false)
	})
}

func TestDownloadRestartCleanup(t *testing.T) {
	a := newTestServer(t).application
	dir := a.temporaryDirectory()
	old := time.Now().Add(-time.Hour)
	for _, name := range []string{"download-123", "upload-123"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	a.startBackground(t.Context())
	defer a.pauseBackground()
	checkDownloadPath(t, filepath.Join(dir, "download-123"), false)
	checkDownloadPath(t, filepath.Join(dir, "upload-123"), true)
}

type slowDownload struct{ *httptest.ResponseRecorder }

func (w slowDownload) Write(b []byte) (int, error) {
	time.Sleep(17 * time.Minute)
	return w.ResponseRecorder.Write(b)
}

func TestDownloadActiveFiles(t *testing.T) {
	withDownloadWorkers(t, func(t *testing.T, a *Application) {
		var path string
		url, _, err := a.downloads.prepare(a.temporaryDirectory(), 1, "test.txt", "text/plain", func(w io.Writer) error {
			path = w.(*os.File).Name()
			if _, err := io.WriteString(w, "hello"); err != nil {
				return err
			}
			old := time.Now().Add(-48 * time.Hour)
			if err := os.Chtimes(path, old, old); err != nil {
				return err
			}
			time.Sleep(17 * time.Minute)
			a.runMaintenance(t.Context())
			checkDownloadPath(t, path, true)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		checkDownloadPath(t, path, true)
		req := httptest.NewRequest("GET", url, nil)
		req = req.WithContext(auth.WithPrincipal(req.Context(), auth.Principal{UserID: 1}))
		req.SetPathValue("id", strings.TrimPrefix(url, downloadPathPrefix))
		out := slowDownload{httptest.NewRecorder()}
		done := make(chan error, 1)
		go func() { done <- a.handleDownload(out, req) }()
		time.Sleep(16 * time.Minute)
		a.runMaintenance(t.Context())
		checkDownloadPath(t, path, true)
		if err := <-done; err != nil || out.Body.String() != "hello" {
			t.Fatalf("transfer %v %q", err, out.Body.String())
		}
		checkDownloadPath(t, path, false)
	})
}

func TestDownloadPauseAndResume(t *testing.T) {
	withDownloadWorkers(t, func(t *testing.T, a *Application) {
		_, path := prepareText(t, a)
		a.pauseBackground()
		time.Sleep(17 * time.Minute)
		checkDownloadPath(t, path, true)
		a.resumeBackground()
		checkDownloadPath(t, path, false)
		_, path = prepareText(t, a)
		time.Sleep(16 * time.Minute)
		synctest.Wait()
		checkDownloadPath(t, path, false)
	})
}

func TestDownloadRemovalRetry(t *testing.T) {
	withDownloadWorkers(t, func(t *testing.T, a *Application) {
		id, path := prepareText(t, a)
		// A non-empty directory makes removal fail even when running as root.
		saved := filepath.Join(a.temporaryDirectory(), "saved")
		if err := os.Rename(path, saved); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		blocked := filepath.Join(path, "blocked")
		if err := os.Rename(saved, blocked); err != nil {
			t.Fatal(err)
		}
		time.Sleep(16 * time.Minute)
		synctest.Wait()
		checkDownloadPath(t, blocked, true)
		if _, ok := a.downloads.take(id, 1); ok {
			t.Fatal("cleanup failure revived token")
		}
		if err := os.Rename(blocked, saved); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(saved, path); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		checkDownloadPath(t, path, false)
	})
}

func TestDownloadStatusClock(t *testing.T) {
	withDownloadWorkers(t, func(t *testing.T, a *Application) {
		id, path := prepareText(t, a)
		confirmed := time.Now()
		status := func(user int64) error {
			req := httptest.NewRequest("GET", downloadPathPrefix+id+"/status", nil)
			req.SetPathValue("id", id)
			req = req.WithContext(auth.WithPrincipal(req.Context(), auth.Principal{UserID: user, ReauthenticatedAt: confirmed.Format(time.RFC3339Nano)}))
			return auth.RequireRecentReauthentication(a.handleDownloadStatus)(httptest.NewRecorder(), req)
		}
		if err := status(2); err != errDownloadGone {
			t.Fatalf("other user: %v", err)
		}
		time.Sleep(10*time.Minute - 3*time.Second)
		if err := status(1); err != httpapi.ErrReauthenticate {
			t.Fatalf("near confirmation boundary: %v", err)
		}
		time.Sleep(time.Minute)
		if err := status(1); err != httpapi.ErrReauthenticate {
			t.Fatalf("stale confirmation: %v", err)
		}
		confirmed = time.Now()
		if err := status(1); err != nil {
			t.Fatal(err)
		}
		checkDownloadPath(t, path, true)
		time.Sleep(4 * time.Minute)
		if err := status(1); err != errDownloadGone {
			t.Fatalf("near expiry: %v", err)
		}
		time.Sleep(time.Minute)
		if err := status(1); err != errDownloadGone {
			t.Fatalf("expired: %v", err)
		}
	})
}

func TestDownloadStatusHTTP(t *testing.T) {
	server := newTestServer(t)
	c := server.claimed()
	start := time.Now()
	var prepared preparedFile
	c.do("POST", "/api/v1/exports", map[string]string{"format": "csv"}).json(t, &prepared)
	if prepared.ExpiresAt.Before(start.Add(15*time.Minute)) || prepared.ExpiresAt.After(time.Now().Add(15*time.Minute)) {
		t.Fatalf("expiry %v", prepared.ExpiresAt)
	}
	status := func() response { return c.do("GET", prepared.DownloadURL+"/status", nil) }
	if _, err := server.application.Store.Database.Exec("UPDATE sessions SET reauthenticated_at = '2000-01-01T00:00:00Z'"); err != nil {
		t.Fatal(err)
	}
	if r := status(); r.Status != 403 || r.code() != "reauthentication_required" {
		t.Fatalf("stale: %d %s", r.Status, r.Body)
	}
	if r := c.do("POST", "/api/v1/account/reauthenticate", map[string]string{"password": testPassword}); r.Status != 204 {
		t.Fatalf("reauth: %d", r.Status)
	}
	for range 2 {
		if r := status(); r.Status != 204 || len(r.Body) != 0 || r.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("probe: %d %v", r.Status, r.Header)
		}
	}
	if r := c.do("GET", prepared.DownloadURL, nil); r.Status != 200 || len(r.Body) == 0 {
		t.Fatalf("transfer: %d", r.Status)
	}
	if r := status(); r.Status != 404 || r.code() != "download_expired" {
		t.Fatalf("used: %d", r.Status)
	}
}
