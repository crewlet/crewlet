package engine

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/prefetch"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/delegated"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
	"github.com/crewlet/crewlet/internal/secrets"
)

// sweepRules is the live rules as a sweep reads them: whether ssh_operate is
// delegated, and to whom.
type sweepRules struct {
	delegates []string
	live      bool
}

func (r sweepRules) Rule(delegated.Kind) ([]string, int, int, bool) {
	return r.delegates, 1, delegated.DefaultSampleOneIn, r.live
}

// sweepAudit keeps what the sweep recorded.
type sweepAudit struct {
	mu       sync.Mutex
	verdicts []builtin.DelegatedVerdict
	// err is every record's failure, none for nil.
	err error
}

func (a *sweepAudit) RecordVerdict(_ context.Context, v builtin.DelegatedVerdict) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err != nil {
		return false, a.err
	}
	a.verdicts = append(a.verdicts, v)
	return true, nil
}

// openHeld opens a held call's arguments as sandboxtest sealed them.
func openHeld(t *testing.T) func(sandbox.PendingRun) (map[string]any, error) {
	t.Helper()
	cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: "k1", Keys: map[string][]byte{"k1": make([]byte, 32)}})
	if err != nil {
		t.Fatal(err)
	}
	seal := sandbox.NewCallSeal(cipher)
	return func(run sandbox.PendingRun) (map[string]any, error) {
		return seal.OpenRawArguments(run.TurnID, *run.HeldCall)
	}
}

// holdingSweep is a sweep on the clock sandboxtest.DelegatedParked holds its
// calls on, which judges them as its own.
func holdingSweep() *heldSightings { return &heldSightings{clock: sandboxtest.HoldingClock} }

// escalation is what the sweep wrote on turnID's held call, nil for none.
func escalation(t *testing.T, store sandbox.PendingStore, turnID string) *sandbox.HeldEscalation {
	t.Helper()
	run, found, err := store.Get(t.Context(), turnID)
	if err != nil || !found {
		t.Fatalf("reading %s: %v, %v", turnID, found, err)
	}
	return run.HeldCall.Delegation.Escalated
}

// A request no delegate answered goes to people once the company's deadline
// passes, not before, whether the deadline is the engine's default or the
// document's; the escalation is recorded as the engine's, naming the server and
// command (the access log refuses a record without), its sentence the deadline.
//
// Mutation: compare the deadline the wrong way round, or skip the sweep's
// write, and a request waits on a silent delegate for ever; sweep by the
// default rather than the document's deadline, and a company that gave its
// delegates longer sees their requests early; record no subject, and the
// escalation never lands in the access log.
func TestADelegatedRequestReachesPeopleAtItsDeadline(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		deadline time.Duration
		words    string
	}{
		{delegated.DefaultDeadline, "within 15 minutes"},
		{25 * time.Minute, "within 25 minutes"},
		{450 * time.Second, "within 450 seconds"},
	} {
		heldAt := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
		store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
		sandboxtest.DelegatedParked(t, store, "t-late", []string{"security-a"}, heldAt)
		rules, audit := sweepRules{delegates: []string{"security-a"}, live: true}, &sweepAudit{}

		sweepDelegated(t.Context(), store, rules, c.deadline, audit, openHeld(t), holdingSweep(), heldAt.Add(c.deadline-time.Second), false)
		if e := escalation(t, store, "t-late"); e != nil || len(audit.verdicts) != 0 {
			t.Fatalf("%v: a request a second before its deadline went to people: %+v, %+v", c.deadline, e,
				audit.verdicts)
		}
		sweepDelegated(t.Context(), store, rules, c.deadline, audit, openHeld(t), holdingSweep(), heldAt.Add(c.deadline), false)
		e := escalation(t, store, "t-late")
		if e == nil || !slices.Equal(e.Overruled, []string{delegated.OverruledDeadline}) {
			t.Fatalf("%v: a request at its deadline: %+v, want it put to people for the deadline", c.deadline, e)
		}
		if len(e.Engine) != 1 || !strings.Contains(e.Engine[0], c.words) {
			t.Fatalf("%v: people are told %q, want it to say %q", c.deadline, e.Engine, c.words)
		}
		if len(audit.verdicts) != 1 || audit.verdicts[0].ByKind != builtin.VerdictByEngine ||
			audit.verdicts[0].Verdict != string(delegated.Escalate) || !audit.verdicts[0].Final ||
			!audit.verdicts[0].At.Equal(heldAt) {
			t.Fatalf("the sweep recorded %+v, want one final escalation by the engine, minted at the request",
				audit.verdicts)
		}
		if v := audit.verdicts[0]; v.Host != "api-1" || v.Subject != "sudo systemctl restart api" {
			t.Fatalf("the engine's escalation names %q on %q, want the command it decided on api-1", v.Subject, v.Host)
		}
		sweepDelegated(t.Context(), store, rules, c.deadline, audit, openHeld(t), holdingSweep(), heldAt.Add(2*c.deadline), false)
		if len(audit.verdicts) != 1 {
			t.Fatalf("a second sweep recorded again: %+v", audit.verdicts)
		}
	}
}

