package deliver

import (
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // an HMAC does not rest on what SHA-1 lost (module.SHA1)
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/whsec"
)

// The three ways a delivery is not proven. They are three facts with three
// answers: nobody has set the secret yet, what is set cannot do the check, and
// this caller did not prove itself.
var (
	ErrNoSecret       = errors.New("there is no secret to check the delivery with")
	ErrUnusableSecret = errors.New("the secret cannot check a delivery")
	ErrUnproven       = errors.New("the delivery is not proven")
)

// standardWindow is how far a Standard Webhooks time may be from now. The
// scheme leaves it to the receiver, and its own libraries take five minutes.
const standardWindow = 5 * time.Minute

// Verify reports whether d was sent by whoever holds secret, as p says it is
// proven. It returns nil, or one of [ErrNoSecret], [ErrUnusableSecret] and
// [ErrUnproven] with the reason. A reason is for the log: a caller told which
// check failed is told how to pass it.
func Verify(p module.Proof, d Delivery, secret string, now time.Time) error {
	if secret == "" {
		return ErrNoSecret
	}
	switch p.Kind {
	case module.ProofHMAC:
		return verifyHMAC(p, d, secret, now)
	case module.ProofToken:
		return verifyToken(p, d, secret)
	case module.ProofStandard:
		return verifyStandard(d, secret, now)
	}
	return unproven("this engine has no check called %q", p.Kind)
}

func unproven(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrUnproven}, args...)...)
}

func verifyToken(p module.Proof, d Delivery, secret string) error {
	// The token is the whole of the check, so one short enough to guess is
	// none.
	if err := secrets.CheckSharedToken(secret); err != nil {
		return fmt.Errorf("%w: %w", ErrUnusableSecret, err)
	}
	got, where := d.Header.Get(p.Header), "header "+p.Header
	if p.Query != "" {
		got, where = d.Query.Get(p.Query), "query value "+p.Query
	}
	switch {
	case got == "":
		return unproven("it has no %s", where)
	case subtle.ConstantTimeCompare([]byte(got), []byte(secret)) != 1:
		return unproven("its %s is another token", where)
	}
	return nil
}

func verifyHMAC(p module.Proof, d Delivery, secret string, now time.Time) error {
	sent := d.Header.Values(p.Header)
	if p.Part != "" {
		sent = parts(sent, p.Part)
	}
	if len(sent) == 0 {
		return unproven("it has no signature in the header %s", p.Header)
	}
	signedAt := ""
	if p.Time != nil {
		from := p.Header
		if p.Time.Header != "" {
			from = p.Time.Header
		}
		times := d.Header.Values(from)
		if p.Time.Part != "" {
			times = parts(times, p.Time.Part)
		}
		if len(times) == 0 {
			return unproven("it does not say when it was signed")
		}
		// The one text that is both compared and signed, so nobody can have
		// one of two times checked and the other covered.
		signedAt = times[0]
		if err := recent(signedAt, p.Time.Within, now); err != nil {
			return err
		}
	}
	covered, err := p.Signs.Fill(func(place string) (string, error) {
		switch place {
		case "body":
			return string(d.Body), nil
		case "time":
			return signedAt, nil
		case "address":
			if d.Address == "" {
				return "", errors.New("the address the vendor was given is not known")
			}
			return d.Address, nil
		}
		name, header := strings.CutPrefix(place, "header.")
		if got := d.Header.Get(name); header && got != "" {
			return got, nil
		}
		return "", errors.New("the delivery does not have it")
	})
	if err != nil {
		return unproven("%s", err)
	}
	newHash := map[module.Hash]func() hash.Hash{
		module.SHA256: sha256.New, module.SHA512: sha512.New, module.SHA1: sha1.New,
	}[p.Hash]
	if newHash == nil {
		return unproven("this engine has no hash called %q", p.Hash)
	}
	mac := hmac.New(newHash, []byte(secret))
	mac.Write([]byte(covered))
	want := mac.Sum(nil)

	decode, err := written(p.Value)
	if err != nil {
		return err
	}
	// Any one of them: a vendor that is changing its secret signs with both.
	for _, s := range sent {
		if got, ok := decode(s); ok && hmac.Equal(got, want) {
			return nil
		}
	}
	return unproven("its signature is not this secret's over these bytes")
}

