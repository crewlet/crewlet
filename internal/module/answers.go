package module

import (
	"slices"
	"time"
)

// Outcome is what an answer means, whatever the vendor's way of saying it.
type Outcome string

const (
	// Yes is an answer that did what was asked.
	Yes Outcome = "yes"
	// Refused is a credential the vendor no longer takes: a person has to
	// replace it, and trying again changes nothing.
	Refused Outcome = "refused"
	// Forbidden is a good credential that may not do this.
	Forbidden Outcome = "forbidden"
	// Gone is something that is not there.
	Gone Outcome = "gone"
	// Busy is the vendor asking to wait, for [Answers.Wait]'s time.
	Busy Outcome = "busy"
	// Down is the vendor's own fault, worth trying again.
	Down Outcome = "down"
	// Wrong is a request the vendor will never take as it is.
	Wrong Outcome = "wrong"
)

// Answers is how this vendor says each [Outcome], where it differs from what
// HTTP says: 401 refused, 403 forbidden, 404 and 410 gone, 429 busy, any 5xx
// down, any other 4xx wrong.
type Answers struct {
	// OK is what a 2xx has to say as well to be a yes.
	OK Condition

	// Rules are read in order, before what HTTP says. The first that fits
	// decides.
	Rules []Rule

	// Says is the vendor's own sentence about its answer. A vendor with two
	// generations of its API writes it in two places.
	Says Value

	// Waits are where a busy answer says how long to wait, beside the standard
	// Retry-After: the first that says so counts.
	Waits []WaitIn
}

// WaitIn is a header that says how long to wait, where When holds. A vendor may send it
// with every answer and mean it for one kind of no alone: until its hour's allowance is
// back says nothing to who was only too fast.
type WaitIn struct {
	Header string
	When   Condition
}

// Rule is an answer the vendor gives, and what it means.
type Rule struct {
	Means  Outcome
	Status []int
	When   Condition
}

// Wait is how long a busy answer asks to wait, and false where it does not
// say. Retry-After counts first: a vendor sends its own headers with every
// answer, and that one when it means it.
func (a Answers) Wait(d Doc, now time.Time) (time.Duration, bool) {
	if d.Header == nil {
		return 0, false
	}
	for _, in := range slices.Concat([]WaitIn{{Header: "Retry-After"}}, a.Waits) {
		if s, ok := d.Header(in.Header); ok && in.When.Holds(d) {
			if until, ok := Ends(s, now); ok {
				return max(until.Sub(now), 0), true
			}
		}
	}
	return 0, false
}

// ReadsBody reports whether what an answer means, or how long it asks to wait, may stand
// in its body: neither is known before that is read.
func (a Answers) ReadsBody() bool {
	inside := func(c Condition) bool {
		return slices.ContainsFunc(c, func(t Test) bool { return t.Path.root == inBody })
	}
	return inside(a.OK) || slices.ContainsFunc(a.Rules, func(r Rule) bool { return inside(r.When) }) ||
		slices.ContainsFunc(a.Waits, func(w WaitIn) bool { return inside(w.When) })
}

// Read is what an answer with this status means.
func (a Answers) Read(status int, d Doc) Outcome {
	for _, r := range a.Rules {
		if (len(r.Status) == 0 || slices.Contains(r.Status, status)) && r.When.Holds(d) {
			return r.Means
		}
	}
	switch {
	case status >= 200 && status < 300:
		if a.OK.Holds(d) {
			return Yes
		}
		return Wrong
	case status == 401:
		return Refused
	case status == 403:
		return Forbidden
	case status == 404, status == 410:
		return Gone
	case status == 429:
		return Busy
	case status >= 500:
		return Down
	}
	return Wrong
}

func (a at) answers() Answers {
	var out Answers
	rules := func(means Outcome) func(at) {
		return func(v at) {
			v.oneOrMore(12, func(v at) {
				r := Rule{Means: means}
				v.object(keys{
					"status": func(v at) { v.oneOrMore(12, func(v at) { r.Status = append(r.Status, v.status()) }) },
					"when":   func(v at) { r.When = v.condition() },
				})
				if len(r.Status) == 0 && len(r.When) == 0 {
					v.fail("fits every answer: it needs status, when, or both")
				}
				out.Rules = append(out.Rules, r)
			})
		}
	}
	a.object(keys{
		"ok":        func(v at) { out.OK = v.condition() },
		"refused":   rules(Refused),
		"forbidden": rules(Forbidden),
		"gone":      rules(Gone),
		"busy":      rules(Busy),
		"down":      rules(Down),
		"says":      func(v at) { out.Says = v.value() },
		"wait":      func(v at) { v.oneOrMore(4, func(v at) { out.Waits = append(out.Waits, v.waitIn()) }) },
	})
	return out
}

func (a at) waitIn() WaitIn {
	if !a.isMapping() {
		return WaitIn{Header: a.phrase(maxLabel)}
	}
	var w WaitIn
	a.object(keys{
		"header": func(v at) { w.Header = v.phrase(maxLabel) },
		"when":   func(v at) { w.When = v.condition() },
	}, "header", "when")
	return w
}

func (a at) status() int {
	s, ok := a.scalar()
	if !ok {
		return 0
	}
	if len(s) == 3 && s[0] >= '1' && s[0] <= '5' && s[1] >= '0' && s[1] <= '9' && s[2] >= '0' && s[2] <= '9' {
		return int(s[0]-'0')*100 + int(s[1]-'0')*10 + int(s[2]-'0')
	}
	a.fail("is %q, which is no HTTP status", s)
	return 0
}