// THE SWEEP TIMES A CALL ANOTHER NODE HELD ON ITS OWN CLOCK, from the pass that
// first saw it waiting (sandbox.HeldCall.WaitedFor): a duty holder whose clock
// runs half an hour ahead of the holding node's does not put a fresh request to
// people at once, and puts it to them the deadline after it first saw it.
//
// Mutation: forget what the sweep saw between passes, or judge the call's own
// instant on the duty's clock, and a check below goes red.
func TestTheSweepTimesACallAnotherNodeHeldOnItsOwnClock(t *testing.T) {
	t.Parallel()
	heldAt := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
	sandboxtest.DelegatedParked(t, store, "t-ahead", []string{"security-a"}, heldAt)
	rules, audit := sweepRules{delegates: []string{"security-a"}, live: true}, &sweepAudit{}
	seen := &heldSightings{clock: "node-b:2"}
	ahead := heldAt.Add(30*time.Minute + time.Second)
	sweepDelegated(t.Context(), store, rules, delegated.DefaultDeadline, audit, openHeld(t), seen, ahead, false)
	if e := escalation(t, store, "t-ahead"); e != nil {
		t.Fatalf("a request a second old went to people on a duty half an hour ahead: %+v", e)
	}
	sweepDelegated(t.Context(), store, rules, delegated.DefaultDeadline, audit, openHeld(t), seen,
		ahead.Add(delegated.DefaultDeadline-time.Second), false)
	if e := escalation(t, store, "t-ahead"); e != nil {
		t.Fatalf("a request went to people before its deadline on the duty's own clock: %+v", e)
	}
	sweepDelegated(t.Context(), store, rules, delegated.DefaultDeadline, audit, openHeld(t), seen,
		ahead.Add(delegated.DefaultDeadline), false)
	if e := escalation(t, store, "t-ahead"); e == nil || !slices.Equal(e.Overruled, []string{delegated.OverruledDeadline}) {
		t.Fatalf("a request the deadline past the duty first saw it reads %+v, want it put to people", e)
	}
	sweepDelegated(t.Context(), store, rules, delegated.DefaultDeadline, audit, openHeld(t), seen,
		ahead.Add(2*delegated.DefaultDeadline), false)
	if len(seen.first) != 0 {
		t.Errorf("the sweep still keeps %d calls no longer waiting on their delegates", len(seen.first))
	}
}

