// Package brokerleave decides whether a member of the embedded broker's cluster may leave it
// now: one whose own list of streams stopped (internal/stoppedwrites), which steps aside while
// its engine runs on, and a healthy one whose node was told to restart or stop.
//
// # Why the members ask each other
//
// Each stream, and the list of them, needs a majority of its copies. Two members that leave at
// once can take it, though each could be spared alone. The coordination store can't say who is
// about to go: a member whose list stopped answers its reads with a refusal. The system account
// is never refused, so the question goes there, and each member answers out of its own process.
//
// # The rule
//
// A member leaves when a majority of ALL voters, itself not counted, answered, write their list
// and stay, and the same holds of the copies of each stream it holds. "All" is the largest
// number that anybody names: a stopped list doesn't hear of a change. Silence is no yes. So with
// one or two voters nobody leaves by it. A member whose streams are off already has nothing to ask:
// it writes no list, so nobody counts it as staying ([Member.Goes]).
//
// A LEAVE IS NO ANSWER TO ANOTHER QUESTION, so a member that leaves already asks too: what it was let go
// on may be less ([Alone]), and its node may stay after all. It never says that it stays meanwhile, but
// that it leaves, or that it asks where the first leave was taken back. So nobody counts it as staying.
//
// # Several at once
//
// Each says that it is [Asking] BEFORE it asks, counts everybody who isn't [Here] as gone, and
// takes only answers to the asking it is in. So of the askings that let those go that leave, take
// the one that began last. Each of the others was asking or had left by the time it was asked, or
// gave no answer, so none of them was counted. What was counted stays, and that is a majority. The
// same goes for a stream, among those that hold a copy of it.
//
// Two that ask at once would keep each other so. There is one order that everybody knows: a
// broken member goes before a healthy one, which would otherwise keep it in, refusing everybody's
// requests, for as long as its restart takes; then the lower peer id. One that isn't spared ends
// its asking, unless only members that come after it are in the way: those it asks again, until
// they have ended theirs. THE ORDER DECIDES WHO WAITS, NEVER WHO COUNTS AS STAYING. Counting one
// that comes later as staying, since it will count me as gone, holds between two members. Three
// can each rely on the next one in a circle, and all go.
//
// Force, a signal and a crash ask nobody ([Unasked]). They can come after an answer was relied on,
// and no question could prevent that.
//
// # One that goes for its own start
//
// A copy that is no longer written, or one that a stopped list keeps from being filled, is mended by
// its node's next start alone, and the members that are down or broken may be waiting for just that
// start. Held for a majority the node would wait for them, and they for it. So once the engine has
// found that nothing is lost by its going, it asks only whether ANOTHER ONE GOES ([Alone]). Whoever
// leaves holds it, and whoever asks, in the order above: one that comes later until it has ended its
// asking, since it may rely on an answer from before this one asked. One that is silent for the whole
// time doesn't, nor does one that is broken or whose streams are off: that is what it goes in spite of.
// So a member that goes and can't be heard is not seen here, but on the fleet's record of who is away
// (internal/coord).
//
// Else an answer or a question that is lost only makes somebody stay. The orders of events between
// two and three members are walked through by this package's tests.
//
// # Who goes in the end
//
// The first in the order, if the rest can spare it. One that comes later and isn't spared at its
// first look ([askAgain]) ends its asking, whoever is still silent, and the first finds it staying
// within the same asking. Where the first is kept for a reason of its own, it stops asking for a
// while too, and the later one goes then: each pauses for a time that is drawn anew ([Pause]), or two
// that pause equally long could meet at every asking. This rests on time, unlike the rule: on
// answers that come while the asking lasts. Without that somebody asks once more.
//
// # Who can ask and answer
//
// The membership code of a member's own process, alone: no other key is let onto the system
// account (internal/queue/jetstream, judgeInProcess), and a route takes the fleet's own. A
// member that said it stays and doesn't would make another one leave.
//
// # Other builds
//
// One that doesn't know the question says nothing, and isn't counted.
package brokerleave

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/words"
)

const (
	// subject is asked on the system account, and every member answers it.
	subject = "crewlet.broker.standing"

	// AnswerWithin is how long the others have to answer. An answer comes out of a member's
	// memory, over a route, within milliseconds; the time is for one that is loaded, or
	// whose disk is slow to answer the server's own health check. A member whose list stopped
	// refuses everybody's requests meanwhile, and has some 45 s before its agents' seats lapse.
	AnswerWithin = 4 * time.Second

	// askAgain is the time between two looks at who else asks: one that comes later in the order is
	// asked again, and one that comes earlier has this member end its own asking. An answer takes
	// milliseconds, so by then the others' are here.
	askAgain = 50 * time.Millisecond
)

