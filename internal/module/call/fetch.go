package call

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/module"
)

const (
	// spare is how long before its end a credential is fetched again for a
	// request: what that and its tries take at most. One that lives a few
	// minutes is used for three quarters of them instead.
	spare = 2 * time.Minute

	// unsaid is how long one is held whose answer did not say its end.
	unsaid = time.Minute

	// refusedFor is how long a vendor's no to a fetch answers whoever asks
	// for the same: ten calls at once with a dead key are one request, and a
	// key replaced meanwhile is another fetch.
	refusedFor = 10 * time.Second

	// refusedMost is what that doubles up to while the vendor goes on saying
	// no. A running box asks every few seconds, and a vendor that counts bad
	// sign-ins shuts out the good ones with them. One lifted at the vendor is
	// seen within a minute.
	refusedMost = time.Minute
)

var (
	// errNothing is a yes that holds no credential.
	errNothing = errors.New("the answer has nothing at")

	// errUnjudged is a clear no of which nobody could say whether it counts yet
	// ([Options.NotYet]).
	errUnjudged = errors.New("the vendor said no, and whether the agent is set up there yet could not be read")
)

// Credential is one the vendor issued.
type Credential struct {
	// Text is all of it ([module.Issued.Read]).
	Text string

	// From is when it was fetched, and Ends when it ends.
	From, Ends time.Time
}

// Needs is how much of a credential's life has to be left for some use of it, where
// it lives for whole.
type Needs func(whole time.Duration) (left time.Duration)

// aRequest is what one request needs.
func aRequest(whole time.Duration) time.Duration { return min(spare, whole/4) }

func (c Credential) serves(now time.Time, needs Needs) bool {
	return c.Ends.Sub(now) > needs(c.Ends.Sub(c.From))
}

// fetchKey is what a fetched credential is held under: whose it is, and a
// digest of all its request was filled with.
type fetchKey struct {
	agent, place string
	from         [sha256.Size]byte
}

// fetch is one credential in a request, for the vendor's no to name.
type fetch struct {
	key  fetchKey
	text string
}

// fetches are the credentials this caller holds, in memory alone.
//
// Not [issued.Cache], which drops whatever it holds on a no and fails a fetch
// that is under way: here a no names the credential it was for, so a late one
// for the last credential leaves the next alone.
type fetches struct {
	mu    sync.Mutex
	held  map[fetchKey]holding
	turns map[fetchKey]*turn
}

// holding is a credential, and why the last fetch brought no other. One that failed
// may have taken nothing away.
type holding struct {
	credential Credential

	// refused is that a vendor did not take the credential, which so serves nobody.
	refused bool

	// no answers whoever asks until again, which is waited after it came. One that says
	// nothing of the next ask answers who keeps asking alone.
	no     error
	again  time.Time
	waited time.Duration
}

// answers reports whether h's no is what whoever needs the credential now is told. A
// vendor that failed may be there for the next request, and a running box that asks
// every few seconds leaves it the time to come back.
func (h holding) answers(now time.Time, keepsAsking bool) bool {
	return h.again.After(now) && (keepsAsking || said(h.no))
}

// said reports whether a fetch failed on the vendor's own word, which whoever asks next
// would hear again.
func said(err error) bool {
	no, ok := errors.AsType[*Error](err)
	return ok && no.Outcome != module.Down && no.Outcome != module.Busy || errors.Is(err, errNothing)
}

// turn lets one caller at a time fetch a credential, so that those who miss it
// together make one request. Some vendors end the last one as they give a new
// one, and two at once would then take each other's away.
type turn struct {
	free chan struct{}
	in   int
}

// use is what a credential is needed for: how long, and whether whoever needs it asks
// again every few seconds.
type use struct {
	needs       Needs
	keepsAsking bool
}

// get is what whoever needs key now is answered with: the credential held, where
// it serves, or why the last fetch brought none. False says to fetch.
func (f *fetches) get(key fetchKey, now time.Time, by use) (Credential, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, h := range f.held {
		// A no is remembered longer than it answers, for the next one's wait.
		if !h.credential.Ends.After(now) && !h.again.Add(refusedMost).After(now) {
			delete(f.held, k)
		}
	}
	switch h, ok := f.held[key]; {
	case ok && !h.refused && h.credential.serves(now, by.needs):
		return h.credential, true, nil
	case ok && h.answers(now, by.keepsAsking):
		return Credential{}, true, h.no
	}
	return Credential{}, false, nil
}

// change makes what to answers of what is held for key.
func (f *fetches) change(key fetchKey, to func(holding) holding) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held == nil {
		f.held = map[fetchKey]holding{}
	}
	f.held[key] = to(f.held[key])
}

// put holds c for key, in place of all there was.
func (f *fetches) put(key fetchKey, c Credential) {
	f.change(key, func(holding) holding { return holding{credential: c} })
}

// refuse holds no for key, the fetch at now having brought it.
func (f *fetches) refuse(key fetchKey, no error, now time.Time) {
	f.change(key, func(h holding) holding {
		if TakesAway(no) {
			h.credential = Credential{}
		}
		h.waited = min(max(2*h.waited, refusedFor), refusedMost)
		h.no, h.again = no, now.Add(h.waited)
		return h
	})
}

