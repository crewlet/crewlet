// Package nodejoin is how a machine that has nothing of a company's yet becomes a node of it: with a code
// that a person made for it in the dashboard, and with that person's yes to the machine that asks with it.
//
// A CODE LETS ONE MACHINE ASK, AND NO MORE. It has two halves, `<id>-<secret>`. The id finds the join and
// crosses as it is. The secret never crosses: it signs what the machine says and what it is answered
// ([Code.Asks], [Code.Answers]). So whoever stands between the two, where the dashboard is opened over plain
// http or through a proxy, can pass for neither.
//
// WHAT THE MACHINE IS GIVEN OPENS FOR IT ALONE. The company's keys are in it. So the machine makes a key pair
// and asks with the public half, and what it gets is sealed to that ([Seal]; RFC 9180). Whoever read the code
// over somebody's shoulder can ask with it too, and then a person sees which machine asks: by its name, the
// address it asks from, and the characters of its key, which it shows as well ([Characters]).
//
// A MACHINE SAYS ONE THING, AGAIN AND AGAIN ([Ask]), until it is given its settings or refused. The same key
// asking is the same machine, so a command that was interrupted goes on where it was. Another one is told that
// the code is used.
//
// Who may make a code and who decides is the API's (internal/api's fleetjoins.go); what a new node is given is
// the engine's (internal/engine's nodejoin.go).
package nodejoin

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// alphabet is Crockford's base32, which leaves out the letters that are taken for others.
const alphabet = "0123456789abcdefghjkmnpqrstvwxyz"

var letters = base32.NewEncoding(alphabet).WithPadding(base32.NoPadding)

const (
	// idBytes is forty bits, in eight characters. Two joins that are open at once must not share one, and
	// whoever makes a code draws again where it is taken.
	idBytes = 5

	// secretBytes is 128 bits, in 26 characters.
	secretBytes = 16
)

// The two keys that a secret makes, one a side, so that nothing one of them said passes for the other's.
const (
	machineDomain = "crewlet.node.join.machine.v1"
	companyDomain = "crewlet.node.join.company.v1"
)

// Header carries the signature on a request and on its answer.
const Header = "X-Crewlet-Join"

// ErrNotACode is a text that no code was ever written as.
var ErrNotACode = errors.New("nodejoin: that is no code: it is the last word of the line that the dashboard " +
	"shows under Settings › Nodes")

// Code is what a person made for one machine.
type Code struct {
	id, secret       string
	machine, company []byte
}

// NewCode makes one.
func NewCode() (Code, error) {
	raw := make([]byte, idBytes+secretBytes)
	if _, err := rand.Read(raw); err != nil {
		return Code{}, fmt.Errorf("nodejoin: make a code: %w", err)
	}
	return codeOf(letters.EncodeToString(raw[:idBytes]), raw[idBytes:])
}

func codeOf(id string, secret []byte) (Code, error) {
	c := Code{id: id, secret: letters.EncodeToString(secret)}
	for _, side := range []struct {
		domain string
		key    *[]byte
	}{{machineDomain, &c.machine}, {companyDomain, &c.company}} {
		key, err := hkdf.Key(sha256.New, secret, []byte(id), side.domain, sha256.Size)
		if err != nil {
			return Code{}, fmt.Errorf("nodejoin: derive a code's keys: %w", err)
		}
		*side.key = key
	}
	return c, nil
}

// ParseCode reads a code as [Code.Text] writes it, in either case.
func ParseCode(text string) (Code, error) {
	text = strings.ToLower(strings.TrimSpace(text))
	id, secret, _ := strings.Cut(text, "-")
	raw, err := letters.DecodeString(secret)
	if err != nil || len(raw) != secretBytes || !ValidID(id) {
		return Code{}, ErrNotACode
	}
	c, err := codeOf(id, raw)
	if err != nil {
		return Code{}, err
	}
	if c.Text() != text {
		return Code{}, ErrNotACode // its last character holds bits that no secret has
	}
	return c, nil
}

// ValidID reports whether id is one that [NewCode] makes.
func ValidID(id string) bool {
	return len(id) == letters.EncodedLen(idBytes) && strings.Trim(id, alphabet) == ""
}

// ID is the half that finds the join.
func (c Code) ID() string { return c.id }

// Text is the whole code, for the one who made it and for the line they paste.
func (c Code) Text() string { return c.id + "-" + c.secret }

// String leaves the secret out, so that no log and no error has it.
func (c Code) String() string { return c.id }

// Asks is the machine's signature on a request.
func (c Code) Asks(method, path string, body []byte) string {
	return sign(c.machine, method, path, string(body))
}

// Answers is the company's signature on an answer, its HTTP status and its body, to the request whose own
// signature is asked.
func (c Code) Answers(asked string, status int, body []byte) string {
	return sign(c.company, asked, strconv.Itoa(status), string(body))
}

// sign puts each part's length before it, so that no two lists of parts read alike.
func sign(key []byte, parts ...string) string {
	mac := hmac.New(sha256.New, key)
	for _, part := range parts {
		_, _ = fmt.Fprintf(mac, "%d:%s", len(part), part)
	}
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Signed reports whether said is the signature want. It takes as long whichever it is.
func Signed(said, want string) bool { return hmac.Equal([]byte(said), []byte(want)) }
