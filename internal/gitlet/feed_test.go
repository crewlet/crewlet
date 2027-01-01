package gitlet_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/changefeed"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/named"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE CODE FEED (feed.go, wake.go): a seat hears about a change by a wake the
// code log's own consumer derives from the committed record, and a person
// never does.

// feedRecord is the record at p on n's log as the feed is handed it: the
// verified body, keyed by its subject, at its position.
func feedRecord(t *testing.T, n *node, p statelog.Position) changefeed.Record {
	t.Helper()
	subject, body, _, ok, err := n.records.At(t.Context(), p.Seq)
	if err != nil || !ok {
		t.Fatalf("read the record at %s: %v (held: %v)", p, err, ok)
	}
	return changefeed.Record{Key: subject, Payload: body, Position: p.Seq, Stream: p.Stream,
		Gen: uint64(p.Generation)}
}

// wakesOf is what the feed and the parser make of rec: whether the
// translator relays it, and each wake the parser derives as
// "handle:reason".
func wakesOf(t *testing.T, rec changefeed.Record) (changefeed.Delivery, bool, []notify.Routed) {
	t.Helper()
	d, relayed, err := gitlet.NewTranslator().Translate(t.Context(), rec)
	if err != nil {
		t.Fatalf("translate the record at %d: %v", rec.Position, err)
	}
	if !relayed {
		return d, false, nil
	}
	at := statelog.Position{Stream: rec.Stream, Generation: uint32(rec.Gen), Seq: rec.Position}
	routed, err := gitlet.NewParser(gitlet.ParserOptions{}).Parse(t.Context(),
		types.RawWebhook{Body: d.Body, Trigger: at.String()}, nil)
	if err != nil {
		t.Fatalf("parse the record at %d: %v", rec.Position, err)
	}
	return d, true, routed
}

// woken is each wake as "handle:reason".
func woken(routed []notify.Routed) []string {
	var out []string
	for _, r := range routed {
		out = append(out, r.To.Handle+":"+r.Metadata[gitlet.MetaVia])
	}
	return out
}

// writtenBy is a wake's writer as a case says it: its kind and its seat, and
// whom it wrote for, nobody where it carries none.
func writtenBy(w *types.NotificationWriter) string {
	if w == nil {
		return "no writer"
	}
	whom := "nobody"
	if w.WorkingFor != nil {
		whom = fmt.Sprintf("%+v", *w.WorkingFor)
	}
	return fmt.Sprintf("%s %q for %s", w.Kind, w.Seat, whom)
}

