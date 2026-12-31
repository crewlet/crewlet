package setup

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"math"
	"net"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/statelog"
)

// Checking a credential somebody has typed, before anything stores it.
//
// A connect seals what it is given and a reconcile pass finds out minutes
// later whether it works; a person pasting a key wants the answer now. So a
// check asks the vendor the one READ-ONLY question that proves a credential
// (who am I, which organization) and stores NOTHING: no value, pointer or
// finding.
//
// A webhook signing secret is proved only by the vendor signing something,
// which needs the hook registered, a write. Such a field is not
// [Requirement.Checkable]; its [Requirement.CheckNote] says when it will be
// proved, and the surface answers [VerifyUnchecked] without asking any vendor.

// VerifyOutcome is what a check found.
type VerifyOutcome string

const (
	// VerifyWorks is the vendor accepting the credential.
	VerifyWorks VerifyOutcome = "works"

	// VerifyPartly is the vendor accepting it, and something it was given for
	// not working all the same: a second key it refused, a right it lacks.
	VerifyPartly VerifyOutcome = "partly"

	// VerifyRefused is the vendor answering and refusing it. Only the
	// vendor's own refusal is this: a refusal is a claim, and a timeout or
	// an outage reported as one sends a person to rotate a key that works.
	VerifyRefused VerifyOutcome = "refused"

	// VerifyUnreachable is the vendor not giving an answer about the
	// credential at all: no connection, a timeout, an outage, or an answer
	// that is not the vendor's API.
	VerifyUnreachable VerifyOutcome = "unreachable"

	// VerifyUnchecked is neither a yes nor a no: a credential that cannot be
	// checked ahead without acting on it ([Requirement.CheckNote]), or a form
	// that a module's program had nothing to ask the vendor about yet.
	VerifyUnchecked VerifyOutcome = "unchecked"
)

// VerifyOutcomes is every outcome, in the order a reader meets them.
var VerifyOutcomes = []VerifyOutcome{
	VerifyWorks, VerifyPartly, VerifyRefused, VerifyUnreachable, VerifyUnchecked,
}

// Valid reports whether o is an outcome this build knows.
func (o VerifyOutcome) Valid() bool {
	for _, known := range VerifyOutcomes {
		if o == known {
			return true
		}
	}
	return false
}

// Verdict is the answer to one check, in the three kinds of thing it says: a
// one-sentence Summary, the Facts it read and the Warnings it raises. A form
// draws each kind differently, so a risk is never read as one more fact.
// None of them ever carries the value that was checked.
type Verdict struct {
	Outcome VerifyOutcome `json:"outcome"`

	// Summary is the answer in one sentence: that it works, or what failed.
	Summary string `json:"summary"`

	// Facts are what the check read: who the credential is, what it reaches,
	// when it expires, what the vendor said.
	Facts []Fact `json:"facts,omitempty"`

	// Warnings are what a person has to act on, each with its action.
	Warnings []Warning `json:"warnings,omitempty"`

	// Said is what a program or a network said of the failure, word for word,
	// where Summary says it in a person's. A form folds it away.
	Said string `json:"said,omitempty" untrusted:"fence"`
}

// Fact is one thing a check read, as a label and its value.
type Fact struct {
	// Label is a term, not a sentence: "Expires".
	Label string `json:"label"`

	// Value is what the label is, without a closing full stop: "2027-11-04".
	Value string `json:"value"`

	// Identifier marks a value that is an ID (a key, a team), drawn in the
	// mono face.
	Identifier bool `json:"identifier,omitempty"` //wiregate:absent-is-false a mark the fact draws only when set
}

// Warning is one risk or problem a check found, with what to do about it.
type Warning struct {
	// Title is the risk, in a sentence. A failed check may leave it empty
	// when its Summary already says what is wrong: "The stack is out of
	// date." needs only its Action.
	Title string `json:"title,omitempty"`

	// Action is what to do, in a sentence. Every warning has one.
	Action string `json:"action"`

	// ActionURL is where at the vendor it is done, as on a finding
	// ([integration.Finding.ActionURL]). Empty where nobody said.
	ActionURL string `json:"action_url,omitempty"`
}

