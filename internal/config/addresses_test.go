package config_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// THE ADDRESS A VENDOR REACHES THIS DEPLOYMENT ON is refused here rather than
// discovered by the third-party app. Every webhook URL is built on it, so a
// value missing its scheme registers a hook the vendor reports as healthy and
// delivers nowhere, which is the exact failure this field exists to close.
//
// IT IS TIER A NOW. This used to be `integrations.public_base_url`, with the
// same shape rule and three more the tier forced: a whole `${VAR}` was legal
// there, the document stored it verbatim, and every caller had to read it
// through a resolver and decide what to do when nothing answered. Tier A
// expands before it decodes, so there is no such state and no such rule.
func TestAnExternalURLWithoutASchemeIsRefused(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"crewlet.example.com", "//crewlet.example.com"} {
		t.Run(base, func(t *testing.T) {
			t.Parallel()
			b := config.RunnableBootstrap()
			b.API.Port = 8000
			b.API.ExternalURL = base
			err := b.Validate()
			if err == nil {
				t.Fatalf("external_url %q was accepted", base)
			}
			if !strings.Contains(err.Error(), "external_url") {
				t.Errorf("error %q does not name the field", err)
			}
		})
	}
}

// A TRAILING SLASH IS TRIMMED ONCE, here, rather than by each of the callers
// that build a URL on it. A base ending in "/" yields "…//webhooks/desk",
// which some vendors normalise, some reject, and some accept while signing the
// unnormalised form.
func TestTheExternalBaseIsTrimmed(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"https://crewlet.example.com/":   "https://crewlet.example.com",
		"https://crewlet.example.com///": "https://crewlet.example.com",
		"  https://crewlet.example.com ": "https://crewlet.example.com",
		"":                               "",
	} {
		api := config.API{ExternalURL: in}
		if got := api.ExternalBase(); got != want {
			t.Errorf("ExternalBase() = %q, want %q", got, want)
		}
	}
}