// Turning delegated decisions off, or moving a kind to other delegates, puts
// every request still waiting on the old ones to people on the next sweep,
// whatever its deadline.
//
// Mutation: ignore the live rule in the sweep, and a request switched off
// waits out its deadline on a delegate the company no longer trusts.
func TestTurningDelegationOffReturnsEveryRequestToPeople(t *testing.T) {
	t.Parallel()
	heldAt := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name  string
		rules sweepRules
	}{
		{"turned off", sweepRules{live: false}},
		{"another delegate", sweepRules{delegates: []string{"security-b"}, live: true}},
	} {
		store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
		sandboxtest.DelegatedParked(t, store, "t-off", []string{"security-a"}, heldAt)
		audit := &sweepAudit{}
		sweepDelegated(t.Context(), store, c.rules, delegated.DefaultDeadline, audit, openHeld(t),
			holdingSweep(), heldAt.Add(time.Minute), false)
		e := escalation(t, store, "t-off")
		if e == nil || !slices.Equal(e.Overruled, []string{delegated.OverruledOff}) || len(audit.verdicts) != 1 {
			t.Errorf("%s: the request reads %+v with %d records, want it put to people for delegation_off",
				c.name, e, len(audit.verdicts))
		}
	}
	// APPROVALS WITHHELD move it the same way, in a sentence of their own: the
	// company turned nothing off. Mutation: say "turned off", and this fails.
	withheld := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
	sandboxtest.DelegatedParked(t, withheld, "t-withheld", []string{"security-a"}, heldAt)
	sweepDelegated(t.Context(), withheld, sweepRules{live: false}, delegated.DefaultDeadline, &sweepAudit{},
		openHeld(t), holdingSweep(), heldAt.Add(time.Minute), true)
	if e := escalation(t, withheld, "t-withheld"); e == nil ||
		!slices.Equal(e.Overruled, []string{delegated.OverruledOff}) || len(e.Engine) != 1 ||
		!strings.Contains(e.Engine[0], "plan") || strings.Contains(e.Engine[0], "turned off") {
		t.Errorf("a request with approvals withheld reads %+v, want it put to people saying the plan", e)
	}
	store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
	sandboxtest.DelegatedParked(t, store, "t-on", []string{"security-a"}, heldAt)
	sweepDelegated(t.Context(), store, sweepRules{delegates: []string{"security-a"}, live: true},
		delegated.DefaultDeadline, &sweepAudit{}, openHeld(t), holdingSweep(), heldAt.Add(time.Minute), false)
	if e := escalation(t, store, "t-on"); e != nil {
		t.Errorf("a request its live rule still delegates went to people early: %+v", e)
	}
}

// A request one of its own delegates made goes to people at once, whatever
// its deadline: no delegate decides its own request, and a panel's other half
// never allows alone. The wake escalates it as it is held; the sweep catches
// one the wake could not.
//
// Mutation: leave a delegate's own request to its deadline, and its delegate
// sits on its own merge for fifteen minutes, or its panel partner allows it.
func TestADelegatesOwnRequestReachesPeopleAtOnce(t *testing.T) {
	t.Parallel()
	heldAt := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
	// sandboxtest's runs are swe's.
	sandboxtest.DelegatedParked(t, store, "t-own", []string{"swe", "security-b"}, heldAt)
	audit := &sweepAudit{}
	sweepDelegated(t.Context(), store, sweepRules{delegates: []string{"swe", "security-b"}, live: true},
		delegated.DefaultDeadline, audit, openHeld(t), holdingSweep(), heldAt.Add(time.Second), false)
	e := escalation(t, store, "t-own")
	if e == nil || !slices.Equal(e.Overruled, []string{delegated.OverruledSelf}) || len(audit.verdicts) != 1 ||
		audit.verdicts[0].Subject == "" {
		t.Fatalf("a delegate's own request reads %+v with records %+v, want it put to people for self at once",
			e, audit.verdicts)
	}
}

