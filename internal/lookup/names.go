// Package lookup contains NameMux's read-only, single-name operations.
package lookup

import (
	"errors"
	"net/netip"
	"regexp"
	"strings"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

var (
	errName  = errors.New("supply one public DNS name without a scheme, wildcard, path or port")
	errOnion = errors.New("use onion_validate to check Tor service names locally")
	labelRE  = regexp.MustCompile(`^_?[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
)

// Normalize separators and IDNs *before* deciding whether a public lookup
// is appropriate. Preserve underscore labels for service and TXT records.
func asciiName(raw string, service bool) (string, error) {
	if len(raw) == 0 || len(raw) > 1024 || strings.TrimSpace(raw) != raw ||
		strings.ContainsAny(raw, "/\\:@#,%?*[] \r\n\t") {
		return "", errName
	}
	raw = strings.NewReplacer("。", ".", "．", ".", "｡", ".").Replace(raw)
	parts := strings.Split(strings.TrimSuffix(raw, "."), ".")
	if len(parts) < 2 {
		return "", errName
	}
	for i, part := range parts {
		prefix := ""
		if service && i < len(parts)-1 && strings.HasPrefix(part, "_") {
			prefix = "_"
			part = part[1:]
		}
		s, err := idna.Lookup.ToASCII(part)
		if err != nil || !labelRE.MatchString(prefix+s) || len(prefix+s) > 63 {
			return "", errName
		}
		parts[i] = prefix + s
	}
	name := strings.Join(parts, ".")
	if len(name) > 253 {
		return "", errName
	}
	if _, err := netip.ParseAddr(name); err == nil {
		return "", errName
	}
	if strings.HasSuffix(name, ".onion") {
		return "", errOnion
	}
	for _, t := range []string{"local", "localhost", "localdomain", "test", "invalid", "example", "internal", "lan", "alt", "home", "arpa"} {
		if strings.HasSuffix(name, "."+t) {
			return "", errName
		}
	}
	// Public suffix list membership keeps accidental private hostnames out of DoH.
	if _, icann := publicsuffix.PublicSuffix(parts[len(parts)-1]); !icann {
		return "", errName
	}
	return name, nil
}

// Registration is at the registry boundary. For a private suffix such as
// github.io, ask the registry for github.io.
func registrable(raw string) (string, error) {
	name, err := asciiName(raw, false)
	if err != nil {
		return "", err
	}
	suffix := name
	for {
		p, icann := publicsuffix.PublicSuffix(suffix)
		if icann {
			if name == p {
				return "", errors.New("a public suffix alone has no registrable domain")
			}
			base := strings.TrimSuffix(name, "."+p)
			return base[strings.LastIndexByte(base, '.')+1:] + "." + p, nil
		}
		_, rest, ok := strings.Cut(suffix, ".")
		if !ok {
			return "", errName
		}
		suffix = rest
	}
}
