package redact_test

import (
	"encoding/base64"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
)

// A HEADER'S CREDENTIAL IS KNOWN WITHOUT ITS SCHEME, and a Basic one by what it
// encodes too, since a server repeats either; a word too short to be one is not
// looked for.
//
// Mutation: answer the value alone, or drop the floor.
func TestAHeadersCredentialIsKnownWithoutItsScheme(t *testing.T) {
	t.Parallel()
	basic := func(plain string) string { return base64.StdEncoding.EncodeToString([]byte(plain)) }
	long, short := basic("git:pass-0123456789"), basic("git:x")
	for value, want := range map[string][]string{
		"":                 nil,
		"key-0123456789":   {"key-0123456789"},
		"Bearer tok-01234": {"Bearer tok-01234", "tok-01234"},
		"Bearer ":          {"Bearer "},
		"basic " + long:    {"basic " + long, long, "git:pass-0123456789", "pass-0123456789"},
		"Basic " + short:   {"Basic " + short, short},
		"Basic not base64": {"Basic not base64", "not base64"},
	} {
		if got := redact.HeaderSecrets(value); !slices.Equal(got, want) {
			t.Errorf("%q carries %q, want %q", value, got, want)
		}
	}
}
