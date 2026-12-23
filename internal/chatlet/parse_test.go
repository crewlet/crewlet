package chatlet_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/changefeed"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
)

// THE WAKE PATH, END TO END: a committed record becomes one notification per
// seat it concerned.
//
// The feed and the parser are two halves of one contract and neither can be
// checked alone — the feed decides WHAT to relay and the parser decides WHO it
// is for by reading that same relayed record. So every case below routes
// through BOTH, and the record they are given is one the shipped writer
// produced rather than one this file made up. A test that built the parser's
// input by hand would agree with itself while the two halves spoke different
// shapes, which is exactly what happened to the knowledge base's feed: every
// delivery decoded cleanly into a change with no page id, and every page
// notification in the company was dropped one line later.

// company is the roster as the notification spine sees it: every handle is a
// seat, and the ones named as people are the `kind: human` ones.
func company(t *testing.T, handles []string, people ...string) *notify.Registry {
	t.Helper()
	human := map[string]bool{}
	for _, h := range people {
		human[h] = true
	}
	o := &org.Organization{Name: "nimbus"}
	for _, handle := range handles {
		role := &org.Role{Name: strings.ToUpper(handle), DeclaredHandle: handle}
		if human[handle] {
			role.Kind = org.KindHuman
		}
		o.Roles = append(o.Roles, role)
	}
	o.Normalize()
	return notify.NewRegistry(o, nil)
}

// wakes runs one committed record through the feed and then the parser, which
// is the whole inbound path a node actually executes.
func wakes(t *testing.T, rec chatlet.MutationRecord, reg *notify.Registry) []notify.Routed {
	t.Helper()
	delivery, wake := translate(t, wakeRecord(t, rec))
	if !wake {
		t.Fatal("the feed declined to relay a record that carries a routing " +
			"snapshot, so the parser was never asked who it was for")
	}
	routed, err := chatlet.NewParser().Parse(t.Context(),
		types.RawWebhook{Body: delivery.Body}, reg)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return routed
}

// ONE MESSAGE MAKES ONE WAKE PER HANDLE, EACH WITH ITS OWN DERIVED ID.
//
// A message may concern several seats (one named, one following, one who
// started the thread), each a separate turn on a separate node. The id is
// DERIVED so a redelivery is recognisable: the feed's claim is the first dedupe
// layer and FAILS OPEN by design (an unreachable coordination store must not
// silently stop notifications), so something else must catch what slips through.
//
// PER RECIPIENT is the whole of it: one id shared by all would deliver the
// first wake and deduplicate the rest away, so the named seat hears nothing and
// nothing reports it.
func TestOneRecordMakesOneWakePerHandleWithIdsOfTheirOwn(t *testing.T) {
	t.Parallel()
	rec := aPost()
	rec.Notify.Recipients = []chatlet.Recipient{
		{Handle: "eng", Reason: chatlet.ReasonMention},
		{Handle: "ops", Reason: chatlet.ReasonFollowAll},
		{Handle: "qa", Reason: chatlet.ReasonReply},
	}
	rec.Notify.ThreadRoot = "msg-0"

	routed := wakes(t, rec, company(t, []string{"jane", "eng", "ops", "qa"}))
	if len(routed) != 3 {
		t.Fatalf("a message concerning three seats woke %d: %+v",
			len(routed), routed)
	}
	for _, r := range routed {
		if r.Comment == nil {
			t.Errorf("the message is not declared a comment to %s, so it reaches no run", r.To.Handle)
		}
	}

	// NOR IS AN EDIT ONE: a run told the new words alone would not know they
	// replace what it read.
	edited := aPost()
	edited.Op, edited.Notify = chatlet.OpEdit, rec.Notify
	for _, r := range wakes(t, edited, company(t, []string{"jane", "eng", "ops", "qa"})) {
		if r.Comment != nil {
			t.Errorf("an edited message is declared a comment to %s", r.To.Handle)
		}
	}

	seen := map[string]bool{}
	ids := map[string]bool{}
	for _, r := range routed {
		if seen[r.To.Handle] {
			t.Errorf("%s was woken twice by one message — a handle appears "+
				"once, under the first reason that names it", r.To.Handle)
		}
		seen[r.To.Handle] = true
		if r.WakeID == uuid.Nil {
			t.Errorf("%s's wake carries no derived id, so nothing downstream "+
				"can recognise a redelivery of it", r.To.Handle)
		}
		if want := changefeed.WakeID(rec.OpID, r.To.Handle); r.WakeID != want {
			t.Errorf("%s's wake id is %s, want the one derived from the "+
				"record's own operation id and this handle — the inbox and "+
				"the completion ledger recompute it to recognise a duplicate",
				r.To.Handle, r.WakeID)
		}
		if ids[r.WakeID.String()] {
			t.Errorf("two recipients share wake id %s, so the second wake is "+
				"deduplicated away and that seat is never told", r.WakeID)
		}
		ids[r.WakeID.String()] = true
	}
	for _, handle := range []string{"eng", "ops", "qa"} {
		if !seen[handle] {
			t.Errorf("%s was named on the record and woken by nobody", handle)
		}
	}
}

