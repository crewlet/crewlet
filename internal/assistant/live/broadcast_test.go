package live

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/memory"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/signedask/signedasktest"
)

// prose is what the person was told: it must cross the broker only encrypted.
const prose = "The signing keys rotate on Friday at noon."

var (
	owner  = uuid.MustParse("0192f0aa-61c2-7d1e-9b40-3c5d7e8f9a10")
	other  = uuid.MustParse("0192f0aa-61c2-7d1e-9b40-3c5d7e8f9a11")
	turnB  = uuid.MustParse("0192f0aa-61c2-7d1e-9b40-3c5d7e8f9a12")
	answer = uuid.MustParse("0192f0aa-61c2-7d1e-9b40-3c5d7e8f9a13")
)

// fleetKeys is one fleet's keyring, as both halves of every channel derive
// their keys from it.
type fleetKeys struct {
	ring   recordseal.Keyring
	cipher secrets.Cipher
}

func keysOf(t *testing.T, signing string, aead byte) fleetKeys {
	t.Helper()
	cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: "k1",
		Keys: map[string][]byte{"k1": bytes.Repeat([]byte{aead}, 32)}})
	if err != nil {
		t.Fatal(err)
	}
	return fleetKeys{ring: recordseal.OneKey("k1", signing), cipher: cipher}
}

// spy records every payload a node broadcast and every reply it was handed.
type spy struct {
	Broker
	mu      sync.Mutex
	payload [][]byte
}

func (s *spy) Broadcast(ctx context.Context, subject string, payload []byte) error {
	s.mu.Lock()
	s.payload = append(s.payload, bytes.Clone(payload))
	s.mu.Unlock()
	return s.Broker.Broadcast(ctx, subject, payload)
}

func (s *spy) AskEach(ctx context.Context, subject string, request []byte,
	each func([]byte) bool) error {

	return s.Broker.AskEach(ctx, subject, request, func(reply []byte) bool {
		s.mu.Lock()
		s.payload = append(s.payload, bytes.Clone(reply))
		s.mu.Unlock()
		return each(reply)
	})
}

func (s *spy) seen() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]byte(nil), s.payload...)
}

// roster is the fleet's presence: the nodes named are present.
type roster map[string]bool

func (r roster) Present(_ context.Context, node string) (bool, error) { return r[node], nil }

func (r roster) Nodes(context.Context) ([]string, error) {
	var out []string
	for n, ok := range r {
		if ok {
			out = append(out, n)
		}
	}
	return out, nil
}

// bootOf is node's incarnation in these cases, as its presence lease names it.
func bootOf(node string) string { return node + ":boot-1" }

// twoNodes is the roster of node-a and node-b, each on its first boot.
var twoNodes = roster{"node-a": true, "node-b": true}

// server is a running node's turns, as the fleet half asks them.
type server struct {
	mu      sync.Mutex
	frames  map[uuid.UUID][]wire.Frame
	stopped []uuid.UUID
	// ended are the turns whose segment has ended (its done told).
	ended map[uuid.UUID]bool
}

func (s *server) ReplayHere(_ context.Context, who, turn uuid.UUID, after uint64) ([]wire.Frame,
	bool, error) {

	s.mu.Lock()
	defer s.mu.Unlock()
	frames, ok := s.frames[turn]
	switch {
	case !ok:
		return nil, false, ErrNotRunning
	case who != owner:
		return nil, false, ErrNotYours
	}
	var out []wire.Frame
	for _, f := range frames {
		if f.Seq > after {
			out = append(out, f)
		}
	}
	return out, s.ended[turn], nil
}

func (s *server) LastHere(_ context.Context, who, turn uuid.UUID) (uint64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	frames, ok := s.frames[turn]
	switch {
	case !ok || len(frames) == 0:
		return 0, ErrNotRunning
	case who != owner:
		return 0, ErrNotYours
	}
	return frames[len(frames)-1].Seq, nil
}