// The shortest and the longest pause between two askings of one member. The draw is as wide as the
// longest asking ([AnswerWithin]), so that two that met needn't again, and what is waited for takes
// many seconds.
const (
	pauseMin = 3 * time.Second
	pauseMax = 7 * time.Second
)

// Pause is how long a member that wasn't spared waits before it asks again. EACH TIME ANOTHER, as draw
// gives one below its argument, so that nobody meets an earlier one's asking every time (package doc,
// "Who goes in the end").
func Pause(draw func(below time.Duration) time.Duration) time.Duration {
	return pauseMin + draw(pauseMax-pauseMin)
}

// State is where a member stands.
type State string

const (
	// Here is a member that stays.
	Here State = "here"
	// Asking is one that waits for the others' answers.
	Asking State = "asking"
	// Leaving is one that goes, or has gone aside ([ListOff]): its answers still come.
	Leaving State = "leaving"
)

// Valid reports whether s is one that this build knows.
func (s State) Valid() bool { return s == Here || s == Asking || s == Leaving }

// List is how a member's own copy of the list of streams stands.
type List string

const (
	// ListLevel is one that is written and level with its leader.
	ListLevel List = "level"
	// ListBehind is one that isn't level, or knows no leader, as every one where most have stopped.
	ListBehind List = "behind"
	// ListStopped is one that is no longer written, until its member starts again.
	ListStopped List = "stopped"
	// ListOff is one of a member whose streams are switched off, until it starts again.
	ListOff List = "off"
)

// Valid reports whether l is one that this build knows.
func (l List) Valid() bool {
	return l == ListLevel || l == ListBehind || l == ListStopped || l == ListOff
}

// Own is what a member says of its own copies.
type Own struct {
	// Voters is how many the list's group counts, zero where it doesn't count this member.
	Voters int  `json:"voters"`
	List   List `json:"list"`
	// Stopped is the streams whose copies it no longer writes.
	Stopped []string `json:"stopped,omitempty"`
}

// rank is a member's place among those that ask at once.
type rank struct {
	Peer string `json:"peer"`
	Name string `json:"name"`
	// Broken is a member whose own list stopped.
	Broken bool `json:"broken,omitempty"`
}

// before reports whether r goes before o.
func (r rank) before(o rank) bool {
	if r.Broken != o.Broken {
		return r.Broken
	}
	return r.Peer < o.Peer
}

// question is what a member that wants to leave asks: everybody, or the one it asks again.
type question struct {
	Peer string `json:"peer"`
	To   string `json:"to,omitempty"`
}

// answer is one member's.
type answer struct {
	rank
	State State `json:"state"`
	Own
}

// Terms is on what a member goes.
type Terms string

const (
	// Spared is on the others going on without it.
	Spared Terms = "spared"
	// Alone is on nobody else going: for one whose own start mends what keeps the others from
	// sparing it (the package doc has why).
	Alone Terms = "alone"
	// Unasked is on nothing: it goes in any case ([Member.Goes]).
	Unasked Terms = "unasked"
)

// Valid reports whether t is one that this build knows.
func (t Terms) Valid() bool { return t == Spared || t == Alone || t == Unasked }

// Need is what has to go on without the member that asks.
type Need struct {
	// Broken is whether the member's own list stopped.
	Broken bool
	// Alone is whether nothing has to, and only one that goes too keeps it ([Alone]).
	Alone bool
	// Voters is the others in the list's group: each one's name by its peer id.
	Voters map[string]string
	// Streams is those it holds a copy of.
	Streams []Stream
}

// Stream is one that the member holds a copy of.
type Stream struct {
	Name string
	// Copies is how many it has, the member's own among them.
	Copies int
	// Whole is the other members that show a copy which lacks no messages for good, by peer id. One
	// that is only behind counts: it catches up from the rest.
	Whole []string
	// Uncompared is those that show one of which it couldn't be told whether it lacks messages. It
	// counts as no whole one, and is told apart from one that lacks some: nothing has to be mended.
	Uncompared []string
}

// round is one asking, from the question to the decision.
type round struct {
	me rank
	// said is what the others answered since it began, and over whether the time for that is. Only
	// the asking itself touches them.
	said map[string]answer
	over bool
}