// THE PARSER AND THE WRITE PATH ROUTE ONE RECORD THE SAME WAY.
//
// The routing arithmetic is ONE function set, not two implementations that
// agree today: the decide resolves the recipients in its snapshot onto the
// record, and the parser resolves them again on another node, minutes later.
// Both call [chatlet.Candidates] and [chatlet.Route]. Were they to disagree, a
// seat would be listed as concerned and woken by nobody, with no error.
//
// The record is written by the SHIPPED writer against a real broker and
// applier, so the parser reads what a company actually puts on its log.
func TestTheParserWakesExactlyTheSeatsTheWriterRouted(t *testing.T) {
	t.Parallel()
	r := newWriteRound(t, agents().withPeople("jane", "sarah"))
	room := r.room(person("jane"), "launch", "eng", "ops", "sarah")
	if _, err := r.store.Post(t.Context(), keyed(person("jane"), requested("k-1")), room.Channel.ID,
		chatlet.NewMessage{
			Body:     "@eng @sarah where are we?",
			Mentions: []string{"eng", "sarah"}}); err != nil {
		t.Fatalf("post: %v", err)
	}
	r.drain()
	rec := r.lastRecord()
	if rec.Notify == nil {
		t.Fatal("a message anybody can answer carried no routing snapshot")
	}

	reg := company(t, []string{"jane", "eng", "ops", "sarah"}, "jane", "sarah")
	routed := wakes(t, rec, reg)

	// THE RECORD'S OWN SET, which the decide computed, against the
	// parser's. Same handles, same reasons, same order.
	want := rec.Notify.Recipients
	if len(want) == 0 {
		t.Fatal("control: the writer routed nobody, so the comparison below " +
			"would hold for a parser that woke nobody either")
	}
	if len(routed) != len(want) {
		t.Fatalf("the writer routed %+v and the parser woke %d seats: %+v",
			want, len(routed), routed)
	}
	for i, r := range routed {
		if r.To.Handle != want[i].Handle {
			t.Errorf("wake %d went to %q and the record says %q",
				i, r.To.Handle, want[i].Handle)
		}
		if got := r.Inbound.Metadata[notify.FollowReasonField]; got != string(want[i].Reason) {
			t.Errorf("%s was woken as %q and the record says %q — the reason "+
				"decides whether they owe an answer", r.To.Handle, got,
				want[i].Reason)
		}
		// AND THE TURN IT WAKES IS FILED UNDER THE MESSAGE, under this
		// seat's own reason, so the message finds the turn it started.
		origin := types.TriggerOrigin{Kind: types.OriginChatMessage,
			ID: r.Inbound.Metadata[notify.MessageIDField], Reason: string(want[i].Reason)}
		if r.Inbound.Origin != origin || origin.ID == "" {
			t.Errorf("%s's wake names origin %+v, want %+v", r.To.Handle,
				r.Inbound.Origin, origin)
		}
	}
	for _, r := range routed {
		if r.To.Handle == "jane" {
			t.Error("jane was woken about her own message")
		}
		if r.To.Handle == "sarah" {
			t.Error("sarah is a person and was woken: a wake runs a TURN, so " +
				"routing one to a human spends a model call answering on " +
				"their behalf")
		}
	}
}

