package iamdomain_test

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iamdomain"
)

// A GESTURE MADE THROUGH A TOKEN IS RECORDED AS ONE ON THE TRAIL.
//
// A machine token acts as its owner, so the actor alone (on iam_history, which
// `GET /iam/audit` reads) reads a token's gesture as the owner's: the record
// names the credential and the row carries it beside the actor. The token's
// row here signs its owner out everywhere, the directory gesture a leaked
// token may still make; the administrator's suspension and removal, which no
// token may write (ADR-0033), name their browser session, and the token's
// attempted suspension writes no row. The node's own writer names none.
// Mutation: drop the column from the apply, or the field from the record, and
// a row goes red; drop the record-layer lock and the refused row appears.
func TestAGestureMadeThroughATokenIsRecordedAsOneOnTheTrail(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	reader := rig.reader(t)
	id := uuid.Must(uuid.NewV7()).String()
	enrolSarah(t, rig, id)

	const token = "pat:0192f00d-0000-7000-8000-00000000000a"
	sarah := principalNamed("sarah.chen", iam.KindPerson,
		[]iam.Grant{iam.GrantWorklet, iam.GrantDoclet})
	sarah.ID = uuid.MustParse(id)
	sarah.Via = token
	herToken := rig.writer.As(sarah)

	const session = "session:0192f00d-0000-7000-8000-00000000000b"
	admin := principalNamed("ana.admin", iam.KindPerson,
		[]iam.Grant{iam.GrantAdmin})
	admin.Via = session
	byBrowser := rig.writer.As(admin)
	admin.Via = "pat:0192f00d-0000-7000-8000-00000000000c"
	adminToken := rig.writer.As(admin)

	for _, step := range []struct {
		reason  string
		gesture func() error
	}{
		{"my laptop was stolen", func() error {
			_, err := herToken.Revoke(t.Context(), id, "op-revoke",
				"my laptop was stolen")
			return err
		}},
		{"left the building", func() error {
			_, err := byBrowser.SetStage(t.Context(), id, iam.StageSuspended,
				"op-suspend", "left the building")
			return err
		}},
		{"came back", func() error {
			_, err := rig.writer.SetStage(t.Context(), id, iam.StageActive,
				"op-restore", "came back")
			return err
		}},
		{"left for good", func() error {
			_, err := byBrowser.Remove(t.Context(), id, "op-remove", "left for good")
			return err
		}},
	} {
		if err := step.gesture(); err != nil {
			t.Fatalf("%s: %v", step.reason, err)
		}
		rig.drain()
	}
	if _, err := adminToken.SetStage(t.Context(), id, iam.StageSuspended,
		"op-suspend-by-token", "suspended by a pipeline"); !errors.Is(err,
		iamdomain.ErrTokenRefused) {
		t.Errorf("a suspension through a token answered %v, want ErrTokenRefused", err)
	}
	rig.drain()

	page, err := reader.History(t.Context(), iamdomain.HistoryQuery{Person: id})
	if err != nil {
		t.Fatalf("read the trail: %v", err)
	}
	rows := map[string]iamdomain.HistoryRow{}
	for _, row := range page.Entries {
		rows[row.Reason] = row
	}
	if row, ok := rows["suspended by a pipeline"]; ok {
		t.Errorf("a suspension refused through a token is on the trail: %+v", row)
	}
	for reason, want := range map[string]struct{ actor, via string }{
		"my laptop was stolen": {"sarah.chen", token},
		"left the building":    {"ana.admin", session},
		"came back":            {"ana.admin", ""},
		"left for good":        {"ana.admin", session},
	} {
		row, ok := rows[reason]
		if !ok {
			t.Errorf("the trail holds no row for %q: %+v", reason, page.Entries)
			continue
		}
		if row.Actor != want.actor || row.OperatorID != want.via {
			t.Errorf("%q is on the trail as %q through %q, want %q through %q",
				reason, row.Actor, row.OperatorID, want.actor, want.via)
		}
	}
}

