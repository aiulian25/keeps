// Package config reads the small set of deployment settings Keeps accepts.
package config

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

const (
	EnvironmentOrigin           = "APP_ORIGIN"
	EnvironmentDataDirectory    = "KEEPS_DATA_DIR"
	EnvironmentDevelopment      = "KEEPS_DEV_LOOPBACK"
	EnvironmentTrustedProxies   = "KEEPS_TRUSTED_PROXIES"
	EnvironmentTLSCertificate   = "KEEPS_TLS_CERT_FILE"
	EnvironmentTLSKey           = "KEEPS_TLS_KEY_FILE"
	DefaultDataDirectory        = "/data"
	developmentLoopbackHostname = "localhost"
	enabledValue                = "1"
)

type Configuration struct {
	Origin              *url.URL
	DataDirectory       string
	DevelopmentLoopback bool
	TrustedProxies      []netip.Prefix
	TLSCertificateFile  string
	TLSKeyFile          string
}

func (c Configuration) DatabasePath() string {
	return filepath.Join(c.DataDirectory, DatabaseFileName)
}

func (c Configuration) Directory(name string) string {
	return filepath.Join(c.DataDirectory, name)
}

func (c Configuration) SecureCookies() bool {
	return c.Origin.Scheme == "https"
}

func (c Configuration) DirectTLS() bool {
	return c.TLSCertificateFile != ""
}

// Load validates settings from a lookup function (os.LookupEnv in production).
func Load(lookup func(string) (string, bool)) (Configuration, error) {
	value := func(name string) string {
		found, _ := lookup(name)
		return strings.TrimSpace(found)
	}

	configuration := Configuration{
		DataDirectory:       value(EnvironmentDataDirectory),
		DevelopmentLoopback: value(EnvironmentDevelopment) == enabledValue,
		TLSCertificateFile:  value(EnvironmentTLSCertificate),
		TLSKeyFile:          value(EnvironmentTLSKey),
	}
	if configuration.DataDirectory == "" {
		configuration.DataDirectory = DefaultDataDirectory
	}

	origin, err := parseOrigin(value(EnvironmentOrigin), configuration.DevelopmentLoopback)
	if err != nil {
		return Configuration{}, err
	}
	configuration.Origin = origin

	proxies, err := parseTrustedProxies(value(EnvironmentTrustedProxies))
	if err != nil {
		return Configuration{}, err
	}
	configuration.TrustedProxies = proxies

	tlsHalfConfigured := (configuration.TLSCertificateFile == "") != (configuration.TLSKeyFile == "")
	if tlsHalfConfigured {
		return Configuration{}, fmt.Errorf("set both %s and %s for direct TLS, or neither", EnvironmentTLSCertificate, EnvironmentTLSKey)
	}
	return configuration, nil
}

func parseOrigin(raw string, developmentLoopback bool) (*url.URL, error) {
	if raw == "" {
		return nil, fmt.Errorf("%s is required: set it to the HTTPS address you configured, e.g. https://keeps.example.com", EnvironmentOrigin)
	}
	origin, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New(EnvironmentOrigin + " must be a valid origin with an optional numeric port. Use brackets around IPv6 addresses, e.g. https://[2001:db8::1]")
	}

	if origin.User != nil || origin.Path != "" || strings.ContainsAny(raw, "?#") || origin.Hostname() == "" {
		return nil, errors.New(EnvironmentOrigin + " must be only a scheme and host, without user info, path, trailing slash, query or fragment")
	}

	// Serialize the trusted setting once. The request Origin must still match
	// literally, and the RP ID must never include a port.
	host, err := browserHost(origin.Hostname())
	if err != nil {
		return nil, err
	}
	loopback := origin.Scheme == "http" && developmentLoopback && host == developmentLoopbackHostname
	if origin.Scheme != "https" && !loopback {
		return nil, errors.New(EnvironmentOrigin + " must use https (http://localhost is allowed only with " + EnvironmentDevelopment + "=1)")
	}
	authority := host
	if strings.HasSuffix(origin.Host, ":") {
		return nil, errors.New(EnvironmentOrigin + " must omit the colon or specify a port")
	}
	if port := origin.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return nil, errors.New(EnvironmentOrigin + " port must be between 1 and 65535")
		}
		defaultPort := origin.Scheme == "https" && n == 443 || loopback && n == 80
		if !defaultPort {
			authority += ":" + strconv.FormatUint(n, 10)
		}
	}
	// A DNS spelling change could alter the RP ID used for existing keys.
	if !strings.HasPrefix(host, "[") && (host != origin.Hostname() || strings.HasPrefix(origin.Host, "[")) {
		return nil, fmt.Errorf("use %s=%s://%s with the lowercase ASCII hostname", EnvironmentOrigin, origin.Scheme, authority)
	}
	origin.Host = authority
	return origin, nil
}

func browserHost(host string) (string, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Is4() {
			return ip.String(), nil
		}
		if ip.Zone() != "" || ip.Is4In6() {
			return "", errors.New(EnvironmentOrigin + " must use an unscoped IPv6 address or a plain IPv4 address")
		}
		return "[" + ip.String() + "]", nil
	}
	name, err := idna.Lookup.ToASCII(host)
	if err != nil || name == "" || strings.HasPrefix(name, ".") || strings.Contains(name, "..") {
		return "", errors.New(EnvironmentOrigin + " must use a valid DNS hostname or IP address")
	}
	// Browsers interpret numeric final labels as IPv4, including shortened,
	// octal and hexadecimal forms. Accept only addresses parsed above.
	domain := strings.TrimSuffix(name, ".")
	last := domain[strings.LastIndexByte(domain, '.')+1:]
	if strings.Trim(last, "0123456789") == "" || strings.HasPrefix(last, "0x") && strings.Trim(last[2:], "0123456789abcdef") == "" {
		return "", errors.New(EnvironmentOrigin + " must use a DNS name or a dotted decimal IPv4 address such as 192.0.2.1")
	}
	return name, nil
}

func parseTrustedProxies(raw string) ([]netip.Prefix, error) {
	if raw == "" {
		return nil, nil
	}
	var prefixes []netip.Prefix
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		prefix, err := netip.ParsePrefix(entry)
		if err != nil {
			address, addressErr := netip.ParseAddr(entry)
			if addressErr != nil {
				return nil, fmt.Errorf("%s entry %q is not an IP address or CIDR prefix", EnvironmentTrustedProxies, entry)
			}
			prefix = netip.PrefixFrom(address, address.BitLen())
		}
		prefixes = append(prefixes, prefix)
	}
	return prefixes, nil
}
