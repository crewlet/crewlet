package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/shortcopy/lastwhole"
	"github.com/crewlet/crewlet/internal/words"
)

// A RESTORE ONTO A CLUSTER of embedded members needs all of its servers at once, and no engine runs on any of them: a member
// alone never has a majority, and an engine would make empty streams. So one server has the backup ([Restore]), and each other
// one only runs its broker for it ([ServeRestore]). They tell each other over the cluster itself, which takes no majority.
//
// NO SERVER TAKES PART WITH WHAT AN EARLIER RESTORE LEFT. While they wait none runs any streams. Once each has said so for this
// restore, each empties its store and starts it, and the first stream is made once each has said that too and the group counts them all.
// One that went on with an earlier log beside two that were new stayed out of the group that those had made, for good (measured, 1 of 9
// restores that were made again), or brought into theirs what the log says of streams that nobody has whole.
//
// EACH OF THEM HAS THE MARK of an unfinished restore ([RestoreMarker]) from before anything is written on it until every copy of
// every stream is whole and synced. Without it on all, two that hold half a company could start and go on with that.

// ErrClusterHolds refuses a restore onto a server of a cluster that has streams of its own, forced or not: the others may be
// using them.
var ErrClusterHolds = errors.New("engine: this server has streams of a cluster")

// ErrRestoreServer ends a restore onto a cluster over one of its other servers.
var ErrRestoreServer = errors.New("engine: a restore onto a cluster needs every server of it")

// restoreSubject is where a server that takes part in a restore answers. No stream takes what is sent there.
const restoreSubject = "crewlet.restore.server"

const (
	// restoreAskEvery is how often the others are asked again, and how long their answers are waited for: a round trip within a
	// network. A machine whose disk is busy with the restore may miss some.
	restoreAskEvery = 2 * time.Second

	// restoreSilence is how long one of them may say nothing before the restore ends: as long as a node's broker may take to
	// come back to the others ([jetstream] gives a lost member as much), and little beside the minutes a restore takes.
	restoreSilence = 30 * time.Second

	// restoreCounted is how long the cluster may take to count a server that has started, and restoreCountEvery how often it is looked at.
	// One that started ten seconds after two others was counted within 2.8 seconds in each of five trials, on a machine of two cores.
	restoreCounted    = 30 * time.Second
	restoreCountEvery = 250 * time.Millisecond

	// restoreSettles is how long a server runs before a stream with consumers is restored into it. nats-server looks once, 30 seconds after
	// it has read its own log, for consumers that the cluster hasn't placed, and DELETES THEM: as it restores a stream it has all of the
	// stream's at once, and the cluster places some fifteen a second (measured, on two cores), so a company of a few hundred agents lost
	// mailboxes. It tells nobody when it has looked. Its log is empty here and read before the server answers, so the five seconds on top
	// are for a machine too busy to look in time.
	restoreSettles = 35 * time.Second

	// restoreLast bounds each word before the first write, for which a server stops its broker or starts it anew, and the last write, that
	// the restore is over, for which the cluster may have to elect.
	restoreLast = time.Minute

	// restoreStops is how long a server's broker may take to stop, before the command ends without it: one with the mailboxes of a thousand
	// agents took up to two minutes (measured, three of them on two cores), and one whose groups were stuck a quarter of an hour.
	restoreStops = 5 * time.Minute

	// restoreOverEvery is how often a server that waits looks whether its restore is over: each hears so at once where it can be reached,
	// and one that couldn't has been waiting for minutes. restoreOverRead bounds such a look, and that of somebody who has to know.
	restoreOverEvery = 5 * time.Second
	restoreOverRead  = 10 * time.Second
)

// restoreAsk is what the server with the backup asks the others.
type restoreAsk struct {
	Want    string `json:"want"`
	Restore string `json:"restore,omitempty"`
}

const (
	wantHere  = "here"  // who is there
	wantStop  = "stop"  // run no streams until Restore has you start
	wantStart = "start" // empty your store and run it, for Restore
	wantDone  = "done"  // it is over ([coord.RestoreOver])
)

// restoreServer is one server's answer.
type restoreServer struct {
	Node   string `json:"node"`
	Copies int    `json:"copies"` // stream.replicas of its file

	// Limit and Left are what its broker has room for ([restoreRoom]).
	Limit int64                  `json:"limit"`
	Left  int64                  `json:"left"`
	Set   jetstream.BudgetSource `json:"set"`

	// Ready is the restore for which it waits without any streams, and Restore the one for which it started on an empty store, NONE FOR A
	// SERVER THAT WAS STARTED AGAIN since: it holds nothing of what was written.
	Ready   string `json:"ready,omitempty"`
	Restore string `json:"restore,omitempty"`
	Done    bool   `json:"done,omitempty"` // and that it knows to be over

	// Began is, for one that was started again, the restore that its mark names.
	Began string `json:"began,omitempty"`

	// Stored is how many bytes its broker holds as it answers.
	Stored uint64 `json:"stored,omitempty"`
}

// ontoCluster reports whether a restore onto b goes onto a cluster of embedded members.
func ontoCluster(b *config.Bootstrap) bool {
	return b.BrokerKind() == placement.BrokerMember && b.Stream.Cluster.Name != ""
}

// RestoredNote is the file that says, beside the node's store, which restore onto its cluster is done on this server, and whether an engine
// has run since on what it left.
//
// THE END OF A RESTORE IS A FACT IN THE CLUSTER ([coord.RestoreOver]), written by the server with the backup once every copy is whole and
// before it tells anybody. TOLD BEFORE IT HAS WRITTEN OUT ITS OWN STORE: the fact stands on a majority by then, and each server's mark goes
// only once that server's own store is synced. One that didn't hear it finds it there, for as long as it runs, and one that was started
// again since ends the restore with it ([endHere]).
func RestoredNote(b *config.Bootstrap) string { return b.Store.Path + ".restored" }

// restoreSays is what the mark and the note of a restore hold.
type restoreSays struct {
	Says string `json:"says"`

	// Restore is which, empty in the mark of a server that has waited for one alone, and on a node that is no cluster's.
	Restore string `json:"restore,omitempty"`
	From    string `json:"from,omitempty"` // The backup, on the server that has it.

	Ran bool `json:"ran,omitempty"` // In a note: an engine has run since, so the streams are the company's ([restoredIsRun]).
}

// saysOf reads the mark or the note at path, false where there is none.
func saysOf(path string) (is restoreSays, found bool, err error) {
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return restoreSays{}, false, nil
	}
	if err == nil {
		err = json.Unmarshal(body, &is)
	}
	if err != nil {
		return restoreSays{}, false, fmt.Errorf("engine: read which restore %s is of: %w", path, err)
	}
	return is, true, nil
}

// noteOf reads this server's note, false where there is none. ONE THAT CAN'T BE READ IS NONE: whoever goes by it asks the cluster then, or
// takes the streams for the company's.
func noteOf(b *config.Bootstrap) (note restoreSays, found bool) {
	note, found, _ = saysOf(RestoredNote(b))
	return note, found
}