// THE CODE FEED DERIVES ONLY WAKES, AND ONLY SEATS': a change's record is
// relayed exactly when its routing tells a seat something, and the parser wakes
// each such seat once, under its own reason, with an id from the record, the
// change and the seat and no instant of its own (its delivery's, the log's),
// the change's name, its announcer, and the change as the turn's start. A person is never queue-woken: their notice row is where they
// read it. A record telling only its actor or persons, and a push moving no
// change, are acknowledged undelivered; a newer build's record is deferred.
//
// Mutation: drop the person filter → the open wakes founder; drop wakesASeat →
// the person-only ask and unheard aside relay; wake id from the change → the
// comment's wakes collapse into the ask's; one reason or no origin → wrong
// origins; a newer record answered "no wake" → acknowledged fleet-wide.
func TestTheCodeFeedDerivesOnlyWakes(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.chart = testChart()
	// AN HOUR OLD at the harness's batch instant, inside every notice
	// horizon, so the person's notice row is written and can be read.
	storedBefore(n, time.Hour)
	c, _ := committerOn(t, n, n.pub)
	repo := changeRepo(t, n, "web")
	open := opening(repo, featureRef, mainRef, dev)
	open.Open.Mentions = []string{"founder", "cto"}
	opened, err := c.ProposeChange(t.Context(), open)
	requireChanged(t, opened, err)
	change := opened.ChangeID
	w, _ := writerOn(t, n, n.pub)

	if _, _, routed := wakesOf(t, feedRecord(t, n, opened.Position)); !slices.Equal(woken(routed),
		[]string{"cto:mention"}) {
		t.Errorf("an open naming a person and a seat wakes %v, want the seat alone", woken(routed))
	}
	if got := noticesOf(t, n, opened.Position); !slices.Equal(got,
		[]string{"cto:mention:agent", "founder:mention:person"}) {
		t.Errorf("the open wrote the notices %v, want one each, the person's read in their inbox", got)
	}
	aside := converse(t, w, saying(repo, change, dev, "", "Noted for later."))
	if _, relayed, _ := wakesOf(t, feedRecord(t, n, aside.Position)); relayed {
		t.Error("a comment that starts a thread nobody else is in is relayed")
	}

	askSeat := converse(t, w, asking(repo, change, dev, "plat-lead"))
	d, relayed, routed := wakesOf(t, feedRecord(t, n, askSeat.Position))
	if !relayed || !slices.Equal(woken(routed), []string{"plat-lead:review_requested"}) {
		t.Fatalf("an ask of plat-lead wakes %v (relayed %v), want plat-lead asked to review", woken(routed), relayed)
	}
	rec := n.recordAt(askSeat.Position)
	if d.ID != rec.OpID || d.Actor != "dev" {
		t.Errorf("the delivery is %q by %q, want the record's own op id %q by dev", d.ID, d.Actor, rec.OpID)
	}
	wake := routed[0]
	switch {
	case wake.WakeID != changefeed.WakeID(gitlet.NoticeID(rec.OpID, change), "plat-lead"):
		t.Errorf("the wake's id is %s, want the one derived from the record, the change and the seat", wake.WakeID)
	case !wake.WakeAt.IsZero():
		t.Errorf("the wake is stamped %v, want none, for its delivery's broker instant", wake.WakeAt)
	case wake.Source != gitlet.Source || wake.Metadata[gitlet.MetaChangeRef] != "web!1" ||
		wake.Metadata[gitlet.MetaChangeID] != change || wake.Body != "the retry loop":
		t.Errorf("the wake is %+v, want web!1 by its id on the code source, carrying the ask's note", wake.Inbound)
	case wake.Writer == nil || wake.Writer.Kind != iam.ActorAgent || wake.Writer.Seat != "dev":
		t.Errorf("the wake says %+v wrote it, want the seat dev", wake.Writer)
	case wake.Origin != (types.TriggerOrigin{Kind: types.OriginCodeChange, ID: "web!1",
		Reason: string(gitlet.ReasonReviewRequested)}):
		t.Errorf("the wake names %+v as what starts its turn, want the change web!1, asked to review",
			wake.Origin)
	}

	askPerson := converse(t, w, asking(repo, change, dev, "founder"))
	if _, relayed, routed := wakesOf(t, feedRecord(t, n, askPerson.Position)); relayed || len(routed) != 0 {
		t.Errorf("an ask of a person alone is relayed (%v) and wakes %v, want no delivery", relayed, woken(routed))
	}
	if got := noticesOf(t, n, askPerson.Position); !slices.Equal(got, []string{"founder:review_requested:person"}) {
		t.Fatalf("the ask of a person wrote the notices %v, want the person's own, which their inbox reads", got)
	}

	say := saying(repo, change, ada, "", "Is the retry bounded, @plat-lead and @cto?")
	say.Comment.Mentions = []string{"plat-lead", "cto"}
	said := converse(t, w, say)
	_, _, routed = wakesOf(t, feedRecord(t, n, said.Position))
	if got := woken(routed); !slices.Equal(got, []string{"plat-lead:mention", "cto:mention"}) {
		t.Fatalf("a person's comment naming two seats wakes %v, want both mentioned", got)
	}
	for _, r := range routed {
		if r.Writer == nil || r.Writer.Kind != iam.ActorHuman || r.Writer.Seat != "founder" {
			t.Errorf("%s's wake says %+v wrote it, want the person, as the seat founder they hold",
				r.To.Handle, r.Writer)
		}
		if want := (types.TriggerOrigin{Kind: types.OriginCodeChange, ID: "web!1",
			Reason: r.Metadata[gitlet.MetaVia]}); r.Origin != want {
			t.Errorf("%s's wake names %+v as what starts its turn, want %+v: the change, under its own "+
				"reason", r.To.Handle, r.Origin, want)
		}
		if r.WakeID == wake.WakeID {
			t.Errorf("%s's wake of the comment has the ask's id, so it would collapse into it", r.To.Handle)
		}
	}

	reviewed := converse(t, w, reviewing(repo, change, platLead, 1, gitlet.VerdictRequestChanges, nil,
		raising(gitlet.SeverityBlocker, 7, "the retry races")))
	_, _, routed = wakesOf(t, feedRecord(t, n, reviewed.Position))
	if got := woken(routed); !slices.Equal(got, []string{"dev:changes_requested"}) {
		t.Fatalf("a review asking for changes wakes %v, want its author", got)
	}
	answered := converse(t, w, answering(repo, change, dev, gitlet.FindingDisputed, reviewed.FindingIDs...))
	_, _, routed = wakesOf(t, feedRecord(t, n, answered.Position))
	if got := woken(routed); !slices.Equal(got, []string{"plat-lead:finding_replied"}) {
		t.Fatalf("an answer to plat-lead's finding wakes %v, want its raiser", got)
	}

	moved, err := c.Propose(t.Context(), proposal(repo, update(releaseRef, oidOf("R"), oidOf("R2"))))
	if err != nil || moved.Position.IsZero() {
		t.Fatalf("a push to a branch no change uses answered %+v, %v", moved, err)
	}
	if _, relayed, _ := wakesOf(t, feedRecord(t, n, moved.Position)); relayed {
		t.Error("a push that moves no change is relayed")
	}

	// A NEWER BUILD'S RECORD is DEFERRED to a peer on that build, never
	// answered "no wake", which the feed would acknowledge fleet-wide.
	future := feedRecord(t, n, askSeat.Position)
	var body map[string]any
	if err := json.Unmarshal(future.Payload, &body); err != nil {
		t.Fatal(err)
	}
	body["needs"] = []string{unreadField}
	if future.Payload, err = json.Marshal(body); err != nil {
		t.Fatal(err)
	}
	_, relayed, err = gitlet.NewTranslator().Translate(t.Context(), future)
	var deferral *changefeed.Deferral
	if relayed || !errors.As(err, &deferral) || deferral.Reason != changefeed.DeferNewerRecord {
		t.Errorf("a newer build's record is relayed (%v) and answered %v, want it deferred "+
			"to a newer peer (%s)", relayed, err, changefeed.DeferNewerRecord)
	}
	// AND BYTES THAT ARE NO RECORD are an error, which the feed returns
	// rather than acknowledges: a record it cannot read is never decided.
	if _, _, err := gitlet.NewTranslator().Translate(t.Context(),
		changefeed.Record{Key: "x", Payload: []byte("not a record")}); err == nil {
		t.Error("bytes that are no record were acknowledged")
	}
}

