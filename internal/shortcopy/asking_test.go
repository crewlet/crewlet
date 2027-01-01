package shortcopy

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/stoppedwrites"
)

// box is member's copy of a mailbox: msgs letters from first to last, all that its log holds up to least, and nothing past most.
func box(member string, msgs, first, last, least, most uint64) streamCopy {
	return with(held(member, msgs, first, last), func(c *streamCopy) { c.dropsOnAcks, c.least, c.most = true, least, most })
}

// A COPY LACKS ONLY WHAT IT LACKED BEFORE THE QUESTION, AND A MAILBOX'S ONLY BESIDE ONE THAT HAD APPLIED AS MUCH OF THE LOG. Whatever a seat
// has read since is gone from the later reading and still in the answer, so whole copies gave up readers by the thousand. One look that
// shows a real lack is enough, at any rate of mail.
//
// Mutation: go by the later reading; leave out the log, or hold it against what this one had applied before its counts; count the letters
// that came since as lacking; or wait for a second look. In a bucket: take what the earlier reading can't tell for whole, or count what was
// purged since.
func TestAReaderGoesOnlyForWhatWasLackingBeforeTheQuestion(t *testing.T) {
	t.Parallel()
	bucket := func(member string, msgs, last uint64) streamCopy { return held(member, msgs, 1, last) }
	for name, c := range map[string]struct {
		before, own, other streamCopy
		lacks              uint64
		undecided          bool
	}{
		"six read since the answer":                 {box("a", 10, 1, 100, 0, 500), box("a", 4, 1, 100, 0, 0), box("b", 10, 1, 100, 500, 0), 0, true},
		"six read, and four came first":             {box("a", 10, 1, 100, 0, 500), box("a", 4, 1, 104, 0, 0), box("b", 14, 1, 104, 520, 0), 0, true},
		"one lacks, and none was read":              {box("a", 9, 1, 100, 0, 500), box("a", 9, 1, 100, 0, 0), box("b", 10, 1, 100, 500, 0), 1, false},
		"a block lacks, five came, four were read":  {box("a", 40, 1, 100, 0, 500), box("a", 41, 1, 105, 0, 0), box("b", 101, 1, 105, 509, 0), 56, false},
		"one lacks, and one was read in between":    {box("a", 9, 1, 100, 0, 500), box("a", 8, 1, 100, 0, 0), box("b", 9, 1, 100, 501, 0), 0, true},
		"the other has six still to drop":           {box("a", 10, 1, 100, 0, 500), box("a", 10, 1, 100, 0, 0), box("b", 16, 1, 100, 499, 0), 0, true},
		"the other says nothing of its log":         {box("a", 10, 1, 100, 0, 500), box("a", 10, 1, 100, 0, 0), box("b", 16, 1, 100, 0, 0), 0, true},
		"this one's log isn't open":                 {box("a", 10, 1, 100, 0, 0), box("a", 10, 1, 100, 0, 0), box("b", 16, 1, 100, 500, 0), 0, true},
		"nothing was read before the question":      {streamCopy{}, box("a", 4, 1, 100, 0, 0), box("b", 10, 1, 100, 500, 0), 0, true},
		"its group was made anew since":             {with(box("a", 4, 1, 100, 0, 9), func(c *streamCopy) { c.group = "S-0" }), box("a", 4, 1, 100, 0, 0), box("b", 10, 1, 100, 500, 0), 0, true},
		"a bucket lost one, and one was written":    {bucket("a", 99, 100), bucket("a", 100, 101), bucket("b", 100, 100), 1, false},
		"a bucket was purged of ten since":          {bucket("a", 100, 100), bucket("a", 91, 101), bucket("b", 100, 100), 0, true},
		"a bucket lost three, twenty were written":  {bucket("a", 97, 100), bucket("a", 97, 121), bucket("b", 100, 120), 2, false},
		"and one expired as well":                   {bucket("a", 97, 100), bucket("a", 96, 121), bucket("b", 100, 120), 2, false},
		"twenty written, and ten were purged since": {bucket("a", 97, 100), bucket("a", 88, 121), bucket("b", 98, 120), 0, true},
		"purged since, and the other is behind it":  {bucket("a", 101, 101), bucket("a", 90, 101), bucket("b", 100, 100), 0, true},
		"a bucket that nothing was read of, lacks":  {streamCopy{}, bucket("a", 90, 100), bucket("b", 100, 100), 10, false},
		"a bucket lost ten, the other is behind it": {bucket("a", 90, 101), bucket("a", 90, 101), bucket("b", 100, 100), 9, false},
	} {
		r, p := recordOf("a"), pair{"S", idOf("b")}
		r.before = copies(c.before, false)
		hand, again := r.look(copies(c.own, true), copies(c.other, false), noon)
		d, found := r.differs[p]
		if found != (c.lacks > 0) || d.missing != c.lacks {
			t.Errorf("%s: found short %t, by %d, want by %d", name, found, d.missing, c.lacks)
		}
		if got := r.giveUp(noon); len(got) > 0 != (c.lacks > 0) {
			t.Errorf("%s: it gives up the readers of %q", name, got)
		}
		if _, undecided := r.undecided[p]; undecided != c.undecided || undecided && (again || len(hand) > 0) {
			t.Errorf("%s: undecided %t, want %t; it hands over %+v, and asks again at once %t", name, undecided, c.undecided, hand, again)
		}
	}
}

