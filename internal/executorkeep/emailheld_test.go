package executorkeep_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executorkeep"
)

const (
	noEmail   = executorkeep.EmailNone
	itsOwn    = executorkeep.EmailWritten
	manyMails = executorkeep.EmailOfMany
	ofASite   = executorkeep.EmailOfSite
	ofANewer  = executorkeep.EmailHeld("a word of a newer build")
)

// A TURN HOLDS WHAT IT EVER GOT: nothing takes a part of it away, a site's words least of all, and in
// whatever order it came the turn is shown to nobody who may not see one part of it.
//
// Mutation: let the last word win in [executorkeep.EmailHeld.With], and most rows go red.
func TestATurnHoldsEveryEmailItEverGot(t *testing.T) {
	t.Parallel()
	toms, anas := executorkeep.EmailOf(types.EmailConversation(uuid.New())), executorkeep.EmailOf(types.EmailConversation(uuid.New()))
	for name, c := range map[string]struct {
		held, more, want executorkeep.EmailHeld
	}{
		"nothing and nothing":           {noEmail, noEmail, noEmail},
		"nothing and a conversation":    {noEmail, toms, toms},
		"a conversation once more":      {toms, toms, toms},
		"a conversation and nothing":    {toms, noEmail, toms},
		"another conversation":          {toms, anas, manyMails},
		"one more beside many":          {manyMails, toms, manyMails},
		"many beside one":               {toms, manyMails, manyMails},
		"one that it wrote":             {noEmail, itsOwn, itsOwn},
		"two that it wrote":             {itsOwn, itsOwn, itsOwn},
		"one that it wrote beside one":  {toms, itsOwn, manyMails},
		"one beside one that it wrote":  {itsOwn, toms, manyMails},
		"a site's beside its own":       {itsOwn, ofASite, ofASite},
		"a site's beside one":           {toms, ofASite, ofASite},
		"one beside a site's":           {ofASite, toms, ofASite},
		"many beside a site's":          {ofASite, manyMails, ofASite},
		"a newer build's beside one":    {toms, ofANewer, ofANewer},
		"one beside a newer build's":    {ofANewer, toms, ofANewer},
		"a site's beside a newer one's": {ofANewer, ofASite, ofANewer},
		"what is too long for a word":   {toms, executorkeep.EmailHeld(strings.Repeat("a", 4096)), ofASite},
	} {
		if got := c.held.With(c.more); got != c.want {
			t.Errorf("%s: %q with %q is %q, want %q", name, c.held, c.more, got, c.want)
		}
	}
}

// WHAT A TURN WRITES TO SOMEBODY IS A WORD OF ITS OWN, but for an email's own conversation, which stays what the
// turn holds: beside what it read elsewhere it is one more.
//
// Mutation: answer [executorkeep.EmailWritten] for every conversation.
func TestWhatATurnWritesForAnEmailIsPartOfItsConversation(t *testing.T) {
	t.Parallel()
	conversation := types.EmailConversation(uuid.New())
	toms := executorkeep.EmailOf(conversation)
	for name, c := range map[string]struct {
		conversation  string
		before, holds executorkeep.EmailHeld
	}{
		"in chat":                             {"chat:C1", noEmail, itsOwn},
		"in chat, after it read one":          {"chat:C1", toms, manyMails},
		"in no conversation":                  {"", noEmail, itsOwn},
		"for an email":                        {conversation, toms, toms},
		"for an email, after it read another": {conversation, manyMails, manyMails},
	} {
		if got := c.before.With(executorkeep.EmailWrittenIn(c.conversation)); got != c.holds {
			t.Errorf("%s: a turn that held %q and wrote to somebody holds %q, want %q", name, c.before, got, c.holds)
		}
	}
}