// write has path say is, in one step and for good.
func (is restoreSays) write(path string) error {
	body, err := json.Marshal(is)
	if err != nil {
		return err
	}
	if err = hostbox.ReplaceFile(path, bytes.NewReader(append(body, '\n'))); err != nil {
		return err
	}
	return hostbox.SyncDir(filepath.Dir(path))
}

// noteRestored has the note in place of the mark, one of which is there at any moment.
func noteRestored(b *config.Bootstrap, restore, from string) error {
	path := RestoredNote(b)
	is := restoreSays{Says: "A restore onto this server's cluster is done here, and no engine has run since. Crewlet keeps this file.",
		Restore: restore, From: from}
	if err := is.write(path); err != nil {
		return fmt.Errorf("%w: note at %s that it is done: %w", ErrPartlyRestored, path, err)
	}
	return removeMarker(b)
}

// dropMarkerBesideNote removes the marker where the note is there too, of the same restore: a power cut between the two steps of [noteRestored]
// leaves both, once all was synced. THE MARK OF ANOTHER RESTORE STANDS, which one between the steps of [writeMarker] leaves: nothing is emptied here
// by then, but that restore had begun, and the others may have been. UNDER THE STORE'S LOCKS, since a restore that ends has both for a moment.
func dropMarkerBesideNote(b *config.Bootstrap, locks *storeLocks) error {
	both := func() (bool, error) {
		note, noted := noteOf(b)
		if !noted {
			return false, nil
		}
		mark, marked, err := saysOf(RestoreMarker(b))
		if err != nil {
			return false, fmt.Errorf("engine: whether a restore onto this server ended: %w", err)
		}
		return marked && mark.Restore == note.Restore, nil
	}
	if are, err := both(); err != nil || !are {
		return err
	}
	if err := locks.holdNew(storePaths(b)...); err != nil {
		return err
	}
	if are, err := both(); err != nil || !are { // Whoever had the locks may have ended.
		return err
	}
	return removeMarker(b)
}

// restoredIsRun has the note say that an engine has run, once this node's broker serves with the others.
//
// NEVER BEFORE: a server that is started alone and waits for the others would have its streams taken for the company's, and nothing would let
// the restore go on. AND NEVER LEFT AS IT WAS: a later restore would replace what the company did since, so a node that can't write it doesn't
// start. KEPT, NOT REMOVED: with too few servers up to say that the restore is over, this one still starts beside one that waits for it
// ([refuseWhileRestored]), where each would wait for the other. One that can't be read goes.
func restoredIsRun(b *config.Bootstrap) error {
	if !ontoCluster(b) || b.Store.Scratch || b.Store.Path == "" {
		return nil
	}
	path := RestoredNote(b)
	note, found := noteOf(b)
	var err error
	switch {
	case !found:
		err = removeForGood(path, hostbox.SyncDir)
	case !note.Ran:
		note.Ran, note.Says = true, "The last restore onto this server's cluster is over, and an engine has run here since. Crewlet keeps this file."
		err = note.write(path)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("engine: have %s no longer say that no engine has run since a restore: %w", path, err)
	}
	return nil
}

// restoreOver is whether the restore called id is over, by the cluster's own word ([coord.RestoreOver]) over js. NO PROOF that the read is the
// newest is asked for: the word is never taken back, so one that comes late only has somebody ask again.
func restoreOver(ctx context.Context, b *config.Bootstrap, js natsjs.JetStream, id string) (bool, error) {
	if id == "" {
		return false, nil
	}
	is, found, err := kv.FindRestoreOver(ctx, js, coordinationStoresOf(b).fleet)
	return found && is.Restore.String() == id, err
}

// refuseWhileRestored refuses an engine's start on a cluster of which another server waits for the end of a restore. ASKED BEFORE
// THIS ONE IS A MEMBER and once more once it is one. A server that waits for a restore which is over keeps nobody out: by the cluster's word,
// or by this server's own note, since two that are done have no majority before either starts ([overByNote]).
func refuseWhileRestored(ctx context.Context, b *config.Bootstrap, conn *nats.Conn) error {
	if !ontoCluster(b) {
		return nil
	}
	waiting, err := whoWaits(ctx, conn)
	if err != nil || len(waiting) == 0 {
		return err
	}
	over, err := overByNote(b)
	if err != nil {
		return err
	}
	js, err := jsapi.Account().Client(conn)
	if err != nil {
		return fmt.Errorf("engine: ask the cluster whether a restore is over: %w", err)
	}
	for _, node := range slices.Sorted(maps.Keys(waiting)) {
		is := waiting[node]
		id := cmp.Or(is.Restore, is.Began)
		if is.Done || id != "" && id == over {
			continue
		}
		if err = refuseFor(ctx, b, js, node, id); err != nil {
			return err
		}
	}
	return nil
}

// overByNote is the restore that this server's own note says is over, empty for none. ONCE AN ENGINE HAS RUN, ONLY WHERE THE SERVER HAS
// STREAMS: an emptied one is no majority with the one that runs, so nobody would lead, and nobody say why. It asks, and is told what to do.
func overByNote(b *config.Bootstrap) (string, error) {
	note, _ := noteOf(b)
	if !note.Ran {
		return note.Restore, nil
	}
	kept, err := jetstream.StreamsKept(b.Stream.StoreDir)
	if err != nil || len(kept) == 0 {
		return "", err
	}
	return note.Restore, nil
}

// whoWaits is each server of the cluster that waits for a restore, by node, none where nobody does.
func whoWaits(ctx context.Context, conn *nats.Conn) (map[string]restoreServer, error) {
	body, err := json.Marshal(restoreAsk{Want: wantHere})
	if err != nil {
		return nil, err
	}
	first, cancel := context.WithTimeout(ctx, restoreAskEvery)
	defer cancel()
	msg, err := conn.RequestWithContext(first, restoreSubject, body)
	switch {
	case errors.Is(err, nats.ErrNoResponders):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("engine: ask whether a server of the cluster waits for a restore's end: %w", err)
	}
	var is restoreServer
	if err = json.Unmarshal(msg.Data, &is); err != nil {
		return nil, fmt.Errorf("engine: read what a server of the cluster that waits for a restore's end says: %w", err)
	}
	// THE OTHERS TOO, of which each may wait for something else.
	more, stop := context.WithTimeout(ctx, restoreAskEvery/4)
	defer stop()
	have, err := (&restoreCluster{}).ask(more, conn, wantHere, func(map[string]restoreServer) bool { return false })
	if have == nil {
		return nil, err
	}
	have[is.Node] = is
	return have, nil
}

// refuseFor refuses an engine's start over node, which waits for the restore called id, empty for none.
func refuseFor(ctx context.Context, b *config.Bootstrap, js natsjs.JetStream, node, id string) error {
	const goOn = "where the backup is, run the same `crewlet restore` again, and start the engines once every server has said that it is done there"
	if id == "" {
		return fmt.Errorf("%w, or `crewlet restore -serve` runs on %s for none. If a restore was begun: %s. If this cluster is in use and none was, "+
			"end `crewlet restore -serve` on %s", ErrRestoreIncomplete, node, goOn, node)
	}
	ctx, cancel := context.WithTimeout(ctx, restoreOverRead)
	defer cancel()
	for {
		over, err := restoreOver(ctx, b, js, id)
		switch {
		case over:
			return nil
		case err == nil:
			return fmt.Errorf("%w: %s waits for the end of one, and the cluster has no word that it is over. To go on, %s", ErrRestoreIncomplete, node, goOn)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w, or that can't be read: %s waits for the end of one, and too few servers run to say whether it is over. If the engines "+
				"have run since, end `crewlet restore -serve` on %s and start them. If not, %s: %w", ErrRestoreIncomplete, node, node, goOn, err)
		case <-time.After(restoreCountEvery):
		}
	}
}