func (s *server) StopHere(_ context.Context, who, turn uuid.UUID) (wire.TurnState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.frames[turn]; !ok {
		return "", ErrNotRunning
	}
	if who != owner {
		return "", ErrNotYours
	}
	s.stopped = append(s.stopped, turn)
	return wire.TurnStopped, nil
}

// node is one fleet member on a shared in-memory broker, its frame channel
// built as the engine builds it, with [FrameClockAllowance].
func node(t *testing.T, b *memory.Broker, id string, keys fleetKeys, s Server) (*Fleet, *spy) {
	t.Helper()
	return nodeOver(t, b, id, keys, s, signedasktest.NewLedger())
}

// nodeOver is [node] keeping the stops it takes in file, the node's own file
// as a restart finds it.
func nodeOver(t *testing.T, b *memory.Broker, id string, keys fleetKeys, s Server,
	file signedask.Ledger) (*Fleet, *spy) {
	t.Helper()
	return nodeLogged(t, b, id, keys, s, file, nil)
}

// nodeLogged is [nodeOver] logging to logger, set before the fleet starts;
// nil keeps the package's own.
func nodeLogged(t *testing.T, b *memory.Broker, id string, keys fleetKeys, s Server,
	file signedask.Ledger, logger *slog.Logger) (*Fleet, *spy) {
	t.Helper()
	return nodeAs(t, b, bootOf(id), keys, s, file, logger, twoNodes)
}

// nodeAs is [nodeLogged] running as incarnation, its peers' presence read off r.
func nodeAs(t *testing.T, b *memory.Broker, incarnation string, keys fleetKeys, s Server,
	file signedask.Ledger, logger *slog.Logger, r Roster) (*Fleet, *spy) {
	t.Helper()
	id, _, _ := strings.Cut(incarnation, ":")
	q := b.Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = q.Stop(context.Background()) })
	frames, err := signedask.NewOneWay[Sealed](FrameChannel, keys.ring,
		FrameClockAllowance)
	if err != nil {
		t.Fatal(err)
	}
	replays, err := signedask.New[ReplayRequest, ReplayReply](ReplayChannel, keys.ring, ReplayClockAllowance)
	if err != nil {
		t.Fatal(err)
	}
	stops, err := signedask.New[StopRequest, StopReply](StopChannel, keys.ring, StopClockAllowance)
	if err != nil {
		t.Fatal(err)
	}
	sp := &spy{Broker: q}
	f, err := NewFleet(FleetOptions{Held: signedasktest.Uncounted, Node: id, Incarnation: incarnation,
		Broker: sp, Roster: r, Cipher: keys.cipher, Frames: frames, Replays: replays, Stops: stops,
		Taken: file, Answers: queue.NewAnswerBudget(nil)})
	if err != nil {
		t.Fatal(err)
	}
	if logger != nil {
		f.log = logger
	}
	if err := f.Start(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(context.Background()); err != nil {
			t.Errorf("close %s: %v", id, err)
		}
	})
	return f, sp
}

func frameOf(turn uuid.UUID, seq uint64, kind wire.EventKind) wire.Frame {
	f := wire.Frame{V: wire.ProtocolVersion, ConversationID: answer, TurnID: turn, Seq: seq,
		At: time.Now().UTC(), Kind: kind}
	switch kind {
	case wire.EventDelta:
		f.Delta = &wire.DeltaEvent{MessageID: answer, Text: prose}
	case wire.EventDone:
		f.Done = &wire.DoneEvent{State: wire.TurnCompleted}
	}
	return f
}

// collector is a stream as a client draws it.
type collector struct {
	mu     sync.Mutex
	frames []wire.Frame
}

func (c *collector) Frame(f wire.Frame) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.frames = append(c.frames, f)
	return nil
}

func (c *collector) Keepalive() error { return nil }

func (c *collector) drawn() []wire.Frame {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]wire.Frame(nil), c.frames...)
}