// A LOOK THAT DECIDES NOTHING TAKES NOTHING BACK. A lack that is noted neither lapses while the counts tell nothing, nor stands sooner for
// it. The next look comes at the next tick, so a letter that slow answers hid is found within one of them once they are quick again. A closer
// look begins for it too, but no more than once a minute: whole copies in use look like this now and then.
//
// Mutation: let the time without a decision count as none; count it as found; wait a minute for the next look; or begin a closer one each time.
func TestALookThatDecidesNothingTakesNothingBack(t *testing.T) {
	t.Parallel()
	r, p := recordOf("a"), pair{"S", idOf("b")}
	at := func(after time.Duration, own, other streamCopy) {
		r.before = copies(box("a", 9, 1, 100, 0, 500), false)
		r.look(copies(own, false), copies(other, false), noon.Add(after))
	}
	short, whole := box("a", 9, 1, 100, 0, 0), box("b", 10, 1, 100, 500, 0)
	readSince, slow := box("a", 3, 1, 100, 0, 0), box("b", 6, 1, 100, 520, 0) // Four letters were read before it counted.
	at(0, short, whole)
	closer := 0
	for after := relookEvery; after < 3*lookEvery; after += relookEvery {
		at(after, readSince, slow)
		if d, found := r.differs[p]; !found || !d.since.Equal(noon) || d.stands() {
			t.Fatalf("after %s without a decision the lack is %+v (noted: %t), want it as it was found", after, d, found)
		}
		if !r.unsettled(noon.Add(after + relookEvery)) {
			t.Fatalf("after %s without a decision the next look waits for a minute", after)
		}
		if _, begun := r.parted[p]; begun {
			closer++
			delete(r.parted, p) // It is over: they were counted behind one entry, and alike.
		}
	}
	if closer != 3 {
		t.Errorf("%d closer looks began in three minutes, want one a minute", closer)
	}
	at(3*lookEvery, short, whole)
	if d := r.differs[p]; !d.since.Equal(noon) || !d.stands() {
		t.Errorf("found again it is %+v, want it to stand since it was found first", d)
	}

	r = recordOf("a")
	at(0, readSince, slow)
	if len(r.differs) > 0 || !r.unsettled(noon.Add(relookEvery)) {
		t.Fatalf("slow answers hide the letter: found %+v, looks again at the next tick %t", r.differs, r.unsettled(noon.Add(relookEvery)))
	}
	at(relookEvery, short, whole)
	if got := r.giveUp(noon.Add(relookEvery)); !slices.Equal(got, []string{"S"}) || len(r.undecided) > 0 {
		t.Errorf("once they are quick again it gives up the readers of %q, and is undecided about %d", got, len(r.undecided))
	}
}

