package call

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

// SignIn is a person's sign-in at the vendor for the company ([module.SignIn]), as whoever
// keeps it answers for each request ([Options.SignIn]).
type SignIn struct {
	// ID is another with each sign-in, and stays the same as its token is renewed. So what
	// was fetched with the last one, or remembered of it, is told apart.
	ID string

	// Scopes are what the vendor allowed it, and Ends when all of it ends, the zero time
	// where the vendor said no such time.
	Scopes []string
	Ends   time.Time

	// Over is why nothing goes out with it any more, nil while it stands.
	Over *Over

	// Token is what a request goes out with. It fails with an [*Over] where the vendor
	// gives no other any more, and with anything else where it may the next time.
	Token func(ctx context.Context) (string, error)

	// Refused is told of a token that the vendor did not take, and Token answers with
	// another from then on. It is nil where there can be no other.
	Refused func(ctx context.Context, token string)
}

// Over is that a sign-in is no good any more, and somebody has to sign in again.
type Over struct {
	// Changed says that the setup names another app since, or another address, so what the
	// company was given is never sent there.
	Changed bool

	// Says is the vendor's own word for giving no other token, on one line. Without it the
	// sign-in changed, or came to its end ([SignIn.Ends]).
	Says string `untrusted:"fence"`
}

func (o *Over) Error() string {
	switch {
	case o.Changed:
		return "the setup changed since somebody signed in, so somebody has to sign in again"
	case o.Says != "":
		return "somebody has to sign in again"
	}
	return "the sign-in came to its end, so somebody has to sign in again"
}

// SignedIn is how the sign-in stands that fills a place: this connection's own, or that of
// the one it rests on. Nil is that nobody signed in, or that nobody does for that place.
func (c *Caller) SignedIn(ctx context.Context, place string) (*SignIn, error) {
	if name, ofBase := strings.CutPrefix(place, "base."); ofBase && c.base != nil {
		return c.base.SignedIn(ctx, "company."+name)
	}
	if c.signIn == nil || !c.signsIn(place) {
		return nil, nil
	}
	return c.signIn(ctx)
}

// signsIn reports whether a place of the connection's own is what a person signs in for.
func (c *Caller) signsIn(place string) bool {
	k := c.def.SignIn()
	return k != nil && place == "company."+k.Name
}

// signed is a token of a person's sign-in in a request.
type signed struct {
	text    string
	refused func(ctx context.Context, token string)
}

// signedIn is what the sign-in at a place gives a request, THE SAME FOR ALL OF IT: another may
// be there between two of its parts that name it. Nobody signed in is no value.
func (c *Caller) signedIn(ctx context.Context, p *prepared, place string) (string, bool, error) {
	if of, ok := p.tokens[c]; ok {
		return of.text, true, nil
	}
	in, err := c.SignedIn(ctx, place)
	if err != nil || in == nil {
		return "", false, err
	}
	var text string
	over := in.Over
	if over == nil {
		text, err = in.Token(ctx)
		over, _ = errors.AsType[*Over](err)
	}
	if over != nil || err != nil {
		// NOTHING WAS SENT, and whoever reads this learns whom to ask: a person where it is
		// over, and nobody where the vendor may give another the next time.
		no := &Error{Method: p.method, Outcome: module.Down, SignIn: true, Err: err}
		if p.to != nil {
			no.Address = shown(p.to, p.quiet)
		}
		if over != nil {
			no.Outcome, no.Says, no.Err = module.Refused, over.Says, over
		}
		return "", false, no
	}
	if p.tokens == nil {
		p.tokens = map[*Caller]signed{}
	}
	p.tokens[c] = signed{text: text, refused: in.Refused}
	p.secret(text)
	return text, true, nil
}