// A MERGE WHOSE PULL REQUEST MERGED BEFORE ANYBODY DECIDED IT is answered by
// the engine, never put to its delegate: recorded first as the engine's final
// denial for already_merged, naming the change, then answered not carried
// out with the reason. A second request of a merge, held while the first was
// carried out, reached its delegate after the merge and cost a delegate turn
// and a flagged denial. A pull request still open, a read or a record that
// fails, or another kind, leave the request to its delegates.
//
// Mutation: skip the record or answer before it, and the engine carries out a
// verdict the access log never held; answer on a failed read, and a merge
// nobody read is denied.
func TestAMergeAlreadyMadeIsAnsweredWithoutWakingItsDelegate(t *testing.T) {
	t.Parallel()
	heldAt := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	request := func(act delegated.Kind) sandbox.PendingRun {
		return sandbox.PendingRun{TurnID: "t-merge", LaunchID: "launch-1", AgentHandle: "pm",
			Status: sandbox.StatusAwaiting, HeldCall: &sandbox.HeldCall{ID: "0190f3a8-0000-7000-8000-0000000000e1",
				LaunchID: "launch-1", Act: string(act), HeldAt: heldAt, Fixed: true,
				Delegation: &sandbox.HeldDelegation{Rule: 2, Delegates: []string{"release"},
					Digest: strings.Repeat("ab", 32)}}}
	}
	args := map[string]any{"change": "https://github.com/acme/web/pull/42", "head": strings.Repeat("a1", 20),
		"method": "merge", "reason": "QA approved it"}
	open := func(sandbox.PendingRun) (map[string]any, error) { return args, nil }
	const said = "acme/web#42 has already merged, so there is nothing left to merge; nobody was asked."
	for name, c := range map[string]struct {
		act      delegated.Kind
		merged   func(context.Context, string, map[string]any) (string, error)
		auditErr error
		answered bool
	}{
		"merged": {act: delegated.KindPRMerge, answered: true,
			merged: func(context.Context, string, map[string]any) (string, error) { return said, nil }},
		"still open": {act: delegated.KindPRMerge,
			merged: func(context.Context, string, map[string]any) (string, error) { return "", nil }},
		"unread": {act: delegated.KindPRMerge,
			merged: func(context.Context, string, map[string]any) (string, error) {
				return "", errors.New("GitHub did not answer")
			}},
		"unrecorded": {act: delegated.KindPRMerge, auditErr: errors.New("the log is down"),
			merged: func(context.Context, string, map[string]any) (string, error) { return said, nil }},
		"a command": {act: delegated.KindSSHOperate,
			merged: func(context.Context, string, map[string]any) (string, error) { return said, nil }},
	} {
		audit := &sweepAudit{err: c.auditErr}
		var answers []string
		answer := func(_ context.Context, run sandbox.PendingRun, words string) error {
			if len(audit.verdicts) == 0 {
				t.Errorf("%s: answered before the access log held the verdict", name)
			}
			answers = append(answers, words)
			return nil
		}
		got := mergedAlready(t.Context(), request(c.act), open, c.merged, audit, answer)
		if got != c.answered || (len(answers) == 1) != c.answered {
			t.Fatalf("%s: answered %v with %q, want answered %v", name, got, answers, c.answered)
		}
		if !c.answered {
			continue
		}
		if answers[0] != said {
			t.Errorf("%s: the run is told %q, want the reason", name, answers[0])
		}
		v := audit.verdicts[0]
		if v.ByKind != builtin.VerdictByEngine || v.Verdict != string(delegated.Deny) || !v.Final ||
			!slices.Equal(v.Overruled, []string{delegated.OverruledAlreadyMerged}) || !v.At.Equal(heldAt) ||
			v.Rule != 2 || v.Handle != "pm" || v.Subject == "" {
			t.Errorf("%s: recorded %+v, want the engine's final denial for already_merged, naming the change", name, v)
		}
	}
}

// A growth act nobody answered lapses a day after it was held, not before:
// the engine answers it Deny, once, with the reason, as the actor a growth
// product records as a lapse, and an act already being answered is left alone.
//
// Mutation: compare the lapse the wrong way round, sweep acts that wait on no
// lapse, or answer as another actor, and a raise runs days after the agent
// reasoned about it, an SSH command a person has not read yet is denied, or a
// lapse is logged as an administrator's denial.
func TestAGrowthActLapsesADayAfterItWasHeld(t *testing.T) {
	t.Parallel()
	if step, _ := growth.Denial(engineActor); step != growth.StepLapsed {
		t.Errorf("the engine answers as %q, which the access log records as %s", engineActor, step)
	}
	heldAt := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	store := sandbox.NewCoordStore(memory.NewFleet(), unmeasuredFleet)
	sandboxtest.GrowthParked(t, store, "t-spend", heldAt)
	sandboxtest.DelegatedParked(t, store, "t-ssh", []string{"security-a"}, heldAt)
	var answered []string
	answer := func(_ context.Context, run sandbox.PendingRun, said string) error {
		if !strings.Contains(said, "lapsed") {
			t.Errorf("the lapse said %q", said)
		}
		answered = append(answered, run.TurnID)
		return nil
	}
	sweepLapsed(t.Context(), store, answer, sandboxtest.Fleet(func() time.Time { return heldAt.Add(sandbox.HeldLapse - time.Second) })())
	if len(answered) != 0 {
		t.Fatalf("answered %v before the lapse", answered)
	}
	sweepLapsed(t.Context(), store, answer, sandboxtest.Fleet(func() time.Time { return heldAt.Add(sandbox.HeldLapse) })())
	if len(answered) != 1 || answered[0] != "t-spend" {
		t.Fatalf("answered %v at the lapse, want the growth act alone", answered)
	}
}

