package worklet_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/worklet"
)

// EVERY RECIPIENT IS TOLD WHY, AND THE REASONS DO NOT LEAK INTO EACH OTHER.
//
// The copies of one record share a metadata map unless one is made, so writing
// in place gives every recipient the last reason rendered: the mentioned person
// is told they are watching. The prompt renders those as an ask and as news.
func TestEveryRecipientCarriesItsOwnReason(t *testing.T) {
	t.Parallel()
	record := parseRecord(&worklet.Notify{
		Kind:    worklet.ChangeComment,
		Excerpt: "can you look at this",
		Snapshot: worklet.Snapshot{
			Key: "ENG-1", Project: "ENG", Title: "wire it",
			Status: worklet.StatusInProgress, Assignee: "cy",
			CommentAuthorKind:  worklet.AuthorHuman,
			ThreadParticipants: []string{"di"},
			// A WATCHER, so a person's comment that names nobody reaches
			// three seats under three reasons (ADR-0113: one naming
			// somebody would wake that somebody alone).
			Watchers: []string{"bo"},
		},
	})

	routed, err := worklet.NewParser(worklet.ParserOptions{}).Parse(
		t.Context(), delivery(t, record), registry(t, "ana", "bo", "cy", "di"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	reasons := map[string]string{}
	for _, r := range routed {
		reasons[r.To.Handle] = r.Metadata[worklet.MetaVia]
		// THE TURN EACH WAKES IS FILED UNDER THE ITEM, under that seat's
		// own reason.
		if r.Origin != (types.TriggerOrigin{Kind: types.OriginWorkItem, ID: "ENG-1",
			Reason: r.Metadata[worklet.MetaVia]}) {
			t.Errorf("%s's wake names origin %+v, want ENG-1 under its reason",
				r.To.Handle, r.Origin)
		}
	}
	want := map[string]string{
		"bo": string(worklet.ReasonWatcher),
		"cy": string(worklet.ReasonAssignee),
		"di": string(worklet.ReasonThread),
	}
	for handle, reason := range want {
		if reasons[handle] != reason {
			t.Errorf("%s was told %q and the reason is %q — the prompt renders "+
				"a mention as an ask and a watch as news, so a reason that "+
				"leaked from another copy asks the wrong person for something",
				handle, reasons[handle], reason)
		}
	}
	if _, woken := reasons["ana"]; woken {
		t.Error("the actor was woken about their own comment")
	}
}

// A NOTICE SAYS WHO WROTE THE CHANGE, BY THE RECORD'S OWN KIND.
//
// The actor is a seat's handle, a credential's login or a node's name, spelled
// alike, and the woken turn decides from the kind whose errand it is: a
// colleague's comment is the colleague's, the engine's repair nobody's. Named by
// the actor alone, each reads as a stranger. An agent's write made in a turn
// somebody woke names them too, and the woken turn works for them (ADR-0109).
//
// Mutation: leave the record's carrier off the writer the parser builds, and
// the agent's write made for ada wakes its seat for the agent.
func TestANoticeSaysWhoWroteTheChangeByTheRecordsKind(t *testing.T) {
	t.Parallel()
	ada := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "ada"}
	for _, c := range []struct {
		actor string
		kind  worklet.AuthorKind
		apps  []iam.Grant
		// carrier is whom the record says it was written for.
		carrier *types.WorkingFor
		want    types.NotificationWriter
	}{
		{"ana", worklet.AuthorHuman, nil, nil, types.NotificationWriter{Kind: iam.ActorHuman, Seat: "ana"}},
		{"bo", worklet.AuthorAgent, nil, nil, types.NotificationWriter{Kind: iam.ActorAgent, Seat: "bo"}},
		// AN AGENT'S WRITE MADE IN A TURN ADA WOKE wakes its seat for ada
		// (ADR-0109).
		{"bo", worklet.AuthorAgent, nil, ada,
			types.NotificationWriter{Kind: iam.ActorAgent, Seat: "bo", WorkingFor: ada}},
		// A CREDENTIAL ACTING AS NO SEAT, by its login and with the apps the
		// node that took its write recorded for it (ADR-0109).
		{"token:ci", worklet.AuthorOperator, []iam.Grant{iam.GrantWorklet}, nil,
			types.NotificationWriter{Kind: iam.ActorOperator, Login: "token:ci",
				Apps: []iam.Grant{iam.GrantWorklet}}},
		// A NODE NAMED LIKE A SEAT is still the engine.
		{"bo", worklet.AuthorSystem, nil, nil, types.NotificationWriter{Kind: iam.ActorSystem}},
	} {
		// THE COMMENT ASKS cy BY NAME, so it wakes cy whoever wrote it:
		// unnamed, only a person's comment asks the assignee anything
		// (ownerAsked), and the writer of a notice that wakes nobody is never read.
		record := parseRecord(&worklet.Notify{
			Kind: worklet.ChangeComment, Excerpt: "can you look at this",
			Mentions: []string{"cy"},
			Snapshot: worklet.Snapshot{Key: "ENG-1", Project: "ENG", Assignee: "cy",
				CommentAuthorKind: c.kind, CommentAsks: ptr(true)},
		})
		record.Actor, record.ActorKind, record.ActorApps = c.actor, c.kind, c.apps
		record.WorkingFor = c.carrier
		routed, err := worklet.NewParser(worklet.ParserOptions{}).Parse(
			t.Context(), delivery(t, record), registry(t, "ana", "bo", "cy"))
		if err != nil || len(routed) != 1 {
			t.Fatalf("Parse = (%d, %v), want cy's one wake", len(routed), err)
		}
		if got := routed[0].Writer; got == nil || !reflect.DeepEqual(*got, c.want) {
			t.Errorf("a %s write by %s names its writer %+v, want %+v",
				c.kind, c.actor, got, c.want)
		}
	}
}

// A HANDLE THAT IS NO LONGER A SEAT IS DROPPED, NOT ROUTED.
//
// A notification addressed to nobody is one nothing reports: it leaves the
// spine, finds no party, and disappears — so the person who was supposed to
// hear about the change learns nothing and no error names them.
func TestAHandleThatIsNoLongerASeatIsDropped(t *testing.T) {
	t.Parallel()
	record := parseRecord(&worklet.Notify{
		Kind: worklet.ChangeComment,
		Snapshot: worklet.Snapshot{
			Key: "ENG-1", Project: "ENG", Assignee: "somebody-who-left",
			CommentAuthorKind:  worklet.AuthorHuman,
			ThreadParticipants: []string{"di"},
		},
	})
	routed, err := worklet.NewParser(worklet.ParserOptions{}).Parse(
		t.Context(), delivery(t, record), registry(t, "ana", "di"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	for _, r := range routed {
		if r.To.Handle == "somebody-who-left" {
			t.Fatal("a notification was routed to a handle that is no longer " +
				"a seat, which nothing downstream reports")
		}
	}
	if len(routed) != 1 || routed[0].To.Handle != "di" {
		t.Fatalf("the change reached %v, and the thread participant who is "+
			"still here should have been told", routed)
	}
}

// THE WAKE ID IS DERIVED FROM THE RECORD AND THE RECIPIENT.
//
// The feed's claim fails open, so this catches the redelivery that slips
// through: with a random id neither the inbox nor the completion ledger sees
// the pair, and the seat is woken twice about one change.
func TestTheWakeIdIsDerivedAndStable(t *testing.T) {
	t.Parallel()
	record := parseRecord(&worklet.Notify{
		Kind: worklet.ChangeComment,
		Snapshot: worklet.Snapshot{
			Key: "ENG-1", Project: "ENG", ThreadParticipants: []string{"di", "bo"},
			CommentAuthorKind: worklet.AuthorHuman,
		},
	})
	parser := worklet.NewParser(worklet.ParserOptions{})
	first, err := parser.Parse(t.Context(), delivery(t, record),
		registry(t, "ana", "bo", "di"))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	again, err := parser.Parse(t.Context(), delivery(t, record),
		registry(t, "ana", "bo", "di"))
	if err != nil {
		t.Fatalf("Parse again: %v", err)
	}
	if len(first) != len(again) || len(first) == 0 {
		t.Fatalf("one record parsed to %d and then %d copies", len(first), len(again))
	}
	seen := map[string]bool{}
	for i := range first {
		if first[i].WakeID != again[i].WakeID {
			t.Fatalf("%s's wake id changed between two deliveries of one "+
				"record — a redelivery that slips the feed's claim would wake "+
				"them twice, and neither the inbox nor the ledger could see it",
				first[i].To.Handle)
		}
		if seen[first[i].WakeID.String()] {
			t.Fatalf("two recipients share one wake id, so the inbox collapses " +
				"one person's wake into another's")
		}
		seen[first[i].WakeID.String()] = true
	}
}

// NO WAKE IS STAMPED WITH ITS RECORD'S AUTHORED INSTANT, its writer's clock:
// each takes its delivery's, the log's broker instant, which every redelivery
// reproduces and the log orders by (notify.Routed.WakeAt).
//
// Mutation: stamp the record's CreatedAt again, and it goes red.
func TestAWakeTakesItsDeliverysInstant(t *testing.T) {
	t.Parallel()
	record := parseRecord(&worklet.Notify{
		Kind: worklet.ChangeComment,
		Snapshot: worklet.Snapshot{
			Key: "ENG-1", Project: "ENG", ThreadParticipants: []string{"di", "bo"},
			CommentAuthorKind: worklet.AuthorHuman,
		},
	})
	routed, err := worklet.NewParser(worklet.ParserOptions{}).Parse(t.Context(),
		delivery(t, record), registry(t, "ana", "bo", "di"))
	if err != nil || len(routed) == 0 {
		t.Fatalf("Parse = (%d, %v)", len(routed), err)
	}
	if record.CreatedAt.IsZero() {
		t.Fatal("the premise: the record carries an authored instant")
	}
	for _, r := range routed {
		if !r.WakeAt.IsZero() {
			t.Errorf("%s's wake is stamped %s, want none, for its delivery's broker instant",
				r.To.Handle, r.WakeAt)
		}
	}
}

// A RELAYED RECORD A NEWER BUILD WROTE IS DEFERRED TO A PEER THAT READS IT, on
// the parser's side of the relay as on the feed's.
//
// Whichever node wins the delivery parses the wake a newer node's feed relayed.
// Refused, the notify service acks it on the one group every node takes
// inbound mail from and the wake is lost to the fleet; deferred, it goes to a
// peer on the newer build.
//
// Mutation: return the decode's error as it is, and no deferral reaches the
// service.
func TestARelayedRecordANewerBuildWroteIsDeferredToAPeer(t *testing.T) {
	t.Parallel()
	w := delivery(t, parseRecord(&worklet.Notify{Kind: worklet.ChangeStatus,
		Snapshot: worklet.Snapshot{Key: "ENG-1", Project: "ENG", Assignee: "cy"}}))
	w.Body["v"] = worklet.RecordVersion + 1

	_, err := worklet.NewParser(worklet.ParserOptions{}).Parse(t.Context(), w,
		registry(t, "ana", "cy"))
	var deferral *notify.Deferral
	if !errors.As(err, &deferral) || deferral.Reason != notify.DeferNewerRecord {
		t.Fatalf("a relayed record a newer build wrote answered %v, want it deferred "+
			"to a peer on that build (%s)", err, notify.DeferNewerRecord)
	}
}

func parseRecord(n *worklet.Notify) worklet.MutationRecord {
	return worklet.MutationRecord{
		RecordEnvelope: worklet.RecordEnvelope{
			V: worklet.RecordVersion, OpID: "op-1",
			Subject: worklet.TaskSubject("t-1"), Op: worklet.OpPatch,
			CreatedAt: time.Unix(1_700_000_000, 0).UTC(), Writer: "node-a",
			Scope: worklet.ScopeSet{Subject: true, Container: "ENG"},
		},
		Mutation: json.RawMessage(`{}`), Actor: "ana",
		ActorKind: worklet.AuthorHuman, Notify: n,
	}
}

func delivery(t *testing.T, record worklet.MutationRecord) types.RawWebhook {
	t.Helper()
	payload, err := record.Encode()
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return types.RawWebhook{Body: body}
}

func registry(t *testing.T, handles ...string) *notify.Registry {
	t.Helper()
	o := &org.Organization{Name: "nimbus"}
	for _, handle := range handles {
		o.Roles = append(o.Roles, &org.Role{
			Name: strings.ToUpper(handle), DeclaredHandle: handle,
		})
	}
	o.Normalize()
	return notify.NewRegistry(o, nil)
}

// A WOKEN SEAT READS THE WHOLE COMMENT, NOT THE CARD'S EXCERPT: a review cut at
// MaxExcerpt is one whose "but" never arrived. A stated excerpt (a hand-off's
// reason), never derived from the payload, is shown as itself.
func TestAWokenSeatReadsTheWholeComment(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("Looks good overall. ", 60) + "BUT the migration is missing."
	wake := worklet.Wake{
		Kind:    worklet.ChangeComment,
		Comment: &worklet.Comment{ID: "c-1", Body: long, Author: "ana", AuthorKind: worklet.AuthorHuman},
		After:   worklet.Task{ID: "t-1", Key: "ENG-1", Project: "ENG", Assignee: "bo"},
	}.Notify(nil)
	if wake == nil || !strings.HasSuffix(wake.Excerpt, "…") {
		t.Fatal("the fixture must produce a cut card excerpt")
	}
	record := parseRecord(wake)
	payload, err := json.Marshal(map[string]any{"comment": worklet.Comment{ID: "c-1", Body: long, Author: "ana"}})
	if err != nil {
		t.Fatal(err)
	}
	record.Mutation = payload
	routed, err := worklet.NewParser(worklet.ParserOptions{}).Parse(
		t.Context(), delivery(t, record), registry(t, "ana", "bo"))
	if err != nil || len(routed) == 0 {
		t.Fatalf("Parse: %d routed, %v", len(routed), err)
	}
	if routed[0].Body != long {
		t.Fatalf("the woken seat read %d bytes of a %d-byte comment", len(routed[0].Body), len(long))
	}

	// A STATED EXCERPT IS SHOWN AS ITSELF: it was not cut from the payload.
	stated := parseRecord(&worklet.Notify{
		Kind: worklet.ChangeComment, Excerpt: "handing this to bo: he owns the schema",
		Snapshot: worklet.Snapshot{
			Key: "ENG-1", Project: "ENG", Assignee: "bo",
			CommentAuthorKind: worklet.AuthorHuman,
		},
	})
	stated.Mutation = payload
	routed, err = worklet.NewParser(worklet.ParserOptions{}).Parse(
		t.Context(), delivery(t, stated), registry(t, "ana", "bo"))
	if err != nil || len(routed) == 0 {
		t.Fatalf("Parse: %d routed, %v", len(routed), err)
	}
	if routed[0].Body != "handing this to bo: he owns the schema" {
		t.Fatalf("a stated excerpt was replaced: %q", routed[0].Body)
	}
}

// A FLOW NOTICE WRITES A ZERO INSTANT AS NONE. The estate's wire carries a
// pointer at the zero instant as nil, so a notice parsed on either side of it
// must read alike: both write no instant, and a real one writes itself.
// Mutation: render a pointer at the zero instant as the year one and it fails.
func TestAFlowNoticeWritesAZeroInstantAsNone(t *testing.T) {
	t.Parallel()
	zero, since := time.Time{}, time.Date(2026, 11, 19, 6, 0, 0, 0, time.UTC)
	metadata := func(at, until *time.Time) map[string]string {
		t.Helper()
		record := parseRecord(&worklet.Notify{Kind: worklet.ChangeFlow, Snapshot: worklet.Snapshot{
			Key: "ENG-1", Project: "ENG", Title: "wire it", Status: worklet.StatusInProgress,
			Assignee: "cy", Flow: &worklet.FlowNotice{ID: "k", Told: "lee", Role: worklet.FlowToldLead,
				State: worklet.FlowStuck, Since: at, Until: until}}})
		routed, err := worklet.NewParser(worklet.ParserOptions{}).Parse(
			t.Context(), delivery(t, record), registry(t, "cy", "lee"))
		if err != nil || len(routed) != 1 || routed[0].To.Handle != "lee" {
			t.Fatalf("the flow notice routed %+v (%v), want the lead alone", routed, err)
		}
		return routed[0].Metadata
	}
	absent, zeroed := metadata(nil, nil), metadata(&zero, &zero)
	for _, key := range []string{worklet.MetaFlowSince, worklet.MetaFlowUntil} {
		if absent[key] != "" || zeroed[key] != "" {
			t.Errorf("%s reads %q absent and %q at the zero instant, want both empty",
				key, absent[key], zeroed[key])
		}
	}
	if got := metadata(&since, nil)[worklet.MetaFlowSince]; got != "2026-11-19T06:00:00Z" {
		t.Errorf("a real instant reads %q", got)
	}
}