// A WOKEN SEAT READS THE WHOLE MESSAGE, never the card's excerpt of it.
//
// The excerpt is a preview cut at [chatlet.MaxExcerpt] for a list of notices; a
// message may run to [chatlet.MaxBody], and the wake prompt is the one thing the
// seat acts on. A top-level message has no thread for the turn-start prefetch
// to read the rest back from, so a seat handed the excerpt answers the first
// six hundred bytes as though they were all of it — and never reads the "but"
// at the end. Both ops that wake anybody are held: the post, and the edit
// that names a seat the first draft did not.
func TestAWokenSeatReadsTheWholeMessageRatherThanItsExcerpt(t *testing.T) {
	t.Parallel()
	r := newWriteRound(t, agents().withPeople("jane"))
	room := r.room(person("jane"), "launch", "eng", "ops")
	reg := company(t, []string{"jane", "eng", "ops"}, "jane")

	long := "@eng " + strings.Repeat("The rollout plan looks right to me.\n", 40) +
		"BUT step four deletes prod."
	if len(long) <= chatlet.MaxExcerpt {
		t.Fatalf("control: the message is %d bytes, inside the %d-byte excerpt, "+
			"so the excerpt would be the whole of it", len(long), chatlet.MaxExcerpt)
	}
	said, err := r.store.Post(t.Context(), keyed(person("jane"), requested("k-long")), room.Channel.ID,
		chatlet.NewMessage{Body: long, Mentions: []string{"eng"}})
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	r.drain()
	routed := wakes(t, r.lastRecord(), reg)
	if len(routed) != 1 || routed[0].To.Handle != "eng" {
		t.Fatalf("the post woke %+v, want eng alone", routed)
	}
	if got := routed[0].Inbound.Body; got != long {
		t.Fatalf("eng was woken with %d bytes of a %d-byte message", len(got), len(long))
	}

	edited := long + " @ops please check before Friday."
	if _, err := r.store.Edit(t.Context(), keyed(person("jane"), requested("k-long-edit")), room.Channel.ID,
		said.Message.ID, chatlet.EditMessage{
			Body:     edited,
			Mentions: []string{"eng", "ops"}}); err != nil {
		t.Fatalf("edit: %v", err)
	}
	r.drain()
	routed = wakes(t, r.lastRecord(), reg)
	if len(routed) != 1 || routed[0].To.Handle != "ops" {
		t.Fatalf("the edit woke %+v, want ops alone — the one handle it added", routed)
	}
	if got := routed[0].Inbound.Body; got != edited {
		t.Fatalf("ops was woken by the edit with %d bytes of a %d-byte message",
			len(got), len(edited))
	}
}

// A ROSTER THE PARSER CANNOT SEE ROUTES NOBODY.
//
// Without it the parser cannot tell a seat the company still has from one it
// does not, nor a person from an agent — and both answers are required before
// anybody is woken. Waking everybody the record named would run a turn on a
// human's behalf and on behalf of seats that no longer exist.
//
// The pair is the point: the same record with a roster wakes somebody, so this
// is a statement about the missing roster rather than about the record.
func TestAParserWithNoRosterWakesNobody(t *testing.T) {
	t.Parallel()
	rec := aPost()
	if got := wakes(t, rec, company(t, []string{"jane", "eng"})); len(got) != 1 {
		t.Fatalf("control: the record woke %+v, want eng alone", got)
	}
	delivery, _ := translate(t, wakeRecord(t, rec))
	routed, err := chatlet.NewParser().Parse(t.Context(),
		types.RawWebhook{Body: delivery.Body}, nil)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(routed) != 0 {
		t.Errorf("a parser with no roster woke %+v", routed)
	}
}