// ownStreams refuses a server of a cluster that has streams of its own: one without a restore's mark, and without the note of one after
// which no engine has run.
func ownStreams(b *config.Bootstrap) error {
	switch _, err := os.Stat(RestoreMarker(b)); {
	case err == nil:
		return nil
	case !errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("engine: whether a restore onto this server ended: %w", err)
	}
	if note, found := noteOf(b); found && !note.Ran {
		return nil
	}
	kept, err := jetstream.StreamsKept(b.Stream.StoreDir)
	if err != nil {
		return err
	}
	if len(kept) > 0 {
		return fmt.Errorf("%w: stream.store_dir %s holds %s, and no restore left them there. A restore onto a cluster "+
			"never replaces them, with -force either. %s", ErrClusterHolds, b.Stream.StoreDir, words.AndMore(kept, namesInARefusal), newStores)
	}
	// WHAT A BROKER KEEPS BESIDE THEM outlasts its own files where somebody removed those alone, and nothing makes room of it in a restore.
	if kept, err = shortcopy.StreamsBeside(b.Stream.StoreDir); err != nil {
		return fmt.Errorf("engine: what is kept of streams in stream.store_dir %s can't be read: %w", b.Stream.StoreDir, err)
	}
	if len(kept) > 0 {
		return fmt.Errorf("%w: stream.store_dir %s has none of a broker's own files any more, but its folders %s and %s still hold what one "+
			"kept of %s. That may be the last copy of something, so a restore onto a cluster never replaces it, with -force either. %s",
			ErrClusterHolds, b.Stream.StoreDir, lastwhole.Dir, shortcopy.AsideDir, words.AndMore(kept, namesInARefusal), newStores)
	}
	return nil
}

// newStores is what to do where a server's store may not be replaced: first what keeps the company.
const newStores = "To go on with it, end `crewlet restore -serve` wherever that runs, and start the engines. To replace it with the backup, " +
	"which gives up everything written since: " + anewEverywhere

// anewEverywhere is what a restore onto a cluster in use takes.
const anewEverywhere = "give every server of the cluster a new, empty stream.store_dir and store.path, and keep the old ones"

// namesInARefusal is how many streams or files a refusal names before it counts the rest.
const namesInARefusal = 3

// startEmpty starts b's broker for a restore onto its cluster, on a store with nothing in it. ONLY UNDER ITS OWN MARK is what the store
// holds a broken-off restore's, whoever asks for this.
func startEmpty(ctx context.Context, b *config.Bootstrap) (*jetstream.Coordination, error) {
	if _, err := os.Stat(RestoreMarker(b)); err != nil {
		return nil, fmt.Errorf("engine: the mark that a restore onto this server isn't over: %w", err)
	}
	cfg, err := streamConfig(ctx, b)
	if err != nil {
		return nil, err
	}
	cfg.LeafPort, cfg.LeafHost, cfg.LeafAdvertise = 0, "", ""
	broker, err := jetstream.OpenRestoreMember(ctx, cfg, true)
	if err != nil {
		return nil, fmt.Errorf("engine: start the broker to restore into: %w", err)
	}
	return broker, nil
}

// openRestoreWait starts this server's own broker without streams, to meet the others of its cluster.
func openRestoreWait(ctx context.Context, b *config.Bootstrap) (*jetstream.Coordination, error) {
	cfg, err := brokerOf(b)
	if err != nil {
		return nil, err
	}
	broker, err := jetstream.OpenRestoreWait(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("engine: start the broker to wait for the cluster's other servers: %w", err)
	}
	return broker, nil
}

// meetForRestore waits until every other server of b's cluster is there and can take part, over a broker without streams that whoever
// asked closes, with an error too: [errRestoreOver] once the one called began is.
func meetForRestore(ctx context.Context, b *config.Bootstrap, began string, within time.Duration, progress backup.Progress) (_ *restoreCluster,
	_ map[string]restoreServer, meets *jetstream.Coordination, err error) {
	node, err := config.ResolveNodeID(b, nil)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("engine: %w", err)
	}
	if meets, err = openRestoreWait(ctx, b); err != nil {
		return nil, nil, nil, err
	}
	r := &restoreCluster{others: b.Stream.Cluster.OtherMembers(), self: node, copies: max(b.Stream.Replicas, 1), id: uuid.NewString()}
	// THE OTHERS MAY NEVER SERVE AGAIN, where what this server's mark is of ended there without it.
	ctx, stop := untilOver(ctx, b, meets.JetStream(), began)
	defer stop()
	if began != "" {
		progress.Say(stoppedInside)
	}
	if within > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, within, fmt.Errorf("%w: not all of the others were there within %s", ErrRestoreServer, within))
		defer cancel()
	}
	have, err := r.gather(ctx, meets.Conn(), progress)
	return r, have, meets, err
}

// errRestoreOver ends the wait of a server that was started again for what is over by now.
var errRestoreOver = errors.New("engine: the restore that this server was in is over")

// untilOver is ctx until the restore called id is over, as the cluster says over js, whose cause is [errRestoreOver] then.
func untilOver(ctx context.Context, b *config.Bootstrap, js natsjs.JetStream, id string) (_ context.Context, stop func()) {
	ctx, end := context.WithCancelCause(ctx)
	if id == "" {
		return ctx, func() { end(nil) }
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			look, cancel := context.WithTimeout(ctx, restoreOverRead)
			over, _ := restoreOver(look, b, js, id) // What can't be read is asked again.
			cancel()
			if over {
				end(errRestoreOver)
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(restoreOverEvery):
			}
		}
	}()
	return ctx, func() { end(nil); <-done }
}

// stopHere stops the broker of a command that ends, and leaves one that doesn't stop to the process's end: by then the server's mark stands, or the
// restore is over, so what it hasn't written out is missed by nobody.
func stopHere(broker interface{ CloseWithin(time.Duration) error }, progress backup.Progress) {
	still := time.AfterFunc(restoreSilence, func() { progress.Say("waiting until this server's broker has stopped, for up to %s", restoreStops) })
	defer still.Stop()
	if err := broker.CloseWithin(restoreStops); err != nil {
		progress.Say("this command ends without its broker: %v", err)
	}
}

// asksOthers is a broker without streams, over which a server asks what the others of its cluster hold.
type asksOthers interface {
	JetStream() natsjs.JetStream
	HeldElsewhere(ctx context.Context, self string, others int, stood shortcopy.Stood, say func(missing string)) error
	Close()
}