// A DELEGATED REVIEW IS READ WHERE IT WAITS EACH TIME ITS WAKE COMES BACK. A wake
// set aside for its seat's runs is handed back as the event the last read left
// it, and by then its delegate may have answered in another turn: it starts none.
//
// Mutation: pass a review already read through, and a turn starts on a request
// that waits on nobody.
func TestADelegatedReviewIsReadAgainEachTimeItsWakeComesBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fleet := memory.NewFleet()
	store := sandbox.NewCoordStore(fleet, unmeasuredFleet)
	heldAt := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	held := sandboxtest.DelegatedParked(t, store, "t-held", []string{"security-a", "security-b"}, heldAt)
	e := &Engine{backends: &Backends{Fleet: fleet}}
	wake := []*events.Event{events.New(types.DelegatedReview{AgentHandle: "security-a", Rule: 1,
		Kind: string(delegated.KindSSHOperate), RequestID: held.ID, HeldTurn: "t-held", HeldLaunch: held.LaunchID,
		Requester: "swe"}, events.TraceContext{})}
	for range 2 {
		wake = e.readDelegatedRequests(ctx, "security-a", wake)
		if len(wake) != 1 {
			t.Fatal("a review whose request waits on its delegate was dropped")
		}
		if read, ok := events.DataAs[*types.DelegatedReviewRead](wake[0]); !ok || read.Request == nil {
			t.Fatalf("the wake carries %T, want the review with its request", wake[0].Data)
		}
	}
	if _, ok, err := store.GiveDelegateVerdict(ctx, "t-held", held.LaunchID, held.ID, sandbox.HeldVerdict{
		By: "security-a", Verdict: string(delegated.Allow), Confidence: string(delegated.High),
		Reason: "routine restart", At: heldAt.Add(time.Minute)}); err != nil || !ok {
		t.Fatalf("GiveDelegateVerdict = %v, %v", ok, err)
	}
	if left := e.readDelegatedRequests(ctx, "security-a", wake); len(left) != 0 {
		t.Fatal("a review its delegate had answered came back as work")
	}
}

// THE COMMAND PUT TO A DELEGATE, and what the command is given, are whole in its
// prompt and stand there under the source no record of its turn keeps; what a
// record does keep says who asks, for which server and why.
//
// Mutation: put the standard input, or the command, among the request's other
// words, or tell the size or the digest of either beside them, and this is red.
func TestTheCommandPutToADelegateStandsUnderTheSourceNoRecordKeeps(t *testing.T) {
	t.Parallel()
	const mark = "(left out)"
	b := provenance.NewBoundary()
	briefOf := func(command, stdin string) (brief, recorded string) {
		args := map[string]any{"host": "db-1", "command": command, "stdin": stdin, "reason": "rotate the login"}
		digest, err := sandbox.HeldArgumentsDigest(args)
		if err != nil {
			t.Fatal(err)
		}
		run := sandbox.PendingRun{AgentHandle: "sre", HeldCall: &sandbox.HeldCall{Act: string(delegated.KindSSHOperate),
			Delegation: &sandbox.HeldDelegation{Rule: 1, Delegates: []string{"security"}, Digest: digest, Code: "C1"}}}
		brief = types.DelegatedReviewRead{DelegatedReview: types.DelegatedReview{Requester: "sre", Rule: 1,
			Kind: string(delegated.KindSSHOperate), RequestID: "req-1"}, Request: sshRequest(nil, run, args, nil)}.FencedBrief(b)
		return brief, provenance.Without(brief, b, provenance.SourceServerCommand, mark)
	}
	brief, recorded := briefOf("mysql -popen-sesame-7", "open-sesame-8\n")
	for _, words := range []string{"mysql -popen-sesame-7", "open-sesame-8", "14 bytes"} {
		if !strings.Contains(brief, words) || strings.Contains(recorded, words) {
			t.Errorf("%q: in the prompt %v, on the record %v; want it in the prompt alone", words,
				strings.Contains(brief, words), strings.Contains(recorded, words))
		}
	}
	for _, words := range []string{"sre asks to run a command", "db-1", "rotate the login", "C1", mark} {
		if !strings.Contains(recorded, words) {
			t.Errorf("the record does not say %q:\n%s", words, recorded)
		}
	}
	// NOTHING OF THEM IS TOLD BY THE REST: a size or a digest confirms a guess.
	if _, other := briefOf("uptime", "y"); other != recorded {
		t.Errorf("two commands for one server and reason are recorded apart:\n%s\n%s", recorded, other)
	}
}