// follow follows turn from node-b while send runs, once node-b listens.
func follow(t *testing.T, follower *Fleet, turn uuid.UUID,
	send func()) []wire.Frame {

	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c := &collector{}
	done := make(chan error, 1)
	go func() {
		reach, err := follower.Follow(ctx, owner, turn, "node-a", 0, c)
		if err == nil && reach != ReachServed {
			err = errors.New("the runner was not reached: " + string(reach))
		}
		done <- err
	}()
	waitFor(t, func() bool { return len(c.drawn()) >= 1 })
	send()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if ctx.Err() != nil {
		t.Fatal("the stream never ended")
	}
	return c.drawn()
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A FRAME THE FLEET DID NOT SEAL IS DROPPED (ADR-0053): a node following a
// turn shows only frames sealed under the fleet's keyring, never one written
// by whoever reached the broker, and never one sealed under another fleet's
// keys or encrypted under another fleet's AEAD key.
//
// Mutation: read a payload that does not open as a frame in the clear (a
// lenient fallback in Follow's listener) and the forged seq 2 is drawn in
// place of the fleet's.
func TestAFrameTheFleetDidNotSealIsDropped(t *testing.T) {
	t.Parallel()
	b := memory.NewBroker()
	fleet := keysOf(t, "fleet-material", 1)
	srv := &server{frames: map[uuid.UUID][]wire.Frame{turnB: {frameOf(turnB, 1, wire.EventDelta)}}}
	runner, _ := node(t, b, "node-a", fleet, srv)
	follower, _ := node(t, b, "node-b", fleet, &server{})

	stranger := keysOf(t, "another-fleets-material", 2)
	strangers, err := signedask.NewOneWay[Sealed](FrameChannel, stranger.ring, FrameClockAllowance)
	if err != nil {
		t.Fatal(err)
	}
	q := b.Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	forged := frameOf(turnB, 2, wire.EventDone)
	forged.Done.State = wire.TurnFailed
	plain, err := json.Marshal(forged)
	if err != nil {
		t.Fatal(err)
	}
	forgeries := [][]byte{
		// A frame in the clear, as anybody on the broker could write one.
		plain,
		sealWith(t, strangers, stranger.cipher, forged),
		// Signed by a peer holding the fleet's signing keys but encrypted
		// under an AEAD key that is not the fleet's.
		sealWith(t, mustOneWay(t, fleet.ring), stranger.cipher, forged),
	}
	drawn := follow(t, follower, turnB, func() {
		for _, p := range forgeries {
			if err := q.Broadcast(t.Context(), topics.AssistantTurnSubject(turnB), p); err != nil {
				t.Fatal(err)
			}
		}
		runner.Publish(frameOf(turnB, 2, wire.EventDone))
	})
	if len(drawn) != 2 || drawn[1].Seq != 2 || drawn[1].Done == nil ||
		drawn[1].Done.State != wire.TurnCompleted {
		t.Fatalf("drew %+v, want the fleet's own seq 1 and its completed seq 2", drawn)
	}
}

// NO FRAME ON THE QUEUE CARRIES THE TURN'S PROSE (ADR-0053): every broadcast
// frame and every replayed page crosses the broker encrypted, so reaching the
// broker reads no conversation.
//
// Mutation: seal the frame's JSON in place of its ciphertext in sealFrame (or
// the page's in answerReplay) and the prose is found in the bytes.
func TestAFrameOnTheQueueCarriesNoneOfTheTurnsProse(t *testing.T) {
	t.Parallel()
	b := memory.NewBroker()
	fleet := keysOf(t, "fleet-material", 1)
	srv := &server{frames: map[uuid.UUID][]wire.Frame{turnB: {frameOf(turnB, 1, wire.EventDelta)}}}
	runner, sent := node(t, b, "node-a", fleet, srv)
	follower, heard := node(t, b, "node-b", fleet, &server{})

	drawn := follow(t, follower, turnB, func() {
		runner.Publish(frameOf(turnB, 2, wire.EventDelta))
		runner.Publish(frameOf(turnB, 3, wire.EventDone))
	})
	if len(drawn) != 3 || drawn[0].Delta == nil || drawn[0].Delta.Text != prose ||
		drawn[1].Delta == nil || drawn[1].Delta.Text != prose {
		t.Fatalf("drew %+v, want the replayed and the broadcast prose, decrypted", drawn)
	}
	crossed := append(sent.seen(), heard.seen()...)
	if len(crossed) < 3 {
		t.Fatalf("saw %d payloads cross the broker, want the replay and two broadcasts",
			len(crossed))
	}
	for _, p := range crossed {
		for _, word := range strings.Fields(prose) {
			if len(word) > 4 && bytes.Contains(p, []byte(word)) {
				t.Fatalf("a payload on the queue carries %q from the turn's prose: %q", word, p)
			}
		}
	}
}

// A FRAME REPLAYED ONTO ANOTHER TURN IS DROPPED (ADR-0053): a frame captured
// off one turn's channel and broadcast on another's does not open there, even
// re-sealed by a peer that can sign, because the turn is in its associated data.
//
// Mutation: drop the turn binding (the turn from FrameAAD, and openFrame's
// checks of the turn in the clear and inside the frame) and the re-sealed
// frame of the first turn is drawn on the second.
func TestAFrameReplayedOntoAnotherTurnIsDropped(t *testing.T) {
	t.Parallel()
	b := memory.NewBroker()
	fleet := keysOf(t, "fleet-material", 1)
	turnA := uuid.MustParse("0192f0aa-61c2-7d1e-9b40-3c5d7e8f9a14")
	srv := &server{frames: map[uuid.UUID][]wire.Frame{turnB: {frameOf(turnB, 1, wire.EventDelta)}}}
	runner, _ := node(t, b, "node-a", fleet, srv)
	follower, _ := node(t, b, "node-b", fleet, &server{})

	// A genuine frame of turn A, as it crossed the broker.
	captured := frameOf(turnA, 2, wire.EventDone)
	captured.Done.State = wire.TurnFailed
	original := sealWith(t, mustOneWay(t, fleet.ring), fleet.cipher, captured)
	// The same ciphertext re-sealed as turn B's by a peer that can sign.
	frames := mustOneWay(t, fleet.ring)
	opened, _, err := frames.Open(original, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	opened.Turn = turnB
	resealed, err := frames.Seal(opened)
	if err != nil {
		t.Fatal(err)
	}
	q := b.Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	drawn := follow(t, follower, turnB, func() {
		for _, p := range [][]byte{original, resealed} {
			if err := q.Broadcast(t.Context(), topics.AssistantTurnSubject(turnB), p); err != nil {
				t.Fatal(err)
			}
		}
		runner.Publish(frameOf(turnB, 2, wire.EventDone))
	})
	if len(drawn) != 2 || drawn[1].TurnID != turnB || drawn[1].Done.State != wire.TurnCompleted {
		t.Fatalf("drew %+v, want turn B's own frames only", drawn)
	}
}

// A COPY OF A FRAME SHOWS NOTHING TWICE OR OUT OF ORDER (ADR-0031): the frame
// channel believes a frame until its expiry and [FrameClockAllowance] have
// passed, so a copy of one the running node sealed an hour ago still opens. A
// follower writes a frame only as the seq after the last it wrote, so a copy
// of seq 1, which it wrote, is dropped, and a copy of seq 3 makes it ask the
// running node for what it missed, written in order.
//
// Mutation: write a frame at or below the last seq written (drop Follow's
// skip) and seq 1 is drawn twice; write a frame further on as it is heard
// (drop Follow's ask on a gap) and seq 3 is drawn without seq 2.
func TestACopyOfAFrameShowsNothingTwiceOrOutOfOrder(t *testing.T) {
	t.Parallel()
	b := memory.NewBroker()
	fleet := keysOf(t, "fleet-material", 1)
	first, second, third := frameOf(turnB, 1, wire.EventDelta), frameOf(turnB, 2, wire.EventDelta),
		frameOf(turnB, 3, wire.EventDone)
	srv := &server{frames: map[uuid.UUID][]wire.Frame{turnB: {first}}}
	node(t, b, "node-a", fleet, srv)
	follower, _ := node(t, b, "node-b", fleet, &server{})

	// SEALED AS THE RUNNING NODE SEALED THEM AN HOUR AGO, by its own clock.
	anHourAgo := &Fleet{node: "node-a", cipher: fleet.cipher, frames: mustOneWay(t, fleet.ring),
		now: func() time.Time { return time.Now().UTC().Add(-time.Hour) }}
	var copies [][]byte
	for _, f := range []wire.Frame{first, third} {
		sealed, err := anHourAgo.sealFrame(f)
		if err != nil {
			t.Fatal(err)
		}
		copies = append(copies, sealed)
	}
	q := b.Client()
	if err := q.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	drawn := follow(t, follower, turnB, func() {
		// THE RUNNING NODE HAS NUMBERED 2 AND 3 meanwhile, and the follower
		// heard neither.
		srv.mu.Lock()
		srv.frames[turnB] = append(srv.frames[turnB], second, third)
		srv.ended = map[uuid.UUID]bool{turnB: true}
		srv.mu.Unlock()
		for _, p := range copies {
			if err := q.Broadcast(t.Context(), topics.AssistantTurnSubject(turnB), p); err != nil {
				t.Fatal(err)
			}
		}
	})
	var seqs []uint64
	for _, f := range drawn {
		seqs = append(seqs, f.Seq)
	}
	if want := []uint64{1, 2, 3}; !slices.Equal(seqs, want) {
		t.Fatalf("drew seqs %v, want %v: a copy of a frame inside the allowance writes "+
			"nothing twice, and one further on is filled in order from the running node", seqs, want)
	}
}

// A STOP OR A REPLAY FOR SOMEBODY ELSE'S TURN IS REFUSED BY THE RUNNER (ADR-0053):
// the node running a turn checks the person the request names, so a peer can
// neither read nor stop another person's turn on its word.
//
// Mutation: read the runner's not_yours as a runner that is gone in Stop and
// another person's stop is answered as if the turn had died.
func TestTheRunnerRefusesAnotherPersonsTurn(t *testing.T) {
	t.Parallel()
	b := memory.NewBroker()
	fleet := keysOf(t, "fleet-material", 1)
	srv := &server{frames: map[uuid.UUID][]wire.Frame{turnB: {frameOf(turnB, 1, wire.EventDelta)}}}
	node(t, b, "node-a", fleet, srv)
	asker, _ := node(t, b, "node-b", fleet, &server{})

	if _, _, err := asker.Stop(t.Context(), other, turnB, bootOf("node-a")); !errors.Is(err, ErrNotYours) {
		t.Fatalf("another person's stop answered %v, want ErrNotYours", err)
	}
	if _, err := asker.Follow(t.Context(), other, turnB, "node-a", 0, &collector{}); !errors.Is(err,
		ErrNotYours) {
		t.Fatalf("another person's replay answered %v, want ErrNotYours", err)
	}
	if len(srv.stopped) != 0 {
		t.Fatal("another person's stop stopped the turn")
	}
	state, reach, err := asker.Stop(t.Context(), owner, turnB, bootOf("node-a"))
	if err != nil || reach != ReachServed || state != wire.TurnStopped {
		t.Fatalf("the owner's stop answered %q %q %v, want stopped by the runner", state, reach, err)
	}
	if _, reach, err := asker.Stop(t.Context(), owner, turnB, bootOf("node-gone")); err != nil ||
		reach != ReachGone {
		t.Fatalf("a stop for a node the roster does not hold answered %q %v, want gone",
			reach, err)
	}
}

// A DRAINING NODE STILL STOPS ITS TURNS: a drain gives up the node's presence
// lease while it runs its turns to their end, so a stop is asked of the
// process the turn's row names first, whatever the roster says, and the roster
// is read only when nobody answers.
//
// Mutation: read the roster before asking and answer gone for a node it does
// not hold, red: the draining node is never asked.
func TestADrainingNodeStillStopsItsTurns(t *testing.T) {
	t.Parallel()
	b := memory.NewBroker()
	fleet := keysOf(t, "fleet-material", 1)
	drained := roster{"node-b": true}
	srv := running()
	nodeAs(t, b, bootOf("node-a"), fleet, srv, signedasktest.NewLedger(), nil, drained)
	asker, _ := nodeAs(t, b, bootOf("node-b"), fleet, &server{}, signedasktest.NewLedger(), nil,
		drained)
	state, reach, err := asker.Stop(t.Context(), owner, turnB, bootOf("node-a"))
	if err != nil || reach != ReachServed || state != wire.TurnStopped || len(srv.stopped) != 1 {
		t.Fatalf("a stop to a draining node = %q %q %v, stopped %v; want it served",
			state, reach, err, srv.stopped)
	}
}

// AN ASK BUDGET NOT ABOVE THE REPLY'S MARGIN IS REFUSED: a replay's read ends
// that margin before its asker's wait does, so such a budget leaves every
// replay no time to read in.
//
// Mutation: drop the check, red: NewFleet builds every such fleet.
func TestAnAskBudgetNotAboveTheReplyMarginIsRefused(t *testing.T) {
	t.Parallel()
	keys := keysOf(t, "fleet-material", 1)
	build := func(budget time.Duration) error {
		frames, err := signedask.NewOneWay[Sealed](FrameChannel, keys.ring, FrameClockAllowance)
		if err != nil {
			t.Fatal(err)
		}
		replays, err := signedask.New[ReplayRequest, ReplayReply](ReplayChannel, keys.ring,
			ReplayClockAllowance)
		if err != nil {
			t.Fatal(err)
		}
		stops, err := signedask.New[StopRequest, StopReply](StopChannel, keys.ring, StopClockAllowance)
		if err != nil {
			t.Fatal(err)
		}
		_, err = NewFleet(FleetOptions{Held: signedasktest.Uncounted, Node: "node-a",
			Incarnation: bootOf("node-a"), Broker: memory.NewBroker().Client(), Roster: twoNodes,
			Cipher: keys.cipher, Frames: frames, Replays: replays, Stops: stops,
			Taken: signedasktest.NewLedger(), Answers: queue.NewAnswerBudget(nil), AskBudget: budget})
		return err
	}
	for _, budget := range []time.Duration{-time.Second, replyMargin / 2, replyMargin} {
		if err := build(budget); err == nil || !strings.Contains(err.Error(), "FleetOptions.AskBudget") {
			t.Errorf("an ask budget of %s built a fleet (err %v), want it refused by name", budget, err)
		}
	}
	for _, budget := range []time.Duration{0, replyMargin + time.Millisecond} {
		if err := build(budget); err != nil {
			t.Errorf("an ask budget of %s was refused: %v", budget, err)
		}
	}
}

// unknownRoster is a roster whose store cannot say who is present.
type unknownRoster struct{}

func (unknownRoster) Present(context.Context, string) (bool, error) {
	return false, errors.New("the coordination store is unreachable")
}

func (unknownRoster) Nodes(context.Context) ([]string, error) {
	return nil, errors.New("the coordination store is unreachable")
}

// A STOP NOBODY ANSWERED, ON A ROSTER THAT CANNOT SAY, IS UNREACHABLE, NEVER
// GONE: gone closes the turn interrupted, which a store that could not be read
// never decides; the not-knowing is logged.
//
// Mutation: answer gone on the roster's error in absent, red.
func TestAnUnansweredStopOnAnUnreadableRosterIsUnreachable(t *testing.T) {
	t.Parallel()
	logged := &aboveDebug{}
	asker, _ := nodeAs(t, memory.NewBroker(), bootOf("node-b"), keysOf(t, "fleet-material", 1),
		&server{}, signedasktest.NewLedger(), slog.New(logged), unknownRoster{})
	if _, reach, err := asker.Stop(t.Context(), owner, turnB, bootOf("node-a")); err != nil ||
		reach != ReachUnreachable {
		t.Fatalf("an unanswered stop on an unreadable roster = %q %v, want unreachable", reach, err)
	}
	if !slices.Contains(logged.messages(), "assistant_runner_unknown") {
		t.Errorf("the unreadable roster was not logged: %v", logged.messages())
	}
}

// A STOP OF A ROW NAMING NO PROCESS SENDS NOTHING AND IS AN ERROR, never gone:
// a row an older build wrote names no boot, and gone would close a turn its
// node may still run.
//
// Mutation: address the stop to an empty boot and read the silence off the
// roster, red: gone for a node the roster does not hold.
func TestAStopOfARowNamingNoProcessIsAnError(t *testing.T) {
	t.Parallel()
	asker, _ := node(t, memory.NewBroker(), "node-b", keysOf(t, "fleet-material", 1), &server{})
	for _, named := range []string{"", "node-a", "node-a:"} {
		if state, reach, err := asker.Stop(t.Context(), owner, turnB, named); err == nil {
			t.Errorf("a stop of a row naming %q answered %q %q, want an error", named, state, reach)
		}
	}
}

// A STOP REPLAYED AT A NODE THAT RESTARTED STOPS NOTHING: a turn's id is its
// client's key's, so the turn retried on the restarted node is the one a
// captured stop names, but the stop names the boot that ran it, which the
// restarted node is not, and its own file still holds the stop's id. And a
// stop whose id the file will not keep stops nothing either.
//
// Mutation: build the stop guard with signedask.Channel.Guard and keep nothing:
// every stop is refused unrecorded, so the first is not carried out, red.
// Mutation: addressedTo ignores the boot: the replay stops the retried turn,
// red.
func TestAStopReplayedAfterARestartStopsNothing(t *testing.T) {
	t.Parallel()
	fleet := keysOf(t, "fleet-material", 1)
	file := signedasktest.NewLedger()
	first := running()
	before, _ := nodeOver(t, memory.NewBroker(), "node-a", fleet, first, file)
	stop, err := before.stops.SealRequest(StopRequest{V: FleetWireVersion, ID: signedask.NewID(),
		Deadline: time.Now().Add(time.Minute), To: bootOf("node-a"), Owner: owner, Turn: turnB})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := before.answerStop(t.Context(), stop); err != nil || len(first.stopped) != 1 {
		t.Fatalf("the stop before the restart = %v, stopped %v; want the turn stopped", err, first.stopped)
	}

	retried := running()
	after, _ := nodeAs(t, memory.NewBroker(), "node-a:boot-2", fleet, retried, file, nil, twoNodes)
	if _, err := after.answerStop(t.Context(), stop); err != nil {
		t.Errorf("the stop replayed after the restart = %v; want it told the boot node-a runs now", err)
	}
	if len(retried.stopped) != 0 {
		t.Fatalf("the stop replayed after the restart stopped the retried turn")
	}

	file.Refuse(errors.New("disk full"))
	fresh, err := after.stops.SealRequest(StopRequest{V: FleetWireVersion, ID: signedask.NewID(),
		Deadline: time.Now().Add(time.Minute), To: "node-a:boot-2", Owner: owner, Turn: turnB})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := after.answerStop(t.Context(), fresh); err == nil || out != nil ||
		len(retried.stopped) != 0 {
		t.Errorf("a stop the file would not keep = %q, %v, stopped %v; want nothing stopped",
			out, err, retried.stopped)
	}
}

// A STOP FOR ANOTHER NODE IS KEPT NOWHERE BUT THERE: every node hears a
// stop, and only the node running the turn records it, so the others write no
// row, fsync nothing and log nothing above debug, and answer nothing on the
// wire.
//
// Mutations: admitted takes the stop before asking whether it is addressed
// here (node-a's file holds the stop, red), or answers NotAddressed through
// its refusal log (node-a logs a warning, red).
func TestAStopForAnotherNodeWritesNoRow(t *testing.T) {
	t.Parallel()
	fleet := keysOf(t, "fleet-material", 1)
	file := signedasktest.NewLedger()
	srv := &server{frames: map[uuid.UUID][]wire.Frame{turnB: {frameOf(turnB, 1, wire.EventDelta)}}}
	logged := &aboveDebug{}
	here, _ := nodeLogged(t, memory.NewBroker(), "node-a", fleet, srv, file, slog.New(logged))
	stop, err := here.stops.SealRequest(StopRequest{V: FleetWireVersion, ID: signedask.NewID(),
		Deadline: time.Now().Add(time.Minute), To: bootOf("node-b"), Owner: owner, Turn: turnB})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := here.answerStop(t.Context(), stop); !errors.Is(err, errNotThisNode) || out != nil {
		t.Fatalf("a stop for node-b at node-a = %q, %v; want no answer", out, err)
	}
	if n := file.Len(StopChannel); n != 0 || len(srv.stopped) != 0 {
		t.Errorf("a stop for node-b left %d rows in node-a's file and stopped %v", n, srv.stopped)
	}
	if got := logged.messages(); len(got) != 0 {
		t.Errorf("node-a logged %q above debug for a stop meant for node-b", got)
	}
}

// aboveDebug is a log handler that keeps the message of every record above
// debug it is handed.
type aboveDebug struct {
	mu   sync.Mutex
	kept []string
}

func (h *aboveDebug) Enabled(context.Context, slog.Level) bool { return true }

func (h *aboveDebug) Handle(_ context.Context, r slog.Record) error {
	if r.Level > slog.LevelDebug {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.kept = append(h.kept, r.Message)
	}
	return nil
}

func (h *aboveDebug) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *aboveDebug) WithGroup(string) slog.Handler      { return h }

func (h *aboveDebug) messages() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.kept...)
}