// endHere ends the restore that mark is of on this server, which was stopped in the middle of it: it is over, as the cluster said over asks,
// which this closes. WHAT ITS BROKER HOLDS GOES, since nobody knows whether that was written out, and its engine copies it from the others.
// NOT BEFORE THEY HAVE ALL OF IT, however long that takes: another one may have been emptied the same way a moment ago. ITS DATABASES STAY:
// they were synced before the restore could be over, and on the server with the backup they are the only ones.
func endHere(ctx context.Context, b *config.Bootstrap, asks asksOthers, mark restoreSays, progress backup.Progress) error {
	defer asks.Close()
	progress.Say("that restore is over: this server lets go of what it had of the streams once every other one holds them whole")
	cfg, err := brokerOf(b)
	if err != nil {
		return err
	}
	stood, err := stoodAfter(ctx, b, asks, mark.Restore)
	if err == nil {
		err = asks.HeldElsewhere(ctx, cfg.ServerName, b.Stream.Cluster.OtherMembers(), stood, func(missing string) {
			progress.Say("waiting until the others hold everything: %s", missing)
		})
	}
	if err != nil {
		return fmt.Errorf("%w: that restore is over, and this server kept what it had, as the others don't hold everything yet. Run this again once "+
			"their engines run: %w", ErrRestoreIncomplete, err)
	}
	asks.Close()
	return letGo(b, mark)
}

// stoodAfter is how the streams stood once the restore called id was over. It asks again until it is told, or ctx ends.
func stoodAfter(ctx context.Context, b *config.Bootstrap, asks asksOthers, id string) (shortcopy.Stood, error) {
	for {
		is, found, err := kv.FindRestoreOver(ctx, asks.JetStream(), coordinationStoresOf(b).fleet)
		switch {
		case err == nil && found && is.Restore.String() == id:
			return shortcopy.Stood{At: is.At, Ends: is.Streams}, nil
		case err == nil:
			return shortcopy.Stood{}, errors.New("the cluster says so of another restore by now")
		}
		select {
		case <-ctx.Done():
			return shortcopy.Stood{}, errors.Join(context.Cause(ctx), err)
		case <-time.After(restoreOverEvery):
		}
	}
}

// letGo is the part of [endHere] that writes: no streams, and the note in place of the mark.
func letGo(b *config.Bootstrap, mark restoreSays) error {
	cfg, err := brokerOf(b)
	if err != nil {
		return err
	}
	if err = jetstream.EmptyStore(cfg); err != nil {
		return err
	}
	if err = removeSnapshots(b); err != nil {
		return err
	}
	return noteRestored(b, mark.Restore, mark.From)
}

// start has every server of the cluster begin on an empty store, this one among them, over meets, which it closes: this server's broker
// once the group counts them all. ALL HAVE STOPPED BEFORE ANY STARTS, so no log of an earlier restore is there to be followed.
func (r *restoreCluster) start(ctx context.Context, b *config.Bootstrap, meets *jetstream.Coordination, progress backup.Progress) (
	*jetstream.Coordination, error) {
	if err := r.all(ctx, meets.Conn(), wantStop, r.ready, progress); err != nil {
		return nil, err
	}
	meets.Close()
	broker, err := startEmpty(ctx, b)
	if err != nil {
		return nil, err
	}
	if err = r.all(ctx, broker.Conn(), wantStart, r.begun, progress); err == nil {
		r.began = time.Now()
		if err = broker.AwaitCluster(ctx, b.Stream.Replicas); err != nil {
			err = orEnded(ctx, fmt.Errorf("%w. %s: %w", ErrRestoreServer, beginAgain, err))
		} else {
			err = r.counted(ctx, broker.Group, progress)
		}
	}
	if err != nil {
		broker.Close()
		return nil, err
	}
	return broker, nil
}

// all tells want to each other server until holds is true of every one, for restoreLast at most, and says which it waits for once a word
// went unheard. ONE THAT CAME BACK in between is none of them: it is ready for nothing. No stream is made yet.
func (r *restoreCluster) all(ctx context.Context, conn *nats.Conn, want string, holds func(restoreServer) bool, progress backup.Progress) error {
	ended := ctx
	ctx, cancel := context.WithTimeout(ctx, restoreLast)
	defer cancel()
	from, said := time.Now(), ""
	have, err := r.ask(ctx, conn, want, func(have map[string]restoreServer) bool {
		lacks := r.lacks(have, holds)
		if waits := words.And(lacks); len(lacks) > 0 && waits != said && time.Since(from) > restoreAskEvery {
			said = waits
			progress.Say("waiting for %s to be ready", waits)
		}
		return len(lacks) == 0
	})
	if lacks := r.lacks(have, holds); err != nil && len(lacks) > 0 {
		return orEnded(ended, fmt.Errorf("%w: %s went away, or was started again, before anything was restored. %s",
			ErrRestoreServer, words.And(lacks), beginAgain))
	}
	return err
}

// orEnded is err, or the end of ctx where that was ended from outside, by hand as a rule: THAT SAYS NOTHING OF THE OTHER SERVERS, which
// are there and wait.
func orEnded(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return context.Cause(ctx)
	}
	return err
}

// beginAgain is what there is to do where a restore ended before it wrote a stream, on every server alike.
const beginAgain = "Run `crewlet restore -serve` again where it ended, and then this command with -force"

func (r *restoreCluster) ready(is restoreServer) bool { return is.Ready == r.id }
func (r *restoreCluster) begun(is restoreServer) bool { return is.Restore == r.id }

// counted waits until the group that decides where streams go counts every other server, and says which it doesn't. A stream that is
// made before that is refused, or has fewer copies to go to.
func (r *restoreCluster) counted(ctx context.Context, group func() (jetstream.MetaGroup, error), progress backup.Progress) error {
	ended := ctx
	ctx, cancel := context.WithTimeout(ctx, restoreCounted)
	defer cancel()
	said := ""
	for {
		out := slices.Clone(r.there)
		is, err := group()
		if err == nil && is.Leader != "" {
			out = slices.DeleteFunc(out, func(node string) bool {
				return slices.ContainsFunc(is.Peers, func(p jetstream.MetaPeer) bool { return p.Name == node })
			})
		}
		if len(out) == 0 {
			return nil
		}
		if missing := words.And(out); missing != said {
			said = missing
			progress.Say("waiting for the cluster to count %s among its servers", missing)
		}
		select {
		case <-ctx.Done():
			return orEnded(ended, fmt.Errorf("%w: the cluster doesn't count %s among its servers after %s. End `crewlet restore -serve` there. %s: %w", ErrRestoreServer,
				said, restoreCounted, beginAgain, cmp.Or(err, context.Cause(ctx))))
		case <-time.After(restoreCountEvery):
		}
	}
}

// onto is what the streams are restored onto: these servers, of which each is asked whether a stream is gone there, and no stream with readers
// before all have looked for unplaced ones.
func (r *restoreCluster) onto(gone func(ctx context.Context, stream string, servers int, within time.Duration) error, progress backup.Progress) backup.Onto {
	servers := r.others + 1
	return backup.Onto{
		Servers:       servers,
		Gone:          func(ctx context.Context, stream string) error { return gone(ctx, stream, servers, restoreSilence) },
		BeforeReaders: func(ctx context.Context) error { return r.looked(ctx, progress) },
	}
}

