package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aiulian25/keeps/internal/config"
)

func originConfig(raw string) (config.Configuration, error) {
	return config.Load(func(key string) (string, bool) {
		switch key {
		case config.EnvironmentOrigin:
			return raw, true
		case config.EnvironmentDevelopment:
			return "1", true
		}
		return "", false
	})
}

func TestBrowserOriginMiddlewareAndPasskeys(t *testing.T) {
	for _, tc := range []struct{ raw, origin, rp string }{
		{"https://keeps.example:443", "https://keeps.example", "keeps.example"},
		{"https://keeps.example:8443", "https://keeps.example:8443", "keeps.example"},
		{"https://192.0.2.1:443", "https://192.0.2.1", ""},
		{"https://[2001:db8::1]:8443", "https://[2001:db8::1]:8443", ""},
		{"http://localhost:80", "http://localhost", "localhost"},
		{"http://localhost:6030", "http://localhost:6030", "localhost"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			cfg, err := originConfig(tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			s, err := NewService(nil, cfg, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.rp == "" {
				if s.PasskeysAvailable() {
					t.Fatal("IP enabled passkeys")
				}
			} else {
				if !s.PasskeysAvailable() {
					t.Fatal("missing RP")
				}
				rp := s.passkeys.webauthn.Config
				if rp.RPID != tc.rp || len(rp.RPOrigins) != 1 || rp.RPOrigins[0] != tc.origin {
					t.Fatalf("RP %s origins %v", rp.RPID, rp.RPOrigins)
				}
			}
			handler := s.Public(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
			for _, candidate := range []string{
				tc.origin, "https://keeps.example:443", "https://Keeps.example",
				"https://keeps.example", "https://keeps.example:8443",
				"http://keeps.example", "https://other.example",
				"http://localhost", "http://localhost:6030", "https://localhost",
			} {
				req := httptest.NewRequest("POST", "/api/v1/bootstrap", nil)
				req.Header.Set("Origin", candidate)
				req.Header.Set("X-Forwarded-Host", "other.example")
				req.Header.Set("X-Forwarded-Proto", "http")
				req.Header.Set("Sec-Fetch-Site", "same-origin")
				res := httptest.NewRecorder()
				handler.ServeHTTP(res, req)
				want := 403
				if candidate == tc.origin {
					want = 204
				}
				if res.Code != want {
					t.Errorf("Origin %q returned %d want %d", candidate, res.Code, want)
				}
			}
		})
	}
	if _, err := originConfig("https://Keeps.example:443"); err == nil {
		t.Fatal("mixed-case RP accepted without correction")
	}
}

func TestBrowserOriginSignedAssertions(t *testing.T) {
	for _, port := range []string{"443", "8443"} {
		t.Run(port, func(t *testing.T) {
			f := newCounterFixture(t, false)
			cfg, err := originConfig("https://keeps.example:" + port)
			if err != nil {
				t.Fatal(err)
			}
			f.s, err = NewService(f.s.store, cfg, f.s.keys)
			if err != nil {
				t.Fatal(err)
			}
			valid, wrong := "https://keeps.example", "https://keeps.example:8443"
			if port == "8443" {
				valid, wrong = wrong, valid
			}
			for i, origin := range []string{
				valid, wrong,
				strings.Replace(valid, "keeps.example", "other.example", 1),
				strings.Replace(valid, "https:", "http:", 1),
			} {
				id, body := f.assertionForOrigin(t, uint32(i+1), 0, origin, "keeps.example")
				result, err := f.s.FinishPasskeyLogin(t.Context(), id, body, raceUserAgent, raceClient)
				if origin == valid {
					if err != nil || result.Token == "" {
						t.Fatalf("valid origin: %v", err)
					}
				} else if !errors.Is(err, ErrPasskeyRejected) || result.Token != "" {
					t.Fatalf("unexpected result for %s: %v", origin, err)
				}
			}
			f.check(t, 1, false, false, 1)
		})
	}
}