// ONE REGULAR QUESTION AT A TIME IS ON ITS WAY TO A MEMBER, however many leads are won meanwhile: they come to one more, once it has
// answered. A MEMBER THAT NEVER ANSWERS HOLDS UP NOBODY ELSE, and itself only until its wait is over. One whose server started anew
// is asked at once, and everybody where somebody isn't known.
//
// Mutation: ask whoever is asked already; ask nobody while one doesn't answer; forget what came up meanwhile, or ask as often as it did;
// take an answer to another question for the one that is waited for; or go on waiting for a server that is gone.
func TestOneRegularQuestionAtATimeToAMember(t *testing.T) {
	t.Parallel()
	r, b, c := recordOf("a"), idOf("b"), idOf("c")
	r.groups["S"] = ids("a", "b", "c")
	ask := func(what string, after time.Duration, want ...string) uint64 {
		t.Helper()
		whom := r.mayBeAsked(noon.Add(after))
		if !slices.Equal(whom, want) {
			t.Fatalf("%s: it asks %q, want %q", what, whom, want)
		}
		if len(whom) == 0 {
			return 0
		}
		return r.asksNow(whom, nil, noon.Add(after))
	}
	ask("nobody is known yet", 0, everyServer)
	r.isThere(b, "B1", noon)
	ask("one isn't known, and all were just asked", time.Millisecond, "B1")
	r.isThere(c, "C1", noon)
	r.isThere(r.self, "A1", noon)
	first := ask("the other one says it is there", 2*time.Millisecond, "C1")
	for range 5 {
		ask("both are asked already", 3*time.Millisecond)
	}
	if r.isDone(c, first-1) {
		t.Error("an answer to another question ends the wait")
	}
	if !r.isDone(c, first) || r.isDone(c, first) {
		t.Error("what came up meanwhile isn't one more question")
	}
	second := ask("one never answers", 4*time.Millisecond, "C1")
	if r.isDone(c, second) {
		t.Error("nothing came up meanwhile, and it is asked again")
	}
	if !r.overdue(noon.Add(time.Millisecond+answersIn)) || r.overdue(noon.Add(time.Second)) {
		t.Error("the one that never answers isn't asked at the tick after its wait, or before")
	}
	ask("its wait is over", time.Millisecond+answersIn, "B1", "C1")
	r.isThere(b, "B2", noon.Add(answersIn))
	ask("its server started anew", 2*time.Millisecond+answersIn, "B2")
	r.isThere(b, "B2", noon.Add(3*lookEvery))
	ask("one wasn't heard of for minutes", 3*lookEvery, everyServer)
}

