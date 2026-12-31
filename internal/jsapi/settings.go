package jsapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// Settings is what a stream is set to and when it was made, by its leader's word, or by a
// member's where the stream has no leader ([SettingsOf]). A TYPE OF ITS OWN: nobody can read
// out of it where the stream ends or what it holds, which a member doesn't know.
type Settings struct {
	Config  jetstream.StreamConfig
	Created time.Time
	// Leader is the server whose word it is as the stream's leader, or "" for a member's.
	Leader string
}

// SettingsOf is what the stream named name is set to, at t's cadences, and
// [jetstream.ErrStreamNotFound] for one that isn't there. What a start asks of a stream that
// exists, so a stream WITHOUT A LEADER answers it too: with two of five members down a stream
// of three copies can have none until one is back, and a start would end at the first it opens.
//
// THE LEADER'S WORD FIRST, then that of a member that names none ([wordFor]). Both have it from
// the metadata group and not from their copy of the stream, so a copy that stopped spoils
// nothing; only a member that no longer writes the metadata log either may know what was set
// before then.
//
// SO NOBODY WRITES BACK WHAT IT READ HERE ([ChangeSettings]).
func SettingsOf(ctx context.Context, t jsprovision.Timing, js jetstream.JetStream, name string) (Settings, error) {
	return settings(ctx, t, js, name, wordFor, existing)
}

// SettledSettings is [SettingsOf] of a stream that was just made, by this node or a peer, and may
// not be visible here yet: asked again for t's read-back window ([jsprovision.SettleWith]).
//
// A MEMBER THAT HAS IT SHOWS THAT IT WAS MADE, so its word goes before an answer that the stream
// isn't there: that is only that whoever answered doesn't have it yet.
func SettledSettings(ctx context.Context, t jsprovision.Timing, js jetstream.JetStream, name string) (Settings, error) {
	return settings(ctx, t, js, name, wordFor, justMade)
}

// reading is how a question for a T is put, at a timing and again where need be, and which answers
// go after the word of a member that names no leader.
type reading[T any] struct {
	ask   func(context.Context, jsprovision.Timing, func(context.Context) (T, error)) (T, error)
	after func(error) bool
}

// asRead is the reading of what is there: every answer but that nobody leads goes first.
func asRead[T any]() reading[T] {
	return reading[T]{ask: func(ctx context.Context, t jsprovision.Timing, one func(context.Context) (T, error)) (T, error) {
		return jsprovision.ReadWith(ctx, t, one, nil)
	}, after: jsprovision.Leaderless}
}

var (
	existing = asRead[Settings]()
	justMade = reading[Settings]{ask: jsprovision.SettleWith[Settings], after: func(err error) bool {
		return jsprovision.Leaderless(err) || jsprovision.NotYetVisible(err)
	}}
)

// settings puts the question as how says, and gives a leader waits's answer to speak in after a
// member that names none.
func settings(ctx context.Context, t jsprovision.Timing, js jetstream.JetStream, name string,
	waits func(took time.Duration) time.Duration, how reading[Settings]) (Settings, error) {

	leader, err := NewLeader(js, name)
	if err != nil {
		return Settings{}, err
	}
	s, err := byAnyone(ctx, t, leader, waits, how, settingsIn)
	if err != nil {
		return Settings{}, fmt.Errorf("jsapi: read what %s is set to: %w", name, err)
	}
	return s, nil
}

// byAnyone is what read makes of the stream's info by l's word, or by a member's where there is no
// leader: read answers [ErrLeaderless] beside what such a one said. A leader has waits's answer to
// speak in after the first of them.
func byAnyone[T any](ctx context.Context, t jsprovision.Timing, l *Leader, waits func(took time.Duration) time.Duration,
	how reading[T], read func(*nats.Msg) (T, error)) (T, error) {

	if nc, ok := l.conn.(*nats.Conn); ok {
		t = t.On(Renewing(nc))
	}
	asking, stop := context.WithCancel(ctx)
	defer stop()
	member := membersWord[T]{stop: stop, waits: waits}
	defer member.over()
	got, err := how.ask(asking, t, func(ctx context.Context) (T, error) {
		sent := time.Now()
		return heard(ctx, l.conn, l.info, nil, func(reply *nats.Msg) (T, error) {
			said, why := read(reply)
			if errors.Is(why, ErrLeaderless) {
				member.take(said, time.Since(sent))
			}
			return said, why
		})
	})
	if err == nil {
		return got, nil
	}
	// A leader that says something, a stream that isn't there among it unless it was just made, goes
	// before the member, also where it says it just as the member's time is over: only an asking that
	// was called off then ends in [context.Canceled].
	calledOff := errors.Is(err, context.Canceled) && asking.Err() != nil && ctx.Err() == nil
	if said, taken := member.word(); taken && (how.after(err) || calledOff) {
		return said, nil
	}
	return got, err
}

