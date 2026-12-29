package call

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

// Answer is what the vendor sent for a request: a yes for a definition's
// ([Caller.Send]), and whatever it said for a program's ([Caller.Pass]).
type Answer struct {
	Status  int
	Outcome module.Outcome

	// Doc is the answer for a definition's paths to read. Its body is nil
	// where the vendor sent no JSON, and for a program, which reads its own.
	Doc module.Doc

	// Header and Body are the answer's own, without any secret the request
	// carried.
	Header http.Header
	Body   string `untrusted:"fence"`

	// Wait is how long the vendor asks to wait, on [module.Busy].
	Wait time.Duration
}

// Error is a request that got no yes. It holds nothing secret.
type Error struct {
	// Method and Address are what was asked. The address has no query.
	Method  string
	Address string

	// Outcome is what the answer means. No answer at all is [module.Down].
	Outcome module.Outcome

	// Status is the answer's, and zero where none came.
	Status int

	// Says is the vendor's sentence about it, on one line.
	Says string `untrusted:"fence"`

	// Wait is how long the vendor asked to wait, on [module.Busy].
	Wait time.Duration

	// OfBase is a no to the credential of the connection that this one rests on, which a
	// product's request was signed with, or was to be, and which is put right there.
	OfBase bool

	// Spent is the company's setting that the request uses up ([module.Issued.Next]), empty
	// for any other: what a person pastes anew where the no is clear.
	Spent string

	// SignIn says that the request went out with a person's sign-in, or was to: a no to
	// that is put right by signing in again.
	SignIn bool

	// Unsure is a write that may have been done all the same: it went out,
	// and no answer or only a gateway's came back.
	Unsure bool

	// Err is why there is no answer, or none that could be read whole.
	Err error

	// page says that the answer was one, for a browser ([TakesAway]).
	page bool

	// answer is what the vendor sent, where it is no longer than a no is ([Unissued]).
	answer *Answer
}

// maxNo is the longest answer that is kept beside what it came to. A vendor's reason for a
// no is a few lines.
const maxNo = 64 << 10

// clear reports whether the vendor said no to who asks, or that what it asks for is not
// there, by the definition's own words for an answer. A PAGE IS NO VENDOR'S WORD whatever its
// status, since a proxy or a portal on the way answers with one, and an app's API does not.
func (e *Error) clear() bool {
	return !e.page && (e.Outcome == module.Refused || e.Outcome == module.Forbidden || e.Outcome == module.Gone)
}

// Unanswered reports that nothing came back that a vendor could have said: no connection, no
// answer in time, or something that speaks no HTTP.
func (e *Error) Unanswered() bool {
	return e.Status == 0 && (e.Outcome == module.Down || e.Outcome == module.Wrong)
}

// Unissued is what whoever wrote a request reads where err kept it here ([Caller.Pass]): the
// vendor's clear no to the credential it is to be signed with. Nil is any other error.
//
// IT READS AS A CREDENTIAL THAT IS NOT TAKEN, with the vendor's own words. That is what the
// request would have come to with the last one, and what a program looks at anyway: it does
// not know that the engine fetches one for it. Whether the no is one yet is for [Early] to say.
func Unissued(err error) *Answer {
	no, ok := errors.AsType[*Error](err)
	if !ok || !no.clear() {
		return nil
	}
	out := &Answer{Status: http.StatusUnauthorized, Outcome: module.Refused, Header: http.Header{}}
	if no.answer != nil {
		out.Body = no.answer.Body
		if kind := no.answer.Header.Get("Content-Type"); kind != "" {
			out.Header.Set("Content-Type", kind)
		}
	}
	return out
}

// Error names what was asked and what came of it.
func (e *Error) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s: ", e.Method, e.Address)
	switch {
	case e.Status != 0 && e.Err != nil:
		fmt.Fprint(&b, e.Status) // it answered, and Err says why that is of no use
	case e.Status != 0:
		fmt.Fprintf(&b, "%d, %s", e.Status, meaning[e.Outcome])
	case e.Outcome == module.Busy:
		b.WriteString("not sent, " + meaning[module.Busy])
	case e.Outcome == module.Refused:
		b.WriteString("not sent, " + meaning[module.Refused])
	default:
		b.WriteString("no answer")
	}
	if e.Wait > 0 {
		fmt.Fprintf(&b, " for %s", e.Wait.Round(time.Second))
	}
	if e.Says != "" {
		b.WriteString(": " + e.Says)
	}
	if e.Err != nil {
		b.WriteString(": " + e.Err.Error())
	}
	if e.Unsure {
		b.WriteString(" (it may have been done)")
	}
	return b.String()
}

// Unwrap is why there is no answer.
func (e *Error) Unwrap() error { return e.Err }

// meaning is each outcome as a person reads it.
var meaning = map[module.Outcome]string{
	module.Refused:   "the credential is not taken",
	module.Forbidden: "the credential may not do this",
	module.Gone:      "it is not there",
	module.Busy:      "the vendor asks to wait",
	module.Down:      "the vendor failed",
	module.Wrong:     "the vendor does not take this request",
}
