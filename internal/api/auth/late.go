package auth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/iam"
)

// A REQUEST IS DECIDED AS ITS HEADERS COME IN, and acts on a body its sender may then hold
// back: for [httpjson.BodyReadTimeout], and an upload for as long as it goes on.
// Whoever is signed out in between would still have what they asked for done. So what
// comes about late is decided once more, ON AN ANSWER OF ITS OWN ([Guard.resolveAgain]):
// one that open connections share may be from before they were ([Guard.ResolveOpen]).
// A body that comes in late ends in the refusal, in place of its end, once the
// credential has ended: what acts on a whole body acts on nothing. A push, whose body
// git reads, asks as it lands ([StillLetIn]).

// lateAfter is how old the decision that let a request in may be once its body is
// whole. A SECOND: a body sent in one go is here by then, so only an upload, or one held
// back, costs another reading of the rows.
const lateAfter = time.Second

// decideLate is r, let in, with whatever of it comes about late decided once more.
//
// NOT ASK CREWLET'S, whose request is whole in this process and whose grant is good for
// one decision.
func (g *Guard) decideLate(r *http.Request) *http.Request {
	//nolint:contextcheck // r's own context, as when it was let in
	again := func() *endedLate { return g.refusedNow(r) }
	switch {
	case IsAssistBearer(g.Credential(r)):
	case GitAccess(r) != GitNone:
		return r.WithContext(context.WithValue(r.Context(), stillKey{}, again))
	case r.Body != nil && r.Body != http.NoBody:
		r.Body = &lateBody{ReadCloser: r.Body, decided: time.Now(), again: again}
	}
	return r
}

// stillKey is what a git client's request asks by ([StillLetIn]).
type stillKey struct{}

// StillLetIn says whether whoever sent the git request of ctx would be let in now: "" while
// they would, a sentence for them once they wouldn't, and an error where this node can't
// tell. Any other request's body asks that ([Guard.decideLate]).
func StillLetIn(ctx context.Context) (refusal string, err error) {
	again, asks := ctx.Value(stillKey{}).(func() *endedLate)
	if !asks {
		return "", nil
	}
	ended := again()
	if ended == nil {
		return "", nil
	}
	return ended.said, ended.unsure
}

// endedMeanwhile is what whoever pushes is told once their token has ended.
const endedMeanwhile = "the token that this was sent with has ended meanwhile; send it again with another"

// refusedNow is what r, let in before, is refused with now, or nil.
func (g *Guard) refusedNow(r *http.Request) *endedLate {
	now, refusal := g.resolveAgain(r)
	switch _, how := iam.From(now.Context()); {
	case how == iam.Unknown:
		why := iam.Reason(now.Context())
		return &endedLate{unsure: why, answer: func(w http.ResponseWriter) { UnavailableIdentity(w, why) }}
	case how != iam.Resolved:
		return &endedLate{said: endedMeanwhile, answer: func(w http.ResponseWriter) {
			httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeInvalidToken)
		}}
	case refusal != nil && refusal.Applies(r):
		return &endedLate{said: refusal.Detail, answer: refusal.Write}
	}
	return nil
}

// lateBody is a request's body that asks again, once, as it ends late. REFUSED, IT IS NEVER
// WHOLE: its last bytes stay out, since who reads as many as were declared and no more
// (io.ReadFull) drops an error that comes with them.
type lateBody struct {
	io.ReadCloser
	decided time.Time
	again   func() *endedLate
	refused *endedLate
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

// endedLate is what a late body ends in: whoever sent it isn't let in any more, said is why,
// or nobody can tell, unsure is why not.
type endedLate struct {
	said   string
	unsure error
	answer func(http.ResponseWriter)
}

func (*endedLate) Error() string {
	return "auth: the request isn't let in any more now that its body has come in"
}

// Answer implements [httpjson.Answering].
func (e *endedLate) Answer(w http.ResponseWriter) { e.answer(w) }
