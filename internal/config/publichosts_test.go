package config

import (
	"errors"
	"strings"
	"testing"
)

// A PUBLIC HOST IS A PUBLIC NAME: an engine fetch reaches it, so an address
// literal, a scheme, a port, a path, a private-network name or a repeat is
// refused.
func TestAPublicHostIsAPublicName(t *testing.T) {
	t.Parallel()
	ok := &Company{PublicHosts: []string{"www.acme.example", "status.acme-site.com", "acme.dev"}}
	if err := ok.validatePublicHosts(); err != nil {
		t.Fatalf("public names refused: %v", err)
	}
	for _, host := range []string{"10.0.0.8", "[::1]", "https://acme.dev", "acme.dev:8443", "acme.dev/status",
		"WWW.ACME.DEV", "intranet", "printer.local", "wiki.internal", "nas.home.arpa", "app.localhost",
		"www.acme.test", "www.acme.invalid", "acme.onion",
		"-bad.acme.dev", strings.Repeat("a", 64) + ".acme.dev"} {
		c := &Company{PublicHosts: []string{host}}
		if err := c.validatePublicHosts(); err == nil {
			t.Errorf("%q admitted", host)
		}
	}
	twice := &Company{PublicHosts: []string{"acme.dev", "acme.dev"}}
	if err := twice.validatePublicHosts(); !errors.Is(err, ErrConflict) {
		t.Errorf("a repeat = %v, want ErrConflict", err)
	}
	many := &Company{PublicHosts: make([]string, MaxPublicHosts+1)}
	for i := range many.PublicHosts {
		many.PublicHosts[i] = "h" + strings.Repeat("x", i%10) + string(rune('a'+i%26)) + ".acme.dev"
	}
	if err := many.validatePublicHosts(); !errors.Is(err, ErrOutOfRange) {
		t.Errorf("%d hosts = %v, want ErrOutOfRange", len(many.PublicHosts), err)
	}
}
