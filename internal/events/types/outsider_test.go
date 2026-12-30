package types_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
)

// AN OUTSIDER IS NAMED BY THE THREAD THEY WROTE IN AND BY NOTHING OF THEIR OWN. What
// a turn hands on is copied onto records and rows that deleting their email never
// reaches, so a carrier holds the thread's id alone, spelled as the conversation the
// thread is, and a thread read back is the one it was made of.
//
// Mutation: spell the conversation with another separator, and the two spellings of
// one thread differ; read any login as a thread, and an address names one.
func TestAnOutsiderIsNamedByTheirThreadAlone(t *testing.T) {
	t.Parallel()
	thread := uuid.MustParse("7d9f2c1e-0b34-4a55-9c11-6f3b2ad01e77")
	carrier := types.OutsiderOf(thread)
	encoded, err := json.Marshal(carrier)
	if want := `{"kind":"outsider","login":"email:7d9f2c1e-0b34-4a55-9c11-6f3b2ad01e77"}`; err != nil ||
		string(encoded) != want {
		t.Errorf("an outsider's carrier is %s (%v), want %s", encoded, err, want)
	}
	if got, ok := carrier.Outsider(); !ok || got != thread {
		t.Errorf("the carrier names thread %s (%v), want %s", got, ok, thread)
	}
	if key := notify.Namespaced(types.EmailSource, thread.String()); key != types.EmailConversation(thread) {
		t.Errorf("the thread's conversation is %q, and a notice of it is filed under %q", types.EmailConversation(thread),
			key)
	}
	for name, w := range map[string]*types.WorkingFor{
		"nobody":                    nil,
		"an address":                {Kind: types.WorkingForOutsider, Login: "email:bob@example.com"},
		"a thread without its kind": {Login: types.EmailConversation(thread)},
		"a credential of the name":  {Kind: types.WorkingForCredential, Login: types.EmailConversation(thread)},
	} {
		if got, ok := w.Outsider(); ok || got != uuid.Nil || w.IsOutsiders() {
			t.Errorf("%s names the outsider of thread %s", name, got)
		}
	}
	// THEY HOLD NO GRANT, so a carrier that pins some is no build's.
	pinned := types.OutsiderOf(thread)
	pinned.Grants = &[]iam.Grant{iam.GrantWorklet}
	if err := pinned.PinFault(); !errors.Is(err, types.ErrPinInvalid) {
		t.Errorf("an outsider's carrier that pins grants is read as %v, want it refused", err)
	}
}

// AN EMAIL'S CONVERSATION IS KNOWN BY ITS SOURCE, whoever wrote in it, and nothing else
// is taken for one.
//
// Mutation: look for the source anywhere in the key, and a room named after it is one.
func TestAnEmailsConversationIsKnownByItsSource(t *testing.T) {
	t.Parallel()
	for key, want := range map[string]bool{
		types.EmailConversation(uuid.New()): true,
		"email:7k2f":                        true,
		"email":                             false,
		"chatlet:email:1":                   false,
		"schedule/role/email%3A1/digest":    false,
		"":                                  false,
	} {
		if got := types.InEmail(key); got != want {
			t.Errorf("%q is an email's conversation: %v, want %v", key, got, want)
		}
	}
}

// A CONVERSATION NAMES ITS THREAD IN ONE SPELLING, so no two keys stand for one thread, and
// a key that only looks like one names none.
//
// Mutation: parse what stands behind the colon and ask no more of it.
func TestAConversationNamesItsThreadInOneSpelling(t *testing.T) {
	t.Parallel()
	thread := uuid.New()
	if got, ok := types.EmailThread(types.EmailConversation(thread)); !ok || got != thread {
		t.Errorf("the conversation of %s names %s (%v)", thread, got, ok)
	}
	for _, key := range []string{"", "email", "email:", "email:7k2f", thread.String(), "chatlet:" + thread.String(),
		"email:" + strings.ToUpper(thread.String()), "email:{" + thread.String() + "}", "email:" + uuid.Nil.String()} {
		if got, ok := types.EmailThread(key); ok || got != uuid.Nil {
			t.Errorf("%q names the thread %s", key, got)
		}
	}
}