// Detail is what a verdict says after its Summary: a [Fact], a [Warning] or what
// was [Said].
type Detail interface {
	addTo(v *Verdict)
}

// addTo keeps a fact with a value: a probe's optional fact leaves an empty
// one, and a form should draw no label over nothing.
func (f Fact) addTo(v *Verdict) {
	f.Label, f.Value = strings.TrimSpace(f.Label), strings.TrimSpace(f.Value)
	if f.Value != "" {
		v.Facts = append(v.Facts, f)
	}
}

// addTo keeps any warning that says something. One missing its Action is kept
// on purpose, so setuptest's rules fail the probe that wrote it.
func (w Warning) addTo(v *Verdict) {
	w.Title, w.Action = strings.TrimSpace(w.Title), strings.TrimSpace(w.Action)
	if w.Title != "" || w.Action != "" {
		v.Warnings = append(v.Warnings, w)
	}
}

// Said is a failure's own words ([Verdict.Said]).
type Said string

func (s Said) addTo(v *Verdict) { v.Said = strings.TrimSpace(string(s)) }

// NothingSaved is what every unreachable verdict's summary ends on: a check stores
// nothing, and a person reading that the vendor did not answer is owed that, and
// what to do.
const NothingSaved = " Nothing was saved. Try again."

// Expiry is a credential's expiry as a verdict says it: the date or "Never",
// and a warning inside the window every reconcile pass warns in
// ([integration.ExpiresSoon]). Whether never expiring is itself a risk is the
// vendor's to say, since only some of them advise an expiry at all.
func Expiry(at, now time.Time) []Detail {
	if at.IsZero() {
		return []Detail{Fact{Label: "Expires", Value: "Never"}}
	}
	date := at.Format(time.DateOnly)
	fact := Fact{Label: "Expires", Value: date}
	switch {
	case at.Before(now):
		return []Detail{fact, Warning{Title: "Its expiry date has passed.", Action: "Create its replacement now."}}
	case integration.ExpiresSoon(at, now):
		return []Detail{fact, Warning{Title: "It expires soon.", Action: "Create its replacement before " + date + "."}}
	}
	return []Detail{fact}
}

// VerifyBudget bounds one check, end to end.
//
// TEN SECONDS, the same order as the vendor clients' own per-request timeouts
// (ten seconds), because a check is one such request and occasionally two (a
// module's program may ask who the credential is and then what it reaches). A
// person is waiting on a button, so a vendor slower than this is reported as
// not answering rather than waited out: nothing is stored either way, and
// pressing the button again costs nothing.
const VerifyBudget = 10 * time.Second

// Check is what a probe is handed.
type Check struct {
	// Field is the requirement being checked, by [Requirement.Field].
	Field string

	// Value answers any field of the same requirement list: what the
	// person typed in the form, else what the company document holds for
	// it (a whole `${VAR}` resolved through this node's chain), else the
	// requirement's [Requirement.Default]. Value(Field) is the credential
	// under check. A field the list does not have answers "".
	Value func(field string) string
}

// Probe checks one credential at its vendor with a read-only call.
//
// It answers a [Verdict] for everything the VENDOR decides, refusals and
// outages included, and an error only for what the engine decides: a check
// the inputs cannot make ([ErrUnusableInput]) or a field the probe was
// never meant to be asked about ([ErrNotCheckable]), which is a wiring
// mistake.
type Probe func(ctx context.Context, check Check) (Verdict, error)

// ErrUnusableInput marks a check the request cannot be made from: a
// companion value is missing (a vendor that checks two keys together), or an
// address is not one the vendor serves. The caller answers it as the
// request's fault, with the error's sentence.
var ErrUnusableInput = errors.New("setup: the check cannot be made from what was given")

// ErrNotCheckable marks a probe asked about a field it does not check. The
// surface asks a probe only about a [Requirement.Checkable] field, so this
// is a requirement list and its probe disagreeing.
var ErrNotCheckable = errors.New("setup: this probe does not check that field")

// Unusable is an [ErrUnusableInput] carrying the sentence a person reads.
func Unusable(sentence string) error {
	return &unusable{sentence: sentence}
}

type unusable struct{ sentence string }

