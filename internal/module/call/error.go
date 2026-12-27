package call

import (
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

	// Unsure is a write that may have been done all the same: it went out,
	// and no answer or only a gateway's came back.
	Unsure bool

	// Err is why there is no answer, or none that could be read whole.
	Err error

	// page says that the answer was one, for a browser ([TakesAway]).
	page bool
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
