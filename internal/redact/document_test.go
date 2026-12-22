package redact_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
)

// A HANDED VALUE IS LOOKED FOR WHOLE, AND BY EACH STRING OF THE JSON DOCUMENT IT
// IS, but for what a Google credential file's format fixes, by the `type` it
// declares: those would blank every address of Google's.
//
// Mutation: look for the document alone, skip its lists or objects, keep a
// constant of either format, or leave one out of another format's document, and a
// case goes red.
func TestAHandedValueIsLookedForByEachStringOfItsDocument(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		value string
		more  []string // beside the value itself
	}{
		"no document":          {value: "opaque-value"},
		"a document cut short": {value: `{"token":"opaque-value"`},
		"two documents":        {value: `{"token":"one"} {"token":"two"}`},
		"no string in it":      {value: `{"port":8080,"on":true,"none":null}`},
		"a string":             {value: `"opaque-value"`, more: []string{"opaque-value"}},
		"by name, and a list's in order": {value: `{"b":["two",{"c":"three"},"four"],"a":"one"}`,
			more: []string{"one", "two", "three", "four"}},
		"a service account's": {value: `{"type":"service_account","private_key":"the key","client_email":"a@example.com",` +
			`"auth_uri":"https://a","token_uri":"https://t","auth_provider_x509_cert_url":"https://c","universe_domain":"u"}`,
			more: []string{"a@example.com", "the key"}},
		"an authorized user's": {value: `{"type":"authorized_user","refresh_token":"the token","token_uri":"https://t",` +
			`"universe_domain":"u","auth_uri":"https://a"}`,
			more: []string{"https://a", "the token"}},
		"another format's": {value: `{"type":"other","token_uri":"https://t"}`, more: []string{"https://t", "other"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, want := redact.HandedValue(tc.value), append([]string{tc.value}, tc.more...); !slices.Equal(got, want) {
				t.Errorf("looked for by %q, want %q", got, want)
			}
		})
	}
}
