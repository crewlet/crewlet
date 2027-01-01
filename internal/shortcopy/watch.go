package shortcopy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

const (
	// everyServer is asked at each look, and one alone again by its id, what [asked] says and
	// what it writes.
	everyServer = "PING"
	countsAsked = "$SYS.REQ.SERVER.%s.JSZ"
	writesAsked = "$SYS.REQ.SERVER.%s.HEALTHZ"

	// countsSaid and writesSaid end the subjects of the two answers, and judgedSaid that of the
	// counts asked for once more, behind what the server says of its raft groups ([Watch.askLogs]).
	countsSaid = ".counts"
	writesSaid = ".writes"
	judgedSaid = ".judged"
	// closerSaid and a question's number end that of the ones that a closer look asks for ([Watch.keepsLooking]).
	closerSaid = ".closer-"
	// placeSaid, that number and a raft group's name end that of what a server says of the group's log for such a look.
	placeSaid = ".place-"
	// doneSaid and that number end that of the answer to whether the server is done with it ([Watch.checksLate]).
	doneSaid = ".done-"
	// standsSaid and a raft group's name end that of what it says of a mailbox's log before the counts of a regular answer.
	standsSaid = ".stands-"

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

	// leftWithin is how long a lead that was given up is waited for, and leftEvery the time
	// between two looks. This member's server gives a lead up within a millisecond of being told, over a
	// request inside this process; meanwhile no other member's answer is read.
	leftWithin = 500 * time.Millisecond
	leftEvery  = 5 * time.Millisecond
)

// ownServer is what the watch asks of this member's own server.
type ownServer interface {
	Name() string
	Jsz(*server.JSzOptions) (*server.JSInfo, error)
	Raftz(*server.RaftzOptions) *server.RaftzStatus
}

// ownLeads is this member's own server where it is told to give up a stream or a consumer without a
// request, and asked whether it leads a stream, or leads a consumer or holds its only copy.
type ownLeads interface {
	JetStreamStepdownStream(account, stream string) error
	JetStreamStepdownConsumer(account, stream, consumer string) error
	JetStreamIsConsumerLeader(account, stream, consumer string) bool
	JetStreamIsStreamLeader(account, stream string) bool
}

// Watch compares this member's copies with the other members'.
type Watch struct {
	ns    ownServer
	leads ownLeads
	// system asks the members, engine moves a lead and changes a group: a
	// stream's API is its own account's. The watch owns both.
	system, engine *nats.Conn
	streams        jetstream.JetStream
	// answers is where the members answer the regular looks, and closerAnswers the closer ones ([Watch.saidCloser]).
	answers, closerAnswers string
	// storeDir is where the member keeps its streams, and beside them the blocks
	// set aside.
	storeDir string
	// wake asks everyone at once, ahead of the next tick, closer has [Watch.keepsLooking] go on, and found [Watch.givesFound].
	wake, closer, found chan struct{}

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

	// stopped is what this member's broker no longer writes ([stoppedwrites.Watch.Look]).
	stopped func() ([]stoppedwrites.Stop, error)

	// refill has the mending refill too, once ([Watch.Refill]), and stopMending ends it ([Watch.mends]).
	refill      sync.Once
	stopMending context.CancelFunc
	mending     sync.WaitGroup
	// wholes is that loop's alone, kept what [Watch.Kept] says, and needed what [Watch.LeaveFree] was told.
	wholes wholes
	kept   Kept
	needed func() (int64, error)
}

// Start begins comparing the copies ns keeps under storeDir, stopped telling which of them it
// no longer writes, over a connection to its system account and one to the engine's, both
// of which it closes: at [Watch.Close], or here where it fails.
func Start(ctx context.Context, ns *server.Server, storeDir string, stopped func() ([]stoppedwrites.Stop, error), system, engine *nats.Conn) (*Watch, error) {
	w := &Watch{ns: ns, leads: ns, storeDir: storeDir, stopped: stopped, system: system, engine: engine, answers: system.NewInbox(), closerAnswers: system.NewInbox(),
		wake: make(chan struct{}, 1), closer: make(chan struct{}, 1), found: make(chan struct{}, 1), record: newRecord(ns.Name())}
	if self, err := ns.Varz(nil); err == nil {
		w.record.runs[w.record.self] = runOf(self.ID, self.Metadata, self.Now, time.Now())
	}
	if err := w.recall(); err != nil {
		logging.Get("shortcopy").Warn("short_copies_unread", "error", err,
			"detail", "what this member knew of its short copies can't be read; they are found again within a minute")
	}
	var err error
	if w.streams, err = jetstream.New(engine); err == nil {
		err = w.listens()
	}
	if err != nil {
		w.closeConns()
		return nil, fmt.Errorf("shortcopy: listen for the members' counts: %w", err)
	}
	running, stop := context.WithCancel(context.WithoutCancel(ctx))
	w.stop = stop
	w.looking.Go(func() { w.run(running) })
	w.looking.Go(func() { w.keepsLooking(running) })
	w.looking.Go(func() { w.givesFound(running) })
	w.looking.Go(func() { w.tidy(running) })
	w.mends(ctx, false)
	return w, nil
}

