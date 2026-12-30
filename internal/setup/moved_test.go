package setup_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/setup"
)

// A STORED CREDENTIAL IS SENT ONLY WHERE IT WAS GIVEN FOR: another scheme, host or port asks
// for it again, by its label, and nothing else does.
//
// Mutation: compare the addresses' text, or take the reference that the form shows as an answer.
func TestAStoredCredentialIsGivenAgainForAnotherAddress(t *testing.T) {
	t.Parallel()
	const old = "https://desk.example.com"
	key := setup.Requirement{Field: "key", Label: "Access token", ConfigPath: "integrations.desk.settings.key",
		Kind: setup.KindSecret, Present: true, Stored: "${DESK_KEY}", SentTo: []string{"url"}}
	const again = "Enter the access token again: the stored one was given for " + old + "."
	for name, tc := range map[string]struct {
		was, now string
		typed    string
		key      func(*setup.Requirement)
		says     string
	}{
		"another host":              {was: old, now: "https://other.example.com", says: again},
		"another port":              {was: old, now: old + ":8443", says: again},
		"another scheme":            {was: old, now: "http://desk.example.com", says: again},
		"what the form shows of it": {was: old, now: "https://other.example.com", typed: " ${DESK_KEY} ", says: again},
		"no address any more":       {was: old, now: "", says: again},
		"another path":              {was: old, now: old + "/desk/"},
		"the same, written apart":   {was: old, now: "HTTPS://Desk.example.com:443"},
		"with the credential":       {was: old, now: "https://other.example.com", typed: "sk-1"},
		"with another reference":    {was: old, now: "https://other.example.com", typed: "${OTHER_KEY}"},
		"the first address":         {was: "", now: old},
		"none is stored": {was: old, now: "https://other.example.com",
			key: func(r *setup.Requirement) { r.Present = false }},
		"it goes elsewhere": {was: old, now: "https://other.example.com",
			key: func(r *setup.Requirement) { r.SentTo = nil }},
		"not asked for just now": {was: old, now: "https://other.example.com", says: again,
			key: func(r *setup.Requirement) { r.AskedWhen = &setup.Gate{Field: "plan", In: []string{"pro"}} }},
		"an address that can't be read": {was: "https://${HOST}", now: old,
			says: "Enter the access token again: the stored one was given for another address."},
		"one that can't be read stays": {was: "https://${HOST}", now: "https://${HOST}"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := key
			if tc.key != nil {
				tc.key(&r)
			}
			at := func(value string) func(string) string { return func(string) string { return value } }
			refused := setup.Moved([]setup.Requirement{{Field: "url", Kind: setup.KindURL, Present: tc.was != ""}, r},
				map[string]string{"key": tc.typed}, at(tc.was), at(tc.now))
			said := ""
			if refused != nil {
				said = refused.Problem
				if refused.Field != "key" || refused.ConfigPath != key.ConfigPath {
					t.Errorf("it is refused at %s, %s", refused.Field, refused.ConfigPath)
				}
			}
			if said != tc.says {
				t.Errorf("it says %q, want %q", said, tc.says)
			}
		})
	}
}

// AN ADDRESS THAT AGENTS HAVE KEYS FOR takes them along to another origin, and nothing else
// does: not another path, nor an address that no agent has a key for.
//
// Mutation: say it of every address, or of every change.
func TestAnAddressTakesTheAgentsKeysAlong(t *testing.T) {
	t.Parallel()
	const old = "https://desk.example.com"
	for name, tc := range map[string]struct {
		keysOf   []string
		was, now string
		takes    bool
	}{
		"another host":      {[]string{"Ada"}, old, "https://other.example.com", true},
		"emptied":           {[]string{"Ada"}, old, "", true},
		"another path":      {[]string{"Ada"}, old, old + "/eu", false},
		"nobody's keys":     {nil, old, "https://other.example.com", false},
		"none given so far": {[]string{"Ada"}, "", old, false},
	} {
		at := func(value string) func(string) string { return func(string) string { return value } }
		got := setup.TakesKeys([]setup.Requirement{{Field: "plan"},
			{Field: "url", Kind: setup.KindURL, Present: tc.was != "", KeysOf: tc.keysOf}}, at(tc.was), at(tc.now))
		if (got != nil) != tc.takes || got != nil && got.Field != "url" {
			t.Errorf("%s: it takes the keys along at %+v, want %t", name, got, tc.takes)
		}
	}
}