// EVERY KEY A READER SOMEWHERE ELSE DEPENDS ON IS STAMPED.
//
// A chat notification travels as a map, each key a contract between this parser
// and a reader in another package (coalescer, working indicator, reply
// obligation, prompt, self-action guard). Spelled at one end only, the reader
// gets "" and answers as though the message had nothing to say, and nothing
// fails or logs.
//
// PRESENCE, NOT CONTENT, for the required set: the thread key is stamped even
// when empty on a top-level message, since an absent key and an empty one are
// the same to every reader and a check cannot see the difference afterwards.
func TestTheParserStampsEveryKeyItsReadersDependOn(t *testing.T) {
	t.Parallel()
	rec := aPost()
	routed := wakes(t, rec, company(t, []string{"jane", "eng"}))
	if len(routed) != 1 {
		t.Fatalf("the record woke %+v, want eng alone", routed)
	}
	meta := routed[0].Inbound.Metadata

	for _, key := range notify.RequiredChatKeys() {
		if _, ok := meta[key]; !ok {
			t.Errorf("the wake does not stamp %q, so whoever reads it gets "+
				"an empty string and cannot tell that from a message that "+
				"genuinely said nothing", key)
		}
	}
	for key, want := range map[string]string{
		notify.TransportField:    chatlet.Source,
		notify.ChannelField:      "room-1",
		notify.ChannelTypeField:  string(chatlet.KindPublic),
		notify.ChannelKindField:  string(types.ChannelPublic),
		notify.ChannelNameField:  "launch",
		notify.MessageIDField:    "msg-1",
		notify.ThreadField:       "",
		notify.ThreadAnchorField: "msg-1",
		notify.UserField:         "jane",
		notify.ActorField:        "jane",
		notify.FollowReasonField: string(chatlet.ReasonMention),
		chatlet.MetaAuthorKind:   string(chatlet.AuthorHuman),
		chatlet.MetaAddressed:    "true",
	} {
		if got := meta[key]; got != want {
			t.Errorf("%s is %q, want %q", key, got, want)
		}
	}
	// A TOP-LEVEL MESSAGE RODE NO FOLLOW, so the key that says why the
	// seat is in the thread must be absent rather than empty: its presence
	// used to be read as an obligation, and a thread a seat had merely
	// spoken in once then obliged it to answer every later message for
	// ever.
	if _, ok := meta[notify.FollowingField]; ok {
		t.Errorf("a top-level mention was stamped as riding a thread follow")
	}
}

// A REPLY THAT RODE A STANDING ARRANGEMENT SAYS WHICH ONE.
//
// [notify.FollowingField] is why the seat is in this THREAD at all, which is
// the only answer a later reply has once the message that named it has
// scrolled away. It carries the REASON and never a bare "true": a follow is
// not an ask, and which follow decides whether the reply obliges an answer.
func TestAReplyStampsWhyTheSeatIsInTheThread(t *testing.T) {
	t.Parallel()
	rec := aPost()
	rec.Notify.ThreadRoot = "msg-0"
	rec.Notify.Recipients = []chatlet.Recipient{
		{Handle: "eng", Reason: chatlet.ReasonFollow},
		{Handle: "ops", Reason: chatlet.ReasonMention},
	}
	routed := wakes(t, rec, company(t, []string{"jane", "eng", "ops"}))

	for _, r := range routed {
		meta := r.Inbound.Metadata
		if meta[notify.ThreadAnchorField] != "msg-0" {
			t.Errorf("%s's reply anchors on %q, want the thread's own root — "+
				"the anchor is where a reply GOES, and the working indicator "+
				"raises on the same value", r.To.Handle,
				meta[notify.ThreadAnchorField])
		}
		switch r.To.Handle {
		case "eng":
			if meta[notify.FollowingField] != string(chatlet.ReasonFollow) {
				t.Errorf("a follower's reply says it is in the thread for "+
					"%q", meta[notify.FollowingField])
			}
		case "ops":
			if _, ok := meta[notify.FollowingField]; ok {
				t.Errorf("being named in THIS message was stamped as a " +
					"standing follow, which would address every later reply " +
					"in the thread for ever")
			}
		}
	}
}