func mustOneWay(t *testing.T, ring recordseal.Keyring) *signedask.OneWay[Sealed] {
	t.Helper()
	w, err := signedask.NewOneWay[Sealed](FrameChannel, ring, FrameClockAllowance)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// sealWith seals f as a node holding w's signing keys and cipher's AEAD key
// would.
func sealWith(t *testing.T, w *signedask.OneWay[Sealed], cipher secrets.Cipher,
	f wire.Frame) []byte {

	t.Helper()
	fl := &Fleet{node: "node-a", cipher: cipher, frames: w,
		now: func() time.Time { return time.Now().UTC() }}
	sealed, err := fl.sealFrame(f)
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

// A SEGMENT THAT ENDED BEFORE THE STREAM RESUMED IS CAUGHT UP, NOT SERVED
// EMPTY: a stream following a turn on another node, resumed after the frame
// that ended its segment (a parked turn reopened from the transcript), answers
// ErrCaughtUp having written nothing, which the HTTP surface answers 204. A
// stream resumed inside the segment is served to its end as before.
//
// Mutation: return ReachServed and nil for an ended segment with nothing
// after, and the follower is answered an empty stream it reads as a drop.
func TestAnEndedSegmentFollowedFromItsEndIsCaughtUp(t *testing.T) {
	t.Parallel()
	b := memory.NewBroker()
	fleet := keysOf(t, "fleet-material", 1)
	srv := &server{frames: map[uuid.UUID][]wire.Frame{turnB: {frameOf(turnB, 1, wire.EventDelta),
		frameOf(turnB, 2, wire.EventDone)}}, ended: map[uuid.UUID]bool{turnB: true}}
	node(t, b, "node-a", fleet, srv)
	follower, _ := node(t, b, "node-b", fleet, &server{})

	c := &collector{}
	reach, err := follower.Follow(t.Context(), owner, turnB, "node-a", 2, c)
	if reach != ReachServed || !errors.Is(err, ErrCaughtUp) || len(c.drawn()) != 0 {
		t.Fatalf("a follow from the segment's end = %q %v, %d frames; want served, caught up, "+
			"nothing written", reach, err, len(c.drawn()))
	}
	c = &collector{}
	reach, err = follower.Follow(t.Context(), owner, turnB, "node-a", 1, c)
	if reach != ReachServed || err != nil || len(c.drawn()) != 1 || c.drawn()[0].Seq != 2 {
		t.Fatalf("a follow from inside the segment = %q %v %+v; want the done frame alone",
			reach, err, c.drawn())
	}
}
