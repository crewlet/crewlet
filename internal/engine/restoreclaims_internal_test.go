package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/jetstream/externaltest"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
)

// NOTHING SAYS "EVERYTHING UP TO HERE" OF MORE THAN THE RESTORED LOG HOLDS. A wake feed's mark, another node's backup
// point and a person's read cursor are copied after the logs, so written while the backup ran they reach past the
// end of the log that is restored, and would count the records written after the restore: a group made again would
// skip them, the trim would delete them as backed up, and the person would never see them as unread. ON AN EXTERNAL
// BROKER, where another node's point stays ([restoredNodes]).
//
// Mutations: leave the marks, the points or the cursors; hold them to their number alone.
func TestARestoredCompanyCountsNoRecordWrittenAfterTheRestore(t *testing.T) {
	t.Parallel()
	ctx, e := t.Context(), mixedNode(t)
	stream, chat := iamdomain.Domain{}.Stream().Name, chatlet.Domain{}.Stream().Name
	room, thread := coordtest.ChatID("room"), coordtest.ChatID("thread")
	claims := func(fleet coord.Fleet, node string, gen uint32, seq uint64) {
		t.Helper()
		_, err := fleet.RaiseFeedMark(ctx, coord.FeedMark{Stream: stream, Group: "group-" + node, Generation: gen, Floor: seq})
		if err == nil {
			err = fleet.PutBackupPoint(ctx, coord.BackupPoint{Owner: node, At: e.FleetTime().Proved(), Verified: true,
				Streams: map[string]coord.Position{stream: {Stream: stream, Generation: gen, Seq: seq}}})
		}
		if err == nil {
			read := map[string]int64{room: statelog.Position{Stream: chat, Generation: gen, Seq: seq}.Packed()}
			_, err = fleet.AdvanceChatRead(ctx, node, coord.ChatReadDelta{Cursors: read,
				ThreadCursors: map[string]int64{thread: read[room]}})
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	claims(e.backends.Fleet, "before", 0, 1)
	first, m := backUp(t, e)
	claims(e.backends.Fleet, "after", 0, 1_000)
	claims(e.backends.Fleet, "reanchored", 1, 1)
	second, _ := backUp(t, e)
	dir := copiedApart(t, first, second, func(name string) bool { return strings.HasPrefix(name, "KV_") })
	boot := *e.boot
	e.Stop(context.Background())

	target := externalTarget(t, boot)
	if _, err := Restore(ctx, target, RestoreOptions{From: dir}); err != nil {
		t.Fatal(err)
	}
	r, err := New(ctx, Options{Bootstrap: target, Company: directoryConfig(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop(context.Background())
	ends := map[string]uint64{}
	for _, s := range m.Streams {
		var state struct {
			LastSeq uint64 `json:"last_seq"`
		}
		if err := json.Unmarshal(s.State, &state); err != nil {
			t.Fatal(err)
		}
		ends[s.Name] = state.LastSeq
	}
	written := statelog.Position{Stream: stream, Seq: ends[stream] + 1}
	next := statelog.Position{Stream: chat, Seq: ends[chat] + 1}
	points, err := r.backends.Fleet.BackupPoints(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range []string{"before", "after", "reanchored"} {
		mark, _, markErr := r.backends.Fleet.FeedMark(ctx, stream, "group-"+node)
		state, readErr := r.backends.Fleet.ChatRead(ctx, node)
		if markErr != nil || readErr != nil {
			t.Fatal(markErr, readErr)
		}
		said := map[string]statelog.Position{
			"feed mark":     {Stream: stream, Generation: mark.Generation, Seq: mark.Floor},
			"room cursor":   statelog.Unpack(chat, state.Cursors[room]),
			"thread cursor": statelog.Unpack(chat, state.ThreadCursors[thread]),
		}
		for _, p := range points {
			if at := p.Streams[stream]; p.Owner == node {
				said["backup point"] = statelog.Position{Stream: stream, Generation: at.Generation, Seq: at.Seq}
			}
		}
		for what, at := range said {
			first := written
			if at.Stream == chat {
				first = next
			}
			before, err := at.Before(first)
			if err != nil || !before {
				t.Errorf("the %s written %s the first copy says everything up to %s, which counts the record written "+
					"after the restore at %s (%v)", what, node, placed(at), placed(first), err)
			}
			if node == "before" && (at.Seq != 1 || at.Generation != 0) && at.Stream == stream {
				t.Errorf("the %s written before the first copy says %s, want it as it was", what, placed(at))
			}
		}
		if len(said) != 4 {
			t.Errorf("%s has %d of the four", node, len(said))
		}
	}
}

func placed(at statelog.Position) string {
	return fmt.Sprintf("%d of generation %d", at.Seq, at.Generation)
}

// A CLUSTER'S OWN RESTORE LEAVES THE SAME BEHIND, and the engine's comes after it: what the store says past the end of
// a log is held to that end. A GENERATION ABOVE THE BACKUP'S STANDS THERE, since the log can be in it with the record
// that opened it trimmed; on a log that shows that record, it is the log's.
//
// Mutations: hold only what this restore brought back; bring every generation back to the backup's; read no opener.
func TestARestoreBesideAClusterHoldsItsStoreToItsLogs(t *testing.T) {
	t.Parallel()
	ctx, srv := t.Context(), externaltest.Start(t, queue.MaxPayloadBytes)
	e := bootDirectoryNodeWith(t, nil, func(b *config.Bootstrap) {
		b.Node.ID = coverageNodeID
		b.Stream = config.Stream{Type: config.StreamNATS, URL: srv.URL(), Token: externaltest.Token}
		b.Coordination.Type = config.CoordinationEmbeddedKV
	})
	applyIdentityRecord(t, e)
	stream := iamdomain.Domain{}.Stream().Name
	for group, at := range map[string]coord.FeedMark{"past": {Floor: 1_000_000}, "above": {Generation: 3, Floor: 1}} {
		at.Stream, at.Group = stream, group
		if _, err := e.backends.Fleet.RaiseFeedMark(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	dir, m := backUp(t, e)
	target := restoreTarget(t, *e.boot)
	target.Stream = e.boot.Stream
	e.StopInstead() // By what runs it, so that nobody waits for it.
	e.Stop(context.Background())
	if _, err := Restore(ctx, target, RestoreOptions{From: dir}); err != nil {
		t.Fatal(err)
	}

	broker, err := openRestoreBroker(ctx, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer broker.Close()
	entry, _ := registrationFor(iamdomain.Domain{}.Name())
	timing := jsprovision.Clustered(false).Timing()
	end, err := restoredEnd(ctx, broker, timing, entry, m.Domains[stream].Generation)
	if err != nil {
		t.Fatal(err)
	}
	fleet, err := kv.OpenFleet(ctx, broker.JetStream(), coordinationStoresOf(target).fleet)
	if err != nil {
		t.Fatal(err)
	}
	past, _, err := fleet.FeedMark(ctx, stream, "past")
	if err != nil || past.Floor != end.Seq || past.Generation != end.Generation {
		t.Errorf("the mark past the log's end says %+v (%v), want the end, %s", past, err, placed(end))
	}
	above, _, err := fleet.FeedMark(ctx, stream, "above")
	if err != nil || above.Generation != 3 || above.Floor != 1 {
		t.Errorf("the mark of a later generation says %+v (%v), want it as it was", above, err)
	}

	opener, _ := entry.Generation.GenerationSubject(7)
	subject := topics.LogSubject(entry.Domain.Stream().SubjectPrefix, opener.Kind, opener.ID)
	if _, err := broker.JetStream().Publish(ctx, subject, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	got, err := restoredEnd(ctx, broker, timing, entry, m.Domains[stream].Generation)
	if want := (statelog.Position{Stream: stream, Generation: 7, Seq: end.Seq + 1}); err != nil || got != want {
		t.Errorf("a log whose last record opened generation 7 ends at %+v (%v), want %+v", got, err, want)
	}
}
