package shortcopy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

const (
	// everyServer is asked at each look, oneServer again.
	everyServer = "$SYS.REQ.SERVER.PING.JSZ"
	oneServer   = "$SYS.REQ.SERVER.%s.JSZ"

	// announcements is where a server says it is there: a quarter of a second
	// after it starts, when it meets another one, and every ten seconds.
	announcements = "$SYS.SERVER.*.STATSZ"

	// askSpacing lets elections that come together share their asks, since each
	// answer names every stream: a member's start brings one a stream, and its stop
	// one for each stream and consumer it led. Measured with 300 streams of two
	// consumers each: the other two members won some 290 within 2 to 3 s, and asked
	// 90 to 100 times between them.
	askSpacing = 2 * time.Millisecond

	// handOverWait bounds the answer to a hand-over, which the leader, this very
	// process, gives.
	handOverWait = 2 * time.Second
)

// ownServer is what the watch asks of this member's own server.
type ownServer interface {
	Name() string
	Jsz(*server.JSzOptions) (*server.JSInfo, error)
}

// Watch compares this member's copies with the other members'.
type Watch struct {
	ns ownServer
	// system asks the members, engine moves a lead and changes a group: a
	// stream's API is its own account's. The watch owns both.
	system, engine *nats.Conn
	streams        jetstream.JetStream
	answers        string
	// storeDir is where the member keeps its streams, and beside them the blocks
	// set aside.
	storeDir string
	// wake asks everyone at once, ahead of the next tick.
	wake chan struct{}

	mu     sync.Mutex
	record *record

	// noting orders the writes of what the next start is told of ([known]), noted is what
	// it was told last, notedAt when, and unnoted whether the last write failed.
	noting  sync.Mutex
	noted   map[string]known
	notedAt time.Time
	unnoted bool

	stop    context.CancelFunc
	looking sync.WaitGroup

	// refill starts the mending once ([Watch.Refill]), and stopMending ends it; stopped
	// is what this member's broker no longer writes.
	refill      sync.Once
	stopped     func() ([]stoppedwrites.Stop, error)
	stopMending context.CancelFunc
	mending     sync.WaitGroup
	// judging is held for a judgement of what is set aside on a member that refills nothing,
	// and mends whether this one does ([mender.tidies]).
	judging sync.Mutex
	mends   bool
}

// Start begins comparing the copies ns keeps under storeDir, over a connection to
// its system account and one to the engine's, both of which it closes: at
// [Watch.Close], or here where it fails.
func Start(ctx context.Context, ns *server.Server, storeDir string, system, engine *nats.Conn) (*Watch, error) {
	w := &Watch{ns: ns, storeDir: storeDir, system: system, engine: engine, answers: system.NewInbox(),
		wake: make(chan struct{}, 1), record: newRecord(ns.Name())}
	if err := w.recall(); err != nil {
		logging.Get("shortcopy").Warn("short_copies_unread", "error", err,
			"detail", "what this member knew of its short copies can't be read; they are found again within a minute")
	}
	var err error
	if w.streams, err = jetstream.New(engine); err == nil {
		for subject, handle := range map[string]nats.MsgHandler{w.answers: w.answered, announcements: w.announced,
			server.JSAdvisoryStreamLeaderElectedPre + ".*":     w.elected,
			server.JSAdvisoryConsumerLeaderElectedPre + ".*.*": w.consumerElected} {
			if _, err = system.Subscribe(subject, handle); err != nil {
				break
			}
		}
	}
	if err == nil {
		err = system.Flush()
	}
	if err != nil {
		w.closeConns()
		return nil, fmt.Errorf("shortcopy: listen for the members' counts: %w", err)
	}
	running, stop := context.WithCancel(context.WithoutCancel(ctx))
	w.stop = stop
	w.looking.Go(func() { w.run(running) })
	w.looking.Go(func() { w.tidy(running) })
	return w, nil
}