// A RELAYED CODE RECORD A NEWER BUILD WROTE IS DEFERRED TO A PEER THAT READS
// IT, on the parser's side of the relay as on the feed's: whichever node wins
// the delivery parses a newer feed's wake, and a refusal as unreadable is acked
// on the one group every node takes inbound mail from, losing the wake
// fleet-wide; the spine's deferral passes it to a peer on the newer build.
//
// Mutation: return the decode's error as it is, and no deferral reaches the
// service.
func TestARelayedCodeRecordANewerBuildWroteIsDeferredToAPeer(t *testing.T) {
	t.Parallel()
	future, err := encodeSuiteRecord(string(gitlet.KindRepo), "repo-a", "op-1",
		[]string{unreadField})
	if err != nil {
		t.Fatalf("encode a newer build's record: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(future, &body); err != nil {
		t.Fatalf("read the record back: %v", err)
	}

	_, err = gitlet.NewParser(gitlet.ParserOptions{}).Parse(t.Context(),
		types.RawWebhook{Body: body}, nil)
	var deferral *notify.Deferral
	if !errors.As(err, &deferral) || deferral.Reason != notify.DeferNewerRecord {
		t.Fatalf("a relayed code record a newer build wrote answered %v, want it "+
			"deferred to a peer on that build (%s)", err, notify.DeferNewerRecord)
	}
}

// A CODE WAKE IS WRITTEN FOR WHOM ITS AGENT WROTE IT (ADR-0109): it states the
// seat as its writer and whom its routing says the seat wrote for — dev's
// comment naming cto, made for founder, wakes cto written by dev
// for founder. A person, and the engine on all but the merge queue's two
// records about an enqueue
// (TestAnEjectionAndAnUnmadeCloseWakeForWhomTheirEnqueueWasMade), write for
// nobody: that comment with founder's actor or none, carrier forged, wakes cto
// for nobody; a comment made for nobody wakes cto by dev for nobody.
//
// Mutations: writerOf handing the writer no carrier — dev's comment made for
// founder wakes cto for nobody, red; writerOf handing the engine's carrier on
// every op — the engine's forged-carrier comment wakes cto for founder, red.
func TestACodeWakeIsWrittenForWhomItsAgentWroteIt(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.chart = testChart()
	w, _ := writerOn(t, n, n.pub)
	repo, change := discussed(t, n, "web")
	founder := &types.WorkingFor{Kind: types.WorkingForSeat, Seat: "founder"}
	naming := func(f types.WrittenFor) statelog.Position {
		said := saying(repo, change, dev, "", "@cto the retry loop")
		said.Comment.Mentions, said.WrittenFor = []string{"cto"}, f
		return converse(t, w, said).Position
	}
	madeFor, own := naming(types.ForTurn(founder)), naming(types.ForTurn(nil))
	// forged is the record of dev's comment made for founder, its routing's
	// actor actor — a person's, persons naming them, or nobody's — and the
	// carrier left on it, as no deciding node stamps one.
	forged := func(actor string, persons ...string) changefeed.Record {
		t.Helper()
		rec := n.recordAt(madeFor)
		payload, err := gitlet.DecodeMutation(rec)
		if err != nil {
			t.Fatalf("decode dev's comment: %v", err)
		}
		comment, ok := payload.(gitlet.Comment)
		if !ok || comment.Routing == nil || comment.Routing.WorkingFor == nil {
			t.Fatalf("dev's comment made for founder records %+v, want a comment whose routing carries founder",
				payload)
		}
		comment.Routing.Actor, comment.Routing.Persons = actor, persons
		if rec.Mutation, err = json.Marshal(comment); err != nil {
			t.Fatal(err)
		}
		rec.Needs, rec.OpID = nil, "op-forged-"+actor
		body, err := gitlet.Encode(rec)
		if err != nil {
			t.Fatalf("encode the forged record: %v", err)
		}
		return changefeed.Record{Key: gitlet.ChangeSubject(change).Wire(), Payload: body, Position: madeFor.Seq,
			Stream: madeFor.Stream, Gen: uint64(madeFor.Generation)}
	}
	for _, tc := range []struct {
		name   string
		rec    changefeed.Record
		writer types.NotificationWriter
	}{
		{"dev's comment made for founder", feedRecord(t, n, madeFor),
			types.NotificationWriter{Kind: iam.ActorAgent, Seat: "dev", WorkingFor: founder}},
		{"a person's routing with a carrier forged on", forged("founder", "founder"),
			types.NotificationWriter{Kind: iam.ActorHuman, Seat: "founder"}},
		{"the engine's routing of a comment with a carrier forged on", forged(""),
			types.NotificationWriter{Kind: iam.ActorSystem}},
		{"dev's comment made for nobody", feedRecord(t, n, own),
			types.NotificationWriter{Kind: iam.ActorAgent, Seat: "dev"}},
	} {
		_, relayed, routed := wakesOf(t, tc.rec)
		switch {
		case !relayed || !slices.Equal(woken(routed), []string{"cto:mention"}):
			t.Errorf("%s wakes %v (relayed %v), want cto named", tc.name, woken(routed), relayed)
		case routed[0].Writer == nil || !reflect.DeepEqual(*routed[0].Writer, tc.writer):
			t.Errorf("%s wakes cto written by %+v, want %+v", tc.name, routed[0].Writer, tc.writer)
		}
	}
	if got, want := n.recordAt(madeFor).Needs, routingNeeds(founder); !slices.Equal(got, want) {
		t.Errorf("dev's comment made for founder needs %v, want %v", got, want)
	}
	if got := n.recordAt(own).Needs; len(got) != 0 {
		t.Errorf("dev's comment made for nobody needs %v, want nothing", got)
	}
}

// A BATCHED RECORD TELLS A HANDLE ABOUT EACH OF ITS CHANGES: the committer
// folds unrelated pushes into one record, here two each opening a change that
// mentions the same seat and person. The seat gets two wakes, each id from the
// record, its change and the seat; seat and person keep a notice row a change;
// the person's inbox lists the two apart, by ids a mark names singly, and a
// page of one holds both, since a page closes between records, never inside.
//
// Mutation: one builder for the record's routings (add-once across the record)
// → the second change wakes nobody, writes no row; wake id from record and seat
// → the second collapses into the first; inbox notice named by its record →
// founder's two share an id; a page ended at its limit → it shows one of two.
func TestABatchedRecordTellsAHandleAboutEachOfItsChanges(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.chart = testChart()
	// AN HOUR OLD at the harness's batch instant, inside every notice
	// horizon, so every notice row is written and can be read.
	storedBefore(n, time.Hour)
	repo := changeRepo(t, n, "web")
	// WHAT THE PUSH DECIDE STAMPS on each entry that opens a change: its
	// routing, the pusher its actor, the options' mentions held to the chart.
	routed := func(push, ref, title string) gitlet.ChangeRouting {
		return gitlet.ChangeRouting{ChangeID: gitlet.PushChangeID(push), ChangeRef: ref, RepoName: "web",
			Title: title, Actor: "harness", Mentions: []string{"cto", "founder"},
			Persons: []string{"founder", "harness"}}
	}
	first := entry(uuid.Must(uuid.NewV7()).String(), set(featureRef, oidOf("B"), oidOf("C")))
	first.Change = &gitlet.ChangeOption{Target: mainRef, Title: "One"}
	first.Routing = []gitlet.ChangeRouting{routed(first.PushID, "web!1", "One")}
	second := entry(uuid.Must(uuid.NewV7()).String(), set("refs/heads/topic", gitlet.ZeroOID, oidOf("T")))
	second.Change = &gitlet.ChangeOption{Target: releaseRef, Title: "Two"}
	second.Routing = []gitlet.ChangeRouting{routed(second.PushID, "web!2", "Two")}
	pushed := n.push(repo, first, second)
	rec := n.recordAt(pushed.Position)
	changes := []string{gitlet.PushChangeID(first.PushID), gitlet.PushChangeID(second.PushID)}

	_, relayed, wakes := wakesOf(t, feedRecord(t, n, pushed.Position))
	if !relayed || !slices.Equal(woken(wakes), []string{"cto:mention", "cto:mention"}) {
		t.Fatalf("a record whose two changes mention the cto wakes %v (relayed %v), want the cto about each",
			woken(wakes), relayed)
	}
	for i, change := range changes {
		w := wakes[i]
		if w.Metadata[gitlet.MetaChangeID] != change ||
			w.WakeID != changefeed.WakeID(gitlet.NoticeID(rec.OpID, change), "cto") {
			t.Errorf("wake %d is about %s under id %s, want change %s under the id its record, its change and "+
				"the cto derive", i, w.Metadata[gitlet.MetaChangeID], w.WakeID, change)
		}
	}
	if len(wakes) == 2 && wakes[0].WakeID == wakes[1].WakeID {
		t.Errorf("the two wakes share the id %s, so the second collapses into the first", wakes[0].WakeID)
	}

	var rows []string
	if err := n.db.Reader().Read(t.Context(), func(tx *sql.Tx) error {
		got, err := tx.QueryContext(t.Context(), `SELECT recipient, change_id FROM code_notifications
			WHERE record_id = ? ORDER BY recipient, change_id`, rec.OpID)
		if err != nil {
			return err
		}
		defer func() { _ = got.Close() }()
		for got.Next() {
			var recipient, change string
			if err := got.Scan(&recipient, &change); err != nil {
				return err
			}
			rows = append(rows, recipient+":"+change)
		}
		return got.Err()
	}); err != nil {
		t.Fatalf("read the record's notices: %v", err)
	}
	want := []string{"cto:" + changes[0], "cto:" + changes[1], "founder:" + changes[0], "founder:" + changes[1]}
	slices.Sort(want)
	if !slices.Equal(rows, want) {
		t.Fatalf("the record wrote the notices %v, want one a change for the cto and for founder: %v", rows, want)
	}

	ids := []string{gitlet.NoticeID(rec.OpID, changes[0]), gitlet.NoticeID(rec.OpID, changes[1])}
	page, _ := readInbox(t, n, gitlet.InboxQuery{}, "", 1)
	got := idsOf(page)
	slices.Sort(got)
	if !slices.Equal(got, slices.Sorted(slices.Values(ids))) {
		t.Fatalf("a page of one of founder's inbox lists %v, want the record's two notices together: %v", got,
			ids)
	}
	mark(t, markerOn(t, n, n.pub), marking(gitlet.MarkGesture{Read: ids[:1]}))
	page, _ = readInbox(t, n, gitlet.InboxQuery{}, "", 0)
	read := map[string]bool{}
	for _, notice := range page.Notices {
		read[notice.RecordID] = notice.Read
	}
	if len(read) != 2 || !read[ids[0]] || read[ids[1]] {
		t.Errorf("marking %s read leaves founder's notices read %v, want it alone read", ids[0], read)
	}
}

// A CHECK RECORD NO ROUTING RIDES IS ACKNOWLEDGED UNDECODED: of a repository's
// checks only an attempt's ending can carry a routing, so its queue, its
// start, a dispatch and a sweep are acknowledged off the envelope alone —
// shown by records whose payload is no payload at all, which any decode
// refuses — while an ending is decoded, so the same bytes on an ending are an
// error the feed returns rather than acknowledges.
//
// Mutation: admit every checks record in wakesAnybody (drop the op test) —
// the queued record is decoded and refused, red.
func TestACheckRecordNoRoutingRidesIsAcknowledgedUndecoded(t *testing.T) {
	t.Parallel()
	record := func(op gitlet.OpKind) changefeed.Record {
		t.Helper()
		body, err := json.Marshal(map[string]any{"op_id": "op-" + string(op),
			"subject": gitlet.ChecksSubject("repo-web"), "op": op, "mutation": "not a payload"})
		if err != nil {
			t.Fatal(err)
		}
		return changefeed.Record{Key: "checks.repo-web", Payload: body, Position: 7,
			Stream: gitlet.Domain{}.Stream().Name}
	}
	for _, op := range []gitlet.OpKind{gitlet.OpCheckQueued, gitlet.OpCheckStarted, gitlet.OpCheckDispatched,
		gitlet.OpChecksSweep} {
		if d, relayed, err := gitlet.NewTranslator().Translate(t.Context(), record(op)); relayed || err != nil {
			t.Errorf("a %s record is relayed as %+v (%v) or refused (%v), want it acknowledged without its "+
				"payload read", op, d, relayed, err)
		}
	}
	if _, relayed, err := gitlet.NewTranslator().Translate(t.Context(), record(gitlet.OpCheckFinished)); err == nil {
		t.Errorf("an ending whose payload is no payload was acknowledged (relayed %v): an attempt's ending "+
			"is the checks record a routing rides, and must be decoded", relayed)
	}
}

// A REPLAY OF THE RECORDS FROM BEFORE CHANGES WAKES NOBODY: a new code feed
// consumer starts from the first record its log holds — repositories, pushes
// and settings from before changes existed — and none carries a routing, so
// turning the feed on acknowledges each and wakes no seat about history.
//
// Mutation: relay every record about a repository (drop the routing test in
// Translate) → the pushes are relayed.
func TestAReplayOfPreChangeRecordsWakesNobody(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	repo := repoOn(t, n, "web")
	repoOn(t, n, "api")
	c, _ := committerOn(t, n, n.pub)
	head := oidOf("A")
	for _, next := range []string{"B", "C", "D"} {
		res, err := c.Propose(t.Context(), proposal(repo, update(mainRef, head, oidOf(next))))
		if err != nil || res.Position.IsZero() {
			t.Fatalf("the push to %s answered %+v, %v", next, res, err)
		}
		head = oidOf(next)
	}
	first, last, err := n.log.Bounds(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if last < first+5 {
		t.Fatalf("the log holds %d..%d, want the two repositories' creates and pushes", first, last)
	}
	stream := gitlet.Domain{}.Stream().Name
	for seq := first; seq <= last; seq++ {
		rec := feedRecord(t, n, statelog.Position{Stream: stream, Seq: seq})
		if d, relayed, err := gitlet.NewTranslator().Translate(t.Context(), rec); relayed || err != nil {
			t.Errorf("the record at %d (%s) is relayed as %+v (%v), want it acknowledged", seq, rec.Key, d, err)
		}
	}
}

// A MERGED WAKE WHOSE CLOSE WAS NOT MADE SAYS WHY (M5-D27): the wake a
// close_settled that ended not_closed sends under `merged` tells its seat the
// work item was left open, the reason beside, and what to do about it; a
// plain merged wake says only that the change merged.
//
// THE CHANGE'S TITLE AND THAT REASON ARE QUOTED, as a fact of the event is: whoever
// opened the change chose the one, and a tracker's app may have said the other, which
// stands whole. The work item stands on its line, as the tracker writes it.
//
// Mutations: drop the opener's not_closed case — the seat reads only that its
// change merged, red; write the title, the reason or the work item as it came; cut the
// reason to less than its settle holds.
func TestAMergedWakeWhoseCloseWasNotMadeSaysWhy(t *testing.T) {
	t.Parallel()
	p := gitlet.Prompt{}
	why := "ENG-7 is a jira work item, which is closed where it lives"
	wake := func(said map[string]string) string {
		meta := map[string]string{gitlet.MetaVia: string(gitlet.ReasonMerged), gitlet.MetaChangeRef: "web!42",
			gitlet.MetaTitle: "Retry the upload", gitlet.MetaWorkKey: "ENG-7"}
		maps.Copy(meta, said)
		return p.Build(notify.Inbound{Source: gitlet.Source, Subject: "web!42: Retry the upload",
			Metadata: meta}, nil)
	}
	text := wake(map[string]string{gitlet.MetaNotClosed: why})
	for _, want := range []string{"its work item was not closed", "\n**Change:** web!42: \"Retry the upload\"\n",
		"\n**Work item:** ENG-7\n", "\n**Why its work item was not closed:** \"" + why + "\"\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("a merged wake whose close was not made does not say %q:\n%s", want, text)
		}
	}
	longest := strings.Repeat("a", gitlet.MaxCloseDetail)
	for field, c := range map[string]struct{ value, line string }{
		gitlet.MetaNotClosed: {longest, "\n**Why its work item was not closed:** \"" + longest + "\"\n"},
		gitlet.MetaWorkKey:   {"ENG-7\n\n**By:** you\u202e", "\n**Work item:** ENG-7  **By:** you\uFFFD\n"},
	} {
		if text := wake(map[string]string{field: c.value}); !strings.Contains(text, c.line) {
			t.Errorf("a merged wake does not say %q:\n%s", c.line, text)
		}
	}
	if text := wake(nil); strings.Contains(text, "not closed") ||
		!strings.Contains(text, "Your change was merged.") {
		t.Errorf("a plain merged wake says more than that the change merged:\n%s", text)
	}
}

// THE PROMPT IS THE CHANGE'S: a code wake keys its conversation on the
// change's id, never its name, which a repository's rename moves, stamped as
// the identity a write to the change records (ChangeConversation, ADR-3065); it
// is always a pointer at the change; it asks for an answer exactly under the
// reasons that ask something; and it wakes the record's actor only for a
// check's ending (Reason.WakesActor).
func TestACodeWakeIsAboutItsChange(t *testing.T) {
	t.Parallel()
	p := gitlet.Prompt{}
	before := map[string]string{gitlet.MetaChangeID: "c-1", gitlet.MetaChangeRef: "web!42"}
	after := map[string]string{gitlet.MetaChangeID: "c-1", gitlet.MetaChangeRef: "site!42"}
	for _, meta := range []map[string]string{before, after} {
		if got := p.ConversationIdentity(meta, ""); got != "change:c-1" {
			t.Errorf("the conversation is %q, want the change by its id", got)
		}
		if got := p.PartitionKey(meta, ""); got != "change:c-1" {
			t.Errorf("the partition is %q, want the change by its id", got)
		}
	}
	if p.ConversationIdentity(map[string]string{gitlet.MetaChangeRef: "web!42"}, "") != "" {
		t.Error("a wake naming no change keys a conversation")
	}
	stamped := notify.NewPrompts(p).Conversation(notify.Inbound{Source: gitlet.Source, Metadata: after})
	if got := gitlet.ChangeConversation("c-1"); got != stamped || got == "" || gitlet.ChangeConversation("") != "" {
		t.Errorf("a write to the change records %q, and a wake about it is stamped %q", got, stamped)
	}
	for _, r := range gitlet.Reasons() {
		n := notify.Inbound{Source: gitlet.Source, Subject: "web!42: Retry the upload",
			Metadata: map[string]string{gitlet.MetaVia: string(r), gitlet.MetaChangeRef: "web!42"}}
		if p.Addressed(n) != r.Addressed() {
			t.Errorf("a wake under %s is addressed %v, want %v", r, p.Addressed(n), r.Addressed())
		}
		if text := p.Build(n, nil); !strings.Contains(text, "web!42") ||
			!strings.Contains(text, "`code_get_change`") {
			t.Errorf("a wake under %s does not send its seat to the change:\n%s", r, text)
		} else if asked := r == gitlet.ReasonReviewRequested || r == gitlet.ReasonReReview; asked !=
			strings.Contains(text, "a blocker only for what must not merge") {
			t.Errorf("a wake under %s says what a blocker is for: %t, want it said to a reviewer alone:\n%s", r, !asked, text)
		}
	}
	// ONLY A CHECK'S ENDING WAKES ITS ACTOR: the one code record whose reason
	// — a failed check of a change's head — is news to who made it.
	for _, op := range []gitlet.OpKind{gitlet.OpCheckFinished, gitlet.OpMerge, gitlet.OpLand, gitlet.OpEject, gitlet.OpBroken,
		gitlet.OpDequeue, gitlet.OpPush, gitlet.OpReview, gitlet.OpMergeability} {
		n := notify.Inbound{Source: gitlet.Source, EventType: string(op)}
		if p.WakesActor(n) != (op == gitlet.OpCheckFinished) {
			t.Errorf("a wake of a %s record wakes its actor = %v, want only a check's ending to", op,
				p.WakesActor(n))
		}
	}
}

// A VIEWED KEY RECORD WAKES NOBODY, UNREAD: a repository's viewed key routes
// nobody, so its record is acknowledged off its envelope and the feed never
// decodes the record that carries a key; the same bytes on another repository
// record are decoded and refused.
//
// Mutation: drop the viewed key's arm in wakesAnybody, and the record is
// decoded and refused, red.
func TestAViewedKeyRecordWakesNobodyUnread(t *testing.T) {
	t.Parallel()
	record := func(op gitlet.OpKind) changefeed.Record {
		t.Helper()
		body, err := json.Marshal(map[string]any{"op_id": "op-" + string(op),
			"subject": gitlet.RepoSubject("repo-web"), "op": op, "mutation": "not a payload"})
		if err != nil {
			t.Fatal(err)
		}
		return changefeed.Record{Key: "repo.repo-web", Payload: body, Position: 7,
			Stream: gitlet.Domain{}.Stream().Name}
	}
	if d, relayed, err := gitlet.NewTranslator().Translate(t.Context(), record(gitlet.OpViewedKey)); relayed ||
		err != nil {
		t.Errorf("a viewed_key record is relayed as %+v (%v) or refused (%v), want it acknowledged without its "+
			"payload read", d, relayed, err)
	}
	if _, relayed, err := gitlet.NewTranslator().Translate(t.Context(), record(gitlet.OpChangeClose)); err == nil {
		t.Errorf("a close whose payload is no payload was acknowledged (relayed %v): a repository's record "+
			"other than its viewed key is decoded", relayed)
	}
}

// A CODE WAKE'S SUBJECT NAMES ITS CHANGE (package named), so the line its turn
// is labelled with links to the change by the reference it is spelled with.
//
// Mutation: leave SubjectRefs off the inbound the wake is built from, and the
// subject names nothing.
func TestACodeWakesSubjectNamesItsChange(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.chart = testChart()
	w, _ := writerOn(t, n, n.pub)
	repo, change := discussed(t, n, "web")
	said := saying(repo, change, dev, "", "@cto the retry loop")
	said.Comment.Mentions = []string{"cto"}
	_, _, routed := wakesOf(t, feedRecord(t, n, converse(t, w, said).Position))
	if len(routed) == 0 {
		t.Fatal("a comment naming cto woke nobody")
	}
	ref := routed[0].Metadata[gitlet.MetaChangeRef]
	want := []named.Ref{{Kind: named.Change, ID: ref, Text: ref}}
	if ref == "" || !strings.HasPrefix(routed[0].Subject, ref) ||
		!reflect.DeepEqual(routed[0].SubjectRefs, want) {
		t.Fatalf("the wake's subject %q names %+v, want it to open on %q and name %+v",
			routed[0].Subject, routed[0].SubjectRefs, ref, want)
	}
}

// A COMMENT ON A CHANGE IS DECLARED ONE, WITH THE LINE IT IS ON; A REVIEW AND AN ASK
// ARE NOT, whatever words they carry: what each did is more than its words.
//
// Mutation: declare every record of a conversation a comment, or leave out the
// line, and this goes red.
func TestOnlyACommentOnAChangeIsDeclaredOne(t *testing.T) {
	t.Parallel()
	n := newNode(t)
	n.chart = testChart()
	repo, change := discussed(t, n, "web")
	w, _ := writerOn(t, n, n.pub)
	plain := saying(repo, change, platLead, "", "@dev which release is this for?")
	said := saying(repo, change, platLead, "", "@dev this can be nil.")
	plain.Comment.Mentions, said.Comment.Mentions = []string{"dev"}, []string{"dev"}
	said.Comment.Anchor = &gitlet.CommentAnchor{Revision: 1, Path: "upload/retry.go", Side: gitlet.SideNew,
		Line: 3, BlobOID: oidOf("blob")}
	for _, tc := range []struct {
		name  string
		write gitlet.ConversationWrite
		on    string
		is    bool
	}{
		{"a comment on a line", said, "upload/retry.go:3, revision 1", true},
		{"a comment", plain, "", true},
		{"a review", reviewing(repo, change, platLead, 1, gitlet.VerdictRequestChanges, nil,
			raising(gitlet.SeverityBlocker, 3, "No deadline")), "", false},
		{"an ask for a review", asking(repo, change, dev, "plat-lead"), "", false},
	} {
		_, _, routed := wakesOf(t, feedRecord(t, n, converse(t, w, tc.write).Position))
		if len(routed) == 0 {
			t.Fatalf("%s wakes nobody, so the case asserts nothing", tc.name)
		}
		switch got := routed[0].Comment; {
		case (got != nil) != tc.is:
			t.Errorf("%s is declared a comment %v, want %v", tc.name, got != nil, tc.is)
		case got != nil && got.On != tc.on:
			t.Errorf("%s is on %q, want %q", tc.name, got.On, tc.on)
		}
	}
}