// Close ends the comparison. Nil is a member with no others to compare with.
func (w *Watch) Close() {
	if w == nil {
		return
	}
	w.stop()
	w.looking.Wait()
	w.refill.Do(func() {}) // None takes its place from here on.
	if w.stopMending != nil {
		w.stopMending()
	}
	w.mending.Wait()
	w.marksLast()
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
	kept, keptErr := setAsideIn(w.storeDir, nil, func(string) bool { return true }, time.Now())
	w.noted = maps.Clone(short)
	w.record.recall(short, kept)
	return errors.Join(err, keptErr, readState(w.storeDir, thenFile, &w.record.stopped))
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

// tidy drops what was known of a copy that there is no more of: one that the group let go, or
// whose stream was deleted.
func (w *Watch) tidy(ctx context.Context) {
	tick := time.NewTicker(relookEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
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
				if waiting = !w.due(asked); waiting {
					w.asksCloser((*record).proving)
				}
			case <-w.wake:
				waiting = false
			}
		}
	}
}

// due is whether everyone, last asked at asked, is asked again at this tick: always while a copy
// here is no longer written, or may stop unsaid since the list of streams did, for the mail whose
// reading this member leads waits for it, and whether it is the last whole one hangs on who is up
// ([Watch.Last]).
func (w *Watch) due(asked time.Time) bool {
	stops, _ := w.stopped() // What was known stands where this look can't tell.
	streams, none := stoppedOf(stops)
	none = none || slices.ContainsFunc(stops, func(s stoppedwrites.Stop) bool { return s.Scope == stoppedwrites.Broker })
	now := time.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	for stream := range w.record.groups {
		if none || streams[stream] {
			return true
		}
	}
	return w.record.overdue(now) || w.record.unheard("", now) || w.record.unsettled(now) || now.Sub(asked) > lookEvery-relookEvery/2
}

func (w *Watch) askEveryone() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// askAll asks the members, once this one's own copies were read ([compare], [record.madeUp]).
func (w *Watch) askAll() {
	w.mu.Lock()
	whom := w.record.mayBeAsked(time.Now())
	w.mu.Unlock()
	w.ask(whom...)
}

// unasked says where a question couldn't be put.
func (w *Watch) unasked(err error) {
	if err != nil && !w.system.IsClosed() {
		logging.Get("shortcopy").Warn("stream_copies_unasked", "error", err,
			"detail", "this member's copies are not compared with the others' until the next look")
	}
}

// askLogs asks the server start whether it runs each of groups, and then for its counts once more,
// which are read by that ([record.unsaid]). The answer is one to the question that inbox is for.
func (w *Watch) askLogs(start, inbox string, groups []string) {
	var err error
	for _, group := range groups {
		if err == nil {
			err = askLog(w.system, start, inbox, logSaid, group)
		}
	}
	if err == nil {
		err = askCounts(w.system, start, inbox+judgedSaid)
	}
	w.unasked(err)
}

// askWrites asks whom which copies it still writes, and askCounts what they hold. IN THIS ORDER, on
// one connection to an inbox with one subscription: a server answers in the order it was asked,
// so its counts are read by what it said just before.
func askWrites(system *nats.Conn, whom, inbox string) error {
	return askServer(system, writesAsked, whom, inbox+writesSaid, stoppedwrites.Question)
}

func askCounts(system *nats.Conn, whom, reply string) error {
	return askServer(system, countsAsked, whom, reply, asked)
}

func askServer(system *nats.Conn, subject, whom, inbox string, question any) error {
	body, err := json.Marshal(question)
	if err != nil {
		return err
	}
	return system.PublishRequest(fmt.Sprintf(subject, whom), inbox, body)
}

