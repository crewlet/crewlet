package oidc

import (
	"encoding/json"
	"testing"
	"time"
)

// A LIFETIME THAT SAYS NOTHING IS NONE, and spoils no answer. Mutation: answer an error
// for one, and a renewal is refused after its token was spent.
func TestALifetimeThatSaysNothingIsNone(t *testing.T) {
	t.Parallel()
	for sent, want := range map[string]time.Duration{
		`1800`: 30 * time.Minute, `"1800"`: 30 * time.Minute, `90.5`: 90*time.Second + 500*time.Millisecond,
		`0`: 0, `-1`: 0, `null`: 0, `"soon"`: 0, `true`: 0, `{}`: 0, `1e300`: 0, `31536001`: 0,
	} {
		var answer tokens
		if err := json.Unmarshal([]byte(`{"refresh_token":"rt","refresh_expires_in":`+sent+`}`), &answer); err != nil {
			t.Errorf("%s: %v", sent, err)
		}
		if got := time.Duration(answer.Lasts); got != want || answer.Refresh != "rt" {
			t.Errorf("%s says %v (the token read: %v), want %v", sent, got, answer.Refresh == "rt", want)
		}
	}
}
