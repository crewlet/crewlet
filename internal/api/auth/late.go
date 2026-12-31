package auth

import (
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/iam"
)

// A REQUEST IS DECIDED AS ITS HEADERS COME IN, and acts on a body its sender may then hold
// back: for [httpjson.BodyReadTimeout], and an upload for as long as it goes on.
// Whoever is signed out in between would still have what they asked for done. So a body
// that comes in late has its request decided once more as the last of it arrives, ON AN
// ANSWER OF ITS OWN ([Guard.resolveAgain]): one that open connections share may be from
// before they were ([Guard.ResolveOpen]). It ends in the refusal, in place of its end, once
// the credential has ended: what acts on a whole body acts on nothing.

// lateAfter is how old the decision that let a request in may be once its body is
// whole. A SECOND: a body sent in one go is here by then, so only an upload, or one held
// back, costs another reading of the rows.
const lateAfter = time.Second

// decideLate has r's body end in its refusal where it comes in late and r would be
// refused by then.
//
// NOT A GIT CLIENT'S, which git reads as it comes in; NOR ASK CREWLET'S, whose request
// is whole in this process and whose grant is good for one decision.
func (g *Guard) decideLate(r *http.Request) {
	if r.Body == nil || r.Body == http.NoBody || GitAccess(r) != GitNone || IsAssistBearer(g.Credential(r)) {
		return
	}
	//nolint:contextcheck // r's own context, as when it was let in
	r.Body = &lateBody{ReadCloser: r.Body, decided: time.Now(), again: func() error { return g.refusedNow(r) }}
}

// refusedNow is the refusal that r, let in before, is answered with now, or nil.
func (g *Guard) refusedNow(r *http.Request) error {
	now, refusal := g.resolveAgain(r)
	switch _, how := iam.From(now.Context()); {
	case how == iam.Unknown:
		return &endedLate{answer: func(w http.ResponseWriter) { UnavailableIdentity(w, iam.Reason(now.Context())) }}
	case how != iam.Resolved:
		return &endedLate{answer: func(w http.ResponseWriter) {
			httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeInvalidToken)
		}}
	case refusal != nil && refusal.Applies(r):
		return &endedLate{answer: refusal.Write}
	}
	return nil
}

// lateBody is a request's body that asks again, once, as it ends late. REFUSED, IT IS NEVER
// WHOLE: its last bytes stay out, since who reads as many as were declared and no more
// (io.ReadFull) drops an error that comes with them.
type lateBody struct {
	io.ReadCloser
	decided time.Time
	again   func() error
	refused error
}

func (b *lateBody) Read(p []byte) (int, error) {
	if b.refused != nil {
		return 0, b.refused
	}
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) && b.again != nil {
		if time.Since(b.decided) > lateAfter {
			b.refused = b.again()
		}
		b.again = nil
		if b.refused != nil {
			return 0, b.refused
		}
	}
	return n, err
}

// endedLate is what a late body ends in: whoever sent it isn't let in any more.
type endedLate struct{ answer func(http.ResponseWriter) }

func (*endedLate) Error() string {
	return "auth: the request isn't let in any more now that its body has come in"
}

// Answer implements [httpjson.Answering].
func (e *endedLate) Answer(w http.ResponseWriter) { e.answer(w) }
