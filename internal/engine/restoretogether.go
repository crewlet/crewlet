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
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/hostbox"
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

	// restoreLast bounds the last word, the guest's start included, and each word before the first write, for which a server stops its
	// broker or starts it anew.
	restoreLast = time.Minute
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
	wantDone  = "done"  // every copy of it is whole, and the server that asks has synced its own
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

	// Stored is how many bytes its broker holds as it answers.
	Stored uint64 `json:"stored,omitempty"`
}

// ontoCluster reports whether a restore onto b goes onto a cluster of embedded members.
func ontoCluster(b *config.Bootstrap) bool {
	return b.BrokerKind() == placement.BrokerMember && b.Stream.Cluster.Name != ""
}

// copiesOnCluster is in how many copies a restore onto b's cluster keeps each stream.
func copiesOnCluster(b *config.Bootstrap) int { return max(b.Stream.Replicas, 1) }

// RestoredNote is the file that says, beside the node's store, that a restore onto its cluster is done on this server and that no
// engine has run on what it left.
//
// THE END OF A RESTORE, in this order: the server with the backup stops its broker, syncs it, and has the note in place of its mark. Only
// then it tells the others, as a guest of theirs ([jetstream.OpenGuest]), and each does the same. So a server without a mark is the
// first, which has the company's database and alone no majority, or runs beside it.
//
// IT IS THERE FOR A POWER CUT between two of them. Where the others wait still, the same restore again only tells them
// ([restoreCluster.finishAgain]), and one that is forced begins anew wherever every server has the mark or the note, or no streams.
func RestoredNote(b *config.Bootstrap) string { return b.Store.Path + ".restored" }

// restoredNote is what [RestoredNote] holds.
type restoredNote struct {
	Says    string `json:"says"`
	Restore string `json:"restore"`
	From    string `json:"from,omitempty"` // The backup, on the server that had it.
}

// noteRestored has the note in place of the mark, one of which is there at any moment.
func noteRestored(b *config.Bootstrap, restore, from string) error {
	path := RestoredNote(b)
	body, err := json.Marshal(restoredNote{Says: "A restore onto this server's cluster is done here, and no engine has run since. Crewlet keeps this file.",
		Restore: restore, From: from})
	if err != nil {
		return err
	}
	err = hostbox.ReplaceFile(path, bytes.NewReader(append(body, '\n')))
	if err == nil {
		err = hostbox.SyncDir(filepath.Dir(path))
	}
	if err != nil {
		return fmt.Errorf("%w: note at %s that it is done: %w", ErrPartlyRestored, path, err)
	}
	return removeMarker(b)
}

