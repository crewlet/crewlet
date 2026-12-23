package shortcopy

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/logging"
)

const (
	// everyServer is asked at an election and at each look, oneServer again.
	everyServer = "$SYS.REQ.SERVER.PING.JSZ"
	oneServer   = "$SYS.REQ.SERVER.%s.JSZ"

	// askSpacing lets the elections of a member's start, one a stream, share
	// their asks: each answer names every stream.
	askSpacing = 2 * time.Millisecond

	// handOverWait bounds the answer to a hand-over, which the leader, this very
	// process, gives.
	handOverWait = 2 * time.Second
)

// Watch compares this member's copies with the other members'.
type Watch struct {
	ns *server.Server
	// system asks the members, engine moves a stream's lead: a stream's API is
	// its own account's. The watch owns both.
	system, engine *nats.Conn
	answers        string
	elections      chan struct{}

	mu     sync.Mutex
	record *record

	stop context.CancelFunc
	done chan struct{}
}

// Start begins comparing ns's copies, over a connection to its system account and
// one to the engine's, both of which it closes: at [Watch.Close], or here where
// it fails.
func Start(ns *server.Server, system, engine *nats.Conn) (*Watch, error) {
	w := &Watch{ns: ns, system: system, engine: engine, answers: system.NewInbox(),
		elections: make(chan struct{}, 1), record: newRecord(), done: make(chan struct{})}
	_, err := system.Subscribe(w.answers, w.answered)
	if err == nil {
		_, err = system.Subscribe(server.JSAdvisoryStreamLeaderElectedPre+".*", w.elected)
	}
	if err == nil {
		err = system.Flush()
	}
	if err != nil {
		w.closeConns()
		return nil, fmt.Errorf("shortcopy: listen for the members' counts: %w", err)
	}
	ctx, stop := context.WithCancel(context.Background())
	w.stop = stop
	go w.run(ctx)
	return w, nil
}

// Close ends the comparison. Nil is a member with no others to compare with.
func (w *Watch) Close() {
	if w == nil {
		return
	}
	w.stop()
	<-w.done
	w.closeConns()
}

func (w *Watch) closeConns() {
	w.system.Close()
	w.engine.Close()
}

// Short is the streams this member's copy has been short of for a minute or
// longer, by name. A member that stops answering leaves what it last showed.
func (w *Watch) Short() []Short {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.record.short(time.Now())
}

func (w *Watch) run(ctx context.Context) {
	defer close(w.done)
	tick := time.NewTicker(relookEvery)
	defer tick.Stop()
	var looked time.Time
	for {
		w.mu.Lock()
		due := w.record.unsettled(time.Now())
		w.mu.Unlock()
		if due || time.Since(looked) >= lookEvery {
			looked = time.Now()
			w.ask(everyServer)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-w.elections:
			w.ask(everyServer)
			select {
			case <-ctx.Done():
				return
			case <-time.After(askSpacing):
			}
		}
	}
}

func (w *Watch) ask(subject string) {
	body, err := json.Marshal(asked)
	if err == nil {
		err = w.system.PublishRequest(subject, w.answers, body)
	}
	if err != nil && !w.system.IsClosed() {
		logging.Get("shortcopy").Warn("stream_copies_unasked", "error", err,
			"detail", "this member's copies are not compared with the others' until the next look")
	}
}

// elected asks the members when this one wins a stream's election.
func (w *Watch) elected(m *nats.Msg) {
	var adv server.JSStreamLeaderElectedAdvisory
	if json.Unmarshal(m.Data, &adv) != nil || adv.Leader != w.ns.Name() || adv.Account != server.DEFAULT_GLOBAL_ACCOUNT {
		return
	}
	w.mu.Lock()
	w.record.asks[adv.Stream] = electionAsks
	w.mu.Unlock()
	select {
	case w.elections <- struct{}{}:
	default:
	}
}

// answered judges this member's copies by one other member's answer. The own half
// is read after it came in, so a lead handed over since is seen as gone.
func (w *Watch) answered(m *nats.Msg) {
	var resp server.ServerAPIJszResponse
	if json.Unmarshal(m.Data, &resp) != nil || resp.Server == nil || resp.Data == nil || resp.Server.Name == w.ns.Name() {
		return
	}
	opts := asked
	info, err := w.ns.Jsz(&opts)
	if err != nil {
		return
	}
	w.mu.Lock()
	hand, again := w.record.look(copiesIn(info, w.ns.Name()), copiesIn(resp.Data, resp.Server.Name), time.Now())
	w.mu.Unlock()
	for _, h := range hand {
		w.handOver(h)
	}
	if again {
		w.ask(fmt.Sprintf(oneServer, resp.Server.ID))
	}
}

func (w *Watch) handOver(h handOver) {
	body, err := json.Marshal(server.JSApiLeaderStepdownRequest{Placement: &server.Placement{Preferred: h.member}})
	var reply *nats.Msg
	if err == nil {
		reply, err = w.engine.Request(fmt.Sprintf(server.JSApiStreamLeaderStepDownT, h.stream), body, handOverWait)
	}
	if err == nil {
		var resp server.JSApiStreamLeaderStepDownResponse
		if err = json.Unmarshal(reply.Data, &resp); err == nil && resp.Error != nil {
			err = resp.Error
		}
	}
	log := logging.Get("shortcopy").With("stream", h.stream, "to", h.member, "messages", h.own,
		"its_messages", h.other, "missing", h.missing)
	if err != nil {
		log.Warn("stream_lead_kept_by_short_copy", "error", err,
			"detail", "this member leads a stream it holds fewer messages of than another, and could not hand the lead over; tried again in a minute")
		return
	}
	log.Warn("stream_lead_handed_over",
		"detail", "this member led a stream it holds fewer messages of than another, and gave it the lead")
}