// THE ROOM'S OWN KIND AND THE CANONICAL ONE ARE BOTH STAMPED, AND THEY ARE
// DIFFERENT FACTS.
//
// The raw kind is this domain's word, read only against the rule this domain
// declared. The canonical one is the cross-backend shape, read by consumers
// that must compare a Chatlet room with a Slack channel — and the mapping
// belongs in the only code that knows what a unit room is.
//
// AN UNKNOWN KIND IS UNKNOWN rather than being guessed into one of the four:
// the canonical value is a closed set a consumer switches on, and a kind a
// newer peer wrote has no place in it.
func TestAWakeCarriesBothTheRoomsOwnKindAndTheCanonicalOne(t *testing.T) {
	t.Parallel()
	for kind, want := range map[chatlet.Kind]types.ChannelKind{
		chatlet.KindDM:                  types.ChannelDM,
		chatlet.KindGroup:               types.ChannelGroup,
		chatlet.KindPrivate:             types.ChannelGroup,
		chatlet.KindPublic:              types.ChannelPublic,
		chatlet.KindUnit:                types.ChannelPublic,
		chatlet.Kind("something-newer"): types.ChannelUnknown,
	} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			rec := aPost()
			rec.Notify.ChannelKind = kind
			routed := wakes(t, rec, company(t, []string{"jane", "eng"}))
			if len(routed) != 1 {
				t.Fatalf("the record woke %+v", routed)
			}
			meta := routed[0].Inbound.Metadata
			if meta[notify.ChannelTypeField] != string(kind) {
				t.Errorf("the room's own kind is stamped as %q",
					meta[notify.ChannelTypeField])
			}
			if got := meta[notify.ChannelKindField]; got != string(want) {
				t.Errorf("the canonical kind is %q, want %q", got, want)
			}
		})
	}
}

// A RECORD WRITTEN BEFORE THE ANSWERER STILL TRANSLATES AND STILL WAKES.
//
// The chat log holds records an earlier build wrote, whose snapshot named the
// fallback seat under `lead` and routed it as `lead_fallback`. The feed naks a
// record it cannot translate, and a nak comes back for ever and holds every
// wake behind it, so such a record must decode, relay and parse. It routes
// differently: `lead` is no field here and is passed over, and `lead_fallback`
// is an unknown reason, still a wake, carried unaddressed.
//
// Mutation: refuse an unknown reason in the parser, or decode the snapshot
// strictly, and this fails.
func TestARecordWrittenBeforeTheAnswererStillTranslates(t *testing.T) {
	t.Parallel()
	rec := aPost()
	rec.Notify.ChannelKind = chatlet.KindUnit
	payload, err := chatlet.Encode(rec)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(payload, &raw); err != nil {
		t.Fatalf("read the encoded record: %v", err)
	}
	snapshot, _ := raw["notify"].(map[string]any)
	if snapshot == nil {
		t.Fatalf("the encoded record carries no snapshot: %s", payload)
	}
	// THE OLD SHAPE, written as an earlier build wrote it.
	snapshot["lead"] = "eng-lead"
	snapshot["recipients"] = []any{map[string]any{"h": "eng-lead", "r": "lead_fallback"}}
	old, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("encode the old shape: %v", err)
	}

	delivery, wake := translate(t, changefeed.Record{Payload: old, Key: rec.Subject.Wire()})
	if !wake {
		t.Fatal("the feed declined to relay a record an earlier build wrote")
	}
	routed, err := chatlet.NewParser().Parse(t.Context(),
		types.RawWebhook{Body: delivery.Body}, company(t, []string{"jane", "eng-lead"}))
	if err != nil {
		t.Fatalf("an earlier build's record does not parse, which the feed would "+
			"nak for ever: %v", err)
	}
	if len(routed) != 1 || routed[0].To.Handle != "eng-lead" {
		t.Fatalf("an earlier build's record woke %+v, want the seat it routed", routed)
	}
	meta := routed[0].Inbound.Metadata
	if meta[notify.FollowReasonField] != "lead_fallback" || meta[chatlet.MetaAddressed] != "false" {
		t.Errorf("the old reason arrives as %q (addressed %q), want it carried "+
			"as a reason this build does not know, unaddressed",
			meta[notify.FollowReasonField], meta[chatlet.MetaAddressed])
	}
}

