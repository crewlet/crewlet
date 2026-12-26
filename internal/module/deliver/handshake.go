package deliver

import (
	"strings"

	"github.com/crewlet/crewlet/internal/module"
)

// maxEcho bounds what a handshake sends back. An unsigned one answers anybody,
// and the longest a vendor is known to send is under a hundred characters.
const maxEcho = 1024

// Reply is the answer to a delivery that only tries the address.
type Reply struct {
	// Value is what is sent back: in Header where that is set, and otherwise
	// as JSON under Key.
	Value  string
	Header string
	Key    string

	// Keep names the kept secret that Value is, to be sealed BEFORE this is
	// sent: a vendor that was answered signs with it from then on.
	Keep string
}

// Handshake is the answer to d where it tries the address, and false where it
// is not one, or not one to be answered yet.
//
// proven says that [Verify] passed. Before that only a handshake marked
// unsigned is answered, which tells a stranger no more than what it sent.
//
// held says whether the secret a handshake brings is held already. One that is
// held is never replaced, and the delivery is then no handshake: it has to be
// proven like any other, or whoever knows the address could bring a secret of
// their own and sign with it.
func Handshake(w *module.Webhook, d module.Doc, proven bool, held func(name string) bool) (Reply, bool) {
	for _, h := range w.Handshakes {
		if !h.When.Holds(d) || !proven && !h.Unsigned || h.Keep != "" && held(h.Keep) {
			continue
		}
		v, ok := h.Echo.Read(d)
		if !ok || v == "" || len(v) > maxEcho {
			continue
		}
		return Reply{Value: v, Header: h.Header, Key: lastKey(h.Echo), Keep: h.Keep}, true
	}
	return Reply{}, false
}

// TriesUnsigned reports whether w answers some delivery before it is proven,
// which is the one reason to decode a body nobody has vouched for.
func TriesUnsigned(w *module.Webhook) bool {
	for _, h := range w.Handshakes {
		if h.Unsigned {
			return true
		}
	}
	return false
}

// lastKey is the key a body's echo stands under: the message's own, so
// `event.challenge` answers `{"challenge": …}`.
func lastKey(v module.Value) string {
	s := v.String()
	if inner, ok := strings.CutSuffix(s, `"]`); ok {
		return inner[strings.LastIndex(inner, `["`)+2:]
	}
	return s[strings.LastIndex(s, ".")+1:]
}