// AN ANSWER IS HELD AGAINST WHAT THIS MEMBER HELD BEFORE ITS OWN QUESTION, whatever was asked since, and against no other reading once
// that is forgotten. The server tells how far it had applied the mailbox's log before it counted, by its question's number too.
//
// Mutation: keep one reading for all questions; take the log's word for another question's, or another server's; or read this member's log
// before its counts.
func TestALateAnswerIsHeldAgainstItsOwnQuestion(t *testing.T) {
	t.Parallel()
	mine := box("a", 10, 1, 100, 400, 500)
	asks, asked := systemOf(t)
	w := &Watch{ns: ownCopy{&mine}, system: asks, stopped: writesAll, record: recordOf("a"), answers: "in"}
	w.record.groups["S"] = ids("a", "b")
	w.record.isThere(idOf("b"), "B1", time.Now())
	from := &server.ServerInfo{Name: "b", ID: "B1", Time: time.Now()}
	says := func(end string, v any) {
		t.Helper()
		body, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		w.said(&nats.Msg{Subject: w.answers + end, Data: body})
	}
	stands := func(number int, id string, applied uint64) {
		t.Helper()
		says(fmt.Sprintf(".%d%sS-1", number, standsSaid), map[string]any{"server": &server.ServerInfo{Name: "b", ID: id},
			"data": server.RaftzStatus{server.DEFAULT_GLOBAL_ACCOUNT: {"S-1": server.RaftzGroup{State: server.Follower.String(), Applied: applied}}}})
	}
	counts := func(number int, theirs streamCopy) (lacks uint64, undecided bool) {
		t.Helper()
		theirs.leader = idOf("b")
		info, err := ownCopy{&theirs}.Jsz(nil)
		if err != nil {
			t.Fatal(err)
		}
		info.ID = "B1"
		s := &info.AccountDetails[0].Streams[0]
		s.Cluster.Replicas = []*server.PeerInfo{{Name: "a", Peer: string(idOf("a"))}, {Name: "c", Peer: string(idOf("c"))}}
		says(fmt.Sprintf(".%d%s", number, countsSaid), server.ServerAPIJszResponse{Server: from, Data: info})
		p := pair{"S", idOf("b")}
		_, undecided = w.record.undecided[p]
		lacks = w.record.differs[p].missing
		delete(w.record.differs, p)
		delete(w.record.undecided, p)
		return lacks, undecided
	}
	says(".1"+writesSaid, server.ServerAPIHealthzResponse{Server: from, Data: &server.HealthStatus{StatusCode: 200, Status: "ok"}})

	w.ask("B1")
	if got, want := asked(), []string{"$SYS.REQ.SERVER.B1.RAFTZ S-1", "$SYS.REQ.SERVER.B1.HEALTHZ ", "$SYS.REQ.SERVER.B1.JSZ "}; !slices.Equal(got, want) {
		t.Fatalf("it asks %q, want %q", got, want)
	}
	if got := w.record.question(1).own["S"]; got.most != 500 {
		t.Fatalf("its own copy goes as far as %d in the log, want 500, which was confirmed after it was counted", got.most)
	}
	mine = box("a", 4, 1, 100, 500, 506) // Six were read since.
	w.ask("B1")
	if lacks, undecided := counts(1, box("b", 10, 1, 100, 0, 0)); lacks != 0 || !undecided {
		t.Errorf("an answer that says nothing of the log: it lacks %d, undecided %t", lacks, undecided)
	}
	stands(1, "B0", 900)
	stands(2, "B1", 505)
	if lacks, undecided := counts(1, box("b", 16, 1, 100, 0, 0)); lacks != 0 || !undecided {
		t.Errorf("the log's word for another question, and from another server: it lacks %d, undecided %t", lacks, undecided)
	}
	stands(1, "B1", 500)
	if lacks, undecided := counts(1, box("b", 10, 1, 100, 0, 0)); lacks != 0 || !undecided {
		t.Errorf("a late answer to the first question: it lacks %d, undecided %t, want nothing decided", lacks, undecided)
	}
	if lacks, _ := counts(1, box("b", 12, 1, 100, 0, 0)); lacks != 2 {
		t.Errorf("a late answer that shows a loss from before the first question: it lacks %d, want 2", lacks)
	}
	if lacks, undecided := counts(2, box("b", 10, 1, 100, 0, 0)); lacks != 0 || !undecided {
		t.Errorf("the other had applied less than was in this copy: it lacks %d, undecided %t", lacks, undecided)
	}
	for range questionsKept {
		w.ask("B1")
	}
	if lacks, undecided := counts(1, box("b", 12, 1, 100, 0, 0)); lacks != 0 || !undecided {
		t.Errorf("an answer to a question that is forgotten: it lacks %d, undecided %t", lacks, undecided)
	}
}