// THE INDICATOR AND THE DELIVERY GATE CANNOT DISAGREE.
//
// Three subsystems ask "is somebody waiting on this seat?" and must not differ:
// the working indicator ("is thinking…"), the delivery check that refuses to
// let an addressed turn end in silence, and the prompt. A spinner over a turn
// allowed to end in silence is the same bug as a silence after one.
//
// They are one evaluation read twice: the parser evaluates [chatlet.AddressRule]
// once and stamps the verdict, the prompt reads the stamp, and the indicator
// evaluates the same rule over the same metadata. The proof is a reason notify
// has never heard of (`reply_to_own_root`, `collective_request`, `answerer`),
// which a vendor-vocabulary fallback would read as "does not address".
func TestTheStampedVerdictIsTheRuleTheIndicatorEvaluates(t *testing.T) {
	t.Parallel()
	prompt := chatlet.NewPrompt()
	rule := chatlet.AddressRule()
	for _, reason := range append(slices.Clone(chatlet.Reasons),
		chatlet.Reason("something-newer")) {

		t.Run(string(reason), func(t *testing.T) {
			t.Parallel()
			rec := aPost()
			rec.Notify.ChannelKind = chatlet.KindPublic
			rec.Notify.ThreadRoot = "msg-0"
			rec.Notify.Answerer = "eng"
			rec.Notify.AuthorKind = chatlet.AuthorHuman
			rec.Notify.Recipients = []chatlet.Recipient{{Handle: "eng", Reason: reason}}
			routed := wakes(t, rec, company(t, []string{"jane", "eng"}))
			if len(routed) != 1 {
				t.Fatalf("a record naming one seat woke %+v", routed)
			}
			in := routed[0].Inbound

			gate := prompt.Addressed(in)
			indicator := rule.Addressed(in.Metadata)
			if gate != indicator {
				t.Fatalf("the reply obligation says %v and the working "+
					"indicator says %v for %q", gate, indicator, reason)
			}
			if want := reason.Addressed(); gate != want {
				t.Errorf("%q addresses=%v, and the vocabulary says %v — the "+
					"rule's follow set is derived from that vocabulary, so "+
					"the two cannot be different answers", reason, gate, want)
			}
		})
	}
}

// A DIRECT CONVERSATION ADDRESSES ITS PARTICIPANTS WHATEVER THE REASON SAYS.
//
// The rule's two halves are both load-bearing and they answer different
// questions. A reason a newer build routed under is one this build cannot
// read — but a message in a conversation that exists only between these
// parties was addressed to them by the room itself, and nothing addresses a
// seat more directly than that.
func TestADirectConversationIsAddressedByTheRoomItself(t *testing.T) {
	t.Parallel()
	rec := aPost()
	rec.Notify.ChannelKind = chatlet.KindDM
	rec.Notify.ChannelName = ""
	rec.Notify.Recipients = []chatlet.Recipient{
		{Handle: "eng", Reason: chatlet.Reason("something-newer")},
	}
	routed := wakes(t, rec, company(t, []string{"jane", "eng"}))
	if len(routed) != 1 {
		t.Fatalf("a direct message woke %+v", routed)
	}
	if !chatlet.NewPrompt().Addressed(routed[0].Inbound) {
		t.Error("a direct message left its recipient owing nobody an answer, " +
			"so the seat may end the turn in silence — and to the person who " +
			"asked, silence is indistinguishable from a message that was lost")
	}
}

// A QUIET RECORD WAKES NOBODY, AT THE PARSER TOO.
//
// The feed drops it first, so this is the second of two guards on one rule —
// deliberately, because the two layers are independent: the feed decides what
// to relay and the parser decides who a relayed record is for. A replayed body,
// a test or a second producer reaching the parser directly must not turn every
// line a room ever narrated into a turn.
func TestARecordThatAnnouncedNothingWakesNobodyAtTheParser(t *testing.T) {
	t.Parallel()
	payload, err := chatlet.Encode(quiet(aPost()))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	body := map[string]any{}
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("read the record back: %v", err)
	}
	routed, err := chatlet.NewParser().Parse(t.Context(),
		types.RawWebhook{Body: body}, company(t, []string{"jane", "eng"}))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(routed) != 0 {
		t.Errorf("a record that announced nothing woke %+v", routed)
	}
}