// stays reports whether the member that gave the answer goes on without the one that asks. A
// [State] of another build's is no yes.
func (a answer) stays() bool { return a.State == Here && a.List == ListLevel && a.Voters > 0 }

// later is the members that keep this one only for as long as they ask themselves, and come after it.
func (r *round) later() (peers []string) {
	for peer, a := range r.said {
		if a.State == Asking && r.me.before(a.rank) {
			peers = append(peers, peer)
		}
	}
	return peers
}

// yields reports whether one that comes before this member asks too.
func (r *round) yields() bool {
	for _, a := range r.said {
		if a.State == Asking && a.before(r.me) {
			return true
		}
	}
	return false
}

// judge is nil where the rest go on without this member.
func (r *round) judge(need Need) *NotSpared {
	no := &NotSpared{Voters: len(need.Voters) + 1}
	staying := map[string]answer{}
	for peer, a := range r.said {
		no.Voters = max(no.Voters, a.Voters)
		switch {
		case a.stays():
			staying[peer] = a
		case a.List == ListOff:
			// BEFORE WHETHER IT LEAVES, as one that has stepped aside says for as long as it runs: it has
			// nothing left to take away, so it keeps none that goes [Alone].
			no.Off = append(no.Off, a.Name)
		case a.State != Here:
			no.Leaving = append(no.Leaving, a.Name)
		case a.List == ListStopped:
			no.Stopped = append(no.Stopped, a.Name)
		default:
			no.Behind = append(no.Behind, a.Name)
		}
	}
	for peer, name := range need.Voters {
		if _, answered := r.said[peer]; !answered {
			no.Silent = append(no.Silent, cmp.Or(name, peer))
		}
	}
	no.Staying = len(staying)
	if need.Alone {
		return no.unlessAlone(r.over)
	}
	for _, s := range need.Streams {
		written := func(peers []string) (n int) {
			for _, peer := range peers {
				if a, stays := staying[peer]; stays && !slices.Contains(a.Stopped, s.Name) {
					n++
				}
			}
			return n
		}
		switch whole := written(s.Whole); {
		case whole*2 > s.Copies:
		case (whole+written(s.Uncompared))*2 > s.Copies:
			no.Uncompared = append(no.Uncompared, s.Name)
		default:
			no.Streams = append(no.Streams, s.Name)
		}
	}
	if no.Staying*2 > no.Voters && len(no.Streams)+len(no.Uncompared) == 0 {
		return nil
	}
	return no.sorted()
}

// unlessAlone is nil for a member that goes [Alone], where no other goes: whoever hasn't answered may,
// until the time for that is over.
func (n *NotSpared) unlessAlone(over bool) *NotSpared {
	n.Stopped, n.Off, n.Behind = nil, nil, nil
	if len(n.Leaving) > 0 {
		n.Silent = nil
	} else if over || len(n.Silent) == 0 {
		return nil
	}
	return n.sorted()
}

func (n *NotSpared) sorted() *NotSpared {
	for _, names := range [][]string{n.Leaving, n.Stopped, n.Off, n.Behind, n.Silent, n.Streams, n.Uncompared} {
		slices.Sort(names)
	}
	return n
}

// NotSpared is a member that the others can't do without.
type NotSpared struct {
	// Staying is how many of the Voters stay, the member itself not counted.
	Staying, Voters int
	// Leaving is the members that go themselves or ask to, except those in Off; Stopped, Off and Behind
	// those whose copy of the list of streams stands so ([List]); and Silent those that gave no answer.
	Leaving, Stopped, Off, Behind, Silent []string
	// Streams is those that would be left with too few whole copies, and Uncompared those that would only
	// be where the copies that couldn't be compared lack messages.
	Streams, Uncompared []string
}

func (n *NotSpared) Error() string { return "brokerleave: " + n.Why() }

// Kind is which kinds of reason keep the member, whoever and however many each names: what has to
// change for the answer to be news.
func (n *NotSpared) Kind() string {
	var kinds []string
	for _, of := range []struct {
		kind  string
		names []string
	}{{"leaving", n.Leaving}, {"stopped", n.Stopped}, {"off", n.Off}, {"behind", n.Behind}, {"silent", n.Silent}, {"streams", n.Streams}, {"uncompared", n.Uncompared}} {
		if len(of.names) > 0 {
			kinds = append(kinds, of.kind)
		}
	}
	return strings.Join(kinds, " ")
}

// namesSaid is how many names a sentence takes before it counts the rest.
const namesSaid = 3

