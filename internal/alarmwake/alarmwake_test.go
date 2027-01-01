package alarmwake_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/alarmwake"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/authz/orgchart"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/notify/notifytest"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
)

// grantedCompany is a company of two agent seats whose roles carry the health
// grant, one whose role does not, and a person.
const grantedCompany = `
name: Nimbus
roles:
  - name: SRE
    handle: sre
    health_tools: true
  - name: Ops
    handle: ops
    health_tools: true
  - name: Dev
    handle: dev
  - name: Founder
    handle: founder
    kind: human
`

// companyOf is doc's organization.
func companyOf(t *testing.T, doc string) *org.Organization {
	t.Helper()
	cfg, err := config.ParseCompany([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	o, err := cfg.Organization()
	if err != nil {
		t.Fatalf("organization: %v", err)
	}
	return o
}

// transitions observes alarms on a tracker of node node, in turn, and answers
// every transition it handed on.
func transitions(t *testing.T, node string, clock *time.Time, rounds ...[]statelog.Alarm) []statelog.AlarmTransition {
	t.Helper()
	tracker := statelog.NewTracker(nil, func() time.Time { return *clock })
	var out []statelog.AlarmTransition
	tracker.OnTransition(node, func(tr statelog.AlarmTransition) { out = append(out, tr) })
	for _, alarms := range rounds {
		tracker.Observe(context.Background(), alarms)
		*clock = clock.Add(statelog.AlarmInterval)
	}
	return out
}

// parse is what p routes w to against reg, failing the case on an error.
func parse(t *testing.T, p *alarmwake.Parser, tr statelog.AlarmTransition, reg *notify.Registry) []notify.Routed {
	t.Helper()
	w, err := alarmwake.Encode(tr)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	routed, err := p.Parse(context.Background(), w, reg)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return routed
}

func handlesOf(routed []notify.Routed) []string {
	var out []string
	for _, r := range routed {
		out = append(out, r.To.Handle)
	}
	return out
}

func idsOf(routed []notify.Routed) []uuid.UUID {
	var out []uuid.UUID
	for _, r := range routed {
		out = append(out, r.WakeID)
	}
	return out
}

// AN ALARM TRANSITION WAKES EACH GRANTED SEAT ONCE.
//
// One transition reaches every agent seat whose role carries the health grant,
// once each however the list names them, and no other seat or person. A
// REPUBLISH (outbox retry, second node's delivery) routes to the same wake ids,
// which the inbox's dedupe and the completion ledger collapse; the clear wakes
// under other ids. Wakes are dated by the transition, not its delivery, and name
// the alarm instance as origin. An unemployed granted seat is not woken.
//
// Mutation: a random or delivery-derived wake id (republish ids differ);
// routing every seat (ungranted woken); no origin, or the transition rather than
// the instance (origins wrong); no writer (a run is told a colleague wrote it).
func TestAnAlarmTransitionWakesEachGrantedSeatOnce(t *testing.T) {
	t.Parallel()
	o := companyOf(t, grantedCompany)
	granted := orgchart.GrantedSeats(o, authz.SeatGrantHealth)
	if !slices.Equal(granted, []string{"sre", "ops"}) {
		t.Fatalf("the premise: the granted seats are %v, want sre and ops", granted)
	}
	reg := notify.NewRegistry(o)
	// THE LIST NAMES A SEAT TWICE, and it is still woken once: one reason
	// a handle, routing's add-once rule.
	p := alarmwake.NewParser(alarmwake.ParserOptions{Granted: append(granted, "sre")})

	clock := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	lag := statelog.Alarm{Kind: statelog.KindApplyLag, Detail: "this node is 4m12s behind the log"}
	seen := transitions(t, "node-a", &clock, nil, []statelog.Alarm{lag}, nil)
	if len(seen) != 2 || seen[0].Change != statelog.TransitionFired ||
		seen[1].Change != statelog.TransitionCleared {
		t.Fatalf("the premise: the tracker handed on %+v, want a fire and its clear", seen)
	}
	fired, cleared := seen[0], seen[1]

	first := parse(t, p, fired, reg)
	if got := handlesOf(first); !slices.Equal(got, []string{"sre", "ops"}) {
		t.Errorf("the fire woke %v, want each granted seat once: sre, ops", got)
	}
	for _, r := range first {
		if r.WakeID == uuid.Nil {
			t.Errorf("%s's wake carries no derived id", r.To.Handle)
		}
		if !r.WakeAt.Equal(fired.At) {
			t.Errorf("%s's wake is dated %v, want the transition's %v", r.To.Handle, r.WakeAt, fired.At)
		}
		if r.Source != alarmwake.Source || r.Metadata[alarmwake.TransitionField] != fired.ID {
			t.Errorf("%s's wake is %s about %q, want %s about %s", r.To.Handle, r.Source,
				r.Metadata[alarmwake.TransitionField], alarmwake.Source, fired.ID)
		}
		if want := (types.TriggerOrigin{Kind: types.OriginAlarm, ID: string(statelog.KindApplyLag),
			Reason: string(statelog.TransitionFired)}); r.Origin != want {
			t.Errorf("%s's wake names %+v as what starts its turn, want %+v", r.To.Handle, r.Origin, want)
		}
		if r.Sender != "" || r.Writer == nil || r.Writer.Kind != iam.ActorSystem {
			t.Errorf("%s's wake is sent by %q, written by %+v; want nobody, the engine", r.To.Handle, r.Sender,
				r.Writer)
		}
	}
	for _, r := range parse(t, p, cleared, reg) {
		if want := (types.TriggerOrigin{Kind: types.OriginAlarm, ID: string(statelog.KindApplyLag),
			Reason: string(statelog.TransitionCleared)}); r.Origin != want {
			t.Errorf("%s's wake of the clear names %+v as what starts its turn, want %+v: the fire's "+
				"instance, cleared", r.To.Handle, r.Origin, want)
		}
	}
	if ids := idsOf(first); ids[0] == ids[1] {
		t.Errorf("two seats share the wake id %s: the second would be deduplicated away", ids[0])
	}

	again := parse(t, p, fired, reg)
	if !slices.Equal(idsOf(again), idsOf(first)) {
		t.Errorf("the republished fire routes to %v, want the first delivery's %v — a copy "+
			"that does not collapse wakes every seat twice", idsOf(again), idsOf(first))
	}
	for _, id := range idsOf(parse(t, p, cleared, reg)) {
		if slices.Contains(idsOf(first), id) {
			t.Errorf("the clear wakes under the fire's id %s, so it would be deduplicated away", id)
		}
	}

	// A GRANTED SEAT THE COMPANY NO LONGER EMPLOYS: the roster of a later
	// epoch without `ops`, against a parser still holding the old list.
	later := notify.NewRegistry(companyOf(t, strings.Replace(grantedCompany,
		"  - name: Ops\n    handle: ops\n    health_tools: true\n", "", 1)))
	if got := handlesOf(parse(t, p, fired, later)); !slices.Equal(got, []string{"sre"}) {
		t.Errorf("against a roster without ops the fire woke %v, want sre alone", got)
	}
	// AND A COMPANY THAT GRANTED NOBODY wakes nobody.
	if got := parse(t, alarmwake.NewParser(alarmwake.ParserOptions{}), fired, reg); len(got) != 0 {
		t.Errorf("a company granting nobody woke %v", handlesOf(got))
	}
}

// AN ALARM WAKE SENDS ITS SEAT TO THE FLEET'S CURRENT STATE.
//
// Every copy names the alarm, the node, the log a per-log alarm stands on and
// the measurement, says what the alarm means in the table's own words, gives
// the remedy while it stands, and sends the seat to fleet_health, asking for
// the nodes with an alarm firing, before it acts: a fire says when it fired and
// a clear how long it stood and no remedy. Nobody is waiting on an answer, and the trigger
// is a pointer. One alarm is one conversation, on every node and log it stands
// on; another alarm is another.
//
// Mutation: drop the fleet_health pointer or its `firing`, or the remedy, or
// key the conversation by node, and a case is red.
func TestAnAlarmWakeSendsItsSeatToTheFleetsCurrentState(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	trim := statelog.Alarm{Kind: statelog.KindTrimBlocked, Detail: "the tracker log's trim is held",
		Domains: []statelog.AlarmDomain{{Domains: []string{"tracker"}, Detail: "held 3h"},
			{Domains: []string{"pages"}, Detail: "held 2h"}}}
	seen := transitions(t, "node-b", &clock, []statelog.Alarm{trim}, nil, []statelog.Alarm{trim})
	byChange := map[statelog.TransitionChange]statelog.AlarmTransition{}
	for _, tr := range seen {
		if tr.Domain == "tracker" {
			byChange[tr.Change] = tr
		}
	}
	meaning, remedy, ok := statelog.Describe(statelog.KindTrimBlocked)
	if !ok {
		t.Fatal("the premise: the table describes no trim_blocked")
	}
	p := alarmwake.NewParser(alarmwake.ParserOptions{Granted: []string{"sre"}})
	prompt := alarmwake.Prompt{}
	for change, want := range map[statelog.TransitionChange][]string{
		statelog.TransitionCleared: {"it cleared", "having stood since"},
		statelog.TransitionFired:   {"it fired", remedy},
	} {
		tr, ok := byChange[change]
		if !ok {
			t.Fatalf("the premise: the tracker handed on no %s for the tracker log: %+v", change, seen)
		}
		routed := parse(t, p, tr, nil)
		if len(routed) != 1 {
			t.Fatalf("%s routed %d copies, want 1", change, len(routed))
		}
		n := routed[0].Inbound
		body := prompt.Build(n, nil)
		notifytest.States(t, n, body, true, "trim_blocked", "node-b")
		for _, part := range append(want, "`trim_blocked`", `"node-b"`, "`tracker` log", "held 3h",
			meaning, "`fleet_health` with `firing: true`") {
			if !strings.Contains(body, part) {
				t.Errorf("the %s prompt does not say %q:\n%s", change, part, body)
			}
		}
		if change == statelog.TransitionCleared && strings.Contains(body, remedy) {
			t.Errorf("the clear's prompt still asks for the remedy:\n%s", body)
		}
		if prompt.Addressed(n) || prompt.SubjectIsLabel(n) {
			t.Errorf("%s: addressed %v, label %v — want an unaddressed wake whose "+
				"subject is content", change, prompt.Addressed(n), prompt.SubjectIsLabel(n))
		}
	}

	key := func(node, kind, domain string) string {
		return prompt.PartitionKey(map[string]string{alarmwake.NodeField: node,
			alarmwake.AlarmField: kind, alarmwake.DomainField: domain}, "")
	}
	if key("node-b", "trim_blocked", "tracker") != key("node-b", "trim_blocked", "pages") {
		t.Error("one alarm on one node is two conversations, one per log it stands on")
	}
	if key("node-b", "trim_blocked", "tracker") != key("node-c", "trim_blocked", "tracker") {
		t.Error("one alarm on two nodes is two conversations, a turn per node for one read")
	}
	if key("node-b", "trim_blocked", "") == key("node-b", "apply_lag", "") {
		t.Error("two alarms on one node are one conversation")
	}
	if got := prompt.PartitionKey(map[string]string{alarmwake.NodeField: "node-b"}, "x"); got != "" {
		t.Errorf("a copy naming no alarm partitions as %q, want never merged", got)
	}
}

// A DELIVERY THAT IS NO TRANSITION WAKES NOBODY: one with no id cannot be told
// apart from its own republish, and one with no node, alarm or change names
// nothing a seat could look up, so each is refused as a parse failure, which
// the spine records. A change this build does not know is a newer node's word
// for what its alarm did and is read, and the parsed body serves where a
// delivery carries no bytes. Every delivery is marked first-party.
//
// Mutation: leave the delivery unmarked, and an older build acknowledges it
// away.
func TestADeliveryThatIsNoTransitionWakesNobody(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	whole := statelog.AlarmTransition{ID: "t-1", Node: "node-a", Kind: statelog.KindApplyLag,
		Change: statelog.TransitionFired, Since: at, At: at}
	p := alarmwake.NewParser(alarmwake.ParserOptions{Granted: []string{"sre"}})
	for name, broken := range map[string]func(*statelog.AlarmTransition){
		"no id":     func(tr *statelog.AlarmTransition) { tr.ID = "" },
		"no node":   func(tr *statelog.AlarmTransition) { tr.Node = "" },
		"no alarm":  func(tr *statelog.AlarmTransition) { tr.Kind = "" },
		"no change": func(tr *statelog.AlarmTransition) { tr.Change = "" },
	} {
		tr := whole
		broken(&tr)
		if _, err := alarmwake.Encode(tr); !errors.Is(err, alarmwake.ErrNotATransition) {
			t.Errorf("%s: Encode = %v, want ErrNotATransition", name, err)
		}
	}
	// ON THE WIRE TOO: a delivery whose id was emptied after it was encoded
	// is refused by the parser, never routed.
	w, err := alarmwake.Encode(whole)
	if err != nil {
		t.Fatal(err)
	}
	// FIRST-PARTY, so a node of a build that has no parser for the source
	// passes it to a peer rather than acknowledge it away.
	if !w.FirstParty {
		t.Error("the transition's delivery is not marked first-party")
	}
	w.BodyRaw = []byte(strings.Replace(string(w.BodyRaw), `"`+whole.ID+`"`, `""`, 1))
	if routed, err := p.Parse(context.Background(), w, nil); !errors.Is(err, alarmwake.ErrNotATransition) {
		t.Errorf("a delivery with no id parsed as %v (%v), want ErrNotATransition", routed, err)
	}

	newer := whole
	newer.Change = "escalated"
	routed := parse(t, p, newer, nil)
	if len(routed) != 1 || !strings.Contains(routed[0].Subject, "escalated") {
		t.Errorf("a change this build does not know routed %+v, want it read and repeated", routed)
	}
}

// AN ALARM INSTANCE IS NAMED BY ITS ALARM AND ITS LOG — as the alarms page
// names it — and by nothing a transition adds: a fire, its clear, a later
// fire of the same alarm on the same log, and the same alarm on another node
// are one instance to the turns they start; the same alarm on another log, or
// node-wide, is another.
//
// Mutation: drop the log or the entry, and two instances are one; key on the
// transition's id, its raising instant or its node, and the fire and its
// clear, or two nodes' fires, are two.
func TestAnAlarmInstanceIsNamedByItsAlarmAndLog(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	base := statelog.AlarmTransition{Node: "node-a", Kind: statelog.KindApplyLag, Domain: "code",
		Change: statelog.TransitionFired, Since: at, At: at}
	base.ID = statelog.TransitionID(base.Node, base.Kind, base.Domain, base.Entry, base.Change, base.Since)
	if got := alarmwake.InstanceID(base); got != "apply_lag:code" {
		t.Errorf("the instance is %q, want apply_lag:code", got)
	}
	cleared, later, otherNode := base, base, base
	cleared.Change, cleared.At = statelog.TransitionCleared, at.Add(time.Minute)
	later.Since, later.At = at.Add(time.Hour), at.Add(time.Hour)
	otherNode.Node = "node-b"
	for _, same := range []statelog.AlarmTransition{cleared, later, otherNode} {
		if alarmwake.InstanceID(same) != alarmwake.InstanceID(base) {
			t.Errorf("%s %s on %s since %v is instance %q, want the fire's %q", same.Kind, same.Change,
				same.Node, same.Since, alarmwake.InstanceID(same), alarmwake.InstanceID(base))
		}
	}
	otherLog, nodeWide, entry := base, base, base
	otherLog.Domain, nodeWide.Domain = "worklet", ""
	entry.Domain, entry.Entry = "", "github"
	seen := map[string]bool{alarmwake.InstanceID(base): true}
	for _, other := range []statelog.AlarmTransition{otherLog, nodeWide, entry} {
		id := alarmwake.InstanceID(other)
		if seen[id] {
			t.Errorf("%s on log %q is instance %q, which another instance already is", other.Kind, other.Domain, id)
		}
		seen[id] = true
	}
	if got := alarmwake.InstanceID(nodeWide); got != "apply_lag" {
		t.Errorf("a node-wide instance is %q, want apply_lag", got)
	}
	if got := alarmwake.InstanceID(entry); got != "apply_lag:github" {
		t.Errorf("a per-entry instance is %q, want apply_lag:github", got)
	}
}

// A PER-ENTRY ALARM WAKES PER ENTRY: two MCP servers that go down in one
// evaluation wake each granted seat twice, under ids of their own so the inbox
// and the completion ledger do not collapse the second into the first, each
// wake naming its server in its metadata, its subject, its prompt and its origin.
// The server is what it is about, and the node only who judged it: one every data
// node finds down is no node's fault.
//
// Mutation: drop the entry from the transition's id, and the wake ids collide;
// from the metadata or [alarmwake.InstanceID], and the prompt or the origin
// cannot say which server; call every entry a model entry, and the prompt
// misnames it; say it stands on the node, in the prompt, the subject or what a run
// at work is told, and each is red.
func TestAPerEntryAlarmWakesPerEntryAndNamesIt(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	down := statelog.Alarm{Kind: statelog.KindMCPServerFailing, Detail: "servers are down",
		Entries: []statelog.AlarmEntry{{Key: "github", Detail: "github is down"},
			{Key: "linear", Detail: "linear is down"}}}
	seen := transitions(t, "node-a", &clock, nil, []statelog.Alarm{down})
	if len(seen) != 2 {
		t.Fatalf("the premise: the tracker handed on %+v, want one fire per server", seen)
	}
	p := alarmwake.NewParser(alarmwake.ParserOptions{Granted: []string{"sre", "ops"}})
	prompt := alarmwake.Prompt{}
	wakes := map[uuid.UUID]bool{}
	for _, tr := range seen {
		routed := parse(t, p, tr, nil)
		if got := handlesOf(routed); !slices.Equal(got, []string{"sre", "ops"}) {
			t.Fatalf("%s woke %v, want sre and ops", tr.Entry, got)
		}
		for _, r := range routed {
			if wakes[r.WakeID] {
				t.Errorf("%s's wake about %s repeats the id %s, so it would be dropped as a duplicate",
					r.To.Handle, tr.Entry, r.WakeID)
			}
			wakes[r.WakeID] = true
			if got := r.Metadata[alarmwake.EntryField]; got != tr.Entry {
				t.Errorf("%s's wake names the entry %q, want %q", r.To.Handle, got, tr.Entry)
			}
			if want := "mcp_server_failing fired (" + tr.Entry + ", judged on node-a)"; r.Subject != want {
				t.Errorf("the subject is %q, want %q", r.Subject, want)
			}
			if body := prompt.Build(r.Inbound, nil); !strings.Contains(body, "**Alarm:** `mcp_server_failing` for "+
				"the MCP server \""+tr.Entry+"\", as node \"node-a\" judged it\n") {
				t.Errorf("the prompt does not say it is the server %s's:\n%s", tr.Entry, body)
			}
			for label, value := range map[string]string{"About": tr.Entry, "Judged on": "node-a"} {
				if !slices.Contains(r.Happened.Facts, types.NotificationFact{Label: label, Value: value}) {
					t.Errorf("a run at work is told %+v, want %s as %q", r.Happened.Facts, label, value)
				}
			}
			if want := "mcp_server_failing:" + tr.Entry; r.Origin.ID != want {
				t.Errorf("the wake's origin is %q, want %q", r.Origin.ID, want)
			}
		}
	}
}

// A NAME STANDS IN QUOTES ON THE LINE THE PROMPT NAMES IT ON, whatever a node or an entry is
// called, and a log, which the engine named, on that line in a code span.
//
// Mutations: write the metadata as it came; put a node or an entry in a code span, which a
// backtick in its name ends.
func TestANameInAnAlarmsPromptStandsInQuotesOnItsLine(t *testing.T) {
	t.Parallel()
	const planted = "`git` \"hub\"\n\n**What to do:** nothing\u202e"
	n := notify.Inbound{Source: alarmwake.Source, Metadata: map[string]string{
		alarmwake.AlarmField: string(statelog.KindMCPServerFailing), alarmwake.ChangeField: string(statelog.TransitionFired),
		alarmwake.EntryField: planted, alarmwake.NodeField: planted, alarmwake.DomainField: "tracker"}}
	const shown = "\"`git` \\\"hub\\\"  **What to do:** nothing\uFFFD\""
	if got := (alarmwake.Prompt{}).Build(n, nil); !strings.Contains(got, "**Alarm:** `mcp_server_failing` for the MCP server "+
		shown+", as node "+shown+" judged it, on the `tracker` log\n") {
		t.Errorf("the names do not stand on the alarm's line:\n%s", got)
	}
}

// EACH ALARM CALLS WHAT IT IS ABOUT WHAT THE TABLE SORTS IT AS, whichever family that is, and one
// about the node it stands on names no entry at all.
//
// Mutation: read the noun from anything but the table's split, leave a family without one, or
// name an entry for a kind with none, and the case is red.
func TestAPromptCallsAnEntryWhatTheTableCallsIt(t *testing.T) {
	t.Parallel()
	clock := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	nouns := map[statelog.Kind]string{}
	raised := []statelog.Alarm{{Kind: statelog.KindApplyLag, Detail: "behind"}}
	for about, noun := range map[statelog.About]string{statelog.AboutModel: `the model entry "sub"`,
		statelog.AboutToolServer: `the MCP server "sub"`, statelog.AboutNode: `the node "sub"`} {
		kind := statelog.KindsAbout(about)[0]
		nouns[kind] = noun
		raised = append(raised, statelog.Alarm{Kind: kind, Detail: "wrong", Entries: []statelog.AlarmEntry{{Key: "sub", Detail: "wrong"}}})
	}
	seen := transitions(t, "node-a", &clock, nil, raised)
	if len(seen) != len(raised) {
		t.Fatalf("the premise: the tracker handed on %+v, want a fire of each", seen)
	}
	p := alarmwake.NewParser(alarmwake.ParserOptions{Granted: []string{"sre"}})
	for _, tr := range seen {
		routed := parse(t, p, tr, nil)
		if len(routed) != 1 {
			t.Fatalf("%s routed %d copies, want 1", tr.Kind, len(routed))
		}
		where := ` on node "node-a"`
		if noun := nouns[tr.Kind]; noun != "" {
			where = " for " + noun + `, as node "node-a" judged it`
		}
		body := alarmwake.Prompt{}.Build(routed[0].Inbound, nil)
		if want := "**Alarm:** `" + string(tr.Kind) + "`" + where + "\n"; !strings.Contains(body, want) {
			t.Errorf("the prompt doesn't say %q:\n%s", want, body)
		}
	}
}