// A DELEGATE DECIDES IN ITS REQUEST'S OWN CONVERSATION, which says what is decided in
// it, so whoever reads a run of it back knows whether it was handed a command.
//
// Mutation: put every request in a conversation of one name, or leave the kind out of it.
func TestADelegateDecidesInItsRequestsOwnConversation(t *testing.T) {
	t.Parallel()
	q := &keptQueue{}
	e := &Engine{backends: &Backends{Queue: q}}
	e.epoch.current.Store(companyWith(t, `
name: Nimbus
providers:
  sandbox: {fake: true}
  llm:
    scripted: {model: claude-x}
roles:
  - {name: Security, handle: security, llm: scripted}
`))
	for _, kind := range delegated.DelegableKinds() {
		q.took = nil
		e.wakeDelegates(t.Context(), sandbox.PendingRun{AgentHandle: "sre", HeldCall: &sandbox.HeldCall{ID: "req-1",
			Act: string(kind), Delegation: &sandbox.HeldDelegation{Rule: 1, Delegates: []string{"security"}}}})
		if len(q.took) != 1 {
			t.Fatalf("%d wakes for a %s request, want its delegate's", len(q.took), kind)
		}
		of := notify.ConversationIdentityOf(q.took[0])
		if of != kind.Conversation("req-1") || notify.KeyOf(q.took[0]) != of ||
			delegated.DecidesCommand(of) != (kind == delegated.KindSSHOperate) {
			t.Errorf("a %s request is decided in %q, want its own conversation, named by its kind", kind, of)
		}
	}
}

// A REQUEST PUT TO A DELEGATE COMES WITH THE WORDS THAT THE RUN ASKING HAS (ADR-0109): its reason may be a
// sentence of an outsider's, so what the delegate does of it is the delegate's own work with those words, as an
// outsider's run and a colleague's with their words ask it alike, and no order in the check of an email. A
// request of clean work comes with nobody's.
//
// Mutation: hand the delegate the request and not whose words its run has.
func TestARequestPutToADelegateSaysWhoseWordsItsRunHas(t *testing.T) {
	t.Parallel()
	outsider := types.OutsiderOf(uuid.MustParse("7d9f3b52-1111-4222-8333-444455556666"))
	cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: "k1", Keys: map[string][]byte{"k1": make([]byte, 32)}})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ whom, want *types.WorkingFor }{
		"an outsider's":                  {outsider, types.WithWords(nil, "security", outsider.Login)},
		"a colleague's with their words": {types.WithWords(forSeat("ada"), "swe", outsider.Login), types.WithWords(nil, "security", outsider.Login)},
		"a colleague's":                  {forSeat("ada"), nil},
		"the seat's own":                 {nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fleet := memory.NewFleet()
			held := sandboxtest.DelegatedParked(t, sandbox.NewCoordStore(fleet, unmeasuredFleet), "t-held", []string{"security"},
				time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC), func(run *sandbox.PendingRun) { run.WorkingFor = tc.whom })
			e := &Engine{backends: &Backends{Fleet: fleet}, cipher: cipher}
			wake := e.readDelegatedRequests(t.Context(), "security", []*events.Event{events.New(types.DelegatedReview{
				AgentHandle: "security", Rule: 1, Kind: string(delegated.KindSSHOperate), RequestID: held.ID, HeldTurn: "t-held",
				HeldLaunch: held.LaunchID, Requester: "swe"}, events.TraceContext{})})
			if len(wake) != 1 {
				t.Fatalf("%d reviews are left, want the one", len(wake))
			}
			if got := workingForIn(wake, "security"); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("the delegate works for %+v, want %+v", got, tc.want)
			}
			ours, others := apartFromOutside(wake[0], prefetch.AskPart{Lead: "decide it", Text: "the release needs it"}, "security")
			if theirs := len(others) > 0; theirs != (tc.want != nil) {
				t.Errorf("the check of an email is told %q as the order and %q as read", ours, others)
			}
		})
	}
}