// AN ENTRY NAMES THE LOGIN OF WHOEVER IT IS ABOUT, WHILE THEY ARE ENROLLED.
//
// The trail names its subject by id, with the login on their row beside it. A
// removal erases what identified them, so their entries then name nobody: the
// CONTROL. Mutation: drop the join and the suspension's entry names nobody.
func TestATrailEntryNamesTheLoginOfWhoeverItIsAbout(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	reader := rig.reader(t)
	id := uuid.Must(uuid.NewV7()).String()
	enrolSarah(t, rig, id)
	if _, err := rig.writer.SetStage(t.Context(), id, iam.StageSuspended,
		"op-suspend", "a leave"); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	rig.drain()
	logins := func() map[string]string {
		t.Helper()
		page, err := reader.History(t.Context(), iamdomain.HistoryQuery{Person: id})
		if err != nil {
			t.Fatalf("read the trail: %v", err)
		}
		out := map[string]string{}
		for _, row := range page.Entries {
			out[row.Reason] = row.Login
		}
		return out
	}
	if got := logins()["a leave"]; got != "sarah.chen" {
		t.Errorf("the suspension's entry names %q, want sarah.chen", got)
	}
	if _, err := rig.writer.Remove(t.Context(), id, "op-remove", "gone"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	rig.drain()
	if got := logins()["a leave"]; got != "" {
		t.Errorf("after the removal the suspension's entry names %q, want nobody", got)
	}
}

// A GESTURE A PERSON MAKES THROUGH THE NODE IS THEIRS ON THE TRAIL.
//
// The node's own writer writes sign-ins, sign-outs, second factors' spends,
// redemptions and reset links, the person holding no grant the record asks of
// its party. Written [iamdomain.Writer.For] the person, the row names them and
// the session it came through, while what the writer may do stays the node's:
// the node writing for a person holding no grant still suspends. The CONTROL
// is the node writing for itself, named as the node. Mutation: leave the
// author unchanged in For and the person's row names the node; carry the
// person's grants and the stage change is refused.
func TestAGestureAPersonMakesThroughTheNodeIsTheirsOnTheTrail(t *testing.T) {
	t.Parallel()
	rig := newWriteRig(t)
	reader := rig.reader(t)
	id := uuid.Must(uuid.NewV7()).String()
	enrolSarah(t, rig, id)
	node := rig.writer.As(principalNamed("node-0", iamdomain.NodeKind,
		[]iam.Grant{iam.GrantAdmin}))

	sarah := principalNamed("sarah.chen", iam.KindPerson, nil)
	sarah.ID = uuid.MustParse(id)
	expires := brokerAt.Add(time.Hour)
	theirs := uuid.Must(uuid.NewV7()).String()
	sarah.Via = iam.SessionName(theirs)
	nodes := uuid.Must(uuid.NewV7()).String()
	proof := rig.proved(id)
	for _, open := range []struct {
		by      *iamdomain.Writer
		lineage string
	}{{node.For(sarah), theirs}, {node, nodes}} {
		if _, err := open.by.OpenSession(t.Context(), iamdomain.SessionStart{
			Lineage: open.lineage, Person: id, AbsoluteExpiresAt: fleettime.StoredDeadline(expires),
			OpID: "session:" + open.lineage, Proof: proof,
		}); err != nil {
			t.Fatalf("open a session: %v", err)
		}
	}
	if _, err := node.For(sarah).SetStage(t.Context(), id, iam.StageSuspended,
		"op-suspend", "a leave"); err != nil {
		t.Errorf("the node writing for a person holding no grant was refused a "+
			"stage change it may make: %v", err)
	}
	rig.drain()

	page, err := reader.History(t.Context(), iamdomain.HistoryQuery{Person: id})
	if err != nil {
		t.Fatalf("read the trail: %v", err)
	}
	type author struct {
		actor    string
		kind     iam.Kind
		operator string
	}
	got := map[string]author{}
	for _, row := range page.Entries {
		got[row.ObjectID] = author{row.Actor, row.ActorKind, row.OperatorID}
	}
	for lineage, want := range map[string]author{
		theirs: {"sarah.chen", iam.KindPerson, iam.SessionName(theirs)},
		nodes:  {"node-0", iamdomain.NodeKind, "node-0"},
	} {
		if got[lineage] != want {
			t.Errorf("the session %s opened on the trail as %+v, want %+v",
				lineage, got[lineage], want)
		}
	}
}