// WHO SEES WHICH EMAIL DECIDES WHICH PAST TURN THEY SEE: all but a site's for a turn that sees every
// conversation, its own one for a turn of an email, none for any other, and always what it holds
// itself. A word that this build doesn't know is shown to no other turn.
//
// Mutation: drop a case of [executorkeep.EmailSight.Shows], and a row goes red.
func TestAPastTurnIsShownByTheEmailsItHolds(t *testing.T) {
	t.Parallel()
	conversation := types.EmailConversation(uuid.New())
	toms, anas := executorkeep.EmailOf(conversation), executorkeep.EmailOf(types.EmailConversation(uuid.New()))
	const self = "the reading turn"
	all := executorkeep.EmailSight{Scope: executorkeep.EmailsAll, Turn: self}
	thread := executorkeep.EmailSight{Scope: executorkeep.EmailsOfThread, Conversation: conversation, Turn: self}
	none := executorkeep.EmailSight{Scope: executorkeep.EmailsNone, Turn: self}
	newer := executorkeep.EmailSight{Scope: "a newer build's", Turn: self}
	for _, held := range []executorkeep.EmailHeld{noEmail, itsOwn, toms, anas, manyMails, ofASite, ofANewer, "email:no-thread"} {
		for name, c := range map[string]struct {
			sight executorkeep.EmailSight
			want  bool
		}{
			"no bound":           {executorkeep.EmailSight{}, true},
			"every conversation": {all, held != ofASite && held != ofANewer},
			"one conversation":   {thread, held == noEmail || held == toms},
			"none":               {none, held == noEmail},
			"a newer build's":    {newer, held == noEmail},
		} {
			if got := c.sight.Shows("another turn", held); got != c.want {
				t.Errorf("%s: a turn that holds %q is shown: %v, want %v", name, held, got, c.want)
			}
			if !c.sight.Shows(self, held) {
				t.Errorf("%s: the turn itself, which holds %q, is not shown what it has", name, held)
			}
		}
	}
	if nameless := (executorkeep.EmailSight{Scope: executorkeep.EmailsNone}); nameless.Shows("", toms) {
		t.Error("a turn of no name is taken for the reading turn, which names none")
	}
}

// ONE SPELLING: an email conversation's key is what [types.EmailConversation] makes, it fits its bound,
// and no other conversation holds an email by its name.
func TestAnEmailConversationIsKnownByItsKey(t *testing.T) {
	t.Parallel()
	key := types.EmailConversation(uuid.New())
	if held := executorkeep.EmailOf(key); string(held) != key || !held.Valid() || len(held) != executorkeep.EmailHeldMaxBytes {
		t.Errorf("the conversation %q holds %q (valid %v, %d bytes)", key, held, held.Valid(), len(held))
	}
	if held := executorkeep.EmailOf(types.EmailSource + ":no-thread"); held == noEmail {
		t.Error("an email's conversation of no thread holds nothing, which every turn would see")
	}
	if held := executorkeep.EmailOf(key + strings.Repeat("0", 4096)); held != ofASite {
		t.Errorf("a key longer than any thread's holds %q, want what no other turn is shown", held)
	}
	for _, other := range []string{"", "email", "slack:C1:1", "worklet:email:1"} {
		if held := executorkeep.EmailOf(other); held != noEmail {
			t.Errorf("the conversation %q holds the email %q", other, held)
		}
	}
}

// A BOUND IS A WHOLE ONE: a read is held to none that names no scope, a scope of another build, or one
// conversation without saying which.
func TestASightNamesWhatItIsAbout(t *testing.T) {
	t.Parallel()
	conversation := types.EmailConversation(uuid.New())
	for name, c := range map[string]struct {
		sight executorkeep.EmailSight
		want  bool
	}{
		"none at all":                    {executorkeep.EmailSight{}, false},
		"every conversation":             {executorkeep.EmailSight{Scope: executorkeep.EmailsAll}, true},
		"no conversation":                {executorkeep.EmailSight{Scope: executorkeep.EmailsNone, Turn: "t"}, true},
		"one conversation":               {executorkeep.EmailSight{Scope: executorkeep.EmailsOfThread, Conversation: conversation}, true},
		"one that is not said":           {executorkeep.EmailSight{Scope: executorkeep.EmailsOfThread}, false},
		"one that is no email's":         {executorkeep.EmailSight{Scope: executorkeep.EmailsOfThread, Conversation: "slack:C1"}, false},
		"every one, and one beside that": {executorkeep.EmailSight{Scope: executorkeep.EmailsAll, Conversation: conversation}, false},
		"a turn alone":                   {executorkeep.EmailSight{Turn: "t"}, false},
		"a scope of another build":       {executorkeep.EmailSight{Scope: "some"}, false},
	} {
		if got := c.sight.Valid(); got != c.want {
			t.Errorf("%s: %+v is a bound: %v, want %v", name, c.sight, got, c.want)
		}
	}
}
