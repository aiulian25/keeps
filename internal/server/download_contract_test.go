package server

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// Exercise the public wire format, including a browser-style form with a
// valid body token. Passing the CSRF check does not decode a preparation.
func TestDownloadRequestContract(t *testing.T) {
	server := newTestServer(t)
	c := server.claimed()
	for _, tc := range []struct {
		name, path, field, value, invalid, code, media string
	}{
		{"backup", "/api/v1/backups", "passphrase", backupPassphrase, "short", "passphrase_too_short", "application/octet-stream"},
		{"csv", "/api/v1/exports", "format", "csv", "other", "invalid_format", "text/csv"},
		{"archive", "/api/v1/exports", "format", "archive", "other", "invalid_format", "application/zip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withoutHeader := *c
			withoutHeader.csrf = ""
			missing := withoutHeader.do("POST", tc.path, map[string]string{tc.field: tc.value})
			if missing.Status != 403 || missing.code() != "bad_csrf" {
				t.Fatalf("missing CSRF header: %d %s", missing.Status, missing.code())
			}

			form := url.Values{"csrfToken": {c.csrf}, tc.field: {tc.value}}
			req, err := http.NewRequest("POST", server.http.URL+tc.path, strings.NewReader(form.Encode()))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", c.origin)
			res, err := c.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if res.StatusCode != 400 || (response{Body: body}).code() != "invalid_request" {
				t.Fatalf("form: %d", res.StatusCode)
			}

			invalid := c.do("POST", tc.path, map[string]string{tc.field: tc.invalid})
			var problem struct{ Fields map[string]string }
			invalid.json(t, &problem)
			if invalid.Status != 400 || invalid.code() != tc.code || problem.Fields[tc.field] == "" {
				t.Fatalf("validation: %d %s", invalid.Status, invalid.code())
			}
			if extra := c.do("POST", tc.path, map[string]string{tc.field: tc.value, "csrfToken": c.csrf}); extra.code() != "invalid_request" {
				t.Fatalf("unexpected JSON field: %d %s", extra.Status, extra.code())
			}
			if len(preparedLeftovers(t, server)) != 0 {
				t.Fatal("invalid request left a file")
			}

			result := c.do("POST", tc.path, map[string]string{tc.field: tc.value})
			if result.Status != 200 || !strings.HasPrefix(result.Header.Get("Content-Type"), "application/json") {
				t.Fatalf("preparation: %d %s", result.Status, result.code())
			}
			var file preparedFile
			result.json(t, &file)
			if !strings.HasPrefix(file.DownloadURL, "/api/v1/downloads/") || file.Filename == "" || !file.ExpiresAt.After(time.Now()) || !file.Complete || file.MissingFiles == nil {
				t.Fatal("missing preparation metadata")
			}
			if status := c.do("GET", file.DownloadURL+"/status", nil); status.Status != 204 {
				t.Fatalf("status: %d", status.Status)
			}
			// A plain link carries the session cookie without an Origin or CSRF header.
			stream, err := c.client.Get(server.http.URL + file.DownloadURL)
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Body.Close()
			if stream.StatusCode != 200 || !strings.HasPrefix(stream.Header.Get("Content-Type"), tc.media) || stream.Header.Get("Content-Disposition") != "attachment; filename=\""+file.Filename+"\"" {
				t.Fatalf("attachment: %d %s", stream.StatusCode, stream.Header.Get("Content-Type"))
			}
			if n, err := io.Copy(io.Discard, stream.Body); err != nil || n == 0 {
				t.Fatalf("read %d bytes: %v", n, err)
			}
			if again := c.do("GET", file.DownloadURL, nil); again.Status != 404 || again.code() != "download_expired" {
				t.Fatalf("replay: %d", again.Status)
			}
		})
	}
}