// dropMarkerBesideNote removes the marker where the note is there too. BOTH ARE LEFT ONLY WHERE THE NOTE'S RESTORE IS WHOLE: by a power cut
// between the two steps of [noteRestored], once all was synced, or of [writeMarker], before anything was emptied. UNDER THE STORE'S LOCKS,
// since a restore that runs has both for a moment, and would go on without its mark.
func dropMarkerBesideNote(b *config.Bootstrap, locks *storeLocks) error {
	both := func() (bool, error) {
		for _, path := range []string{RestoredNote(b), RestoreMarker(b)} {
			if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
				return false, nil
			} else if err != nil {
				return false, fmt.Errorf("engine: whether a restore onto this server ended: %w", err)
			}
		}
		return true, nil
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

// restoredIsRun takes the note away, once this node's broker serves with the others.
//
// NEVER BEFORE: a server that is started alone and waits for the others has neither mark nor note then, and nothing would let the restore
// go on. AND NEVER LEFT: with it a later restore would replace what the company did since, so a node that can't remove it doesn't start.
func restoredIsRun(b *config.Bootstrap) error {
	if !ontoCluster(b) || b.Store.Scratch || b.Store.Path == "" {
		return nil
	}
	path := RestoredNote(b)
	if err := removeForGood(path, hostbox.SyncDir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("engine: remove %s, which says that no engine has run since a restore: %w", path, err)
	}
	return nil
}

// restoredFrom is the restore whose backup from was, which is done on this server and which no engine has run on since, empty
// where there is none.
func restoredFrom(b *config.Bootstrap, from string) (restore string, err error) {
	body, err := os.ReadFile(RestoredNote(b))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	var is restoredNote
	if err == nil {
		err = json.Unmarshal(body, &is)
	}
	if err != nil {
		return "", fmt.Errorf("engine: read which restore is done on this server: %w", err)
	}
	if is.From != from {
		return "", nil
	}
	return is.Restore, nil
}

// refuseWhileRestored refuses an engine's start on a cluster of which another server waits for the end of a restore. ASKED BEFORE
// THE BROKER JOINS AND ONCE IT HAS ([asksToJoin]): with a single one that waits nobody has a majority, or answers a guest, until then.
// A machine that comes back starts its engine by itself, and with two that wait it would run the company on servers that nobody starts again.
func refuseWhileRestored(ctx context.Context, b *config.Bootstrap, conn *nats.Conn) error {
	if !ontoCluster(b) {
		return nil
	}
	body, err := json.Marshal(restoreAsk{Want: wantHere})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, restoreAskEvery)
	defer cancel()
	msg, err := conn.RequestWithContext(ctx, restoreSubject, body)
	switch {
	case errors.Is(err, nats.ErrNoResponders):
		return nil
	case err != nil:
		return fmt.Errorf("engine: ask whether a server of the cluster waits for a restore's end: %w", err)
	}
	var is restoreServer
	if err = json.Unmarshal(msg.Data, &is); err != nil {
		return fmt.Errorf("engine: read what a server of the cluster that waits for a restore's end says: %w", err)
	}
	const goOn = "where the backup is, run the same `crewlet restore` again, and start the engines once every server has said that it is done there"
	if is.Restore != "" {
		return fmt.Errorf("%w: %s waits for the end of one. To go on, %s", ErrRestoreIncomplete, is.Node, goOn)
	}
	// ONE THAT WAS STARTED AGAIN SAYS THE SAME as one that nobody restores onto.
	return fmt.Errorf("%w, or `crewlet restore -serve` runs on %s for none. If a restore was begun: %s. If this cluster is in use and none was, "+
		"end `crewlet restore -serve` on %s", ErrRestoreIncomplete, is.Node, goOn, is.Node)
}

// ownStreams refuses a server of a cluster that has streams of its own. ANEW is that what it has is a restore's that isn't over
// everywhere, by its mark or its note.
func ownStreams(b *config.Bootstrap) (anew bool, err error) {
	for _, says := range []string{RestoreMarker(b), RestoredNote(b)} {
		switch _, err = os.Stat(says); {
		case err == nil:
			return true, nil
		case !errors.Is(err, os.ErrNotExist):
			return false, fmt.Errorf("engine: whether a restore onto this server ended: %w", err)
		}
	}
	kept, err := jetstream.StreamsKept(b.Stream.StoreDir)
	if err != nil {
		return false, err
	}
	if len(kept) > 0 {
		return false, fmt.Errorf("%w: stream.store_dir %s holds %s, and no restore left them there. A restore onto a cluster "+
			"never replaces them, with -force either. %s", ErrClusterHolds, b.Stream.StoreDir, words.AndMore(kept, namesInARefusal), newStores)
	}
	// WHAT A BROKER KEEPS BESIDE THEM outlasts its own files where somebody removed those alone, and nothing makes room of it in a restore.
	if kept, err = shortcopy.StreamsBeside(b.Stream.StoreDir); err != nil {
		return false, fmt.Errorf("engine: what is kept of streams in stream.store_dir %s can't be read: %w", b.Stream.StoreDir, err)
	}
	if len(kept) > 0 {
		return false, fmt.Errorf("%w: stream.store_dir %s has none of a broker's own files any more, but its folders %s and %s still hold what one "+
			"kept of %s. That may be the last copy of something, so a restore onto a cluster never replaces it, with -force either. %s",
			ErrClusterHolds, b.Stream.StoreDir, lastwhole.Dir, shortcopy.AsideDir, words.AndMore(kept, namesInARefusal), newStores)
	}
	return false, nil
}

// newStores is what to do where a server's store may not be replaced.
const newStores = "Give every server of the cluster a new, empty stream.store_dir, and keep the old ones"

// namesInARefusal is how many streams or files a refusal names before it counts the rest.
const namesInARefusal = 3