// A LATE ANSWER THAT LEAVES SOMETHING OPEN PUTS NO QUESTION BESIDE THE ONE ON ITS WAY: it is one more after that one's answer. Each of two
// would lead to the next, for as long as they leave something open.
//
// Mutation: ask again at once for what an answer leaves open; or forget it where a question is on its way.
func TestALateAnswerPutsNoSecondQuestion(t *testing.T) {
	t.Parallel()
	mine, b := held("a", 98, 1, 98), idOf("b")
	mine.leader = idOf("a")
	asks, asked := systemOf(t)
	w := &Watch{ns: ownCopy{&mine}, system: asks, stopped: writesAll, record: recordOf("a"), answers: "in", closer: make(chan struct{}, 1)}
	w.record.groups["S"], w.record.asks["S"] = ids("a", "b"), electionAsks
	w.record.isThere(b, "B1", time.Now())
	from := &server.ServerInfo{Name: "b", ID: "B1", Time: time.Now()}
	says := func(end string, v any) {
		t.Helper()
		body, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		w.said(&nats.Msg{Subject: w.answers + end, Data: body})
	}
	counts := func(number int, last uint64) {
		t.Helper()
		theirs := held("b", last, 1, last)
		theirs.leader = idOf("a")
		info, err := ownCopy{&theirs}.Jsz(nil)
		if err != nil {
			t.Fatal(err)
		}
		info.ID = "B1"
		says(fmt.Sprintf(".%d%s", number, countsSaid), server.ServerAPIJszResponse{Server: from, Data: info})
	}
	says(".1"+writesSaid, server.ServerAPIHealthzResponse{Server: from, Data: &server.HealthStatus{StatusCode: 200, Status: "ok"}})
	once := []string{"$SYS.REQ.SERVER.B1.HEALTHZ ", "$SYS.REQ.SERVER.B1.JSZ "}

	w.ask("B1")
	w.ask("B1") // The first one's answer wasn't waited for any longer.
	asked()
	counts(1, 100)
	if left := w.record.asks["S"]; left != electionAsks-1 {
		t.Fatalf("the late answer left %d askings, want %d: it was to leave something open", left, electionAsks-1)
	}
	if got := asked(); len(got) > 0 {
		t.Errorf("beside the question on its way it asks %q", got)
	}
	counts(2, 98)
	if got := asked(); !slices.Equal(got, once) {
		t.Errorf("after that one's answer it asks %q, want %q", got, once)
	}
	counts(3, 98)
	if got := asked(); len(got) > 0 {
		t.Errorf("with nothing open any more it asks %q", got)
	}
}

// A CLOSER LOOK GIVES THE READERS UP TOO, since it finds a single letter where the regular one can't tell. Whole copies that it finds to
// differ by what was read meanwhile give up none.
//
// Mutation: leave it to the regular look; or go by the later reading here.
func TestACloserLookGivesTheReadersUp(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		before, own, other streamCopy
		want               []string
	}{
		"one lacks":                 {box("a", 9, 1, 100, 0, 500), box("a", 9, 1, 100, 0, 500), box("b", 10, 1, 100, 500, 500), []string{"S"}},
		"one lacks, and two came":   {box("a", 9, 1, 100, 0, 500), box("a", 11, 1, 102, 0, 502), box("b", 12, 1, 102, 501, 502), []string{"S"}},
		"two read since":            {box("a", 10, 1, 100, 0, 500), box("a", 8, 1, 100, 0, 502), box("b", 10, 1, 100, 500, 500), nil},
		"the other has one to drop": {box("a", 9, 1, 100, 0, 500), box("a", 9, 1, 100, 0, 500), box("b", 10, 1, 100, 499, 499), nil},
	} {
		w := &Watch{record: recordOf("a"), closer: make(chan struct{}, 1)}
		r, b := w.record, idOf("b")
		r.groups["S"], r.own = ids("a", "b", "c"), copies(c.own, false)
		r.hears(b, "B1", copies(c.other, false), noon)
		r.closerAsked[b] = question{at: noon, own: copies(c.before, false)}
		got, _ := w.answeredCloser(b, copies(c.own, false), copies(c.other, false), noon)
		if !slices.Equal(got, c.want) || len(r.differs) != len(c.want) {
			t.Errorf("%s: it gives up the readers of %q, and found %+v; want %q", name, got, r.differs, c.want)
		}
	}
}

// leadsPlaced is the server of member a, which leads a stream that another could lead as well and holds a copy of it.
type leadsPlaced struct {
	*leadsOf
	copy ownCopy
}

func (l leadsPlaced) Jsz(opts *server.JSzOptions) (*server.JSInfo, error) { return l.copy.Jsz(opts) }

func (l leadsPlaced) Raftz(opts *server.RaftzOptions) *server.RaftzStatus { return l.copy.Raftz(opts) }

