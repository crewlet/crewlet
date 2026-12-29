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

// settingsAsk is one question for a stream's settings.
type settingsAsk = func(context.Context) (Settings, error)

// reading is how the question is put, and which answers go after the word of a member that names
// no leader.
type reading struct {
	ask   func(context.Context, jsprovision.Timing, settingsAsk) (Settings, error)
	after func(error) bool
}

var (
	existing = reading{ask: func(ctx context.Context, t jsprovision.Timing, one settingsAsk) (Settings, error) {
		return jsprovision.ReadWith(ctx, t, one, nil)
	}, after: jsprovision.Leaderless}
	justMade = reading{ask: jsprovision.SettleWith[Settings], after: func(err error) bool {
		return jsprovision.Leaderless(err) || jsprovision.NotYetVisible(err)
	}}
)

// settings puts the question as read says, and gives a leader waits's answer to speak in after a
// member that names none.
func settings(ctx context.Context, t jsprovision.Timing, js jetstream.JetStream, name string,
	waits func(took time.Duration) time.Duration, read reading) (Settings, error) {

	leader, err := NewLeader(js, name)
	if err != nil {
		return Settings{}, err
	}
	if nc, ok := leader.conn.(*nats.Conn); ok {
		t = t.On(Renewing(nc))
	}
	asking, stop := context.WithCancel(ctx)
	defer stop()
	member := membersWord{stop: stop, waits: waits}
	defer member.over()
	got, err := read.ask(asking, t, func(ctx context.Context) (Settings, error) {
		sent := time.Now()
		return heard(ctx, leader.conn, leader.info, nil, func(reply *nats.Msg) (Settings, error) {
			s, why := settingsIn(reply)
			if errors.Is(why, ErrLeaderless) {
				member.take(s, time.Since(sent))
			}
			return s, why
		})
	})
	if err == nil {
		return got, nil
	}
	// A leader that says something, a stream that isn't there among it unless it was just made, goes
	// before the member, also where it says it just as the member's time is over: only an asking that
	// was called off then ends in [context.Canceled].
	calledOff := errors.Is(err, context.Canceled) && asking.Err() != nil && ctx.Err() == nil
	if said, taken := member.word(); taken && (read.after(err) || calledOff) {
		return said, nil
	}
	return Settings{}, fmt.Errorf("jsapi: read what %s is set to: %w", name, err)
}

// ChangeSettings has write change what the stream named name is set to, within t.Budget and asked
// again as a create is ([jsprovision.Timing.Place]). write gets the settings as they are, and
// answers nil without a request where they need no change.
//
// AN UPDATE REPLACES THE WHOLE CONFIGURATION, and the broker takes none on a condition. So every
// request is made of settings read right before it, by the word of a leader that had just heard from
// a majority ([led]): one sent again as it was first made would take back what others have set
// meanwhile, and so would one made by the word of a leader that was replaced and doesn't know it.
// WHAT IS LEFT is a request that is on its way while another is carried out.
//
// A stream without a leader ends it with [jsprovision.Leaderless], after no more than a lookup's
// time where it had none from the first.
func ChangeSettings(ctx context.Context, t jsprovision.Timing, js jetstream.JetStream, name string,
	write func(context.Context, jetstream.StreamConfig) error) error {

	is, err := lookup(ctx, t, js, name, ledInfo)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, t.Budget)
	defer cancel()
	fresh := true
	return t.Place(ctx, func(ctx context.Context) error {
		if !fresh {
			if is, err = lookup(ctx, t, js, name, ledInfo); err != nil {
				return err
			}
		}
		fresh = false
		return write(ctx, is.Config)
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
type membersWord struct {
	stop  func()
	waits func(took time.Duration) time.Duration

	mu    sync.Mutex
	said  *Settings
	timer *time.Timer
}

func (w *membersWord) take(s Settings, took time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.said == nil {
		w.said, w.timer = &s, time.AfterFunc(w.waits(took), w.stop)
	}
}

func (w *membersWord) word() (Settings, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.said == nil {
		return Settings{}, false
	}
	return *w.said, true
}

// over lets go of the timer.
func (w *membersWord) over() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil {
		w.timer.Stop()
	}
}
