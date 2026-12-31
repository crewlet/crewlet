package auth

import (
	"context"
	"errors"
	"fmt"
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
// git reads, asks as it lands ([StillLetIn]), and so does what waited for somebody else,
// such as a vendor that a credential is tried at, right before it writes ([StillIn]).

// lateAfter is how old the decision that let a request in may be once its body is
// whole. A SECOND: a body sent in one go is here by then, so only an upload, or one held
// back, costs another reading of the rows.
const lateAfter = time.Second

// decideLate is r, let in, with whatever of it comes about late decided once more.
//
// ASK CREWLET'S BODY IS WHOLE in this process, and its grant is good for one decision: what
// is asked again is whether whom it asks for is still signed in.
func (g *Guard) decideLate(r *http.Request) *http.Request {
	//nolint:contextcheck // r carries ctx
	again := func(ctx context.Context) *Ended { return g.refusedNow(r.WithContext(ctx)) }
	if IsAssistBearer(g.Credential(r)) {
		//nolint:contextcheck // as above
		again = func(ctx context.Context) *Ended { return g.asksForNobody(r.WithContext(ctx)) }
	} else if GitAccess(r) == GitNone && r.Body != nil && r.Body != http.NoBody {
		//nolint:contextcheck // r's own context, as when it was let in
		r.Body = &lateBody{ReadCloser: r.Body, decided: time.Now(), again: func() *Ended { return again(r.Context()) }}
	}
	return r.WithContext(context.WithValue(r.Context(), stillKey{}, again))
}

// stillKey is what a request that was let in is asked about again by.
type stillKey struct{}

// StillLetIn is what whoever sent the request of ctx would be refused with now, nil while they
// would be let in, and for a request that this guard never decided. ASKED IN THE TIME OF ctx,
// not of the request: a change that goes on once its sender has stopped waiting is theirs all
// the same. FOR WHAT ANSWERS THEM IN WORDS OF ITS OWN, as a push does; a handler asks [StillIn].
func StillLetIn(ctx context.Context) *Ended {
	again, asks := ctx.Value(stillKey{}).(func(context.Context) *Ended)
	if !asks {
		return nil
	}
	return again(ctx)
}

// StillIn says whether whoever sent r would be let in now, and answers them where they
// wouldn't. FOR A HANDLER THAT WAITED FOR SOMEBODY ELSE before it writes, a vendor or other
// nodes: whoever is signed out meanwhile would still leave behind what they asked for.
func StillIn(w http.ResponseWriter, r *http.Request) bool {
	ended := StillLetIn(r.Context())
	if ended != nil {
		ended.Answer(w)
	}
	return ended == nil
}

// endedMeanwhile is what whoever isn't let in any more is refused with.
var endedMeanwhile = &Refusal{Status: http.StatusUnauthorized, Code: httpjson.CodeInvalidToken,
	Detail: "the sign-in or token that this was sent with has ended meanwhile; send it again with another"}

// refusedNow is what r, let in before, is refused with now, or nil.
func (g *Guard) refusedNow(r *http.Request) *Ended {
	now, refusal := g.resolveAgain(r)
	switch _, how := iam.From(now.Context()); {
	case how == iam.Unknown:
		return &Ended{Unsure: iam.Reason(now.Context())}
	case how != iam.Resolved:
		return &Ended{Refusal: endedMeanwhile}
	case refusal != nil && refusal.Applies(r):
		return &Ended{Refusal: refusal}
	}
	return nil
}

// asksForNobody is what r of Ask Crewlet's is refused with now, or nil while whom it asks for
// is signed in: by their session alone, since its grant was used up as it was let in.
func (g *Guard) asksForNobody(r *http.Request) *Ended {
	claims, _ := AssistOf(r.Context())
	p, how := g.delegations.lineages.PrincipalFor(r.Context(), claims.Credential, needOf(r.Method))
	switch {
	case how == iam.Unknown:
		return &Ended{Unsure: errIdentityUnavailable}
	case how != iam.Resolved, p.ID != claims.Principal, assistable(p) != "":
		return &Ended{Refusal: endedMeanwhile}
	}
	return nil
}

// lateBody is a request's body that asks again, once, as it ends late. REFUSED, IT IS NEVER
// WHOLE: its last bytes stay out, since who reads as many as were declared and no more
// (io.ReadFull) drops an error that comes with them.
type lateBody struct {
	io.ReadCloser
	decided time.Time
	again   func() *Ended
	refused *Ended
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

// Ended is what a request comes to that is decided once more. Refusal is what whoever sent it is
// told where they aren't let in any more. It is nil where nobody can tell, and Unsure is why not.
type Ended struct {
	Refusal *Refusal
	Unsure  error
}

func (e *Ended) Error() string {
	if e.Refusal == nil {
		return fmt.Sprintf("auth: whether whoever sent the request is still let in can't be read now: %v", e.Unsure)
	}
	return "auth: whoever sent the request isn't let in any more: " + e.Refusal.Detail
}

// Unwrap is why nobody can tell.
func (e *Ended) Unwrap() error { return e.Unsure }

// Answer implements [httpjson.Answering].
func (e *Ended) Answer(w http.ResponseWriter) {
	if e.Refusal == nil {
		UnavailableIdentity(w, e.Unsure)
		return
	}
	e.Refusal.Write(w)
}
