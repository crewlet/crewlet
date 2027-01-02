package nodejoin_test

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/nodejoin"
)

// fixed is a code of known bytes: 0 to 4, and 16 to 31.
const fixed = "000g40r4-208h44rm2mb1e60s38dhr78y3w"

func code(t *testing.T, text string) nodejoin.Code {
	t.Helper()
	c, err := nodejoin.ParseCode(text)
	if err != nil {
		t.Fatalf("read %q: %v", text, err)
	}
	return c
}

// companys is a key that every node of one company has.
var companys = []byte("a key of the company's")

func newCode() nodejoin.Code { return nodejoin.CodeOf(nodejoin.NewID(), companys) }

func newKey(t *testing.T) nodejoin.Key {
	t.Helper()
	k, err := nodejoin.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// A CODE IS READ AS IT WAS WRITTEN, or not at all: one that lost a character, or has one that was taken for
// another, would be told that no such join exists. And no log or error shows its secret.
//
// Mutations, each red: read one in capitals as another; take a secret of any length, or any id; leave out
// what the last character's spare bits say; print it whole.
func TestACodeIsReadAsItWasWritten(t *testing.T) {
	t.Parallel()
	made := newCode()
	for how, text := range map[string]string{"as it is": made.Text(), "in capitals": strings.ToUpper(made.Text()),
		"with what was copied around it": "  " + made.Text() + "\n"} {
		if got := code(t, text); got.Text() != made.Text() || got.ID() != made.ID() {
			t.Errorf("%s, %q reads as %q with the id %q", how, text, got.Text(), got.ID())
		}
	}
	if again := newCode(); again.ID() == made.ID() || again.Text() == made.Text() {
		t.Errorf("two codes are %q and %q", made.Text(), again.Text())
	}
	id, secret, _ := strings.Cut(made.Text(), "-")
	for _, verb := range []string{"%v", "%+v", "%s"} {
		if said := fmt.Sprintf(verb, made); said != id {
			t.Errorf("%s prints it as %q, want its id alone", verb, said)
		}
	}
	for what, text := range map[string]string{
		"nothing": "", "an id alone": id, "a secret alone": "-" + secret, "no id": secret,
		"a character less": made.Text()[:len(made.Text())-1], "one more": made.Text() + "0",
		"a whole byte less":     made.Text()[:len(made.Text())-2], // 24 characters are 15 bytes, with no bit to spare
		"an id too short":       id[1:] + "-" + secret,
		"an o for a 0":          "ooog40r4" + fixed[8:],
		"an l for a 1":          strings.Replace(fixed, "1", "l", 1),
		"bits that no code has": fixed[:len(fixed)-1] + "x",
	} {
		if got, err := nodejoin.ParseCode(text); !errors.Is(err, nodejoin.ErrNotACode) {
			t.Errorf("%s, %q, reads as %q (%v), want it refused", what, text, got.Text(), err)
		}
	}
}

// A SIGNATURE IS OF ONE SIDE AND ONE MESSAGE: what the machine said can't come back as what the company
// answered, and neither says a word more or less than was signed. The two are fixed for good, as a machine with
// one build of the program joins a company that runs another.
//
// Mutations, each red: one key for both sides; leave out the method, the path, the body, the request or the
// status; join the parts with nothing between them; derive a key without the id.
func TestASignatureIsOfOneSideAndOneMessage(t *testing.T) {
	t.Parallel()
	c := code(t, fixed)
	path, body := "/fleet/join/"+c.ID(), []byte(`{"key":"AAAA"}`)
	asked := c.Asks("POST", path, body)
	said := []byte(`{"step":"asked"}`)
	answered := c.Answers(asked, http.StatusOK, said)
	if asked != "1Cun6piyWC8KxLnOLt91LUbLuj6mRZ6o-gku1doTORk" || answered != "m0DkIajcjHV1fESoEg612VomDI5pKv7BRk5COwscqJQ" {
		t.Errorf("signed as %q and %q, which no other build would take", asked, answered)
	}
	other := code(t, "100g40r4"+fixed[8:])
	for what, said := range map[string]string{
		"another method":        c.Asks("GET", path, body),
		"another path":          c.Asks("POST", path+"/taken", body),
		"another body":          c.Asks("POST", path, []byte(`{"key":"AAAB"}`)),
		"a path into the body":  c.Asks("POST", path+"{", body[1:]),
		"another code":          newCode().Asks("POST", path, body),
		"another join's secret": other.Asks("POST", path, body),
		"the company's":         c.Answers("POST", http.StatusOK, body),
	} {
		if nodejoin.Signed(said, asked) {
			t.Errorf("%s has the machine's signature", what)
		}
	}
	for what, said := range map[string]string{
		"another request's": c.Answers(c.Asks("GET", path, nil), http.StatusOK, said),
		"another status":    c.Answers(asked, http.StatusConflict, said),
		"another answer":    c.Answers(asked, http.StatusOK, []byte(`{"step":"refused"}`)),
		"another join's":    other.Answers(asked, http.StatusOK, said),
		"none":              "",
	} {
		if nodejoin.Signed(said, answered) {
			t.Errorf("%s has the company's signature", what)
		}
	}
	if !nodejoin.Signed(code(t, strings.ToUpper(fixed)).Asks("POST", path, body), asked) {
		t.Error("the same code signs the same request otherwise")
	}
}

// EVERY NODE OF A COMPANY MAKES THE SAME CODE OF AN ID, whatever build it runs, since a machine asks through
// whichever answers it. Under another company's key, or of another id, it is another one.
//
// Mutations, each red: make it of the key alone; make the secret of fewer bytes.
func TestEveryNodeOfACompanyMakesTheSameCode(t *testing.T) {
	t.Parallel()
	const made = "000g40r4-d35mr7w54sr6jzhvkn4h6w0vkw"
	if got := nodejoin.CodeOf("000g40r4", companys); got.Text() != made {
		t.Errorf("the code is %q, want %q, as any other node makes it", got.Text(), made)
	}
	for what, other := range map[string]nodejoin.Code{"another company's key": nodejoin.CodeOf("000g40r4", []byte("another")),
		"another id": nodejoin.CodeOf("100g40r4", companys)} {
		if strings.HasSuffix(other.Text(), made[8:]) {
			t.Errorf("%s makes the same secret: %q", what, other.Text())
		}
	}
	if id := nodejoin.NewID(); !nodejoin.ValidID(id) {
		t.Errorf("%q was drawn, which is no id", id)
	}
}

// WHAT A MACHINE IS GIVEN OPENS FOR IT ALONE, in the join it was given in, as it was sealed. A command that was
// interrupted reads its key back from a file, and that one opens it as well.
//
// Mutations, each red: seal without the join's id; take a key that is none.
func TestWhatAMachineIsGivenOpensForItAlone(t *testing.T) {
	t.Parallel()
	machine, given := newKey(t), []byte("node:\n  id: node-b\n")
	public := machine.Public()
	if len(public) != nodejoin.PublicKeyBytes {
		t.Fatalf("its public half is %d bytes, want %d", len(public), nodejoin.PublicKeyBytes)
	}
	sealed, err := nodejoin.Seal(public, "000g40r4", given)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, given) {
		t.Fatal("it crosses as it is")
	}
	kept, err := machine.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	again, err := nodejoin.ParseKey(kept)
	if err != nil {
		t.Fatal(err)
	}
	if opened, err := again.Open("000g40r4", sealed); err != nil || !bytes.Equal(opened, given) {
		t.Errorf("the machine opens %q (%v), want what it was given", opened, err)
	}
	if opened, err := newKey(t).Open("000g40r4", sealed); err == nil {
		t.Errorf("another machine opens %q", opened)
	}
	if opened, err := machine.Open("100g40r4", sealed); err == nil {
		t.Errorf("in another join it opens as %q", opened)
	}
	sealed[len(sealed)-1] ^= 1
	if opened, err := machine.Open("000g40r4", sealed); err == nil {
		t.Errorf("with a bit turned over it opens as %q", opened)
	}
	for what, none := range map[string][]byte{"nothing": nil, "half a key": public[1:], "zeros": make([]byte, len(public))} {
		if _, err := nodejoin.Seal(none, "000g40r4", given); err == nil || nodejoin.ValidPublic(none) == nil {
			t.Errorf("%s is a machine's key", what)
		}
	}
	if err := nodejoin.ValidPublic(public); err != nil {
		t.Errorf("its own key is refused: %v", err)
	}
}

// THE CHARACTERS OF A KEY ARE THE SAME WHEREVER IT IS SHOWN, and another machine's are others.
//
// Mutation: take them from the key's first bytes.
func TestCharactersTellTwoMachinesApart(t *testing.T) {
	t.Parallel()
	if said := nodejoin.Characters([]byte("a public key")); said != "1DSM-HYG3" {
		t.Errorf("a known key is shown as %s", said)
	}
	one, another := nodejoin.Characters(newKey(t).Public()), nodejoin.Characters(newKey(t).Public())
	if one == another || !regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}$`).MatchString(one) {
		t.Errorf("two machines are shown as %s and %s", one, another)
	}
}