// A RELAYED RECORD A NEWER BUILD WROTE IS DEFERRED TO A PEER THAT READS IT, on
// the parser's side of the relay as on the feed's.
//
// The feed on a newer node relays the record's wake, and whichever node wins
// the delivery parses it, so an older node meets the record here too. Refused
// as a payload nobody can read, the notify service acked it on the one group
// every node takes inbound mail from, and the named seat's wake was gone for
// the fleet (crewlet#993); answered with the spine's deferral, the service
// passes it to a peer on the newer build.
//
// Mutation: return the decode's error as it is, and no deferral reaches the
// service.
func TestARelayedRecordANewerBuildWroteIsDeferredToAPeer(t *testing.T) {
	t.Parallel()
	payload, err := chatlet.Encode(aPost())
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	body := map[string]any{}
	if err := json.Unmarshal(payload, &body); err != nil {
		t.Fatalf("read the record back: %v", err)
	}
	body["needs"] = []any{"MessagePost.Later"}

	_, err = chatlet.NewParser().Parse(t.Context(), types.RawWebhook{Body: body},
		company(t, []string{"jane", "eng"}))
	var deferral *notify.Deferral
	if !errors.As(err, &deferral) || deferral.Reason != notify.DeferNewerRecord {
		t.Fatalf("a relayed record a newer build wrote answered %v, want it deferred "+
			"to a peer on that build (%s)", err, notify.DeferNewerRecord)
	}
}

// A DELIVERY WITH NO RECORD IN IT IS AN ERROR THAT SAYS SO.
//
// The parser's whole input is the record the feed relayed. An empty body is a
// producer that relayed something else, and answering "nobody" would make that
// indistinguishable from a company in which nothing is being said.
func TestAnEmptyDeliveryIsRefusedRatherThanRoutedToNobody(t *testing.T) {
	t.Parallel()
	_, err := chatlet.NewParser().Parse(t.Context(), types.RawWebhook{}, nil)
	if err == nil {
		t.Fatal("a delivery carrying no record parsed as a message nobody " +
			"was concerned by")
	}
	if !strings.Contains(err.Error(), "record") {
		t.Errorf("the refusal reads %q and does not say what is missing", err)
	}
}

// NO WAKE IS STAMPED WITH ITS RECORD'S AUTHORED INSTANT, its writer's clock
// (record.go: never ordered on): each takes its delivery's, the log's broker
// instant, which every redelivery reproduces and the room's rows order by
// (notify.Routed.WakeAt).
//
// Mutation: stamp the record's CreatedAt again, and it goes red.
func TestAWakeTakesItsDeliverysInstant(t *testing.T) {
	t.Parallel()
	rec := aPost()
	rec.CreatedAt = time.Date(2031, 4, 2, 3, 14, 0, 0, time.UTC)
	rec.Notify.Recipients = []chatlet.Recipient{
		{Handle: "eng", Reason: chatlet.ReasonMention},
		{Handle: "ops", Reason: chatlet.ReasonFollowAll},
	}
	routed := wakes(t, rec, company(t, []string{"jane", "eng", "ops"}))
	if len(routed) != 2 {
		t.Fatalf("a message concerning two seats woke %d", len(routed))
	}
	for _, r := range routed {
		if !r.WakeAt.IsZero() {
			t.Errorf("%s's wake is stamped %s, want none, for its delivery's broker instant",
				r.To.Handle, r.WakeAt)
		}
	}
}