// looked waits until every server has looked for consumers that the cluster hasn't placed ([restoreSettles]).
func (r *restoreCluster) looked(ctx context.Context, progress backup.Progress) error {
	left := restoreSettles - time.Since(r.began)
	if left <= 0 {
		return nil
	}
	progress.Say("waiting %s until every server has looked through its new store: one that finds readers there too early deletes them",
		left.Round(time.Second))
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-time.After(left):
		return nil
	}
}

// stoppedInside is what a server says that was stopped in the middle of a restore and waits. TWO LIKE IT leave no majority to say whether that
// one is over: nothing can have been written since then, so it begins again. WHERE SOMETHING WAS, a server whose engine ran since refuses to serve one.
const stoppedInside = "This server was stopped in the middle of a restore. If every other one is done with it, start their engines: it ends here then, and " +
	"nothing is restored. If a second one was stopped like this, stop every engine and restore the backup again: `crewlet restore -serve` on every " +
	"other server, and the restore with -force on the one that has the backup"

// onAnotherServer is where the backup is, in the mark of a server that serves a restore.
const onAnotherServer = "another server of its cluster"

// doneBefore is what a server says that serves again though its restore is done here.
const doneBefore = "A restore is done on this server already, and nothing here changes unless another one begins. If none is to come, end this command and " +
	"start this server's engine. It ends by itself once the engines of the others run"

// servesAfter is the restore that b's server was in as it begins to serve, and whether that one is done here. ONE THAT IS DONE KEEPS ITS NOTE while
// it waits, and has the next one's mark as that starts: with a mark that names none in the note's place, nobody could tell it that its own is over,
// and its engine would stay out for good. Any other server that has none gets a mark here.
func servesAfter(b *config.Bootstrap, locks *storeLocks) (was restoreSays, done bool, err error) {
	if err = dropMarkerBesideNote(b, locks); err != nil {
		return restoreSays{}, false, err
	}
	if err = ownStreams(b); err != nil {
		return restoreSays{}, false, err
	}
	was, marked, err := saysOf(RestoreMarker(b))
	if err != nil || marked {
		return was, false, err
	}
	if note, found := noteOf(b); found && !note.Ran {
		return note, true, nil
	}
	return restoreSays{}, false, writeMarker(b, onAnotherServer, "")
}

// servedNone is err, with which b's server ended before a restore was over, and what stands here now.
func servedNone(b *config.Bootstrap, err error) error {
	mark, marked, unread := saysOf(RestoreMarker(b))
	switch {
	case unread == nil && !marked:
		return fmt.Errorf("engine: no other restore began here, and the one before is done: this server's engine can start: %w", err)
	case unread == nil && mark.neverBegan():
		return fmt.Errorf("%w: %s: %w", ErrRestoreIncomplete, howWithoutOne(b), err)
	}
	return fmt.Errorf("%w: this server stopped before the restore was over, and its mark (%s) stays: %w", ErrPartlyRestored, RestoreMarker(b), err)
}

// neverBegan is whether the mark is says is that of a server which waited for a restore, and on which none began: nothing was written under it. NOT ANY
// THAT NAMES NONE: that of a restore onto a node which was no cluster's names its backup.
func (is restoreSays) neverBegan() bool { return is.Restore == "" && is.From == onAnotherServer }

// howWithoutOne is what to do about such a mark.
func howWithoutOne(b *config.Bootstrap) string {
	return fmt.Sprintf("none has begun here, `crewlet restore -serve` only waited for one. If one is still to come, run that again. If none is, remove %s "+
		"and start the engine: nothing was written under it", RestoreMarker(b))
}

// ServeRestore runs b's broker for a restore that another server of its cluster has the backup of ([Restore]), and returns once
// that one said that it is over. It holds this node's store locks, so no engine starts meanwhile, and its mark, so none starts
// on what a restore left halfway either: from the first on, or on a server that was done with one, from the next one's start ([servesAfter]).
func ServeRestore(ctx context.Context, b *config.Bootstrap, progress backup.Progress) error {
	switch {
	case !HoldsEstate(b) || !ontoCluster(b):
		return fmt.Errorf("%w: -serve is for a server whose own broker is a member of a cluster (stream.cluster)", ErrNoRestoreHere)
	case b.Stream.Cluster.OtherMembers() == 0:
		return fmt.Errorf("%w: stream.cluster.peers names no other server", ErrNoRestoreHere)
	}
	node, err := config.ResolveNodeID(b, nil)
	if err != nil {
		return fmt.Errorf("engine: %w", err)
	}
	locks := &storeLocks{held: map[string]func(){}}
	defer locks.release()
	if err = locks.holdNew(storePaths(b)...); err != nil {
		return err
	}
	// ITS DATABASE COMES FROM THE OTHERS, and one of another company would be asked for what these logs never had.
	if held := filesHeld(b, backup.Manifest{}); len(held) > 0 {
		return fmt.Errorf("%w: it holds %s. This server takes the company from the others: give it a new, empty store.path and "+
			"store.replicated_path", ErrNotEmpty, words.And(held))
	}
	was, done, err := servesAfter(b, locks)
	if err != nil {
		return err
	}
	// WHAT AN EARLIER RESTORE LEFT GOES ONLY ONCE THIS ONE STARTS, under the mark that says what it is ([startEmpty]).
	room := roomOnceStarted(ctx, b, 0)
	is := restoreServer{Node: node, Copies: max(b.Stream.Replicas, 1), Limit: room.limit, Left: room.left, Set: room.source, Began: was.Restore}
	progress.Say("%s waits for the restore. Run `crewlet restore -from <backup>` on the server that has the backup, and "+
		"`crewlet restore -serve` on every other one", node)
	switch {
	case done:
		progress.Say(doneBefore)
	case is.Began != "":
		progress.Say(stoppedInside)
	}
	broker, restore, err := serveRestore(ctx, is, servingBrokers{
		waits: func(ctx context.Context) (servingBroker, error) { return openRestoreWait(ctx, b) },
		runs: func(ctx context.Context, restore string) (servingBroker, error) {
			if unmarked := writeMarker(b, onAnotherServer, restore); unmarked != nil {
				return (*jetstream.Coordination)(nil), unmarked
			}
			return startEmpty(ctx, b)
		},
		over: func(ctx context.Context, broker servingBroker, restore string) bool {
			look, cancel := context.WithTimeout(ctx, restoreAskEvery)
			defer cancel()
			over, _ := restoreOver(look, b, broker.JetStream(), restore) // What can't be read is asked again.
			return over
		},
	}, progress)
	defer func() { stopHere(broker, progress) }()
	if waits, is := broker.(*jetstream.Coordination); is && errors.Is(err, errRestoreOver) {
		if !done { // One that is done has its streams synced, and keeps them.
			if err = endHere(ctx, b, waits, was, progress); err != nil {
				return err
			}
		}
		progress.Say("done here. Start this server's engine")
		return nil
	}
	if err != nil {
		progress.Say("this server's broker is being stopped: %v", err)
		return servedNone(b, err)
	}
	progress.Say("every copy is whole: this server syncs its own")
	if err = broker.Seal(restoreStops); err != nil {
		return fmt.Errorf("%w: %w", ErrPartlyRestored, err)
	}
	if err = noteRestored(b, restore, ""); err != nil {
		return err
	}
	progress.Say("done here. Start this server's engine")
	return nil
}

