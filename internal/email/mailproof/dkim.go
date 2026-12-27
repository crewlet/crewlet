package mailproof

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/emersion/go-msgauth/dkim"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// MaxSignatures is how many signatures of a message are looked at, from the top. A message
// has one or two, its writer's and his mail service's, and each takes a question and a
// hash of the whole body.
const MaxSignatures = 5

// maxSigned is how many header lines a signature may name. RFC 6376 section 5.4.1 lists 19
// that are worth it, so ten times as many are no honest signature's. The library looks for
// each of them among all the others: measured, eight seconds for one signature that names
// as many as [mailtext.MaxHeader] holds.
const maxSigned = 200

// signature is a DKIM-Signature line, as far as it is read here.
type signature struct {
	domain string
	signed []string // the names of the lines it is over, in lower case
}

// signatures checks a message's signatures (RFC 6376), and has the names of the lines that
// each is over.
func (q *questions) signatures(ctx context.Context, header mailtext.Header, lines [][]byte, body []byte) (proofs []Proof, over [][]string) {
	ended := sync.OnceValue(func() bool { return allEnded(body) })
	for at, field := range header {
		if len(proofs) == MaxSignatures {
			break
		}
		if !strings.EqualFold(field.Name, "DKIM-Signature") {
			continue
		}
		s, verdict := readSignature(field.Value, header)
		if verdict == "" && !ended() {
			// To the library a lone LF is the same as a whole line end, so what it
			// finds signed is not what is there.
			verdict = VerdictPolicy
		}
		if verdict == "" {
			// These readers hand over all they have at once, which costs the least.
			verdict = q.verify(ctx, s, io.MultiReader(bytes.NewReader(s.over(header, lines, at)), bytes.NewReader(body)))
		}
		proofs, over = append(proofs, Proof{Domain: s.domain, Verdict: verdict}), append(over, s.signed)
	}
	return proofs, over
}

// readSignature reads a signature, and gives a verdict on one that needs no key for that.
func readSignature(text string, header mailtext.Header) (signature, Verdict) {
	tags, whole := readTags(text)
	if !whole || slices.ContainsFunc([]string{"v", "a", "b", "bh", "d", "h", "s"}, func(name string) bool { return tags[name] == "" }) {
		return signature{}, VerdictNeutral
	}
	domain, err := mailtext.ParseDomain(tight(tags["d"]))
	if err != nil {
		return signature{}, VerdictNeutral
	}
	s := signature{domain: domain, signed: strings.Split(strings.ToLower(tight(tags["h"])), ":")}
	_, part := tags["l"] // the body may go on behind what was signed (section 8.2)
	algorithm := tight(tags["a"])
	if part || algorithm != "rsa-sha256" && algorithm != "ed25519-sha256" || len(s.signed) > maxSigned || !s.covers(header) {
		return s, VerdictPolicy
	}
	return s, ""
}

// covers is whether s is over each From and each Subject line there is, and nobody can have
// put another of the [Lines] that it is over on top of the signed one. A signature is over
// the lowest lines of a name, as many as it says, and holds as before with one more
// (sections 5.4.2 and 8.15). One that says the same is no harm: some mail programs write a
// line twice.
func (s signature) covers(header mailtext.Header) bool {
	named := s.named()
	for _, line := range Lines {
		n, there := named[string(line)], header.All(string(line))
		if n > 0 && len(there) > n && len(slices.Compact(there)) > 1 {
			return false
		}
	}
	return len(header.All("From")) <= named["from"] && len(header.All("Subject")) <= named["subject"]
}

// named is how many lines of each name s is over.
func (s signature) named() map[string]int {
	named := map[string]int{}
	for _, name := range s.signed {
		named[name]++
	}
	return named
}

// over is the header that s is over, which is the whole one to the library: the line at
// which s stands, and of the others the ones it names. So what the library does for each
// name it does with these few, and not with all that a stranger can put into a header.
func (s signature) over(header mailtext.Header, lines [][]byte, at int) []byte {
	named := s.named()
	var signed [][]byte
	for i := len(header) - 1; i >= 0; i-- {
		if name := strings.ToLower(header[i].Name); i != at && named[name] > 0 {
			named[name]--
			signed = append(signed, lines[i])
		}
	}
	signed = append(signed, lines[at])
	slices.Reverse(signed)
	return append(bytes.Join(signed, nil), "\r\n"...)
}

// allEnded is whether each CR and LF in body is one half of a line's end.
func allEnded(body []byte) bool {
	for i, c := range body {
		if c == '\n' && (i == 0 || body[i-1] != '\r') || c == '\r' && (i+1 == len(body) || body[i+1] != '\n') {
			return false
		}
	}
	return true
}

// verify asks for the key of s and checks it over message, whose first signature it is. It
// is one call for each signature: the library asks for the keys of several all at once.
func (q *questions) verify(ctx context.Context, s signature, message io.Reader) Verdict {
	found, err := dkim.VerifyWithOptions(message, &dkim.VerifyOptions{
		MaxVerifications: 1,
		LookupTXT:        func(name string) ([]string, error) { return q.LookupTXT(ctx, name) },
	})
	if err != nil && !errors.Is(err, dkim.ErrTooManySignatures) || len(found) != 1 {
		return VerdictNeutral
	}
	switch v := found[0]; {
	case dkim.IsTempFail(v.Err):
		return VerdictTempError
	case dkim.IsPermFail(v.Err):
		return VerdictPermError
	case v.Err != nil:
		return VerdictFail
	case !strings.EqualFold(v.Domain, s.domain) || !slices.EqualFunc(v.HeaderKeys, s.signed, strings.EqualFold):
		// It holds, for something else than was read here.
		return VerdictNeutral
	}
	return VerdictPass
}

// readTags reads a list of `name=value` with semicolons between them (section 3.2). Where
// a name stands twice, the first one counts. whole is whether it is nothing but such a
// list, with each name once.
func readTags(text string) (tags map[string]string, whole bool) {
	tags = map[string]string{}
	whole = !strings.ContainsFunc(text, func(r rune) bool { return r > '~' || r < ' ' && r != '\t' })
	for part := range strings.SplitSeq(text, ";") {
		name, value, ok := strings.Cut(part, "=")
		if name = strings.Trim(name, " \t"); !ok || name == "" {
			whole = whole && part == "" // behind the last semicolon
			continue
		}
		if _, twice := tags[name]; twice {
			whole = false
			continue
		}
		tags[name] = strings.Trim(value, " \t")
	}
	return tags, whole
}

// tight is a value without the spaces that may stand inside it.
func tight(value string) string {
	return strings.NewReplacer(" ", "", "\t", "").Replace(value)
}
