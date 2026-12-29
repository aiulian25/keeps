package config

import (
	"strings"
	"testing"
)

func lookupFrom(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, found := values[name]
		return value, found
	}
}

func TestLoadOrigin(t *testing.T) {
	cases := []struct {
		name        string
		environment map[string]string
		wantError   bool
	}{
		{"https origin", map[string]string{EnvironmentOrigin: "https://keeps.example.com"}, false},
		{"https with port", map[string]string{EnvironmentOrigin: "https://keeps.example.com:8443"}, false},
		{"missing", map[string]string{}, true},
		{"trailing slash", map[string]string{EnvironmentOrigin: "https://keeps.example.com/"}, true},
		{"path", map[string]string{EnvironmentOrigin: "https://example.com/keeps"}, true},
		{"plain http", map[string]string{EnvironmentOrigin: "http://keeps.example.com"}, true},
		{"http localhost without dev flag", map[string]string{EnvironmentOrigin: "http://localhost:6030"}, true},
		{"http localhost with dev flag", map[string]string{EnvironmentOrigin: "http://localhost:6030", EnvironmentDevelopment: "1"}, false},
		{"http lan ip with dev flag", map[string]string{EnvironmentOrigin: "http://192.168.10.5:6030", EnvironmentDevelopment: "1"}, true},
		{"userinfo", map[string]string{EnvironmentOrigin: "https://user@keeps.example.com"}, true},
		{"half tls", map[string]string{EnvironmentOrigin: "https://keeps.example.com", EnvironmentTLSCertificate: "/c.pem"}, true},
		{"bad proxy", map[string]string{EnvironmentOrigin: "https://keeps.example.com", EnvironmentTrustedProxies: "nope"}, true},
		{"good proxies", map[string]string{EnvironmentOrigin: "https://keeps.example.com", EnvironmentTrustedProxies: "172.18.0.0/16, 10.0.0.2"}, false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			configuration, err := Load(lookupFrom(testCase.environment))
			if testCase.wantError != (err != nil) {
				t.Fatalf("error = %v, wantError %v", err, testCase.wantError)
			}
			if err == nil && configuration.DataDirectory != DefaultDataDirectory {
				t.Fatalf("data directory = %q", configuration.DataDirectory)
			}
		})
	}
}

func TestBrowserOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"https://keeps.example:443":   "https://keeps.example",
		"https://keeps.example:8443":  "https://keeps.example:8443",
		"https://keeps.example:08443": "https://keeps.example:8443",
		"https://192.0.2.1:443":       "https://192.0.2.1",
		"https://[2001:0db8::1]:8443": "https://[2001:db8::1]:8443",
		"https://[::1]:443":           "https://[::1]",
		"http://localhost:80":         "http://localhost",
		"http://localhost:6030":       "http://localhost:6030",
		"https://localhost:80":        "https://localhost:80",
	} {
		t.Run(raw, func(t *testing.T) {
			c, err := Load(lookupFrom(map[string]string{EnvironmentOrigin: raw, EnvironmentDevelopment: "1"}))
			if err != nil || c.Origin.String() != want {
				t.Fatalf("got %v err=%v, want %s", c.Origin, err, want)
			}
		})
	}
}

func TestBrowserOriginCorrections(t *testing.T) {
	for raw, hint := range map[string]string{
		"https://2001:db8::1:443":     "brackets",
		"https://[::ffff:192.0.2.1]":  "IPv4",
		"https://Keeps.example:443":   "https://keeps.example",
		"https://Keeps.example:8443":  "https://keeps.example:8443",
		"https://bücher.example":      "https://xn--bcher-kva.example",
		"http://LOCALHOST:80":         "http://localhost",
		"https://:443":                "host",
		"https://keeps.example:65536": "port",
		"https://keeps.example:":      "port",
		"https://keeps.example?":      "query",
		"https://keeps.example#":      "fragment",
		"https://127.1":               "IPv4",
		"https://0x7f000001":          "IPv4",
		"https://[fe80::1%25eth0]":    "IPv6",
	} {
		t.Run(raw, func(t *testing.T) {
			_, err := parseOrigin(raw, true)
			if err == nil || !strings.Contains(err.Error(), hint) {
				t.Fatalf("want correction containing %q, got %v", hint, err)
			}
		})
	}
}