// WORK AN EMAIL STARTED ASKS NOBODY, WHOEVER WROTE IT, and neither does any work for an
// outsider, in whatever conversation; every other turn may ask.
//
// Mutation: read the conversation alone, or whom the work is for alone.
func TestWorkAnEmailStartedAsksNobody(t *testing.T) {
	t.Parallel()
	thread := uuid.New()
	ada := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}
	for name, tc := range map[string]struct {
		conversation string
		w            *types.WorkingFor
		want         bool
	}{
		"an outsider's email":                 {types.EmailConversation(thread), types.OutsiderOf(thread), true},
		"an email of one of its people":       {types.EmailConversation(thread), nil, true},
		"an email handed on for a colleague":  {types.EmailConversation(thread), ada, true},
		"an outsider's work, handed on":       {"worklet:t-1", types.OutsiderOf(thread), true},
		"a person's work in chat":             {"chatlet:C1", nil, false},
		"a person's work, handed on":          {"worklet:t-1", ada, false},
		"a stranger's":                        {"slack:C1:1", &types.WorkingFor{Kind: types.WorkingForStranger}, false},
		"an outsider's that names no thread":  {"worklet:t-1", &types.WorkingFor{Kind: types.WorkingForOutsider}, true},
		"the agent's own work, of no address": {"", nil, false},
	} {
		if got := types.AsksNobody(tc.conversation, tc.w); got != tc.want {
			t.Errorf("%s asks nobody: %v, want %v", name, got, tc.want)
		}
	}
}

// WHOSE WORDS WORK CAME WITH IS ONE QUESTION WITH ONE ANSWER, for work that is an outsider's own and
// for work of somebody else's that came with theirs: the thread they wrote in. What a build can't read
// there, and an outsider of no thread, are words too, and work that names none has none.
//
// Mutation: read the field alone, and an outsider's own work has nobody's words; or take only a
// thread for words, and a carrier that can't tell has none.
func TestWhoseWordsWorkCameWithHasOneAnswer(t *testing.T) {
	t.Parallel()
	thread := uuid.New()
	words := types.EmailConversation(thread)
	for name, tc := range map[string]struct {
		w    *types.WorkingFor
		of   string
		came bool
	}{
		"nobody's":                       {nil, "", false},
		"a colleague's":                  {&types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}, "", false},
		"a stranger's":                   {&types.WorkingFor{Kind: types.WorkingForStranger}, "", false},
		"an outsider's":                  {types.OutsiderOf(thread), words, true},
		"an outsider's of no thread":     {&types.WorkingFor{Kind: types.WorkingForOutsider}, types.WordsUntold, true},
		"a colleague's with their words": {&types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada", WordsOf: words}, words, true},
		"one that can't be told": {&types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada", WordsOf: types.WordsUntold},
			types.WordsUntold, true},
		"one this build can't read": {&types.WorkingFor{Kind: types.WorkingForStranger, WordsOf: "guest:7"}, "guest:7", true},
	} {
		if of, came := tc.w.OutsidersWords(); of != tc.of || came != tc.came {
			t.Errorf("work that is %s came with the words of %q (%v), want %q (%v)", name, of, came, tc.of, tc.came)
		}
	}
}

// THE WORDS STAND BESIDE WHOM THE WORK IS FOR AND TAKE NOTHING FROM IT: her seat, her bound and her
// pin stay, a seat's own work names that seat, an outsider's names them once, and whoever a faulty pin
// leaves a stranger has the words still. Taken off again, whom the work is for is what it was.
//
// Mutation: make the whole work the outsider's, and the colleague can't be asked in it any more; drop
// the words with a faulty pin, and a node that writes one rids a carrier of them; have a second outsider's
// words take the first one's place.
func TestWordsStandBesideWhomTheWorkIsFor(t *testing.T) {
	t.Parallel()
	thread := uuid.New()
	words := types.EmailConversation(thread)
	held := []iam.Grant{iam.GrantWorklet}
	ada := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada", Grants: &held}
	with := types.WithWords(ada, "maya", words)
	if with.Seat != "ada" || !types.SamePin(with.Pin(), ada.Pin()) || with.WordsOf != words || ada.WordsOf != "" {
		t.Errorf("ada's work with an outsider's words is %+v, and hers was changed to %+v", with, ada)
	}
	if as := types.ActingAs("maya", "", "", nil, with); as.Kind != types.ActsAsSeat || as.Seat != "ada" {
		t.Errorf("ada's work with an outsider's words acts as %+v, want for ada", as)
	}
	if got := with.WithoutWords(); got.WordsOf != "" || got.Seat != "ada" || with.WordsOf != words {
		t.Errorf("without the words the work is %+v, and it was changed to %+v", got, with)
	}
	own := types.WithWords(nil, "maya", words)
	if as := types.ActingAs("maya", "", "", nil, own); own.Kind != types.WorkingForSeat || as.Kind != types.ActsAsNobody {
		t.Errorf("maya's own work with an outsider's words is %+v and acts as %+v, want her own", own, as)
	}
	if got := types.WithWords(nil, "maya", ""); got != nil {
		t.Errorf("maya's own work with nobody's words is carried as %+v", got)
	}
	// A SECOND OUTSIDER'S NEVER TAKE THE PLACE OF THE FIRST ONE'S.
	for add, want := range map[string]string{words: words, types.EmailConversation(uuid.New()): types.WordsUntold,
		types.WordsUntold: types.WordsUntold, "": words} {
		if got := types.WithWords(with, "maya", add); got.WordsOf != want || got.Seat != "ada" || with.WordsOf != words {
			t.Errorf("work with the words of %s and of %q too has those of %q, want %q", words, add, got.WordsOf, want)
		}
	}
	theirs := types.OutsiderOf(thread)
	if got := types.WithWords(theirs, "maya", types.WordsUntold); !reflect.DeepEqual(got, types.OutsiderOf(thread)) {
		t.Errorf("an outsider's own work is %+v, want them named once", got)
	}
	faulty := with.Clone()
	faulty.Grants = &[]iam.Grant{iam.GrantAdmin}
	if got := faulty.Kept(); got.Kind != types.WorkingForStranger || got.WordsOf != words {
		t.Errorf("a faulty pin leaves %+v, want a stranger with the words", got)
	}
	encoded, err := json.Marshal(own)
	if want := `{"kind":"seat","seat":"maya","words_of":"` + words + `"}`; err != nil || string(encoded) != want {
		t.Errorf("the carrier is %s (%v), want %s", encoded, err, want)
	}
	// SHE CAN BE ASKED IN IT, which an outsider's work may not.
	if types.AsksNobody("worklet:t-1", with) || !types.AsksNobody("worklet:t-1", theirs) {
		t.Error("work for ada that came with an outsider's words asks nobody, or the outsider's own asks")
	}
}