// Close ends the comparison. Nil is a member with no others to compare with.
func (w *Watch) Close() {
	if w == nil {
		return
	}
	w.stop()
	w.looking.Wait()
	w.refill.Do(func() {}) // No mending begins from here on.
	if w.stopMending != nil {
		w.stopMending()
	}
	w.mending.Wait()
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

// recall takes over what the last run and the start before this one left, so that the
// alarm stands from the first second.
func (w *Watch) recall() error {
	if w.storeDir == "" {
		return nil
	}
	short, err := readKnown(w.storeDir)
	kept, keptErr := setAsideIn(w.storeDir, func(string) bool { return true }, time.Now())
	w.noted = maps.Clone(short)
	w.record.recall(short, kept)
	return errors.Join(err, keptErr)
}

// remember tells the next start of the copies known to be short, where that changed. What
// they hold changes with every write, so for that alone it does no sooner than relookEvery
// after the last time: a start after a crash goes by counts that old.
func (w *Watch) remember() {
	if w.storeDir == "" {
		return
	}
	w.noting.Lock()
	defer w.noting.Unlock()
	w.mu.Lock()
	short := w.record.remembers()
	w.mu.Unlock()
	if maps.EqualFunc(short, w.noted, known.tells) &&
		(maps.EqualFunc(short, w.noted, known.counted) || time.Since(w.notedAt) < relookEvery) {
		return
	}
	err := writeKnown(w.storeDir, short)
	if err == nil {
		w.noted, w.notedAt = short, time.Now()
	} else if !w.unnoted {
		logging.Get("shortcopy").Warn("short_copies_unnoted", "error", err,
			"detail", "a restart of this member won't know which of its copies are short; tried again at each look")
	}
	w.unnoted = err != nil
}

// tidy judges what is set aside where nothing else does ([mender.tidies]). And it drops what was
// known of a copy that there is no more of, on every member, whether it refills its copies or
// not: one that the group let go, or whose stream was deleted.
func (w *Watch) tidy(ctx context.Context) {
	tick, m := time.NewTicker(relookEvery), newMender(w)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			m.tidies(ctx, time.Now())
			w.forgetGone(ctx, time.Now())
		}
	}
}

func (w *Watch) forgetGone(ctx context.Context, now time.Time) {
	w.mu.Lock()
	streams := slices.Collect(maps.Keys(w.record.known))
	w.mu.Unlock()
	if len(streams) == 0 {
		return
	}
	own, err := w.ownCopies()
	if err != nil {
		return
	}
	w.mu.Lock()
	w.record.settle(own, now)
	w.mu.Unlock()
	for _, stream := range streams {
		if w.deleted(ctx, stream, own, now) {
			w.mu.Lock()
			delete(w.record.known, stream)
			w.mu.Unlock()
		}
	}
	w.remember()
}

func (w *Watch) run(ctx context.Context) {
	tick := time.NewTicker(relookEvery)
	defer tick.Stop()
	for {
		asked := time.Now()
		w.mu.Lock()
		clear(w.record.heard)
		w.mu.Unlock()
		w.askAll()
		select {
		case <-ctx.Done():
			return
		case <-time.After(askSpacing):
		}
		for waiting := true; waiting; {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				waiting = !w.due(asked)
			case <-w.wake:
				waiting = false
			}
		}
	}
}

// due is whether everyone, last asked at asked, is asked again at this tick.
func (w *Watch) due(asked time.Time) bool {
	now := time.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.record.unheard("", now) || w.record.unsettled(now) || now.Sub(asked) > lookEvery-relookEvery/2
}