// storingBroker is a broker that says what it stores, servingBroker what a server that waits needs of its own, and servingBrokers starts
// that, without streams and with an empty store.
type (
	storingBroker interface {
		Conn() *nats.Conn
		JetStream() natsjs.JetStream
		Stored() uint64
	}
	servingBroker interface {
		storingBroker
		Died() *jetstream.Death
		Seal(within time.Duration) error
		CloseWithin(within time.Duration) error
	}
	servingBrokers struct {
		waits func(context.Context) (servingBroker, error)
		runs  func(_ context.Context, restore string) (servingBroker, error)

		// over is whether the cluster says of a restore that it is over.
		over func(_ context.Context, broker servingBroker, restore string) bool
	}
)

// serveRestore does what the server with the backup asks of this one, which is as is says, until a restore is over: the broker that has
// everything of it, and which it was. The broker with an error too, never nil: [errRestoreOver] where this server was started again in the
// middle of the one that is over. NOBODY IS ANSWERED OVER A BROKER THAT IS CLOSED, nor over the one that it gives back.
func serveRestore(ctx context.Context, is restoreServer, open servingBrokers, progress backup.Progress) (servingBroker, string, error) {
	var broker servingBroker = (*jetstream.Coordination)(nil)
	change := func(to func(context.Context) (servingBroker, error)) error {
		if err := broker.CloseWithin(restoreStops); err != nil {
			broker = (*jetstream.Coordination)(nil) // Its store stays locked until this process ends.
			return err
		}
		next, err := to(ctx)
		if err != nil {
			broker = (*jetstream.Coordination)(nil)
			return err
		}
		broker = next
		return nil
	}
	if err := change(open.waits); err != nil {
		return broker, "", err
	}
	var answers *restoreAnswering
	defer func() { answers.end() }()
	look := time.NewTicker(restoreOverEvery)
	defer look.Stop()
	for {
		asked := make(chan restoreAsk, 1)
		var err error
		if answers, err = answerRestore(broker, is, asked); err != nil {
			return broker, "", err
		}
		var ask restoreAsk
		for ask.Want == "" {
			select {
			case <-ctx.Done():
				return broker, "", context.Cause(ctx)
			case <-broker.Died().Done():
				return broker, "", fmt.Errorf("its broker ended: %w", broker.Died().Err())
			case ask = <-asked:
			case <-look.C:
				if one := cmp.Or(is.Restore, is.Began); one == "" || !open.over(ctx, broker, one) {
					continue
				}
				if is.Restore == "" {
					return broker, is.Began, errRestoreOver
				}
				// IT SAYS SO ONCE MORE to the server with the backup, which may be asking still.
				answers.end()
				is.Done = true
				if answers, err = answerRestore(broker, is, asked); err != nil {
					return broker, "", err
				}
				select {
				case <-ctx.Done():
					return broker, "", context.Cause(ctx)
				case <-time.After(2 * restoreAskEvery):
				}
				return broker, is.Restore, nil
			}
		}
		answers.end() // What it says from here on is another thing.
		var says string
		switch ask.Want {
		case wantDone:
			return broker, ask.Restore, nil
		case wantStop:
			if is.Restore != "" {
				progress.Say("an earlier restore was broken off, starting empty for the new one")
				err = change(open.waits)
			}
			is.Ready, is.Restore, is.Began, says = ask.Restore, "", "", "ready for the restore: waiting until every other server is"
		case wantStart:
			err = change(func(ctx context.Context) (servingBroker, error) { return open.runs(ctx, ask.Restore) })
			is.Ready, is.Restore, says = "", ask.Restore, "the restore begins"
		}
		if err != nil {
			return broker, "", err
		}
		progress.Say("%s", says)
	}
}

// takes is whether ask is for this server to do something, which is as is says. ONE THAT KNOWS THE RESTORE TO BE OVER, or that has started
// for the very restore that asks, never empties its store: it has everything of it.
func (is restoreServer) takes(ask restoreAsk) bool {
	if is.Done || ask.Restore == "" {
		return false
	}
	switch ask.Want {
	case wantStop:
		return ask.Restore != is.Ready && ask.Restore != is.Restore
	case wantStart:
		return ask.Restore == is.Ready
	case wantDone:
		return ask.Restore == is.Restore
	}
	return false
}

// restoreAnswering is what a server answers the one with the backup, until its end. Nil answers nobody.
type restoreAnswering struct {
	sub  *nats.Subscription
	turn chan struct{} // holds one while nobody is being answered, and is closed once nobody is any more
}

// one answers somebody by what answer does, unless the answering is over.
func (a *restoreAnswering) one(answer func()) {
	if _, goesOn := <-a.turn; !goesOn {
		return
	}
	defer func() { a.turn <- struct{}{} }()
	answer()
}

// end ends it, ONCE WHOEVER IS BEING ANSWERED HAS BEEN: an answer reads the broker, which may be closed right after this, and one that is
// being given goes on past the end of its subscription.
func (a *restoreAnswering) end() {
	if a == nil {
		return
	}
	_ = a.sub.Unsubscribe() // One that fails is of a connection that is closed.
	if _, goesOn := <-a.turn; goesOn {
		close(a.turn)
	}
}

// answerRestore answers over broker as is, which is this answering's alone from here on, and passes on to asked what this server is to
// do ([restoreServer.takes]). THE END IS ANSWERED FIRST, since the server stops with it. Whoever calls it ends it, before the broker is closed.
func answerRestore(broker storingBroker, is restoreServer, asked chan<- restoreAsk) (*restoreAnswering, error) {
	conn, a := broker.Conn(), &restoreAnswering{turn: make(chan struct{}, 1)}
	a.turn <- struct{}{}
	answer := func(msg *nats.Msg) {
		var ask restoreAsk
		if json.Unmarshal(msg.Data, &ask) != nil {
			return
		}
		takes := is.takes(ask)
		if takes && ask.Want == wantDone {
			is.Done = true
		}
		is.Stored = broker.Stored()
		body, err := json.Marshal(is)
		if err != nil || msg.Respond(body) != nil || conn.Flush() != nil {
			return // Asked again, it answers again.
		}
		switch {
		case is.Done:
			tell(asked, restoreAsk{Want: wantDone, Restore: is.Restore})
		case takes:
			tell(asked, ask)
		}
	}
	var err error
	if a.sub, err = conn.Subscribe(restoreSubject, func(msg *nats.Msg) { a.one(func() { answer(msg) }) }); err == nil {
		err = conn.Flush()
	}
	if err != nil {
		a.end()
		return nil, fmt.Errorf("engine: answer the server with the backup: %w", err)
	}
	return a, nil
}

// tell says ask on to, which has room for one, once.
func tell(to chan<- restoreAsk, ask restoreAsk) {
	select {
	case to <- ask:
	default:
	}
}

// restoreCluster is the server with the backup, as it asks the others of its cluster.
type restoreCluster struct {
	others int // how many there are
	self   string
	copies int    // stream.replicas of this one's file, which every other's has to say too
	id     string // of this restore

	there []string  // the other servers by node, once all are there
	began time.Time // by when every one of them had started on an empty store
}