// openRestoreMember starts this server's own broker for a restore onto its cluster.
func openRestoreMember(ctx context.Context, b *config.Bootstrap, anew bool) (*jetstream.Coordination, error) {
	cfg, err := streamConfig(ctx, b)
	if err != nil {
		return nil, err
	}
	cfg.LeafPort, cfg.LeafHost, cfg.LeafAdvertise = 0, "", ""
	broker, err := jetstream.OpenRestoreMember(ctx, cfg, anew)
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
// asked closes, with an error too.
func meetForRestore(ctx context.Context, b *config.Bootstrap, progress backup.Progress) (_ *restoreCluster, _ map[string]restoreServer,
	meets *jetstream.Coordination, err error) {
	node, err := config.ResolveNodeID(b, nil)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("engine: %w", err)
	}
	if meets, err = openRestoreWait(ctx, b); err != nil {
		return nil, nil, nil, err
	}
	r := &restoreCluster{others: b.Stream.Cluster.OtherMembers(), self: node, copies: copiesOnCluster(b), id: uuid.NewString()}
	have, err := r.gather(ctx, meets.Conn(), progress)
	return r, have, meets, err
}

// start has every server of the cluster begin on an empty store, this one among them, over meets, which it closes: this server's broker
// once the group counts them all. ALL HAVE STOPPED BEFORE ANY STARTS, so no log of an earlier restore is there to be followed.
func (r *restoreCluster) start(ctx context.Context, b *config.Bootstrap, meets *jetstream.Coordination, anew bool, progress backup.Progress) (
	*jetstream.Coordination, error) {
	if err := r.all(ctx, meets.Conn(), wantStop, r.ready, progress); err != nil {
		return nil, err
	}
	meets.Close()
	broker, err := openRestoreMember(ctx, b, anew)
	if err != nil {
		return nil, err
	}
	if err = r.all(ctx, broker.Conn(), wantStart, r.begun, progress); err == nil {
		err = broker.AwaitCluster(ctx, r.copies)
	}
	if err == nil {
		err = r.counted(ctx, broker.Group, progress)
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
		return fmt.Errorf("%w: %s went away, or was started again, before anything was restored. %s", ErrRestoreServer, words.And(lacks), beginAgain)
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
			return fmt.Errorf("%w: the cluster doesn't count %s among its servers after %s. End `crewlet restore -serve` there. %s: %w", ErrRestoreServer,
				said, restoreCounted, beginAgain, cmp.Or(err, context.Cause(ctx)))
		case <-time.After(restoreCountEvery):
		}
	}
}

// ServeRestore runs b's broker for a restore that another server of its cluster has the backup of ([Restore]), and returns once
// that one said that it is over. It holds this node's store locks, so no engine starts meanwhile, and its mark, so none starts
// on what a restore left halfway either.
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
	if _, err = ownStreams(b); err != nil {
		return err
	}
	// WHAT AN EARLIER RESTORE LEFT GOES ONLY ONCE THIS ONE STARTS, under the mark that says what it is ([startEmpty]).
	room := roomOnceStarted(ctx, b, 0)
	if err = writeMarker(b, "another server of its cluster"); err != nil {
		return err
	}
	is := restoreServer{Node: node, Copies: copiesOnCluster(b), Limit: room.limit, Left: room.left, Set: room.source}
	progress.Say("%s waits for the restore. Run `crewlet restore -from <backup>` on the server that has the backup, and "+
		"`crewlet restore -serve` on every other one", node)
	broker, restore, err := serveRestore(ctx, is, servingBrokers{
		waits: func(ctx context.Context) (servingBroker, error) { return openRestoreWait(ctx, b) },
		runs:  func(ctx context.Context) (servingBroker, error) { return startEmpty(ctx, b) },
	}, progress)
	defer func() { broker.Close() }()
	if err != nil {
		return fmt.Errorf("%w: this server stopped before the restore was over, and its mark (%s) stays: %w", ErrPartlyRestored, RestoreMarker(b), err)
	}
	progress.Say("every copy is whole: this server syncs its own")
	if err = broker.Seal(); err != nil {
		return fmt.Errorf("%w: %w", ErrPartlyRestored, err)
	}
	if err = noteRestored(b, restore, ""); err != nil {
		return err
	}
	progress.Say("done here. Start this server's engine once every server of the cluster has said so")
	return nil
}

// startEmpty starts b's broker for a restore, on a store with nothing in it. ONLY UNDER ITS OWN MARK is what the store holds a broken-off
// restore's, whoever asks for this.
func startEmpty(ctx context.Context, b *config.Bootstrap) (*jetstream.Coordination, error) {
	if _, err := os.Stat(RestoreMarker(b)); err != nil {
		return nil, fmt.Errorf("engine: the mark that a restore onto this server isn't over: %w", err)
	}
	return openRestoreMember(ctx, b, true)
}