// Why is what keeps the member, in a sentence's words.
func (n *NotSpared) Why() string {
	var why []words.Said
	add := func(names []string, one, more string) {
		if len(names) == 0 {
			return
		}
		said := more
		if len(names) == 1 {
			said = one
		}
		why = append(why, words.Said(words.AndMore(names, namesSaid)+said))
	}
	add(n.Leaving, " is about to leave the broker's cluster itself", " are about to leave the broker's cluster themselves")
	add(n.Stopped, "'s broker no longer writes the list of streams", "'s brokers no longer write the list of streams")
	add(n.Off, "'s broker has its streams switched off", "'s brokers have their streams switched off")
	add(n.Behind, "'s broker isn't level with the list of streams, or finds no leader for it",
		"'s brokers aren't level with the list of streams, or find no leader for it")
	add(n.Silent, "'s broker gave no answer", "'s brokers gave no answer")
	if len(n.Streams) > 0 {
		why = append(why, words.Said(words.Count(len(n.Streams), "stream", "streams")+" would have too few whole copies left"))
	}
	if len(n.Uncompared) > 0 {
		why = append(why, words.Said("too few copies of "+words.Count(len(n.Uncompared), "stream", "streams")+
			" are known to be whole, since they couldn't be compared"))
	}
	if len(why) == 0 {
		return fmt.Sprintf("the broker has %s, too few to go on without one", words.Count(n.Voters, "member", "members"))
	}
	return words.And(why)
}

// Wire takes a member's question to every member, and their answers back: [System], or between the
// members of one test brokerleavetest's.
type Wire interface {
	// Answers has say answer what is asked from then on, nil for nothing, until end.
	Answers(say func(question []byte) []byte) (end func(), err error)
	// Opens has got take what is sent to an address of its own, until shut.
	Opens(got func(answer []byte)) (address string, shut func(), err error)
	// Asks sends question to every member that answers, itself among them, the answers to address.
	Asks(address string, question []byte) error
}

// System is a member's broker's system account, over a connection that stays the caller's.
type System struct{ Conn *nats.Conn }

// Answers implements [Wire].
func (w System) Answers(say func([]byte) []byte) (func(), error) {
	sub, err := w.Conn.Subscribe(subject, func(msg *nats.Msg) {
		if body := say(msg.Data); body != nil {
			_ = msg.Respond(body) // Lost, it counts as silence.
		}
	})
	if err != nil {
		return nil, err
	}
	if err = w.Conn.Flush(); err != nil {
		_ = sub.Unsubscribe()
		return nil, err
	}
	return func() { _ = sub.Unsubscribe() }, nil
}

// Opens implements [Wire].
func (w System) Opens(got func([]byte)) (string, func(), error) {
	inbox := w.Conn.NewInbox()
	sub, err := w.Conn.Subscribe(inbox, func(msg *nats.Msg) { got(msg.Data) })
	return inbox, func() { _ = sub.Unsubscribe() }, err
}

// Asks implements [Wire].
func (w System) Asks(address string, question []byte) error {
	return w.Conn.PublishRequest(subject, address, question)
}

// Member is one member's part in it: it answers the others, and asks them.
type Member struct {
	me   rank
	own  func() Own
	wire Wire
	// ends stops the answers.
	ends func()
	// asks is held by the one asking at a time.
	asks chan struct{}

	mu sync.Mutex
	// leaves is how many had this member leave and didn't take it back: its own stopped list and an
	// order for its node can both, and neither ends the other's.
	leaves int
	round  *round
}

// Join has the member called name, with that peer id, answer on wire. own is asked for each answer.
func Join(wire Wire, name, peer string, own func() Own) (*Member, error) {
	m := newMember(name, peer, own)
	m.wire = wire
	ends, err := wire.Answers(m.answers)
	if err != nil {
		return nil, fmt.Errorf("brokerleave: answer the members that want to leave: %w", err)
	}
	m.ends = ends
	return m, nil
}

func newMember(name, peer string, own func() Own) *Member {
	return &Member{me: rank{Peer: peer, Name: name}, own: own, asks: make(chan struct{}, 1), ends: func() {}}
}

// answers is the answer to body, or nil for a question that isn't this member's to answer.
func (m *Member) answers(body []byte) []byte {
	var q question
	if json.Unmarshal(body, &q) != nil || q.Peer == m.me.Peer || q.To != "" && q.To != m.me.Peer {
		return nil
	}
	a := m.stands()
	a.Own = m.own()
	said, err := json.Marshal(a)
	if err != nil {
		return nil
	}
	return said
}

