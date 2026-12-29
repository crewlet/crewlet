package deliver

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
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
	if err := Usable(p, secret); err != nil {
		return err
	}
	return check(p, d, secret, func(at time.Time, within time.Duration) error { return recent(at, within, now) })
}

// Signed is when a delivery says that it was signed, and how long after that a node takes
// it. Zero for a proof that says no time.
type Signed struct {
	At     time.Time
	Within time.Duration
}

// Fault is what is wrong with d under p whatever the secret is: an [ErrUnproven] with the
// reason, and nil where only the secret can say. IT HOLDS NO TIME AGAINST d, since a
// delivery that somebody recorded is always an old one: that is for the reader of [Signed].
func Fault(p module.Proof, d Delivery) (Signed, error) {
	if d.Address == "" {
		d.Address = "-" // No signature is compared, so that it is not known is no fault of the delivery's.
	}
	var signed Signed
	err := check(p, d, "", func(at time.Time, within time.Duration) error {
		signed = Signed{At: at, Within: within}
		return nil
	})
	if _, only := errors.AsType[*anothers](err); only {
		err = nil
	}
	return signed, err
}

// anothers is a proof that is all there and is not this secret's.
type anothers struct{ says string }

func (a *anothers) Error() string { return a.says }

// check holds d to p under secret, and hands the time it was signed at to fresh.
func check(p module.Proof, d Delivery, secret string, fresh func(at time.Time, within time.Duration) error) error {
	switch p.Kind {
	case module.ProofHMAC:
		return verifyHMAC(p, d, secret, fresh)
	case module.ProofToken:
		return verifyToken(p, d, secret)
	case module.ProofStandard:
		return verifyStandard(d, secret, fresh)
	}
	return unproven("this engine has no check called %q", p.Kind)
}

// Usable reports whether secret can check deliveries proven as p says: nil, or
// one of [ErrNoSecret] and [ErrUnusableSecret].
func Usable(p module.Proof, secret string) error {
	if secret == "" {
		return ErrNoSecret
	}
	switch p.Kind {
	case module.ProofToken:
		// The token is the whole of the check, so one short enough to guess
		// is none.
		if err := secrets.CheckSharedToken(secret); err != nil {
			return fmt.Errorf("%w: %w", ErrUnusableSecret, err)
		}
	case module.ProofStandard:
		if _, ok := whsec.Key(secret); !ok {
			return fmt.Errorf("%w: it is no Standard Webhooks secret, which is %s and the base64 of %d to %d bytes",
				ErrUnusableSecret, whsec.Prefix, whsec.MinKeyBytes, whsec.MaxKeyBytes)
		}
	}
	return nil
}

func unproven(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrUnproven}, args...)...)
}

func verifyToken(p module.Proof, d Delivery, secret string) error {
	got, where := d.Header.Get(p.Header), "header "+p.Header
	if p.Query != "" {
		got, where = d.Query.Get(p.Query), "query value "+p.Query
	}
	switch {
	case got == "":
		return unproven("it has no %s", where)
	case subtle.ConstantTimeCompare([]byte(got), []byte(secret)) != 1:
		return unproven("%w", &anothers{"its " + where + " is another token"})
	}
	return nil
}

func verifyHMAC(p module.Proof, d Delivery, secret string, fresh func(time.Time, time.Duration) error) error {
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
		if err := signedIn(signedAt, p.Time.Within, fresh); err != nil {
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
	want := p.Hash.Under(secret, covered)
	if want == nil {
		return unproven("this engine has no hash called %q", p.Hash)
	}

	decode, err := written(p.Value)
	if err != nil {
		return err
	}
	// Any one of them: a vendor that is changing its secret signs with both.
	readable := false
	for _, s := range sent {
		got, ok := decode(s)
		if ok && hmac.Equal(got, want) {
			return nil
		}
		readable = readable || ok
	}
	if !readable {
		return unproven("its signature in the header %s is not written as %s", p.Header, p.Value)
	}
	return unproven("%w", &anothers{"its signature is not this secret's over these bytes"})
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
func verifyStandard(d Delivery, secret string, fresh func(time.Time, time.Duration) error) error {
	key, _ := whsec.Key(secret) // [Verify] has refused one that is none, and [Fault] has none.
	id, at := d.Header.Get("webhook-id"), d.Header.Get("webhook-timestamp")
	if id == "" || at == "" {
		return unproven("it has no webhook-id or no webhook-timestamp")
	}
	if err := signedIn(at, standardWindow, fresh); err != nil {
		return err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + at + "."))
	mac.Write(d.Body)
	want, readable := mac.Sum(nil), false
	for _, line := range d.Header.Values("webhook-signature") {
		for one := range strings.FieldsSeq(line) {
			// Another version is another construction. Passing over it is what
			// lets a vendor send both.
			text, ok := strings.CutPrefix(one, "v1,")
			if !ok {
				continue
			}
			got, err := base64.StdEncoding.DecodeString(text)
			if err == nil && hmac.Equal(got, want) {
				return nil
			}
			readable = readable || err == nil
		}
	}
	if !readable {
		return unproven("it has no v1 signature in the header webhook-signature")
	}
	return unproven("%w", &anothers{"it has no v1 signature of this secret's over these bytes"})
}

// signedIn reads the time that text says and hands it to fresh.
func signedIn(text string, within time.Duration, fresh func(time.Time, time.Duration) error) error {
	at, ok := module.Moment(text)
	if !ok {
		return unproven("what stands where it says when it was signed is no time")
	}
	return fresh(at, within)
}

// recent refuses a time further than within from now, on either side: one from
// the future is what an old delivery looks like to a clock that runs slow.
func recent(at time.Time, within time.Duration, now time.Time) error {
	if now.Sub(at).Abs() > within {
		return unproven("it was signed at %s, more than %s from now", at.UTC().Format(time.RFC3339), within)
	}
	return nil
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
