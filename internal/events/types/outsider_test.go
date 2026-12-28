package types_test

import (
	"encoding/json"
	"errors"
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