// A SEAT'S POST AND EVERY REPLY IN ITS THREAD ARE ONE CONVERSATION: the
// identity the post records (MessageConversation) is the one a wake about a
// reply there is stamped with, exactly, so a running run's router finds the
// reply (ADR-3065). In a room it is the thread, its root's own post included;
// in a direct conversation the line, whatever thread; another thread of the
// room is another conversation.
//
// Mutation: anchor a room's post on its own id when it replies in a thread, or
// key a direct line by thread, and a case goes red.
func TestAReplyIsStampedWithTheConversationThePostRecords(t *testing.T) {
	t.Parallel()
	reg := company(t, []string{"jane", "eng"}, "jane")
	prompts := notify.NewPrompts(chatlet.NewPrompt())
	stamped := func(kind chatlet.Kind, message, root string) string {
		rec := aPost()
		rec.Notify.ChannelKind, rec.Notify.MessageID, rec.Notify.ThreadRoot = kind, message, root
		routed := wakes(t, rec, reg)
		if len(routed) != 1 {
			t.Fatalf("the reply woke %d seats, want one", len(routed))
		}
		return prompts.Conversation(routed[0].Inbound)
	}
	for _, tc := range []struct {
		name   string
		kind   chatlet.Kind
		posted chatlet.Message
	}{
		{"a room's post, replied to", chatlet.KindPublic, chatlet.Message{ID: "msg-0"}},
		{"a reply in a room's thread", chatlet.KindPublic, chatlet.Message{ID: "msg-5", ThreadRoot: "msg-0"}},
		{"a direct message", chatlet.KindDM, chatlet.Message{ID: "msg-0"}},
		{"a reply in a direct line's thread", chatlet.KindDM, chatlet.Message{ID: "msg-5", ThreadRoot: "msg-3"}},
	} {
		got := chatlet.MessageConversation(chatlet.Channel{ID: "room-1", Kind: tc.kind}, tc.posted)
		if want := stamped(tc.kind, "msg-9", "msg-0"); got == "" || got != want {
			t.Errorf("%s records %q, and a reply in its thread is stamped %q", tc.name, got, want)
		}
	}
	elsewhere := stamped(chatlet.KindPublic, "msg-7", "")
	if got := chatlet.MessageConversation(chatlet.Channel{ID: "room-1", Kind: chatlet.KindPublic},
		chatlet.Message{ID: "msg-0"}); got == elsewhere {
		t.Errorf("a post's thread and another top-level message of the room are one conversation, %q", got)
	}
	if chatlet.MessageConversation(chatlet.Channel{Kind: chatlet.KindPublic}, chatlet.Message{ID: "msg-0"}) != "" {
		t.Error("a message in no room records a conversation")
	}
}

// A CONVERSATION KEY SAYS WHERE IT IS SAID: the room, and in a room the message
// whose thread it is, which a reply to that message lands in; a direct line is
// its whole room. Another source's key names no place here.
//
// Mutation: anchor a direct line, or read the room off the key whole, and a
// case goes red.
func TestAConversationKeySaysWhereItIsSaid(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		kind   chatlet.Kind
		posted chatlet.Message
		anchor string
	}{
		{"a room's post", chatlet.KindPublic, chatlet.Message{ID: "msg-0"}, "msg-0"},
		{"a reply in a room's thread", chatlet.KindPublic, chatlet.Message{ID: "msg-5", ThreadRoot: "msg-0"}, "msg-0"},
		{"a direct message", chatlet.KindDM, chatlet.Message{ID: "msg-0"}, ""},
		{"a reply in a direct line's thread", chatlet.KindDM, chatlet.Message{ID: "msg-5", ThreadRoot: "msg-3"}, ""},
	} {
		key := chatlet.MessageConversation(chatlet.Channel{ID: "room-1", Kind: tc.kind}, tc.posted)
		if room, anchor, ok := chatlet.ConversationPlace(key); !ok || room != "room-1" || anchor != tc.anchor {
			t.Errorf("%s: %q places (%q, %q, %v), want (room-1, %q)", tc.name, key, room, anchor, ok, tc.anchor)
		}
	}
	for _, key := range []string{"slack:C1:1700000000.1", "", "chat:"} {
		if room, anchor, ok := chatlet.ConversationPlace(key); ok {
			t.Errorf("%q places (%q, %q), want none", key, room, anchor)
		}
	}
}
