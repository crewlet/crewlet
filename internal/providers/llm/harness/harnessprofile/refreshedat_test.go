package harnessprofile

import (
	"slices"
	"strings"
	"testing"
)

// A LOGIN FILE'S OWN WORD ON ITS AGE orders two copies of it, for every harness whose
// refresh writes one. The copies are in each shape the shipped profiles name.
//
// Mutations: read a number alone, and Codex's file says nothing; the first of several
// entries alone, and a refresh of the second is none.
func TestTheLaterRefreshOfALoginFileIsToldFromItsOwnWords(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		keys        []string
		early, late string
	}{
		"milliseconds": {[]string{"o.accessToken", "o.expiresAt"},
			`{"o":{"expiresAt":1790000000000}}`, `{"o":{"expiresAt":1790000360000}}`},
		"a time": {[]string{"tokens.access_token", "last_refresh"},
			`{"last_refresh":"2026-12-20T10:00:00.5Z"}`, `{"last_refresh":"2026-12-20T10:00:00.7Z"}`},
		"an entry of several": {[]string{"*.access", "*.expires"},
			`{"a":{"expires":5},"b":{"expires":7}}`, `{"a":{"expires":5},"b":{"expires":9}}`},
		"at the top, a lifetime beside it": {[]string{"expires_in", "expires_at"},
			`{"expires_in":900,"expires_at":100}`, `{"expires_in":300,"expires_at":200}`},
	} {
		rule := FileRule{Name: "auth.json", RefreshKeys: tc.keys}
		first, ok := rule.RefreshedAt([]byte(tc.early))
		later, okLater := rule.RefreshedAt([]byte(tc.late))
		if !ok || !okLater || first >= later {
			t.Errorf("%s: %v (%v) and %v (%v), want both said and the second later", name, first, ok, later, okLater)
		}
	}
	for name, content := range map[string]string{"no time": `{"token":"t"}`, "no words": `{"expires":"soon"}`, "no JSON": `{`} {
		if at, ok := (FileRule{Name: "auth.json", RefreshKeys: []string{"token", "expires"}}).RefreshedAt([]byte(content)); ok {
			t.Errorf("a file with %s says it was refreshed at %v", name, at)
		}
	}
}

// EVERY SHIPPED PROFILE THAT NAMES A REFRESH KEY SAYS WHEN, so a new one whose file keeps its
// time under another name is seen here.
func TestEveryShippedLoginFileSaysWhenItWasRefreshed(t *testing.T) {
	t.Parallel()
	for _, harness := range BuiltinNames() {
		p, ok := Builtin(harness)
		if !ok {
			t.Fatalf("no profile %s", harness)
		}
		for name, keys := range p.RefreshKeys {
			said := false
			for _, key := range keys {
				said = said || slices.Contains(refreshedKeys, key[strings.LastIndex(key, ".")+1:])
			}
			if !said {
				t.Errorf("%s's %s has no refresh key among %v: %v", harness, name, refreshedKeys, keys)
			}
		}
	}
}