// stands is this member's answer as far as its memory goes.
func (m *Member) stands() answer {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.leaves > 0:
		return answer{rank: m.me, State: Leaving}
	case m.round != nil:
		return answer{rank: m.round.me, State: Asking}
	}
	return answer{rank: m.me, State: Here}
}

// begin starts an asking, with no answer to an earlier one.
func (m *Member) begin(broken bool) *round {
	m.mu.Lock()
	defer m.mu.Unlock()
	me := m.me
	me.Broken = broken
	m.round = &round{me: me, said: map[string]answer{}}
	return m.round
}

// take keeps an answer to r.
func (m *Member) take(r *round, a answer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r.said[a.Peer] = a
}

// decide is nil where the member may go, and has it [Leaving] from then on. Else it is who keeps
// it, and which of them to ask again.
func (m *Member) decide(r *round, need Need) (no *NotSpared, again []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if no = r.judge(need); no != nil {
		return no, r.later()
	}
	m.leaves, m.round = m.leaves+1, nil
	return nil, nil
}

// stay ends an asking that came to nothing.
func (m *Member) stay() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.round = nil
}

// back takes one leave back.
func (m *Member) back() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.leaves--
}

// Leave is a member's word that it goes.
type Leave struct{ back func() }

// Back takes it back, where the member stays after all. IT HAS TO BE CALLED THEN: everybody
// else would count the member as gone, and stay for it. More than once does nothing more, and a
// member that somebody else had leave goes on leaving.
func (l *Leave) Back() { l.back() }

func (m *Member) leave() *Leave { return &Leave{back: sync.OnceFunc(m.back)} }

// Ask asks the others whether they go on without this member, and has it leave where they do.
// A [*NotSpared] says who keeps it. WHOEVER ASKS AGAIN WAITS SOME SECONDS FIRST: a member that comes
// before this one can go only once this one is no longer asking. ONE THAT LEAVES ALREADY ASKS TOO (package
// doc, "The rule"), and that leave stands whatever the others say.
func (m *Member) Ask(ctx context.Context, need Need) (*Leave, error) {
	select {
	case m.asks <- struct{}{}:
		defer func() { <-m.asks }()
	case <-ctx.Done():
		return nil, fmt.Errorf("brokerleave: wait for this member's other question: %w", ctx.Err())
	}
	r := m.begin(need.Broken)
	if err := m.put(ctx, r, need); err != nil {
		m.stay()
		return nil, err
	}
	return m.leave(), nil
}

// put puts the question and waits for the answers that decide it.
func (m *Member) put(ctx context.Context, r *round, need Need) error {
	answers := make(chan answer, 16)
	over, done := context.WithTimeout(ctx, AnswerWithin)
	defer done()
	// OF THIS ASKING ALONE: an answer to the last one can be older than its member's own asking.
	address, shut, err := m.wire.Opens(func(body []byte) {
		var a answer
		if json.Unmarshal(body, &a) != nil || a.Peer == "" {
			return
		}
		select {
		case answers <- a:
		case <-over.Done():
		}
	})
	if err != nil {
		return fmt.Errorf("brokerleave: ask the other members: %w", err)
	}
	defer shut()
	if err = m.publish(address, question{Peer: r.me.Peer}); err != nil {
		return err
	}
	tick := time.NewTicker(askAgain)
	defer tick.Stop()
	for {
		no, again := m.decide(r, need)
		if no == nil {
			return nil
		}
		if len(again) == 0 && len(no.Silent) == 0 {
			return no
		}
		select {
		case a := <-answers:
			m.take(r, a)
		case <-tick.C:
			if r.yields() {
				return no
			}
			for _, peer := range again {
				if err = m.publish(address, question{Peer: r.me.Peer, To: peer}); err != nil {
					return err
				}
			}
		case <-over.Done():
			if ctx.Err() != nil {
				return fmt.Errorf("brokerleave: ask the other members: %w", ctx.Err())
			}
			r.over = true
			if no, _ = m.decide(r, need); no != nil {
				return no
			}
			return nil
		}
	}
}

func (m *Member) publish(address string, q question) error {
	body, err := json.Marshal(q)
	if err == nil {
		err = m.wire.Asks(address, body)
	}
	if err != nil {
		return fmt.Errorf("brokerleave: ask the other members: %w", err)
	}
	return nil
}

// Goes has the member leave whatever the others say. Whoever asks from now on hears of it.
func (m *Member) Goes() *Leave {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.leaves++
	return m.leave()
}

// Close ends the answers.
func (m *Member) Close() {
	if m != nil {
		m.ends()
	}
}