// WORK THAT AN OUTSIDER'S WORDS CAME WITH IS TOLD APART FROM A RUN WITHOUT THEM: in that run they
// would stand beside what one of the company's people ordered. The outsider's own work is as much
// that as work that came with their words, one outsider's are not another's, and work with nobody's
// brings none to any run.
//
// Mutations, each red: let words into a run that has none; take any words for the run's own.
func TestAnOutsidersWordsAreBroughtOnlyWhereTheyAre(t *testing.T) {
	t.Parallel()
	one, two := uuid.New(), uuid.New()
	ada := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}
	with := func(of string) *types.WorkingFor { return types.WithWords(ada, "maya", of) }
	ones, untold := types.EmailConversation(one), types.WordsUntold
	for name, tc := range map[string]struct {
		wake, run *types.WorkingFor
		brings    bool
	}{
		"nobody's to nobody's":              {nil, nil, false},
		"ada's to ada's":                    {ada, ada, false},
		"ada's to one with words":           {ada, with(ones), false},
		"words to ada's":                    {with(ones), ada, true},
		"words to nobody's":                 {with(ones), nil, true},
		"words to their own":                {with(ones), with(ones), false},
		"words to the outsider's own":       {with(ones), types.OutsiderOf(one), false},
		"another's words":                   {with(types.EmailConversation(two)), with(ones), true},
		"an outsider's work to ada's":       {types.OutsiderOf(one), ada, true},
		"what can't be told to ada's":       {with(untold), ada, true},
		"what can't be told to a known one": {with(untold), with(ones), true},
		"what can't be told to the same":    {with(untold), with(untold), false},
	} {
		if got := tc.wake.BringsWordsTo(tc.run); got != tc.brings {
			t.Errorf("%s: brings words %v, want %v", name, got, tc.brings)
		}
	}
}

// A CARRIER SAYS WHOSE WORDS IN ONE SPELLING: an email thread's, or that it can't be told, beside
// whom the work is for and never beside an outsider. A surface that bounds what a carrier takes
// asks this, so nobody writes a sentence into it.
//
// Mutation: admit any text, and the address passes.
func TestACarrierSaysWhoseWordsInOneSpelling(t *testing.T) {
	t.Parallel()
	thread := uuid.New()
	for name, tc := range map[string]struct {
		w    types.WorkingFor
		fine bool
	}{
		"nobody's":              {types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}, true},
		"a thread's":            {types.WorkingFor{Kind: types.WorkingForSeat, WordsOf: types.EmailConversation(thread)}, true},
		"untold":                {types.WorkingFor{Kind: types.WorkingForCredential, WordsOf: types.WordsUntold}, true},
		"an address":            {types.WorkingFor{Kind: types.WorkingForSeat, WordsOf: "email:bob@example.com"}, false},
		"an outsider's":         {*types.OutsiderOf(thread), true},
		"an outsider's, twice":  {types.WorkingFor{Kind: types.WorkingForOutsider, WordsOf: types.EmailConversation(thread)}, false},
		"an outsider's, untold": {types.WorkingFor{Kind: types.WorkingForOutsider, WordsOf: types.WordsUntold}, false},
	} {
		if got := tc.w.SpellsWords(); got != tc.fine {
			t.Errorf("a carrier with %s words is spelled right %v, want %v", name, got, tc.fine)
		}
	}
}
