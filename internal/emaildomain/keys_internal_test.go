package emaildomain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

func keysOf(t *testing.T, content, lookup byte) *Keys {
	t.Helper()
	keys, err := NewKeys(planKey(content), planKey(lookup))
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	return keys
}

// WHAT IS SEALED OF ONE EMAIL OPENS IN ITS OWN ROW AND COLUMN AND NOWHERE ELSE, and under
// the company's key alone. Whoever can write to the file could otherwise lay one person's
// words into another's email; and an error of it ends up in a log, so it quotes none.
//
// Mutation: bind a value to no row in place, or to no column in placeOfReason.
func TestWhatIsSealedOpensInItsOwnPlaceAlone(t *testing.T) {
	t.Parallel()
	keys := keysOf(t, 1, 2)
	writer, err := mailtext.ParseAddress("jane.doe@customer.example")
	if err != nil {
		t.Fatal(err)
	}
	words := private{Address: writer, Name: "Jane Doe", Subject: "Invoice", Reason: "no such user"}
	row := Row{Step: Step{ID: "one"}}
	if row.Sealed, err = keys.sealed("one", words); err != nil {
		t.Fatal(err)
	}
	if row.Reason, err = keys.reason("one", words.Reason); err != nil {
		t.Fatal(err)
	}
	if got, err := keys.opened(row); err != nil || !got.equal(words) || got.Reason != words.Reason {
		t.Fatalf("in its own place it opens as %+v, %v", got, err)
	}
	other := func(change func(*Row)) Row { r := row; change(&r); return r }
	for name, c := range map[string]struct {
		keys *Keys
		row  Row
	}{
		"another row's words":  {keys, other(func(r *Row) { r.ID, r.Reason = "two", "" })},
		"another row's reason": {keys, other(func(r *Row) { r.ID, r.Sealed = "two", "" })},
		"words as a reason":    {keys, other(func(r *Row) { r.Reason, r.Sealed = r.Sealed, "" })},
		"a reason as words":    {keys, other(func(r *Row) { r.Sealed, r.Reason = r.Reason, "" })},
		"another key":          {keysOf(t, 3, 2), row},
		"no envelope at all":   {keys, other(func(r *Row) { r.Sealed = "Jane Doe" })},
	} {
		got, err := c.keys.opened(c.row)
		if !errors.Is(err, ErrUnreadable) || !got.equal(private{}) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
		if err != nil && strings.Contains(strings.ToLower(err.Error()), "jane") {
			t.Errorf("%s: the error quotes the words: %v", name, err)
		}
	}
}

// WHAT AN ADDRESS IS FOUND BY SAYS NOTHING TO WHOEVER LACKS THE KEY: the same text gives
// another hash under another key, and none is the plain digest that a list of names can be
// tried against.
//
// Mutation: hash without the key.
func TestAHashIsMadeWithTheCompanysKey(t *testing.T) {
	t.Parallel()
	const text = "address:jane.doe@customer.example"
	one, again, other := keysOf(t, 1, 2).Hash(text), keysOf(t, 9, 2).Hash(text), keysOf(t, 1, 3).Hash(text)
	if one != again || len(one) != 32 {
		t.Errorf("one key gives %q and then %q", one, again)
	}
	plain := sha256.Sum256([]byte(text))
	if one == other || strings.HasPrefix(hex.EncodeToString(plain[:]), one) {
		t.Errorf("the hash is %q under every key", one)
	}
	if one == keysOf(t, 1, 2).Hash(text+"x") {
		t.Error("two texts have one hash")
	}
}

// A PRIVATE ADDRESS IS MADE WITH THE COMPANY'S KEY AS WELL, and is no hash that stands in the
// book: whoever reads one of those there can tell no address by it.
//
// Mutation: make it without the key, or with the label of [Keys.Hash].
func TestAPrivateAddressIsMadeWithTheCompanysKey(t *testing.T) {
	t.Parallel()
	of := func(k *Keys, whom ...string) string {
		mac := k.Private(whom...)
		return hex.EncodeToString(mac[:])
	}
	one := of(keysOf(t, 1, 2), "site", "maya", "tool.example.com")
	if one != of(keysOf(t, 9, 2), "site", "maya", "tool.example.com") {
		t.Error("one key gives two")
	}
	if strings.HasPrefix(one, keysOf(t, 1, 2).Hash("site\x00maya\x00tool.example.com")) {
		t.Error("a hash of the book is the beginning of it")
	}
	for name, other := range map[string]string{
		"another key":   of(keysOf(t, 1, 3), "site", "maya", "tool.example.com"),
		"another agent": of(keysOf(t, 1, 2), "site", "ben", "tool.example.com"),
		"another site":  of(keysOf(t, 1, 2), "site", "maya", "shop.example.com"),
		"a system":      of(keysOf(t, 1, 2), "system", "maya", "tool.example.com"),
		"other cuts":    of(keysOf(t, 1, 2), "site", "may", "atool.example.com"),
	} {
		if other == one {
			t.Errorf("%s has the same one", name)
		}
	}
}

// A KEY THAT IS NONE IS REFUSED BY ITS NAME, and its value is in no error.
func TestAKeyThatIsNoneIsRefusedByItsName(t *testing.T) {
	t.Parallel()
	const bad = "c2hvcnQ="
	for name, c := range map[string][2]string{ContentKeyName: {bad, planKey(1)}, LookupKeyName: {planKey(1), bad}} {
		if _, err := NewKeys(c[0], c[1]); err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), bad) {
			t.Errorf("a short %s: %v", name, err)
		}
	}
}