func (u *unusable) Error() string { return u.sentence }
func (u *unusable) Unwrap() error { return ErrUnusableInput }

// NotCheckable is the [ErrNotCheckable] a probe answers for a field outside
// its switch.
func NotCheckable(app, field string) error {
	return fmt.Errorf("%w: the %s probe was asked about %q", ErrNotCheckable, app, field)
}

// Works is the verdict for an accepted credential.
func Works(summary string, details ...Detail) Verdict {
	return verdict(VerifyWorks, summary, details)
}

// Partly is the verdict for an accepted credential beside something that does not
// work, each named by a warning.
func Partly(summary string, details ...Detail) Verdict {
	return verdict(VerifyPartly, summary, details)
}

// Refused is the verdict for a credential the vendor answered and refused. Only
// the vendor's own no is one: a 404 from a wrong address, a 429, a 5xx or a dead
// connection said nothing about it ([Unreachable]).
func Refused(summary string, details ...Detail) Verdict {
	return verdict(VerifyRefused, summary, details)
}

// Unreachable is the verdict for a vendor that gave no answer about the
// credential, its summary ending on [NothingSaved].
func Unreachable(summary string, details ...Detail) Verdict {
	return verdict(VerifyUnreachable, strings.TrimSpace(summary)+NothingSaved, details)
}

// Unchecked is the verdict for what no vendor was asked about.
func Unchecked(summary string, details ...Detail) Verdict {
	return verdict(VerifyUnchecked, summary, details)
}

// verdict sorts details into their kinds, in the order the probe gave them.
func verdict(outcome VerifyOutcome, summary string, details []Detail) Verdict {
	v := Verdict{Outcome: outcome, Summary: strings.TrimSpace(summary)}
	for _, detail := range details {
		detail.addTo(&v)
	}
	return v
}

// maxReasonRunes is how much of a vendor's reason a verdict repeats.
//
// A reason is shown under a button as part of one sentence, so past a
// couple of hundred characters it is a page of somebody else's prose rather
// than a reason, and it is left out whole rather than cut: a cut reason is a
// different message. Vendors that explain a refusal at all do it in a short
// phrase ("Invalid API key", `invalid_auth`, "401 Unauthorized").
const maxReasonRunes = 200

// Unanswered is the verdict for a vendor that gave no answer, app its name and err
// what the transport reported.
func Unanswered(app string, err error) Verdict { return Unreachable(Silence(app, err)) }

// Silence is a sentence about a vendor that gave a check no answer, app its name
// and err what the transport reported.
func Silence(app string, err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Sprintf("%s did not answer within %s.", app, statelog.Spoken(VerifyBudget))
	}
	return fmt.Sprintf("%s could not be reached: %s.", app, connectionCause(err))
}

// sayable is a vendor's reason fit to repeat in a verdict, or "": its
// whitespace collapsed, and left out whole when it is longer than a reason
// reads or carries any of the credentials that were checked.
func sayable(reason string, secrets ...string) string {
	reason = strings.Join(strings.Fields(reason), " ")
	if reason == "" || utf8.RuneCountInString(reason) > maxReasonRunes {
		return ""
	}
	typed := make([]string, len(secrets))
	for i, secret := range secrets {
		typed[i] = strings.TrimSpace(secret)
	}
	if redact.NewKnown(typed, math.MaxInt).Within([]byte(reason)) {
		return ""
	}
	return reason
}

// SaidBy is a vendor's own reason as a verdict's fact, labelled "<app> said",
// or an empty fact where it gave none fit to repeat ([sayable]).
func SaidBy(app, reason string, secrets ...string) Fact {
	return Fact{Label: app + " said", Value: strings.TrimRight(sayable(reason, secrets...), ".")}
}

// connectionCause names why a connection failed in words a person can act
// on, rather than the transport's own text, which carries the whole request
// line around a cause nobody can find.
func connectionCause(err error) string {
	var dns *net.DNSError
	var unknownAuthority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	switch {
	case errors.As(err, &dns):
		return "the address does not resolve"
	case errors.As(err, &unknownAuthority), errors.As(err, &hostname), errors.As(err, &invalid):
		return "its certificate is not one this engine trusts"
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return "the connection was refused or timed out"
	}
	return "the connection failed"
}
