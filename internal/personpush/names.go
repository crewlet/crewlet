package personpush

import (
	"strings"

	"github.com/crewlet/crewlet/internal/iam"
)

// Names is the company's name for the seat a handle is, "" where no seat is.
type Names func(handle string) string

// who is how a person is told of a record's author: their seat's name, else
// their login, a machine's as its holder knows it, and nobody ("") for the
// engine itself, whose record says what happened rather than who did it.
func (n Names) who(author string, kind iam.ActorKind) string {
	if kind == iam.ActorSystem {
		return ""
	}
	// AN OPERATOR'S NAME IS A LOGIN, which a seat's handle may spell too.
	if kind != iam.ActorOperator {
		if name := n(author); name != "" {
			return name
		}
	}
	if token, ok := strings.CutPrefix(author, iam.TokenLoginPrefix); ok {
		return token + " (API token)"
	}
	return author
}

// named is said, a sentence of the engine's own, with handle in it as its
// seat's name: a seat reads those sentences too, and asks by handle. A WHOLE
// HANDLE ALONE, a hyphen being part of one, and in any case, since one that
// opens a sentence is written with a capital.
func (n Names) named(said, handle string) string {
	name := n(handle)
	if handle == "" || name == "" {
		return said
	}
	part := func(i int) bool {
		return i >= 0 && i < len(said) && (said[i] == '-' || said[i] == '_' ||
			said[i] >= '0' && said[i] <= '9' || said[i]|0x20 >= 'a' && said[i]|0x20 <= 'z')
	}
	var out strings.Builder
	from := 0
	for i := 0; i+len(handle) <= len(said); {
		end := i + len(handle)
		if !strings.EqualFold(said[i:end], handle) || part(i-1) || part(end) {
			i++
			continue
		}
		out.WriteString(said[from:i])
		out.WriteString(name)
		i, from = end, end
	}
	out.WriteString(said[from:])
	return out.String()
}

// by is what somebody did, or the same said of nobody where the record names
// none.
func by(who, did, ofNobody string) string {
	if who == "" {
		return ofNobody
	}
	return who + " " + did
}
