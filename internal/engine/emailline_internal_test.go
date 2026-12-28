package engine

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/providers/llm"
)

// heldModel keeps each question until the case lets one go on, the one that has waited longest
// first, and notes whose each was, by the `from:` that the case wrote into the email. Then it
// has nothing against the email.
type heldModel struct {
	on chan error // what a question ends with

	mu    sync.Mutex
	asked []string
}

func keepsWaiting() *heldModel { return &heldModel{on: make(chan error)} }

func (*heldModel) Model() string { return "held" }

func (m *heldModel) Complete(ctx context.Context, req llm.Request) (*llm.Completion, error) {
	_, whose, _ := strings.Cut(req.Messages[1].Content, "from:")
	m.mu.Lock()
	m.asked = append(m.asked, strings.Fields(whose)[0])
	m.mu.Unlock()
	select {
	case err := <-m.on:
		if err != nil {
			return nil, err
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	word := "fine"
	if strings.Contains(req.Messages[0].Content, "before it leaves") {
		word = "send"
	}
	return (&promptModel{word: word}).Complete(ctx, req)
}

// had is whose questions have reached the model, once all there is to do now is done.
func (m *heldModel) had() string {
	synctest.Wait()
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.Join(m.asked, " ")
}

// goesOn lets one of the questions go on, to end with err.
func (m *heldModel) goesOn(err error) {
	synctest.Wait()
	m.on <- err
	synctest.Wait()
}

// checking is the checks that a case has under way.
type checking struct {
	*checkRig
	ends sync.WaitGroup
}

// in begins the check of an email that somebody of that kind wrote, and out that of one that an
// agent did. Whoever began first stands first in the line.
func (c *checking) in(t *testing.T, whose string, who email.Who, isNew bool) {
	m := letter(who, isNew)
	m.Copy += "\nfrom:" + whose
	c.ends.Go(func() {
		if word, _, err := c.In(t.Context(), m); word != email.WordFine {
			t.Errorf("the email from %s comes to %q (%v)", whose, word, err)
		}
	})
	synctest.Wait()
}

func (c *checking) out(t *testing.T, whose string) {
	l := ofAgent()
	l.Body.Text += "\nfrom:" + whose
	c.ends.Go(func() {
		if look, err := c.Out(t.Context(), l); err != nil {
			t.Errorf("the email of %s comes to %q (%v)", whose, look.Word, err)
		}
	})
	synctest.Wait()
}

// NEW WRITERS NEVER TAKE THE LAST SLOT OF A MODEL, NOR THE LAST OF THE CHECKS' TOKENS, however many
// of them write: with two slots one is free for whoever else comes, and past half of the budget
// only their questions are refused. A model with one slot is for everybody.
//
// Mutation: treat a writer nobody has answered as any other, or a model with one slot as one that
// is never free for him.
func TestNewWritersNeverTakeTheLastSlotOrToken(t *testing.T) {
	t.Parallel()
	slots := func(n int) string {
		return strings.Replace(emailDoc, "big: {model: sonnet}", fmt.Sprintf("big: {model: sonnet, max_concurrent: %d}", n), 1)
	}
	synctest.Test(t, func(t *testing.T) {
		big := keepsWaiting()
		c := checking{checkRig: newCheckRig(t, slots(2), map[string]llm.Provider{"big": big, "other": plays()})}
		c.in(t, "new-1", email.WhoOutsider, true)
		c.in(t, "new-2", email.WhoOutsider, true)
		if got := big.had(); got != "new-1" {
			t.Errorf("with two slots and two new writers the model was asked for %q, want the first alone", got)
		}
		c.in(t, "known", email.WhoOutsider, false)
		if got := big.had(); got != "new-1 known" {
			t.Errorf("a writer answered before finds no slot beside new ones: the model was asked for %q", got)
		}
		big.goesOn(nil)
		if got := big.had(); got != "new-1 known" {
			t.Errorf("with one slot free and one taken a new writer has the free one: %q", got)
		}
		big.goesOn(nil)
		if got := big.had(); got != "new-1 known new-2" {
			t.Errorf("with both slots free the new writer who waits is asked for: %q", got)
		}
		big.goesOn(nil)
		c.ends.Wait()

		c.runs(t, slots(1), map[string]llm.Provider{"big": big, "other": plays()})
		c.in(t, "new-3", email.WhoOutsider, true)
		if got := big.had(); !strings.HasSuffix(got, "new-3") {
			t.Errorf("a model with one slot is never asked for a new writer: %q", got)
		}
		big.goesOn(nil)
		c.ends.Wait()
	})

	big := plays(submits("fine"), submits("fine"), submits("send"))
	r := newCheckRig(t, cappedEmailDoc("{day: 1000000}", "{day: 100000}"), map[string]llm.Provider{"big": big, "other": plays()})
	r.spends(t, coord.EmailChecksScope, 50000)
	r.spends(t, coord.EmailChecksNewScope, 50000)
	if _, _, err := r.In(t.Context(), letter(email.WhoOutsider, true)); noWord(t, "a new writer past half", err, noWordSpent) != nil && len(big.Seen()) != 0 {
		t.Error("the model was asked for a new writer who had nothing left to spend")
	}
	for _, who := range []email.Who{email.WhoOutsider, email.WhoPerson} {
		if _, _, err := r.In(t.Context(), letter(who, false)); err != nil {
			t.Errorf("what new writers spent holds back a %s nobody is new to: %v", who, err)
		}
	}
	if _, err := r.Out(t.Context(), ofAgent()); err != nil {
		t.Errorf("what new writers spent holds back an answer: %v", err)
	}
}

// WHO IS ASKING COUNTS BEFORE WHEN THEY CAME: what wants to leave and what the company's own
// people write go first, then whoever was answered before and the company's systems, then new
// writers, and among each whoever came first.
//
// Mutation: serve the line in the order they came, or a system as a stranger.
func TestTheLineServesTheCompanysOwnFirst(t *testing.T) {
	t.Parallel()
	doc := strings.Replace(emailDoc, "big: {model: sonnet}", "big: {model: sonnet, max_concurrent: 1}", 1)
	synctest.Test(t, func(t *testing.T) {
		big := keepsWaiting()
		c := checking{checkRig: newCheckRig(t, doc, map[string]llm.Provider{"big": big, "other": plays()})}
		c.in(t, "first", email.WhoOutsider, true)
		c.in(t, "new", email.WhoOutsider, true)
		c.in(t, "known", email.WhoOutsider, false)
		c.in(t, "system", email.WhoSystem, true)
		c.in(t, "colleague", email.WhoPerson, true)
		c.out(t, "answer")
		c.in(t, "colleague-2", email.WhoPerson, false)
		for range 7 {
			big.goesOn(nil)
		}
		c.ends.Wait()
		if got, want := big.had(), "first colleague answer colleague-2 known system new"; got != want {
			t.Errorf("the model was asked for %q, want %q", got, want)
		}
	})
}

// A FLEET'S CHECKS GO WHERE A SLOT IS FREE, whichever member the fleet would ask first, and one
// that goes on to the next member after a failure leaves its slot for whoever comes next.
//
// Mutation: wait for the first member while the second has room, or keep the slot of a member that
// failed.
func TestAFleetsCheckGoesWhereASlotIsFree(t *testing.T) {
	t.Parallel()
	doc := strings.NewReplacer("{model: sonnet}", "{model: sonnet, max_concurrent: 1}", "{model: opus}", "{model: opus, max_concurrent: 1}",
		"members: [big, b, c]", "members: [big, b]").Replace(fleetEmailDoc)
	synctest.Test(t, func(t *testing.T) {
		big, b := keepsWaiting(), keepsWaiting()
		c := checking{checkRig: newCheckRig(t, doc, map[string]llm.Provider{"big": big, "b": b, "other": plays()})}
		c.in(t, "one", email.WhoPerson, false)
		c.in(t, "two", email.WhoPerson, false)
		c.in(t, "three", email.WhoPerson, false)
		if first, second := big.had(), b.had(); first != "one" || second != "two" {
			t.Fatalf("the members were asked for %q and %q, want one question each and the third in line", first, second)
		}
		big.goesOn(&llm.Error{Kind: llm.KindServer, Err: errUnsaid}) // "one" goes on to b, and waits there
		if first, second := big.had(), b.had(); first != "one three" || second != "two" {
			t.Errorf("behind a member that failed the members were asked for %q and %q", first, second)
		}
		b.goesOn(nil)
		if second := b.had(); second != "two one" {
			t.Errorf("the check whose first member failed is not asked at the second: %q", second)
		}
		big.goesOn(nil)
		b.goesOn(nil)
		c.ends.Wait()
		if taken := c.e.email.checks.line.taken; len(taken) != 0 {
			t.Errorf("with nothing left to check the slots taken are %v", taken)
		}
	})
}

// NO SLOT IS LOST OR GIVEN TWICE, however many come at once, give up in line, or give up in the
// moment they have one; and a new writer is never the one that fills the entries of a check.
//
// Mutation: forget the slot of one that gave up as it got it, or count a slot given back twice.
func TestNoSlotOfAModelIsLostOrGivenTwice(t *testing.T) {
	t.Parallel()
	among := []checkSlots{{"a", 2}, {"b", 1}}
	for seed := range uint64(20) {
		synctest.Test(t, func(t *testing.T) {
			var line checkLine
			var all sync.WaitGroup
			for i := range 200 {
				r := rand.New(rand.NewPCG(seed, uint64(i)))
				rank, comes := checkRank(r.IntN(3)), time.Duration(r.IntN(400))*time.Millisecond
				patience, lasts := time.Duration(1+r.IntN(60))*time.Millisecond, time.Duration(1+r.IntN(20))*time.Millisecond
				all.Go(func() {
					time.Sleep(comes)
					ctx, cancel := context.WithTimeout(t.Context(), patience)
					defer cancel()
					place, err := line.enter(ctx, rank, among)
					if err != nil {
						return
					}
					line.mu.Lock()
					if line.taken["a"] > 2 || line.taken["b"] > 1 || !slices.Contains([]string{"a", "b"}, place.entry) {
						t.Errorf("the slots taken are %v as one is given at %q", line.taken, place.entry)
					}
					line.mu.Unlock()
					time.Sleep(lasts)
					if place.at(ctx, "b") == nil {
						time.Sleep(lasts)
					}
					place.leave()
					place.leave()
				})
			}
			all.Wait()
			if len(line.taken) != 0 || len(line.waiting) != 0 {
				t.Errorf("with everybody gone %v is taken and %d wait", line.taken, len(line.waiting))
			}
		})
	}
}
