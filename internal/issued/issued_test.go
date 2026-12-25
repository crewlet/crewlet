package issued

import (
	"errors"
	"testing"
	"time"
)

var (
	noon   = time.Date(2026, 8, 23, 12, 0, 0, 0, time.UTC)
	errWas = errors.New("the vendor said no")
)

// hold has cache hold value for key until an hour past noon.
func hold(t *testing.T, cache *Cache[string, string], key, value string) {
	t.Helper()
	ask := cache.Ask(key)
	defer ask.End()
	if err := ask.Answered(value, noon.Add(time.Hour)); err != nil {
		t.Fatalf("Answered: %v", err)
	}
}

// A CREDENTIAL IS SERVED FOR AS LONG AS IT IS GOOD, to whoever asks for no more life
// than it has, and forgotten once it ran out, whichever key is asked for.
//
// Mutations, each red: serve one too short; keep one run out.
func TestACredentialIsServedWhileItIsGood(t *testing.T) {
	t.Parallel()
	var cache Cache[string, string]
	hold(t, &cache, "a", "a-token")
	if got, ok := cache.Held("a", noon, noon.Add(50*time.Minute)); !ok || got != "a-token" {
		t.Errorf("Held = %q, %v, want the token with an hour left", got, ok)
	}
	if got, ok := cache.Held("a", noon, noon.Add(time.Hour)); ok || got != "" {
		t.Errorf("Held = %q, %v for more life than it has, want none", got, ok)
	}
	if _, ok := cache.Held("b", noon.Add(time.Hour), noon.Add(time.Hour)); ok || len(cache.held) != 0 {
		t.Errorf("the cache still holds %v, want what ran out forgotten", cache.held)
	}
}

// A WITHDRAWN CREDENTIAL IS SERVED TO NOBODY, and what its vendor gave before saying
// so does not come back in after it; another key's stays, and one asked for afterwards
// is held.
//
// Mutations, each red: withdraw what is held alone; what is asked for alone; every key.
func TestAWithdrawnCredentialDoesNotComeBack(t *testing.T) {
	t.Parallel()
	var cache Cache[string, string]
	hold(t, &cache, "a", "a-token")
	hold(t, &cache, "b", "b-token")
	before, other := cache.Ask("a"), cache.Ask("b")
	cache.Withdraw("a", errWas)
	if got, ok := cache.Held("a", noon, noon); ok {
		t.Errorf("a withdrawn credential is served: %q", got)
	}
	if got, ok := cache.Held("b", noon, noon); !ok || got != "b-token" {
		t.Errorf("Held = %q, %v for another key, want its credential untouched", got, ok)
	}
	if err := before.Answered("an-older-token", noon.Add(time.Hour)); !errors.Is(err, errWas) {
		t.Errorf("an answer the no overtook = %v, want the no", err)
	}
	if got, ok := cache.Held("a", noon, noon); ok {
		t.Errorf("a token fetched before the no came back in after it: %q", got)
	}
	if err := other.Answered("b-next", noon.Add(time.Hour)); err != nil {
		t.Errorf("another key's ask = %v, want it untouched", err)
	}
	before.End()
	other.End()
	if len(cache.asking) != 0 {
		t.Errorf("asks that ended are still kept: %v", cache.asking)
	}
	hold(t, &cache, "a", "a-new-token")
	if got, ok := cache.Held("a", noon, noon); !ok || got != "a-new-token" {
		t.Errorf("Held = %q, %v, want the credential issued after the no", got, ok)
	}
}