// THE LEAD THAT A CLOSER ANSWER GIVES UP GOES, with nobody looking again: the server is told. A mailbox's waits for a regular look.
//
// Mutation: tell nobody, or again in the next round; or hand over a mailbox's too.
func TestACloserAnswerMovesTheLead(t *testing.T) {
	t.Parallel()
	for name, told := range map[string][]string{"a bucket": {"S"}, "a mailbox": nil} {
		mine, theirs := held("a", 99, 1, 100), held("b", 100, 1, 100)
		mine.leader, mine.dropsOnAcks, theirs.dropsOnAcks = idOf("a"), told == nil, told == nil
		mine.least, mine.most, theirs.least, theirs.most = 500, 500, 500, 500
		leads := &leadsOf{stream: true, yields: true}
		w := &Watch{ns: leadsPlaced{leads, ownCopy{&mine}}, leads: leads, closer: make(chan struct{}, 1), record: recordOf("a"),
			stopped: func() ([]stoppedwrites.Stop, error) {
				return []stoppedwrites.Stop{{Scope: stoppedwrites.Metadata}}, stoppedwrites.ErrUnread
			}}
		r, p, noted := w.record, pair{"S", idOf("b")}, time.Now()
		r.groups["S"], r.differs[p] = ids("a", "b", "c"), difference{since: noted.Add(-lookEvery), last: noted}
		r.hears(p.member, "B1", copies(theirs, false), time.Now())
		log := raftLog{Committed: 500, Applied: 500, State: server.Leader.String()}
		logs := map[string]raftLog{"S-1": log}
		r.closerAsked[p.member] = question{at: time.Now(), own: copies(mine, true), groups: []string{"S-1"}, from: logs, to: logs, theirs: copies(theirs, false)}
		w.judgesCloser(p.member, false)
		w.gives()
		if w.gives(); !slices.Equal(leads.told, told) || r.differs[p].last.Equal(noted) {
			t.Errorf("%s: the server is told to give up %q, want %q; found %+v", name, leads.told, told, r.differs[p])
		}
	}
}

// A CLOSER LOOK FINDS WHAT ANY OTHER STREAM LACKS TOO, by its log, and its lead goes at once with its consumers. What is dropped in between
// hides nothing where the two were counted behind one entry, and calls no whole copy short, as the counts alone would.
//
// Mutation: leave it to the regular look; go by the counts; take a member for level that hasn't dropped yet what this one has; or keep the
// lead.
func TestACloserLookFindsWhatAnyStreamLacks(t *testing.T) {
	t.Parallel()
	bucket := func(member string, msgs, last, index uint64) streamCopy {
		return with(held(member, msgs, 1, last), func(c *streamCopy) {
			c.least, c.most, c.place, c.leads = index, index, place{1, index}, member == "a"
		})
	}
	anew := func(c streamCopy) streamCopy { return with(c, func(c *streamCopy) { c.group = "S-2" }) }
	for name, c := range map[string]struct {
		before, own, other streamCopy
		lacks              bool
	}{
		"one lacks":                                 {bucket("a", 99, 100, 500), bucket("a", 99, 100, 500), bucket("b", 100, 100, 500), true},
		"one lacks, two came and four went":         {bucket("a", 99, 100, 500), bucket("a", 97, 102, 506), bucket("b", 98, 102, 506), true},
		"one lacks, and one went behind the answer": {bucket("a", 99, 100, 500), bucket("a", 98, 100, 501), bucket("b", 100, 100, 500), true},
		"whole": {bucket("a", 100, 100, 500), bucket("a", 100, 100, 500), bucket("b", 100, 100, 500), false},
		"whole, one came, and two went after that":   {bucket("a", 100, 100, 500), bucket("a", 99, 101, 503), bucket("b", 101, 101, 501), false},
		"whole, and one went before the other's did": {bucket("a", 99, 100, 501), bucket("a", 99, 100, 501), bucket("b", 100, 100, 500), false},
		"filled since the question, and one came":    {bucket("a", 99, 100, 500), bucket("a", 101, 101, 501), bucket("b", 101, 101, 501), false},
		"in another group since the question":        {bucket("a", 99, 100, 500), anew(bucket("a", 100, 100, 500)), anew(bucket("b", 100, 100, 500)), false},
	} {
		w := &Watch{record: recordOf("a"), closer: make(chan struct{}, 1)}
		r, b := w.record, idOf("b")
		r.groups["S"], r.own = ids("a", "b", "c"), copies(c.own, true)
		r.hears(b, "B1", copies(c.other, false), noon)
		r.closerAsked[b] = question{at: noon, own: copies(c.before, true)}
		short, hand := w.answeredCloser(b, copies(c.own, true), copies(c.other, false), noon)
		if lead := len(hand) == 1 && hand[0].pair == (pair{"S", b}); (len(short) == 1) != c.lacks || lead != c.lacks || len(r.differs) != len(short) {
			t.Errorf("%s: it gives up the consumers of %q and the leads %+v, want them to go: %t", name, short, hand, c.lacks)
		}
	}
}