// listens takes what the members answer and announce, each kind in a row of its own: one that waits holds up no other.
func (w *Watch) listens() error {
	for subject, handle := range map[string]nats.MsgHandler{w.answers + ".>": w.said, w.closerAnswers + ".*": w.saidCloser, announcements: w.announced,
		server.JSAdvisoryStreamLeaderElectedPre + ".*":     w.elected,
		server.JSAdvisoryConsumerLeaderElectedPre + ".*.*": w.consumerElected} {
		if _, err := w.system.Subscribe(subject, handle); err != nil {
			return err
		}
	}
	return w.system.Flush()
}

// said takes one server's answer to a question of a regular look.
func (w *Watch) said(m *nats.Msg) {
	switch {
	case strings.HasSuffix(m.Subject, writesSaid):
		w.writes(m)
	case strings.Contains(m.Subject, logSaid):
		w.logged(m)
	case strings.Contains(m.Subject, standsSaid):
		w.stood(m)
	default:
		w.answered(m)
	}
}

// logged keeps whether one other member's server runs a raft group.
func (w *Watch) logged(m *nats.Msg) {
	from, group, log, ok := logIn(m, logSaid)
	if !ok {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	member := idOf(from.Name)
	word, heard := w.record.healths[member]
	if !heard || word.server != from.ID {
		return
	}
	if word.runs == nil {
		word.runs = map[string]bool{}
	}
	word.runs[group] = log.runs()
	w.record.healths[member] = word
}

// writes keeps which copies one other member's server says it writes.
func (w *Watch) writes(m *nats.Msg) {
	var resp server.ServerAPIHealthzResponse
	if json.Unmarshal(m.Data, &resp) != nil || resp.Server == nil || resp.Server.Name == w.ns.Name() {
		return
	}
	member := idOf(resp.Server.Name)
	w.mu.Lock()
	was := w.record.healths[member]
	is := healthOf(resp.Server.ID, resp.Data, was)
	w.record.healths[member] = is
	w.mu.Unlock()
	if is.list && (!was.list || was.server != is.server) {
		logging.Get("shortcopy").Warn("broker_member_refuses", "member", resp.Server.Name, "detail", "that member no longer writes its "+
			"list of streams. Until it switches them off, which it does where the others can spare it, or its node "+
			"restarts, its broker refuses nearly every request about streams and consumers, whichever node asks, and no "+
			"node that starts meanwhile gets up. Restart that node first")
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
	w.record.leads(adv.Stream, idOf(adv.Leader))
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
	if json.Unmarshal(m.Data, &adv) != nil || adv.Account != server.DEFAULT_GLOBAL_ACCOUNT {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.record.leads(adv.Stream, idOf(adv.Leader)); idOf(adv.Leader) != w.record.self {
		return
	}
	delete(w.record.moved, consumer{adv.Stream, adv.Consumer})
	if w.record.suspect(adv.Stream, time.Now()) {
		w.askEveryone()
	}
}

// announced asks the members when one is there whose copy of a stream this one
// holds hasn't been compared since they were last asked, or whose server started
// anew: it has just joined, and may hold what this member lost.
func (w *Watch) announced(m *nats.Msg) {
	var msg struct {
		Server struct {
			Name string `json:"name"`
			ID   string `json:"id"`
		} `json:"server"`
	}
	if json.Unmarshal(m.Data, &msg) != nil || msg.Server.Name == "" {
		return
	}
	member := idOf(msg.Server.Name)
	w.mu.Lock()
	w.record.isThere(member, msg.Server.ID, time.Now())
	said, heard := w.record.said[member]
	anew := heard && said.server != msg.Server.ID
	unheard := w.record.unheard(member, time.Now())
	w.mu.Unlock()
	if unheard || anew {
		w.askEveryone()
	}
}

// What a member's server says of the run it began with: the process it runs in ([RunBy]), when that
// began it, whether the store's last run had ended with a clean stop, which one that was, and which of its copies were made anew, when
// ([Begun]).
const (
	processKey = "process"
	beganKey   = "began"
	cleanKey   = "after_clean_stop"
	refillsKey = "refilled"
	afterKey   = "after_run"
	differKey  = "differed"
	unmetKey   = "unmet"
)

// RunBy is the metadata of a member's server that process runs, which nats-server sends
// with each of its answers: what a member says is its process's word, and one that was
// killed can be followed by another before anybody else notices.
func RunBy(process string) map[string]string { return map[string]string{processKey: process} }

// RunnerOf is the process that metadata names ([RunBy]), empty where it names none.
func RunnerOf(metadata map[string]string) string { return metadata[processKey] }

// Ended is how the last run on a store ended ([BeforeStart]).
type Ended struct {
	// Clean is whether with a clean stop, and nothing was lost since. So is a store that holds no stream.
	Clean bool
	// Run is the id of the server that stopped so, by the list it left. A new store has none, and lacks what others knew of any run.
	Run string
	// Differed is the streams, with a space between, whose copy here and another's differed as that one stopped ([record.parts]).
	Differed string
	// Unmet is the mailboxes, likewise, whose copy here may have been cut down by a leader in doubt and hadn't met the others since
	// ([record.startsMet]). Whoever that was may be gone by now, so this one's word is all that tells of it.
	Unmet string
}

// Begun adds to metadata that its server begins at now on storeDir, whose last run ended like that, and which copies there were made anew
// ([refillsIn]).
func Begun(metadata map[string]string, storeDir string, last Ended, now time.Time) {
	if refills := refillsIn(storeDir, now); refills != "" {
		metadata[refillsKey] = refills
	}
	metadata[beganKey], metadata[cleanKey] = now.UTC().Format(time.RFC3339Nano), strconv.FormatBool(last.Clean)
	metadata[afterKey], metadata[differKey], metadata[unmetKey] = last.Run, last.Differed, last.Unmet
}

// run is one start of a member's server, by its own word.
type run struct {
	process string
	// server is its id, after that of the run before it, where it began after the clean stop of that one, and differs what that one said
	// of its copies ([Ended]).
	server, after, differs string
	// unmet is the mailboxes whose copy it says hadn't met the others then.
	unmet string
	// crashed is whether the store's last run ended in any way but a clean stop. One that doesn't say
	// counts as one that did.
	crashed bool
	// began is when it started, zero where it doesn't say.
	began time.Time
	// refilled is when its copies were last made anew ([refillsIn]).
	refilled map[string]time.Time
}

// differed is whether the run before it said of its copy of stream that it differed from another's.
func (r run) differed(stream string) bool {
	return slices.Contains(strings.Fields(r.differs), stream)
}

// unproven is whether its copy of stream has to be proven: it may have come back short, by a crash or by what that run said of it.
func (r run) unproven(stream string) bool {
	return r.crashed || slices.Contains(strings.Fields(r.unmet), stream)
}

// runOf reads what a server told with an answer that came in at now. Its clock and this one's differ,
// so it is by its own that it has been up for as long as it has.
func runOf(server string, metadata map[string]string, told, now time.Time) run {
	is := run{process: RunnerOf(metadata), server: server, after: metadata[afterKey], differs: metadata[differKey], unmet: metadata[unmetKey], crashed: metadata[cleanKey] != strconv.FormatBool(true)}
	if began, err := time.Parse(time.RFC3339Nano, metadata[beganKey]); err == nil && !told.Before(began) {
		is.began = now.Add(-told.Sub(began))
	}
	if refills := metadata[refillsKey]; refills != "" {
		if json.Unmarshal([]byte(refills), &is.refilled) != nil {
			is.refilled = map[string]time.Time{"": told} // It names them in another way, so it may be any.
		}
		for stream, at := range is.refilled {
			is.refilled[stream] = now.Add(-told.Sub(at))
		}
	}
	return is
}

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
	stops, _ := w.stopped()
	_, unlisted := stoppedOf(stops)
	now, member := time.Now(), idOf(resp.Server.Name)
	theirs, told := copiesIn(resp.Data, resp.Server.Name)
	w.mu.Lock()
	maps.Copy(w.record.names, told)
	w.record.isThere(member, resp.Server.ID, now)
	w.record.runs[member] = runOf(resp.Server.ID, resp.Server.Metadata, resp.Server.Time, now)
	w.record.stores[member] = storeOf(resp.Data)
	if !strings.HasSuffix(m.Subject, judgedSaid) && !resp.Data.Disabled {
		if groups := w.record.unsaid(member, resp.Server.ID, own, theirs, unlisted); len(groups) > 0 {
			w.mu.Unlock()
			w.askLogs(resp.Server.ID, strings.TrimSuffix(m.Subject, countsSaid), groups)
			return
		}
	}
	number := w.numberIn(m.Subject)
	again := w.record.isDone(member, number)
	defer func() {
		if again {
			w.asksAgain(member, resp.Server.ID)
		}
	}()
	q := w.record.question(number)
	w.record.before = q.own
	q.fills(resp.Server.ID, theirs)
	word := w.record.healths[member]
	word.mark(theirs)
	w.record.healths[member] = word
	if resp.Data.Disabled {
		w.record.hearsOff(member, resp.Server.ID, own, now)
		w.mu.Unlock()
		return
	}
	w.record.hears(member, resp.Server.ID, theirs, now)
	if unread != nil {
		if errors.Is(unread, errSwitchedOff) { // Its own stand still as they were last seen.
			w.record.standsStill(w.record.own, true, now)
			w.record.remains(theirs, now)
		}
		w.mu.Unlock()
		return
	}
	hand, open := w.record.look(own, theirs, now)
	again = again || open
	w.closely(now)
	giveUp, leave := w.record.giveUp(now), w.record.leaves(member, own, theirs, unlisted, now)
	w.mu.Unlock()
	w.remember()
	for _, h := range hand {
		w.handOver(h, unlisted)
	}
	if len(giveUp)+len(leave) > 0 {
		w.handOverConsumers(giveUp, leave, resp.Server.Name, unlisted, now)
	}
}

// handOver gives up the lead h names. unlisted is a member whose list of streams stopped, which goes
// about it as [Watch.handOverConsumers] does: whoever it is that leads next gives the lead up too,
// if its copy is short.
func (w *Watch) handOver(h handOver, unlisted bool) {
	gone := func() bool {
		return soon(func() bool { return !w.leads.JetStreamIsStreamLeader(server.DEFAULT_GLOBAL_ACCOUNT, h.stream) })
	}
	var err error
	if unlisted {
		if err = w.leads.JetStreamStepdownStream(server.DEFAULT_GLOBAL_ACCOUNT, h.stream); err == nil && !gone() {
			err = errors.New("no other member took it")
		}
	} else if err = w.asksToLead(h); server.IsNatsErr(err, server.JSClusterNotAvailErr) && gone() {
		err = nil // Another member whose list stopped answers so before the leader, this one, does.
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

// asksToLead has the member h names lead the stream.
func (w *Watch) asksToLead(h handOver) error {
	body, err := json.Marshal(server.JSApiLeaderStepdownRequest{Placement: &server.Placement{Preferred: h.to}})
	if err != nil {
		return err
	}
	reply, err := w.engine.Request(fmt.Sprintf(server.JSApiStreamLeaderStepDownT, h.stream), body, handOverWait)
	if err != nil {
		return err
	}
	var resp server.JSApiStreamLeaderStepDownResponse
	if err = json.Unmarshal(reply.Data, &resp); err == nil && resp.Error != nil {
		err = resp.Error
	}
	return err
}

// handOverConsumers gives the consumers this member leads to member: those on short, streams it
// holds fewer messages of, and those on still, streams it no longer writes. ONLY WHAT IT LEADS NO
// MORE IS SAID TO HAVE GONE, by its own server: a request answered is no lead given up. What
// stayed is tried again at the next look, and one it wins back at once ([Watch.consumerElected]).
//
// A CONSUMER OF ONE COPY HAS NOBODY TO BE LED BY INSTEAD. On a stream that stands still it hears of
// nothing any more, so one that keeps nothing is removed: a feed opens another, which the server
// places on any member, and again until it isn't this one.
//
// A SERVER WHOSE LIST OF STREAMS STOPPED REFUSES BOTH REQUESTS, since it sees no leader of that
// list (unlisted). So it is told in process to step down, and chooses itself who comes next. One of
// a single copy stays, and hears nothing new once the stream isn't written either.
func (w *Watch) handOverConsumers(short, still []string, member string, unlisted bool, now time.Time) {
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
	led, alone := consumersLed(info, w.ns.Name())
	maps.DeleteFunc(led, func(stream string, _ []string) bool {
		return !slices.Contains(still, stream) && !slices.Contains(short, stream)
	})
	maps.DeleteFunc(alone, func(stream string, _ []string) bool { return unlisted || !slices.Contains(still, stream) })
	w.mu.Lock()
	for _, of := range []map[string][]string{led, alone} {
		for stream, names := range of {
			of[stream] = w.record.moves(stream, names, now)
		}
	}
	w.mu.Unlock()
	for stream, names := range led {
		for _, name := range names {
			if unlisted {
				_ = w.leads.JetStreamStepdownConsumer(server.DEFAULT_GLOBAL_ACCOUNT, stream, name)
				continue
			}
			w.tells(server.JSApiConsumerLeaderStepDownT, stream, name, body)
		}
	}
	for stream, names := range alone {
		for _, name := range names {
			w.tells(server.JSApiConsumerDeleteT, stream, name, nil)
		}
	}
	soon(func() bool {
		stay := 0
		for _, of := range []map[string][]string{led, alone} {
			for stream, names := range of {
				stay += w.stay(stream, names)
			}
		}
		return stay == 0
	})
	for stream, names := range led {
		why := "holds fewer messages of than another: they step over what it lacks"
		if slices.Contains(still, stream) {
			why = "no longer writes: they get nothing new here"
		}
		w.saysLeft(stream, names, "consumer_leads_handed_over", "this member led consumers of a stream it "+why,
			"consumer_leads_kept", "this member leads consumers of a stream it "+why+". They are still led here; tried again every few seconds")
	}
	for stream, names := range alone {
		w.saysLeft(stream, names, "consumers_removed",
			"consumers of one copy got nothing new on this member, which no longer writes the stream. Whoever reads through one opens another",
			"consumers_kept", "consumers of one copy get nothing new on this member, which no longer writes the stream, and are still there; tried again every few seconds")
	}
}

// tells puts one request about a consumer, whose answer says nothing that [Watch.stay] doesn't.
func (w *Watch) tells(request, stream, name string, body []byte) {
	if err := w.engine.PublishRequest(fmt.Sprintf(request, stream, name), w.engine.NewInbox(), body); err != nil && !w.engine.IsClosed() {
		logging.Get("shortcopy").Warn("consumer_request_unsent", "stream", stream, "error", err,
			"detail", "a consumer that gets nothing new on this member, or steps over messages, stays there until the next look")
	}
}

// soon is whether it is so within leftWithin.
func soon(is func() bool) bool {
	for until := time.Now().Add(leftWithin); !is(); time.Sleep(leftEvery) {
		if !time.Now().Before(until) {
			return false
		}
	}
	return true
}

// stay is how many of the consumers names on stream this member leads, or alone holds, still.
func (w *Watch) stay(stream string, names []string) (n int) {
	for _, name := range names {
		if w.leads.JetStreamIsConsumerLeader(server.DEFAULT_GLOBAL_ACCOUNT, stream, name) {
			n++
		}
	}
	return n
}

// saysLeft logs went for those of the consumers names that this member gave up, and stayed for
// those it didn't, once for as long as they are as many: they are tried again every few seconds.
func (w *Watch) saysLeft(stream string, names []string, went, wentWhy, stayed, stayedWhy string) {
	if len(names) == 0 {
		return
	}
	stay, on := w.stay(stream, names), consumer{stream, stayed}
	w.mu.Lock()
	before := w.record.kept[on]
	w.record.kept[on] = stay
	w.mu.Unlock()
	log := logging.Get("shortcopy").With("stream", stream)
	if gone := len(names) - stay; gone > 0 {
		log.Warn(went, "consumers", gone, "detail", wentWhy)
	}
	if stay > 0 && stay != before {
		log.Warn(stayed, "consumers", stay, "detail", stayedWhy)
	}
}

// consumersLed is the consumers member leads, by stream: the replicated ones, and those of a
// single copy that keep nothing, neither a name to come back to nor an acknowledgement. NO OTHER
// IS EVER REMOVED: a mailbox without its reader hands its letters to nobody until a node makes it
// one, and a replicated one whose raft group isn't up yet shows no replicas either.
func consumersLed(info *server.JSInfo, member string) (led, alone map[string][]string) {
	led, alone = map[string][]string{}, map[string][]string{}
	for _, account := range info.AccountDetails {
		if account == nil || account.Id != server.DEFAULT_GLOBAL_ACCOUNT {
			continue
		}
		for _, s := range account.Streams {
			for _, c := range s.Consumer {
				switch {
				case c == nil || c.Cluster == nil || c.Cluster.Leader != member:
				case len(c.Cluster.Replicas) > 0:
					led[s.Name] = append(led[s.Name], c.Name)
				case c.Config != nil && c.Config.Durable == "" && c.Config.AckPolicy == server.AckNone:
					alone[s.Name] = append(alone[s.Name], c.Name)
				}
			}
		}
	}
	return led, alone
}