// written reads a signature off a header as value says it is written.
//
// THE BYTES ARE COMPARED, NOT THE TEXT: a vendor may write its hex in
// capitals. A value with no place, or two, is refused here as well as where a
// definition is read, since one with none is a word that anybody can send.
func written(value module.Template) (func(string) ([]byte, bool), error) {
	places := value.Places()
	if len(places) != 1 {
		return nil, unproven("the definition writes a signature as %q, which holds not one place but %d", value, len(places))
	}
	const cut = "\x00"
	frame, err := value.Fill(func(string) (string, error) { return cut, nil })
	if err != nil {
		return nil, unproven("%s", err)
	}
	before, after, _ := strings.Cut(frame, cut)
	decode := hex.DecodeString
	switch places[0] {
	case "hex":
	case "base64":
		decode = func(s string) ([]byte, error) {
			return base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "="))
		}
	default:
		return nil, unproven("the definition writes a signature as {%s}, which is no way to write one", places[0])
	}
	return func(s string) ([]byte, bool) {
		s, ok := strings.CutPrefix(s, before)
		if !ok {
			return nil, false
		}
		if s, ok = strings.CutSuffix(s, after); !ok {
			return nil, false
		}
		got, err := decode(s)
		return got, err == nil
	}, nil
}

// verifyStandard checks the Standard Webhooks scheme: `{id}.{time}.{body}`
// under the key a `whsec_` secret stands for, sent as `v1,<base64>`, several
// with spaces between.
func verifyStandard(d Delivery, secret string, now time.Time) error {
	key, ok := whsec.VendorKey(secret)
	if !ok {
		return fmt.Errorf("%w: it is no Standard Webhooks secret, which is %s and the base64 of %d to %d bytes",
			ErrUnusableSecret, whsec.Prefix, whsec.MinVendorKeyBytes, whsec.MaxVendorKeyBytes)
	}
	id, at := d.Header.Get("webhook-id"), d.Header.Get("webhook-timestamp")
	if id == "" || at == "" {
		return unproven("it has no webhook-id or no webhook-timestamp")
	}
	if err := recent(at, standardWindow, now); err != nil {
		return err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + at + "."))
	mac.Write(d.Body)
	want := mac.Sum(nil)
	for _, line := range d.Header.Values("webhook-signature") {
		for one := range strings.FieldsSeq(line) {
			// Another version is another construction. Passing over it is what
			// lets a vendor send both.
			text, ok := strings.CutPrefix(one, "v1,")
			if !ok {
				continue
			}
			if got, err := base64.StdEncoding.DecodeString(text); err == nil && hmac.Equal(got, want) {
				return nil
			}
		}
	}
	return unproven("it has no v1 signature of this secret's over these bytes")
}

// recent refuses a time further than within from now, on either side: one from
// the future is what an old delivery looks like to a clock that runs slow.
func recent(text string, within time.Duration, now time.Time) error {
	at, ok := moment(text)
	if !ok {
		return unproven("what stands where it says when it was signed is no time")
	}
	if now.Sub(at).Abs() > within {
		return unproven("it was signed at %s, more than %s from now", at.UTC().Format(time.RFC3339), within)
	}
	return nil
}

// latestSecond is the year 5138 in seconds, and 1973 in milliseconds, so a
// number on either side of it is only one of the two.
const latestSecond = 100_000_000_000

// moment reads a time of signing: Unix seconds, Unix milliseconds or RFC 3339.
// The three cannot be taken for each other, so a definition need not say.
func moment(text string) (time.Time, bool) {
	if n, err := strconv.ParseInt(text, 10, 64); err == nil {
		switch {
		case n <= 0:
			return time.Time{}, false
		case n < latestSecond:
			return time.Unix(n, 0), true
		}
		return time.UnixMilli(n), true
	}
	at, err := time.Parse(time.RFC3339, text)
	return at, err == nil
}

// parts are the values of every entry called name in a header written as a
// list (`t=1718,v1=5257a8`).
func parts(lines []string, name string) []string {
	var out []string
	for _, line := range lines {
		for entry := range strings.FieldsFuncSeq(line, func(r rune) bool { return r == ',' || r == ';' }) {
			if key, value, ok := strings.Cut(strings.TrimSpace(entry), "="); ok && key == name && value != "" {
				out = append(out, value)
			}
		}
	}
	return out
}