// drop ends the credential of a request a vendor refused, where it is still held.
func (f *fetches) drop(refused fetch) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if h, ok := f.held[refused.key]; ok && h.credential.Text == refused.text {
		h.refused = true
		f.held[refused.key] = h
	}
}

// notTaken is the credential for key that its vendor refused, "" for none.
func (f *fetches) notTaken(key fetchKey) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if h := f.held[key]; h.refused {
		return h.credential.Text
	}
	return ""
}

// take waits for key's turn, as long as ctx lasts. done ends it.
func (f *fetches) take(ctx context.Context, key fetchKey) (done func(), err error) {
	f.mu.Lock()
	if f.turns == nil {
		f.turns = map[fetchKey]*turn{}
	}
	t := f.turns[key]
	if t == nil {
		t = &turn{free: make(chan struct{}, 1)}
		f.turns[key] = t
	}
	t.in++
	f.mu.Unlock()
	leave := func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if t.in--; t.in == 0 {
			delete(f.turns, key)
		}
	}
	select {
	case t.free <- struct{}{}:
		return func() { <-t.free; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

// Issue is the credential fetched for agent under the name it is kept by, for a use of
// it beyond this caller's requests: a box holds one for longer than a request takes.
//
// IT IS THE ONE THOSE REQUESTS GO OUT WITH. Where that has less of its life left than
// needs asks, another is fetched and serves everybody from then on, since some vendors
// end the last credential as they give the next. What the vendor gives is answered,
// however soon it ends. A failure is for [TakesAway], [Early] and [Passes] to judge.
func (c *Caller) Issue(ctx context.Context, agent, name string, needs Needs) (Credential, error) {
	i, place, _ := c.def.Issued("agent." + name)
	if i == nil {
		return Credential{}, fmt.Errorf("%s: {%s} is no credential that is fetched", c.connection, place)
	}
	held, _, err := c.fetch(ctx, For{Agent: agent}, place, i, use{needs: needs, keepsAsking: true})
	if err != nil {
		return Credential{}, fmt.Errorf("%s: %w", c.connection, err)
	}
	return held, nil
}

// early is a vendor's clear no that says nothing yet of the agent it was said to
// ([Options.NotYet]).
type early struct{ error }

func (e *early) Error() string { return e.error.Error() + " (the agent may not be set up there yet)" }
func (e *early) Unwrap() error { return e.error }

// Early reports whether a fetch that failed with err met a no that waiting clears: the
// vendor's words for an agent who is not set up there yet are those for one who was taken
// out. What it issued before is as good as it was.
func Early(err error) bool {
	_, ok := errors.AsType[*early](err)
	return ok
}

// TakesAway reports whether a fetch that failed with err met the vendor's clear no, at
// whichever request of it: who asks is refused, may not ask, or asks for what is no
// longer there, by the definition's own words for an answer. What the vendor issued
// before is then good no more. ALL ELSE SAYS NOTHING OF THAT.
func TakesAway(err error) bool {
	no, ok := errors.AsType[*Error](err)
	return ok && no.clear() && !Early(err)
}

// Passes reports whether a fetch that failed with err may bring a credential later with
// nobody acting: the vendor failed, asked to wait or answered with none, or its no is
// not one yet.
func Passes(err error) bool {
	if errors.Is(err, errNothing) || errors.Is(err, errUnjudged) || Early(err) {
		return true
	}
	no, ok := errors.AsType[*Error](err)
	return ok && (no.Outcome == module.Down || no.Outcome == module.Busy)
}

// fetch is the credential i brings for a place: the one held, where it serves by, or
// another.
func (c *Caller) fetch(ctx context.Context, to For, place string, i *module.Issued, by use) (Credential, fetchKey, error) {
	key, err := c.basis(ctx, to, place, &i.Request)
	if err != nil {
		return Credential{}, key, err
	}
	if held, ok, no := c.fetches.get(key, c.now(), by); ok {
		return held, key, no
	}
	done, err := c.fetches.take(ctx, key)
	if err != nil {
		return Credential{}, key, fmt.Errorf("fetching {%s}: %w", place, err)
	}
	defer done()
	if held, ok, no := c.fetches.get(key, c.now(), by); ok {
		return held, key, no
	}
	var got Credential
	if i.Spends() {
		got, key, err = c.renewed(ctx, to, place, i, key, by)
	} else {
		got, err = c.ask(ctx, to, i)
	}
	if err == nil {
		c.fetches.put(key, got)
		return got, key, nil
	}
	_, asked := errors.AsType[*Error](err)
	err = fmt.Errorf("fetching {%s}: %w", place, c.judged(ctx, to.Agent, err))
	// A value that is missing here may be there for the next who asks, and an asker who
	// gave up has not heard the vendor out.
	if (asked || errors.Is(err, errNothing)) && !errors.Is(ctx.Err(), context.Canceled) {
		c.fetches.refuse(key, err, c.now())
	}
	return Credential{}, key, err
}

// judged is err, why a fetch for agent failed, with a clear no told apart from one that
// says nothing yet. The *[Error] in it may be another's to read as well, so it is left as
// it is.
func (c *Caller) judged(ctx context.Context, agent string, err error) error {
	if c.notYet == nil || agent == "" || !TakesAway(err) {
		return err
	}
	switch yet, unread := c.notYet(ctx, agent); {
	case unread != nil:
		return fmt.Errorf("%w: %w", errUnjudged, unread)
	case yet:
		return &early{err}
	}
	return err
}

// ask makes i's request.
func (c *Caller) ask(ctx context.Context, to For, i *module.Issued) (Credential, error) {
	answer, err := c.asked(ctx, to, i)
	if err != nil {
		return Credential{}, err
	}
	return c.issuedIn(i, answer)
}

// asked is what i's request is answered.
func (c *Caller) asked(ctx context.Context, to For, i *module.Issued) (*Answer, error) {
	answer, err := c.Send(ctx, &i.Request, to)
	if err != nil {
		if no, ok := errors.AsType[*Error](err); ok && no.Unsure {
			// Whatever became of this one, the request that needed it never
			// went out. One that is remembered was settled so before anybody read it.
			no.Unsure = false
		}
		return nil, err
	}
	return answer, nil
}

// issuedIn is the credential in the answer to i's request.
func (c *Caller) issuedIn(i *module.Issued, answer *Answer) (Credential, error) {
	now := c.now()
	text, lacks := i.Read(answer.Doc)
	if text == "" {
		return Credential{}, fmt.Errorf("%w %s", errNothing, lacks)
	}
	lasts := i.Lasts
	if said, ok := i.Expires.First(answer.Doc); ok && !i.Expires.IsZero() {
		if ends, ok := module.Ends(said, now); ok {
			lasts = ends.Sub(now)
		}
	}
	if lasts <= 0 {
		lasts = unsaid
	}
	return Credential{Text: text, From: now, Ends: now.Add(lasts)}, nil
}

// basis is the key for what r fetches with the values as they stand.
func (c *Caller) basis(ctx context.Context, to For, place string, r *module.Request) (fetchKey, error) {
	from, err := c.digest(ctx, c.filledWith(r.Places(), r.As), c.values(ctx, nil, to), func(string) error { return nil })
	return fetchKey{agent: to.Agent, place: place, from: from}, err
}

// digest tells apart what fills places, and asks absent of one that nothing fills.
//
// NOTHING IS FETCHED FOR IT: a credential the vendor issues is told apart by what it is
// asked for with, and a person's sign-in by which one it is. So one that is renewed leaves
// alone what was fetched with the last.
func (c *Caller) digest(ctx context.Context, places []string, values module.Values, absent func(place string) error) ([sha256.Size]byte, error) {
	h := sha256.New()
	err := c.tell(ctx, h, places, values, absent)
	return [sha256.Size]byte(h.Sum(nil)), err
}

// tell writes to h what [Caller.digest] is of.
func (c *Caller) tell(ctx context.Context, h hash.Hash, places []string, values module.Values, absent func(place string) error) error {
	seen := map[string]bool{}
	var base []string
	var add func(places []string) error
	add = func(places []string) error {
		for _, named := range places {
			if name, ofBase := strings.CutPrefix(named, "base."); ofBase {
				base = append(base, "company."+name)
				continue
			}
			i, place, _ := c.def.Issued(named)
			if seen[place] {
				continue
			}
			seen[place] = true
			if i != nil {
				if err := add(c.filledWith(i.Request.Places(), i.Request.As)); err != nil {
					return err
				}
				continue
			}
			v, ok, err := c.standsFor(ctx, place, values)
			if err == nil && !ok {
				err = absent(place)
			}
			if err != nil {
				return err
			}
			fmt.Fprintf(h, "%q %t %q\n", place, ok, fmt.Sprint(v))
		}
		return nil
	}
	if err := add(places); err != nil || len(base) == 0 {
		return err
	}
	// What the base fetches is told apart by what it is asked for with, as its own is.
	fmt.Fprintln(h, "base")
	here := func(place string) string { return "base." + strings.TrimPrefix(place, "company.") }
	return c.base.tell(ctx, h, base, func(place string) (any, bool, error) { return values(here(place)) },
		func(place string) error { return absent(here(place)) })
}

// standsFor is what tells apart what fills a place: the value, or which sign-in it is.
func (c *Caller) standsFor(ctx context.Context, place string, values module.Values) (any, bool, error) {
	if !c.signsIn(place) {
		return values(place)
	}
	in, err := c.SignedIn(ctx, place)
	if err != nil || in == nil {
		return nil, false, err
	}
	return in.ID, true, nil
}

// filledWith is every place that something with places of its own, which goes
// out as as, is filled with.
func (c *Caller) filledWith(places []string, as string) []string {
	if a := c.auths[as]; a != nil {
		places = slices.Concat(places, a.Places())
	}
	slices.Sort(places)
	return slices.Compact(places)
}