// storingBroker is a broker that says what it stores, servingBroker what a server that waits needs of its own, and servingBrokers starts
// that, without streams and with an empty store.
type (
	storingBroker interface {
		Conn() *nats.Conn
		Stored() uint64
	}
	servingBroker interface {
		storingBroker
		Died() *jetstream.Death
		Seal() error
		Close()
	}
	servingBrokers struct {
		waits, runs func(context.Context) (servingBroker, error)
	}
)

// serveRestore does what the server with the backup asks of this one, which is as is says, until a restore is over: the broker that has
// everything of it, and which it was. The broker with an error too, never nil.
func serveRestore(ctx context.Context, is restoreServer, open servingBrokers, progress backup.Progress) (servingBroker, string, error) {
	var broker servingBroker = (*jetstream.Coordination)(nil)
	change := func(to func(context.Context) (servingBroker, error)) error {
		broker.Close()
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
	for {
		asked := make(chan restoreAsk, 1)
		still, err := answerRestore(broker, is, asked)
		if err != nil {
			return broker, "", err
		}
		var ask restoreAsk
		select {
		case <-ctx.Done():
			return broker, "", context.Cause(ctx)
		case <-broker.Died().Done():
			return broker, "", fmt.Errorf("its broker ended: %w", broker.Died().Err())
		case ask = <-asked:
		}
		var says string
		switch ask.Want {
		case wantDone:
			return broker, ask.Restore, nil
		case wantStop:
			_ = still.Unsubscribe() // What it says from here on is another thing.
			if is.Restore != "" {
				progress.Say("an earlier restore was broken off, starting empty for the new one")
				err = change(open.waits)
			}
			is.Ready, is.Restore, says = ask.Restore, "", "ready for the restore: waiting until every other server is"
		case wantStart:
			err = change(open.runs)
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

// answerRestore answers over broker as is, which is this subscription's alone from here on, and passes on to asked what this server is to
// do ([restoreServer.takes]). THE END IS ANSWERED FIRST, since the server stops with it.
func answerRestore(broker storingBroker, is restoreServer, asked chan<- restoreAsk) (*nats.Subscription, error) {
	conn := broker.Conn()
	sub, err := conn.Subscribe(restoreSubject, func(msg *nats.Msg) {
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
	})
	if err == nil {
		err = conn.Flush()
	}
	if err != nil {
		return nil, fmt.Errorf("engine: answer the server with the backup: %w", err)
	}
	return sub, nil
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
	copies int
	id     string // of this restore

	there []string // the other servers by node, once all are there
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

// stored is how many bytes the servers hold together, this one's own among them, of those that answer within a look.
func (r *restoreCluster) stored(ctx context.Context, broker storingBroker) uint64 {
	ctx, cancel := context.WithTimeout(ctx, restoreAskEvery)
	defer cancel()
	have, _ := r.ask(ctx, broker.Conn(), wantHere, func(have map[string]restoreServer) bool { return len(have) >= len(r.there) })
	all := broker.Stored()
	for _, is := range have {
		all += is.Stored
	}
	return all
}

// everyCopyWhole waits until short names no stream, whose copies the servers fill meanwhile. IT ENDS WHERE NOTHING MOVES for
// restoreStands, neither what is short nor what stored says: a server whose disk is full or hangs takes no more, says so in its own log
// alone, and answers as before.
func everyCopyWhole(ctx context.Context, copies int, short func(context.Context) ([]string, error), stored func(context.Context) uint64,
	progress backup.Progress) error {
	said := false
	var before []string
	var held uint64
	moved := time.Now()
	for {
		is, err := short(ctx)
		if err == nil && len(is) == 0 {
			progress.Say("every stream has its %s", words.Count(copies, "copy", "copies"))
			return nil
		}
		if err != nil && ctx.Err() == nil {
			progress.Say("asking again whether every copy is whole: %v", err)
		} else if !said {
			said = true
			progress.Say("waiting until every copy is whole: %s to go", words.Count(len(is), "stream", "streams"))
		}
		if now := stored(ctx); now != held || err == nil && !slices.Equal(is, before) {
			held, moved = now, time.Now()
			if err == nil {
				before = is
			}
		}
		if ctx.Err() == nil && time.Since(moved) >= restoreStands {
			return fmt.Errorf("engine: the copies haven't got any further for %s, and short of %s is %s. Look at the disk under "+
				"stream.store_dir on every server. %s: %w", restoreStands, words.Count(copies, "copy", "copies"),
				cmp.Or(words.AndMore(before, 5), "every stream, for all that can be read"), beginAgain, cmp.Or(err, ErrRestoreServer))
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(restoreAskEvery):
		}
	}
}

// shortOf is what [everyCopyWhole] asks for: which streams are short of copies on broker's cluster, held against in and against what the
// restore made itself, counted at the first look.
func shortOf(broker *jetstream.Coordination, in []shortcopy.Restored, copies int) func(context.Context) ([]string, error) {
	counted := false
	return func(ctx context.Context) ([]string, error) {
		if !counted {
			all, err := broker.Counted(ctx, in)
			if err != nil {
				return nil, err
			}
			in, counted = all, true
		}
		return broker.Short(ctx, in, copies)
	}
}

// finish tells the others that the restore is over, once it is on this server, and names those that didn't answer, whose marks
// stand. IT FAILS WHERE MORE ARE SILENT than the copies can do without.
func (r *restoreCluster) finish(ctx context.Context, b *config.Bootstrap) (silent []string, _ error) {
	ctx, cancel := context.WithTimeout(ctx, restoreLast)
	defer cancel()
	cfg, err := brokerOf(b)
	if err != nil {
		return nil, err
	}
	have := map[string]restoreServer{}
	guest, err := jetstream.OpenGuest(ctx, cfg)
	if err == nil {
		defer guest.Close()
		have, err = r.ask(ctx, guest.Conn(), wantDone, func(have map[string]restoreServer) bool { return len(r.lacks(have, r.done)) == 0 })
	}
	return r.heard(have, err)
}

// heard is who of the other servers didn't say in have that the restore is over there too, err being why no more was heard. AN ERROR ONLY
// WHERE THOSE THAT DID HAVE NO MAJORITY with this one: they start without the others, which take the company from them.
func (r *restoreCluster) heard(have map[string]restoreServer, err error) (silent []string, _ error) {
	silent = r.lacks(have, r.done)
	if len(silent) > (r.copies-1)/2 {
		return silent, fmt.Errorf("%w: it is done here, and %s didn't hear so. While `crewlet restore -serve` runs there, run this command again "+
			"as it is, without -force: %w", ErrRestoreServer, words.And(silent), cmp.Or(err, ErrRestoreServer))
	}
	return silent, nil
}

// finishAgain is finish by the server on which this restore is done, once more: as it went down, or the others didn't hear, some may
// wait still. NOTHING IS RESTORED OR LOOKED AT AGAIN: that it is done here was written down once every copy was whole, and one that
// waits has been running since then, or it wouldn't know of this restore.
func (r *restoreCluster) finishAgain(ctx context.Context, b *config.Bootstrap) (silent []string, _ error) {
	cfg, err := brokerOf(b)
	if err != nil {
		return nil, err
	}
	bounded, cancel := context.WithTimeout(ctx, restoreLast)
	defer cancel()
	guest, err := jetstream.OpenGuest(bounded, cfg)
	if err != nil {
		return nil, fmt.Errorf("%w: it is done here, and %w. %s", ErrRestoreServer, err, whereNobodyWaits)
	}
	defer guest.Close()
	look, stop := context.WithTimeout(bounded, restoreSilence)
	defer stop()
	waits := func(have map[string]restoreServer) (n int) {
		for _, is := range have {
			if r.begun(is) {
				n++
			}
		}
		return n
	}
	have, err := r.ask(look, guest.Conn(), wantHere, func(have map[string]restoreServer) bool { return waits(have) >= r.others })
	if waits(have) == 0 {
		return nil, fmt.Errorf("%w: it is done here, and no other server waits for its end. %s", cmp.Or(err, ErrRestoreServer), whereNobodyWaits)
	}
	r.there = slices.DeleteFunc(slices.Sorted(maps.Keys(have)), func(node string) bool { return !r.begun(have[node]) })
	guest.Close()
	return r.finish(ctx, b)
}

// whereNobodyWaits is what there is to do on a server where a restore is done, and none of the others can be told so.
const whereNobodyWaits = "Where every server has said that it is done there, start the engines. Where one hasn't, run `crewlet restore -serve` " +
	"on every other server and this command with -force"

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