// ask sends want over conn until enough is content with who has answered since, or ctx ends: the last answer of each, by node.
func (r *restoreCluster) ask(ctx context.Context, conn *nats.Conn, want string, enough func(map[string]restoreServer) bool) (map[string]restoreServer, error) {
	body, err := json.Marshal(restoreAsk{Want: want, Restore: r.id})
	if err != nil {
		return nil, err
	}
	inbox := conn.NewInbox()
	answers := make(chan *nats.Msg, 64)
	sub, err := conn.ChanSubscribe(inbox, answers)
	if err != nil {
		return nil, fmt.Errorf("engine: ask the cluster's other servers: %w", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	again := time.NewTicker(restoreAskEvery)
	defer again.Stop()
	have := map[string]restoreServer{}
	for {
		if err = conn.PublishRequest(restoreSubject, inbox, body); err != nil {
			return have, fmt.Errorf("engine: ask the cluster's other servers: %w", err)
		}
	answered:
		for {
			select {
			case <-ctx.Done():
				return have, context.Cause(ctx)
			case <-again.C:
				break answered
			case msg := <-answers:
				var is restoreServer
				if json.Unmarshal(msg.Data, &is) != nil || is.Node == "" {
					continue // Nobody there, or a word that this build doesn't know.
				}
				have[is.Node] = is
				if enough(have) {
					return have, nil
				}
			}
		}
	}
}

// gather waits until every other server is there, however long that takes, saying who is whenever that changes, and refuses
// those that a restore can't go onto together.
func (r *restoreCluster) gather(ctx context.Context, conn *nats.Conn, progress backup.Progress) (map[string]restoreServer, error) {
	said := -1
	say := func(have map[string]restoreServer) {
		if len(have) == said {
			return
		}
		said = len(have)
		if said < r.others {
			progress.Say("waiting for the cluster's other servers: %d of %d there%s. Run `crewlet restore -serve` on each. Nothing is written "+
				"until all are", said, r.others, names(have))
		}
	}
	say(nil)
	have, err := r.ask(ctx, conn, wantHere, func(have map[string]restoreServer) bool { say(have); return len(have) >= r.others })
	if err != nil {
		return nil, err
	}
	for _, node := range slices.Sorted(maps.Keys(have)) {
		is := have[node]
		switch {
		case node == r.self:
			return nil, fmt.Errorf("%w: another server has this one's name, %q. Give each a node.id of its own", ErrRestoreServer, node)
		case is.Copies != r.copies:
			return nil, fmt.Errorf("%w: stream.replicas is %d on %s and %d here. Say the same on every server", ErrRestoreServer, is.Copies, node, r.copies)
		}
	}
	r.there = slices.Sorted(maps.Keys(have))
	return have, nil
}

// names is the names of those in have, as a clause, empty for none.
func names(have map[string]restoreServer) string {
	if len(have) == 0 {
		return ""
	}
	return " (" + words.And(slices.Sorted(maps.Keys(have))) + ")"
}

// lacks names the other servers that aren't in have, or of which holds isn't true.
func (r *restoreCluster) lacks(have map[string]restoreServer, holds func(restoreServer) bool) []string {
	return slices.DeleteFunc(slices.Clone(r.there), func(node string) bool {
		is, there := have[node]
		return there && holds(is)
	})
}

// watched is ctx until one of the other servers is gone for restoreSilence, or was started again: what goes on being written then
// has fewer copies than it is said to. stop ends the watch.
func (r *restoreCluster) watched(ctx context.Context, conn *nats.Conn) (_ context.Context, stop func()) {
	ctx, end := context.WithCancelCause(ctx)
	over := make(chan struct{})
	go func() {
		defer close(over)
		for ctx.Err() == nil {
			if err := r.gone(ctx, conn); err != nil {
				end(err)
				return
			}
			select {
			case <-ctx.Done():
			case <-time.After(restoreAskEvery):
			}
		}
	}()
	return ctx, func() { end(nil); <-over }
}

// gone asks once whether each other server is there as the restore began with it, for restoreSilence at most: [ErrRestoreServer] by name
// for one that isn't, and nil where ctx ends first.
func (r *restoreCluster) gone(ctx context.Context, conn *nats.Conn) error {
	look, cancel := context.WithTimeout(ctx, restoreSilence)
	defer cancel()
	have, err := r.ask(look, conn, wantHere, func(have map[string]restoreServer) bool { return len(have) >= len(r.there) })
	if ctx.Err() != nil {
		return nil
	}
	if lacks := r.lacks(have, r.begun); len(lacks) > 0 {
		return fmt.Errorf("%w: %s went away or was started again. Run `crewlet restore -serve` there again, and on the others where it "+
			"ended", ErrRestoreServer, words.And(lacks))
	}
	return err
}

// over is what ended the restore, of which a step ended with err: the server that is gone, where one is. IT IS ASKED FOR, since a step that
// waits for that server may give up before the watch does, and knows no more than that nobody answered.
func (r *restoreCluster) over(ctx context.Context, conn *nats.Conn, err error) error {
	if errors.Is(err, ErrRestoreServer) {
		return err
	}
	if gone := r.gone(ctx, conn); gone != nil {
		if errors.Is(err, jetstream.ErrStillHeld) {
			return fmt.Errorf("%w: %w", err, gone) // It says which stream is left there.
		}
		return gone
	}
	if cause := context.Cause(ctx); errors.Is(cause, ErrRestoreServer) {
		return cause
	}
	return err
}

// restoreStands is how long the copies may stay as they are before the restore gives up: a dozen tries of a server that fills one, which
// asks again once it has got nothing for ten seconds (nats-server v2.15.4, streamCatchupActivityInterval). Giving up too early costs the
// whole restore.
const restoreStands = 2 * time.Minute

// stored is how many bytes each server holds, this one among them, of those that answer within a look.
func (r *restoreCluster) stored(ctx context.Context, broker storingBroker) map[string]uint64 {
	ctx, cancel := context.WithTimeout(ctx, restoreAskEvery)
	defer cancel()
	have, _ := r.ask(ctx, broker.Conn(), wantHere, func(have map[string]restoreServer) bool { return len(have) >= len(r.there) })
	all := map[string]uint64{r.self: broker.Stored()}
	for node, is := range have {
		all[node] = is.Stored
	}
	return all
}

// restoreShortNamed is how many streams the end names, each with what is missing of it: what stops one server mostly stops all of them.
const restoreShortNamed = 5

// filling is how far the copies of a restore ever got. A LOOK IS HELD TO THE BEST ONE BEFORE IT, never to the last: a server that answers every
// other look alone would else move something for good, with a full disk.
type filling struct {
	most  map[string]uint64 // by server: the most that it ever said it holds
	short []string          // the streams that no look has found whole yet, by name
	look  bool              // whether short is there
}

// further is whether a look finds anything that none did before: which streams are short, where it could tell, and what each server holds.
func (f *filling) further(short []shortcopy.ShortRestored, told bool, stored map[string]uint64) bool {
	on := false
	if told && !f.look {
		f.look, on = true, true
		for _, is := range short {
			f.short = append(f.short, is.Stream)
		}
	} else if told {
		had := len(f.short)
		f.short = slices.DeleteFunc(f.short, func(name string) bool {
			return !slices.ContainsFunc(short, func(is shortcopy.ShortRestored) bool { return is.Stream == name })
		})
		on = len(f.short) < had
	}
	for node, holds := range stored {
		if most, known := f.most[node]; !known || holds > most {
			f.most[node], on = holds, true
		}
	}
	return on
}

// lacks is what the last look, short, found missing of the streams that none has found whole. Of all that it names where each was whole at some look
// and never all of them at one.
func (f *filling) lacks(short []shortcopy.ShortRestored) string {
	var says []string
	for _, is := range short {
		if len(f.short) == 0 || slices.Contains(f.short, is.Stream) {
			says = append(says, is.Stream+" ("+strings.Join(is.Lacks, "; ")+")")
		}
	}
	if more := len(says) - restoreShortNamed; more > 0 {
		says = append(says[:restoreShortNamed], "and "+words.Count(more, "more stream", "more streams"))
	}
	return cmp.Or(strings.Join(says, ", "), "nobody could say which stream")
}

// says is what each of servers got to, and which of them the last look, stored, had nothing of.
func (f *filling) says(servers []string, stored map[string]uint64) string {
	out := make([]string, 0, len(servers))
	for _, node := range servers {
		most, known := f.most[node]
		_, answers := stored[node]
		switch {
		case !known:
			out = append(out, node+" never said what it has")
		case !answers:
			out = append(out, fmt.Sprintf("%s had %s, and doesn't answer now", node, objstore.SizeWords(int64(most))))
		default:
			out = append(out, fmt.Sprintf("%s has %s", node, objstore.SizeWords(int64(most))))
		}
	}
	return strings.Join(out, "; ")
}

// everyCopyWhole waits until short names no stream, whose copies servers fill meanwhile. IT ENDS WHERE NOTHING GETS ANY FURTHER for
// restoreStands ([filling]): a server whose disk is full or hangs takes no more, says so in its own log alone, and answers as before.
func everyCopyWhole(ctx context.Context, copies int, servers []string, short func(context.Context) ([]shortcopy.ShortRestored, error),
	stored func(context.Context) map[string]uint64, progress backup.Progress) error {
	said, unread := false, ""
	got := filling{most: map[string]uint64{}}
	var last []shortcopy.ShortRestored
	moved := time.Now()
	for {
		is, err := short(ctx)
		if err == nil && len(is) == 0 {
			progress.Say("every stream has its %s", words.Count(copies, "copy", "copies"))
			return nil
		}
		switch {
		case err == nil:
			last, unread = is, ""
			if !said {
				said = true
				progress.Say("waiting until every copy is whole: %s to go", words.Count(len(is), "stream", "streams"))
			}
		case ctx.Err() == nil && err.Error() != unread:
			unread = err.Error()
			progress.Say("asking again whether every copy is whole: %v", err)
		}
		holds := stored(ctx)
		if got.further(is, err == nil, holds) {
			moved = time.Now()
		}
		if ctx.Err() == nil && time.Since(moved) >= restoreStands {
			return fmt.Errorf("engine: the copies haven't got any further for %s, and aren't whole: %s. In all, %s. What stopped "+
				"them isn't known here: read what `crewlet restore` said meanwhile on each server that lacks something. %s: %w", restoreStands,
				got.lacks(last), got.says(servers, holds), beginAgain, cmp.Or(err, ErrRestoreServer))
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(restoreAskEvery):
		}
	}
}

// restoredStands is where each of in ended, for [coord.RestoreOver.Streams]. What that couldn't hold is left out, and is then held to its leader alone: no
// restore fails at its end for the name of a stream.
func restoredStands(in []shortcopy.Restored) map[string]uint64 {
	ends := make(map[string]uint64, len(in))
	for _, r := range in {
		if coord.RecordsRestored(r.Stream) && len(ends) < coord.MaxRestoredStreams {
			ends[r.Stream] = max(r.State.LastSeq, r.Last)
		}
	}
	return ends
}

// shortOf is what [everyCopyWhole] asks for: which streams are short of copies, and of what, on broker's cluster of so many servers, held against in and
// against what the restore made itself, counted at the first look. A SERVER HAS restoreSilence TO ANSWER, as for any other question: one
// that counts thousands of readers on a busy disk is slow, and would hold nothing at any look that is shorter than its answer takes.
func shortOf(broker *jetstream.Coordination, in *[]shortcopy.Restored, copies, servers int) func(context.Context) ([]shortcopy.ShortRestored, error) {
	counted := false
	return func(ctx context.Context) ([]shortcopy.ShortRestored, error) {
		if !counted {
			all, err := broker.Counted(ctx, *in)
			if err != nil {
				return nil, err
			}
			*in, counted = all, true
		}
		look, cancel := context.WithTimeout(ctx, restoreSilence)
		defer cancel()
		return broker.Short(look, *in, copies, servers)
	}
}

// record has the cluster say that the restore is over, once every copy is whole: from then on each server ends it, whoever goes down. ASKED
// AGAIN where no answer came, as of the same restore it is written once ([coord.RestoresOver]).
func (r *restoreCluster) record(ctx context.Context, b *config.Bootstrap, broker *jetstream.Coordination, in []shortcopy.Restored) error {
	ctx, cancel := context.WithTimeout(ctx, restoreLast)
	defer cancel()
	id, err := uuid.Parse(r.id)
	if err != nil {
		return fmt.Errorf("engine: the restore's own id: %w", err)
	}
	ends := restoredStands(in)
	for {
		fleet, err := openRestoredFleet(ctx, b, broker)
		if err == nil {
			err = fleet.SetRestoreOver(ctx, coord.RestoreOver{Restore: id, At: time.Now().UTC(), Streams: ends})
		}
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: every copy is whole, and too few servers answer to write down that the restore is over: %w", ErrRestoreServer, err)
		case <-time.After(restoreCountEvery):
		}
	}
}

// tell says to the others over conn that the restore is over, and names those that didn't answer within restoreSilence: each finds it out by
// itself once it has the cluster back ([restoreCluster.record]).
func (r *restoreCluster) tell(ctx context.Context, conn *nats.Conn) (silent []string) {
	ctx, cancel := context.WithTimeout(ctx, restoreSilence)
	defer cancel()
	have, _ := r.ask(ctx, conn, wantDone, func(have map[string]restoreServer) bool { return len(r.lacks(have, r.done)) == 0 })
	return r.lacks(have, r.done)
}

func (r *restoreCluster) done(is restoreServer) bool { return is.Done && r.begun(is) }

// roomOnOthers refuses m where one of the other servers hasn't the room for it, each of which has a copy of its own.
func (r *restoreCluster) roomOnOthers(b *config.Bootstrap, m backup.Manifest, have map[string]restoreServer) error {
	for _, node := range slices.Sorted(maps.Keys(have)) {
		is := have[node]
		if _, err := bucketFor(b, m, restoreRoom{limit: is.Limit, left: is.Left, source: is.Set}); err != nil {
			return fmt.Errorf("on %s: %w", node, err)
		}
	}
	return nil
}