// A QUESTION THAT SOMEBODY STILL OWES AN ANSWER TO IS KEPT, however often one that answers at once is asked meanwhile, as an election
// does. One that nobody ever answers goes in its turn.
//
// Mutation: forget the oldest one first, answered or not; forget none; or take a question to everybody for answered by those known.
func TestAQuestionThatIsOwedAnAnswerIsKept(t *testing.T) {
	t.Parallel()
	r, own := recordOf("a"), copies(held("a", 266, 1, 266), false)
	r.isThere(idOf("b"), "B1", noon)
	r.isThere(idOf("c"), "C1", noon)
	kept := func(number uint64) bool { return r.question(number).own != nil }
	everybody := r.asksNow([]string{everyServer}, own, noon)
	r.isDone(idOf("b"), everybody)
	r.isDone(idOf("c"), everybody)
	both := r.asksNow([]string{"B1", "C1"}, own, noon)
	r.isDone(idOf("b"), both)
	for range electionAsks {
		r.isDone(idOf("b"), r.asksNow([]string{"B1"}, own, noon))
	}
	if !kept(everybody) || !kept(both) || len(r.questions) != questionsKept {
		t.Errorf("after an election's questions to one member: it keeps the one to everybody %t, the one that the other owes %t, and %d in all; want both of %d",
			kept(everybody), kept(both), len(r.questions), questionsKept)
	}
	for range questionsKept {
		r.asksNow([]string{"C1"}, own, noon)
	}
	if kept(everybody) || kept(both) || len(r.questions) != questionsKept {
		t.Errorf("after as many that nobody answers it keeps the old ones: %t and %t, and %d in all", kept(everybody), kept(both), len(r.questions))
	}
}

// LOOKS THAT CAN'T TELL KEEP NO DIFFERENCE OF A LOG ALIVE: two looks a minute apart, with nothing but such in between, are two first
// ones, and nobody is told. A mailbox's is another matter ([record.leavesNoted]).
//
// Mutation: keep it at each look that is open.
func TestOpenLooksKeepNoDifferenceAlive(t *testing.T) {
	t.Parallel()
	r, p := recordOf("a"), pair{"S", idOf("b")}
	look := func(after time.Duration, mine streamCopy) {
		theirs := held("b", 100, 1, 100)
		r.before = copies(mine, false)
		r.hears(p.member, "B1", copies(theirs, false), noon.Add(after))
		r.look(copies(mine, false), copies(theirs, false), noon.Add(after))
	}
	short, behind := held("a", 98, 1, 100), held("a", 98, 1, 98)
	if v := judge(behind, held("b", 100, 1, 100)); !v.open {
		t.Fatalf("a copy that is behind by all that it holds fewer is judged %+v, want open", v)
	}
	look(0, short)
	if r.differs[p].missing != 2 {
		t.Fatalf("the first look finds %+v, want 2 missing", r.differs[p])
	}
	for after := relookEvery; after < lookEvery; after += relookEvery {
		look(after, behind)
	}
	look(lookEvery, short)
	if d := r.differs[p]; !d.since.Equal(noon.Add(lookEvery)) {
		t.Errorf("the look a minute later goes on with the difference noted at %s, want its own of %s", d.since, noon.Add(lookEvery))
	}
}