// AnyInfo is [Leader.Info] at t's cadences, or what a member says of its own copy where the stream
// has no leader, one that led no more as it answered ([led]) among them. FOR A START ALONE, which
// goes on without one and whose every use of it is put right at the next look: such a copy may
// lack what was stored last, and hold what was removed since. led is whether a leader said it.
func (l *Leader) AnyInfo(ctx context.Context, t jsprovision.Timing) (info *jetstream.StreamInfo, led bool, err error) {
	said, err := byAnyone(ctx, t, l, wordFor, asRead[ledInfo](), clientsInfo)
	if err != nil {
		return nil, false, fmt.Errorf("jsapi: read %s's info: %w", l.stream, err)
	}
	return said.StreamInfo, said.led, nil
}

// ChangeSettings has write change what the stream named name is set to, within t.Budget and asked
// again as a create is ([jsprovision.Timing.Place]). write gets the stream as it is, and answers
// nil without a request where its settings need no change.
//
// AN UPDATE REPLACES THE WHOLE CONFIGURATION, and the broker takes none on a condition. So every
// request is made of settings read right before it, by the word of a leader that had just heard from
// a majority ([LookupStream]): one sent again as it was first made would take back what others have set
// meanwhile, and so would one made by the word of a leader that was replaced and doesn't know it.
// WHAT IS LEFT is a request that is on its way while another is carried out.
//
// A stream without a leader ends it with [jsprovision.Leaderless], after no more than a lookup's
// time where it had none from the first.
func ChangeSettings(ctx context.Context, t jsprovision.Timing, js jetstream.JetStream, name string,
	write func(context.Context, *jetstream.StreamInfo) error) error {

	return change(ctx, t, js, name, t.Place, write)
}

// TryChangeSettings is [ChangeSettings] where a refusal to place a copy is the answer and not
// waited out ([jsprovision.Timing.Ask]): for a caller that says so, or tries again by itself.
func TryChangeSettings(ctx context.Context, t jsprovision.Timing, js jetstream.JetStream, name string,
	write func(context.Context, *jetstream.StreamInfo) error) error {

	return change(ctx, t, js, name, func(ctx context.Context, one func(context.Context) error, _ func()) error {
		return t.Ask(ctx, one, nil)
	}, write)
}

// change is [ChangeSettings], write asked for again as asked does.
func change(ctx context.Context, t jsprovision.Timing, js jetstream.JetStream, name string,
	asked func(ctx context.Context, one func(context.Context) error, awaiting func()) error,
	write func(context.Context, *jetstream.StreamInfo) error) error {

	is, err := LookupStreamWith(ctx, t, js, name)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, t.Budget)
	defer cancel()
	fresh := true
	return asked(ctx, func(ctx context.Context) error {
		if !fresh {
			if is, err = LookupStreamWith(ctx, t, js, name); err != nil {
				return err
			}
		}
		fresh = false
		return write(ctx, is)
	}, nil)
}

// settingsIn is a reply to a request for a stream's info as its settings, with [ErrLeaderless]
// beside those of a member that names no leader.
func settingsIn(reply *nats.Msg) (Settings, error) {
	var resp struct {
		Error   *server.ApiError        `json:"error"`
		Config  *jetstream.StreamConfig `json:"config"`
		Created time.Time               `json:"created"`
		Cluster *struct {
			Leader string `json:"leader"`
		} `json:"cluster"`
	}
	switch err := json.Unmarshal(reply.Data, &resp); {
	case err != nil:
		return Settings{}, fmt.Errorf("decode the answer: %w", err)
	case resp.Error != nil:
		return Settings{}, ClientError(resp.Error)
	case resp.Config == nil:
		return Settings{}, errNothingStated
	}
	s := Settings{Config: *resp.Config, Created: resp.Created}
	if resp.Cluster == nil {
		return s, nil
	}
	if s.Leader = resp.Cluster.Leader; s.Leader == "" {
		return s, LeaderlessInfo()
	}
	return s, nil
}

// wordFor is how long a leader has to answer once a member has named none, given how long that
// member's answer took. TWICE AS LONG: the question that every member's answer comes back to is
// only then put ([heard]), and one round trip brings the leader's if there is one. 25 ms at least,
// for a member that answered at once and a busy leader, and no more: a start asks this of every
// stream it opens, of some more than once and one after the other. A read's term at most, after
// which it would be asked again. NOT LONG ENOUGH FOR AN ELECTION, which takes four seconds: its
// winner would say what the member has said.
func wordFor(took time.Duration) time.Duration {
	return min(max(2*took, 25*time.Millisecond), jsprovision.ReadTerm)
}

// membersWord is the first word a member gave that names no leader. stop ends the asking once
// the leader has had its time to answer after it, which is what waits says ([wordFor]).
type membersWord[T any] struct {
	stop  func()
	waits func(took time.Duration) time.Duration

	mu    sync.Mutex
	said  *T
	timer *time.Timer
}

func (w *membersWord[T]) take(s T, took time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.said == nil {
		w.said, w.timer = &s, time.AfterFunc(w.waits(took), w.stop)
	}
}

func (w *membersWord[T]) word() (said T, taken bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.said == nil {
		return said, false
	}
	return *w.said, true
}

// over lets go of the timer.
func (w *membersWord[T]) over() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil {
		w.timer.Stop()
	}
}