func (w *Watch) askEveryone() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// askAll asks every member, once this one's own copies were read ([record.madeUp]).
func (w *Watch) askAll() {
	if before, err := w.ownCopies(); err == nil {
		w.mu.Lock()
		w.record.before = before
		w.mu.Unlock()
	}
	w.ask(everyServer)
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

// elected asks the members when this one wins a stream's election, and notes who
// else won one.
func (w *Watch) elected(m *nats.Msg) {
	var adv server.JSStreamLeaderElectedAdvisory
	if json.Unmarshal(m.Data, &adv) != nil || adv.Account != server.DEFAULT_GLOBAL_ACCOUNT {
		return
	}
	w.mu.Lock()
	w.record.elected(adv.Stream, idOf(adv.Leader), time.Now())
	w.mu.Unlock()
	if adv.Leader == w.ns.Name() {
		w.askEveryone()
	}
}

// consumerElected asks the members when this one wins the election of a consumer
// on a stream it may hold a short copy of: it steps over every message it lacks,
// and what all consumers stepped over leaves the whole copies too.
func (w *Watch) consumerElected(m *nats.Msg) {
	var adv server.JSConsumerLeaderElectedAdvisory
	if json.Unmarshal(m.Data, &adv) != nil || adv.Account != server.DEFAULT_GLOBAL_ACCOUNT || adv.Leader != w.ns.Name() {
		return
	}
	w.mu.Lock()
	delete(w.record.moved, consumer{adv.Stream, adv.Consumer})
	suspect := w.record.suspect(adv.Stream, time.Now())
	w.mu.Unlock()
	if suspect {
		w.askEveryone()
	}
}

// announced asks the members when one is there whose copy of a stream this one
// holds hasn't been compared since they were last asked: it has just joined, and
// may hold what this member lost.
func (w *Watch) announced(m *nats.Msg) {
	var msg struct {
		Server struct {
			Name string `json:"name"`
		} `json:"server"`
	}
	if json.Unmarshal(m.Data, &msg) != nil || msg.Server.Name == "" {
		return
	}
	w.mu.Lock()
	unheard := w.record.unheard(idOf(msg.Server.Name), time.Now())
	w.mu.Unlock()
	if unheard {
		w.askEveryone()
	}
}

// processKey is where a member's server names the process it runs in.
const processKey = "process"

// RunBy is the metadata of a member's server that process runs, which nats-server sends
// with each of its answers: what a member says is its process's word, and one that was
// killed can be followed by another before anybody else notices.
func RunBy(process string) map[string]string { return map[string]string{processKey: process} }

// RunnerOf is the process that metadata names ([RunBy]), empty where it names none.
func RunnerOf(metadata map[string]string) string { return metadata[processKey] }

// fromAnother is whether resp is another server's answer.
func fromAnother(resp server.ServerAPIJszResponse, self string) bool {
	return resp.Server != nil && resp.Data != nil && resp.Server.Name != self
}

// answered judges this member's copies by one other member's answer. The own half
// is read after it came in, so a lead handed over since is seen as gone.
func (w *Watch) answered(m *nats.Msg) {
	var resp server.ServerAPIJszResponse
	if json.Unmarshal(m.Data, &resp) != nil || !fromAnother(resp, w.ns.Name()) {
		return
	}
	own, unread := w.ownCopies()
	now, member := time.Now(), idOf(resp.Server.Name)
	theirs, told := copiesIn(resp.Data, resp.Server.Name)
	w.mu.Lock()
	maps.Copy(w.record.names, told)
	w.record.processes[member] = RunnerOf(resp.Server.Metadata)
	if resp.Data.Disabled {
		w.record.hearsOff(member, resp.Server.ID, own, now)
		w.mu.Unlock()
		return
	}
	w.record.hears(member, resp.Server.ID, theirs, now)
	if unread != nil {
		w.mu.Unlock()
		return
	}
	hand, again := w.record.look(own, theirs, now)
	giveUp := w.record.giveUp(now)
	w.mu.Unlock()
	w.remember()
	for _, h := range hand {
		w.handOver(h)
	}
	if len(giveUp) > 0 {
		w.handOverConsumers(giveUp, resp.Server.Name, now)
	}
	if again {
		w.ask(fmt.Sprintf(oneServer, resp.Server.ID))
	}
}

func (w *Watch) handOver(h handOver) {
	body, err := json.Marshal(server.JSApiLeaderStepdownRequest{Placement: &server.Placement{Preferred: h.to}})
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
	log := logging.Get("shortcopy").With("stream", h.stream, "to", h.to, "messages", h.own,
		"its_messages", h.other, "missing", h.missing)
	if err != nil {
		log.Warn("stream_lead_kept_by_short_copy", "error", err,
			"detail", "this member leads a stream it holds fewer messages of than another, and could not hand the lead over; tried again in a few seconds")
		return
	}
	log.Warn("stream_lead_handed_over",
		"detail", "this member led a stream it holds fewer messages of than another, and gave it the lead")
}

// handOverConsumers gives the consumers this member leads on streams to member. No
// answer is waited for: one it wins back is looked at again at once
// ([Watch.consumerElected]), and one it still leads at the next look.
func (w *Watch) handOverConsumers(streams []string, member string, now time.Time) {
	opts := asked
	opts.Consumer = true
	info, err := w.ns.Jsz(&opts)
	if err != nil {
		return
	}
	body, err := json.Marshal(server.JSApiLeaderStepdownRequest{Placement: &server.Placement{Preferred: member}})
	if err != nil {
		return
	}
	for stream, led := range consumersLed(info, w.ns.Name()) {
		if !slices.Contains(streams, stream) {
			continue
		}
		w.mu.Lock()
		consumers := w.record.moves(stream, led, now)
		w.mu.Unlock()
		if len(consumers) == 0 {
			continue
		}
		log := logging.Get("shortcopy").With("stream", stream, "to", member, "consumers", len(consumers))
		for _, name := range consumers {
			if err = w.engine.PublishRequest(fmt.Sprintf(server.JSApiConsumerLeaderStepDownT, stream, name),
				w.engine.NewInbox(), body); err != nil {
				break
			}
		}
		if err != nil {
			log.Warn("consumer_leads_kept_by_short_copy", "error", err,
				"detail", "this member leads consumers of a stream it holds fewer messages of than another, and could not hand them over: they step over what it lacks; tried again in a few seconds")
			continue
		}
		log.Warn("consumer_leads_handed_over",
			"detail", "this member led consumers of a stream it holds fewer messages of than another, and gave them to it")
	}
}

// consumersLed is the replicated consumers member leads, by stream. One of a
// single copy has nobody to be led by instead.
func consumersLed(info *server.JSInfo, member string) map[string][]string {
	out := map[string][]string{}
	for _, account := range info.AccountDetails {
		if account == nil || account.Id != server.DEFAULT_GLOBAL_ACCOUNT {
			continue
		}
		for _, s := range account.Streams {
			for _, c := range s.Consumer {
				if c != nil && c.Cluster != nil && c.Cluster.Leader == member && len(c.Cluster.Replicas) > 0 {
					out[s.Name] = append(out[s.Name], c.Name)
				}
			}
		}
	}
	return out
}