// THE COUNTS ASKED FOR ONCE MORE ARE AN ANSWER TO THE SAME QUESTION, so its number stays with them, and with what comes before them.
//
// Mutation: ask for them under another number, or under none.
func TestCountsAskedForOnceMoreKeepTheirQuestion(t *testing.T) {
	t.Parallel()
	mine, theirs := held("a", 266, 1, 266), held("b", 266, 1, 266)
	asks, _ := systemOf(t)
	sub, err := asks.SubscribeSync("$SYS.REQ.SERVER.B1.>")
	if err != nil {
		t.Fatal(err)
	}
	w := &Watch{ns: ownCopy{&mine}, system: asks, stopped: writesAll, record: recordOf("a"), answers: "in"}
	says := func(end string, v any) {
		t.Helper()
		body, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		w.said(&nats.Msg{Subject: w.answers + end, Data: body})
	}
	counted, err := ownCopy{&theirs}.Jsz(nil)
	if err != nil {
		t.Fatal(err)
	}
	from := &server.ServerInfo{Name: "b", ID: "B1", Time: time.Now()}
	stopped := &server.HealthStatus{StatusCode: 503, Errors: []server.HealthzError{{Type: server.HealthzErrorJetStream, Error: "JetStream meta layer write error: no space left on device"}}}
	says(".7"+writesSaid, server.ServerAPIHealthzResponse{Server: from, Data: stopped})
	says(".7"+countsSaid, server.ServerAPIJszResponse{Server: from, Data: counted})
	if err := asks.Flush(); err != nil {
		t.Fatal(err)
	}
	var replies []string
	for n, _, _ := sub.Pending(); n > 0; n-- {
		m, err := sub.NextMsg(time.Second)
		if err != nil {
			t.Fatal(err)
		}
		replies = append(replies, m.Reply)
	}
	if want := []string{"in.7" + logSaid + "S-1", "in.7" + judgedSaid}; !slices.Equal(replies, want) {
		t.Errorf("it is to answer to %q, want %q", replies, want)
	}
}

// EACH ANSWER IS HELD AGAINST THE READING BEFORE ITS OWN QUESTION, also where another member's came last. By the older one a copy that
// is still behind counts as whole for a stop, and by the later one what this member's own lacked at the question goes unseen.
//
// Mutation: hold every member's answer against the reading of the one that came last, for a stop or for a refill.
func TestTwoMembersAnswersKeepTheirOwnReadings(t *testing.T) {
	t.Parallel()
	b, c := idOf("b"), idOf("c")
	answers := func(r *record, member string, before, theirs streamCopy) {
		r.before = copies(before, false)
		r.hears(idOf(member), member+"1", copies(theirs, false), noon)
	}
	stop := recordOf("a")
	answers(stop, "b", held("a", 150, 1, 150), held("b", 120, 1, 120))
	answers(stop, "c", held("a", 100, 1, 100), held("c", 100, 1, 100))
	asking := comparison{found: map[pair]difference{}, whole: map[pair]bool{}}
	stop.lookAtOthers(&asking, copies(held("a", 160, 1, 160), false), noon, noon)
	if asking.whole[pair{"S", b}] || !asking.whole[pair{"S", c}] {
		t.Errorf("b's copy, thirty behind what was here when b was asked, counts as whole: %t; c's, which had it all: %t",
			asking.whole[pair{"S", b}], asking.whole[pair{"S", c}])
	}
	refill, theirs := recordOf("a"), held("b", 95, 1, 100)
	answers(refill, "b", held("a", 90, 1, 100), theirs)
	answers(refill, "c", held("a", 118, 1, 130), held("c", 123, 1, 130))
	if v := refill.against("S", held("a", 122, 1, 135), theirs); v.missing != 5 {
		t.Errorf("this member's copy lacked five of what b holds when b was asked, and is found to lack %d", v.missing)
	}
}
