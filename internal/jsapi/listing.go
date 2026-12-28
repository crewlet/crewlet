package jsapi

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// THE PAGED LISTINGS, EACH PAGE ITS OWN READ.
//
// Subjects, streams and consumers come in pages that only a leader
// answers: a member still believing in a leader its group lost drops each
// without a word. So each PAGE is asked as a metadata read is
// ([jsprovision.ReadBoundedWith]), never the whole listing as one read: asked
// whole, a listing slower than the term restarts from its first page with every
// earlier run still going, each costing the leader the whole listing again,
// while a dropped page costs one page. The client's listers held the whole
// listing to one deadline, which a 13-second million-subject listing never
// meets. Terms: [Leader.Subjects], [leadersWait]; overlap: [sorted].

// ErrLeaderless is a page a member answered from its own copy while its group
// had no leader — a stream's info is the leader's EXCEPT then
// (server/jetstream_api.go, jsStreamInfoRequest), and a member that had not
// applied the last writes names less than the quorum holds. Never taken: the
// read asks again as after a member's refusal ([Leader.answerTo]), and ends so only
// where its bound ends first ([LeaderlessInfo]).
var ErrLeaderless = errors.New("jsapi: a member answered from its own copy while " +
	"its group had no leader, which can name less than the quorum holds")

// LeaderlessInfo is [ErrLeaderless] with the code a member refuses any other
// leader read with then (503, err_code 10008), which that info lacks: so
// [jsprovision.Leaderless] knows it, and a caller asking through
// [jsprovision.ThroughElection] asks again.
//
// NOT THE SENTINEL'S OWN: the client's APIError matches every error carrying its
// code, so a member's refusal would read as an answer from its own copy.
func LeaderlessInfo() error {
	return ClientError(fmt.Errorf("%w: %w", ErrLeaderless, server.NewJSClusterNotAvailError()))
}

// ErrNoStream is the metadata leader answering that the stream a listing named
// does not exist — an answer, not a failure: a stream deleted between being
// listed and having its consumers listed holds none.
var ErrNoStream = errors.New("jsapi: no such stream")

// leadersWait is how long the metadata leader waits for the consumers' own leaders
// to answer a CONSUMER.LIST page before it answers with what it has and names the
// rest missing: the vendored server's jsClusteredConsumerListRequest, a
// `const timeout = 4 * time.Second`. A page is presumed lost only once that wait
// and a read term have passed, since the leader is still gathering it until then.
// That is five seconds, the client's whole bound, so a page whose caller set no
// deadline is asked once, as the client asked it. A stream names page is a sort,
// the read term's.
const leadersWait = 4 * time.Second

// requester is the one call a leader read or a listing's page makes of a
// connection: one request, answered by the first reply to it or ended with
// ctx. A *nats.Conn is one.
type requester interface {
	RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
}

// requesterOf is what the reads and pages asked through js are put on: js
// ITSELF where it answers requests ([Meta]'s seam), and otherwise js's
// connection.
func requesterOf(js jetstream.JetStream) requester {
	if own, ok := js.(requester); ok {
		return own
	}
	return js.Conn()
}

// ask puts one request on subject at timing's term — its reply's arrival with it
// ([Leader.timed]) — asked again with every earlier request still outstanding,
// held where its caller set no deadline to bound (the client's own
// DefaultTimeout, and the arrival a carrying reader adds to it), and never past
// timing's ceiling ([jsprovision.ReadBoundedWith]), and answers what read makes of the
// first reply.
func ask[T any](ctx context.Context, conn requester, subject string, req []byte,
	timing jsprovision.Timing, bound time.Duration, read func(*nats.Msg) (T, error)) (T, error) {

	a, err := askWith(ctx, conn, subject, req, timing, bound, read)
	return a.v, err
}

// whole reads a reply as it is.
func whole(reply *nats.Msg) (*nats.Msg, error) { return reply, nil }

// answer is what a request's first reply reads as, and how long that request took
// to be answered: its own round trip, never the time the requests before it were
// asked for — a page whose first request a member dropped and whose second was
// answered at once is a page the leader answers at once. heard is whether it was
// answered by a leader, if only to refuse.
type answer[T any] struct {
	v     T
	took  time.Duration
	heard bool
}

// askTimed is a request asked as [ask] asks one whose answer arrives at once,
// with term as its term in place of the read term.
func askTimed[T any](ctx context.Context, conn requester, subject string, req []byte,
	term, bound time.Duration, read func(*nats.Msg) (T, error)) (answer[T], error) {

	timing := jsprovision.Clustered(false).Timing()
	timing.ReadTerm = term
	return askWith(ctx, conn, subject, req, timing, bound, read)
}

// askWith asks one request on subject at timing's term and ceiling, held
// where its caller set no deadline to bound ([jsprovision.ReadBoundedWith]),
// answering what read makes of the first reply. READ WHERE IT IS ASKED: a reply
// that read finds to be an election ([jsprovision.Leaderless]) is waited out as a
// member's refusal is.
func askWith[T any](ctx context.Context, conn requester, subject string, req []byte,
	timing jsprovision.Timing, bound time.Duration, read func(*nats.Msg) (T, error)) (answer[T], error) {

	if nc, ok := conn.(*nats.Conn); ok {
		timing = timing.On(Renewing(nc))
	}
	return jsprovision.ReadBoundedWith(ctx, timing, bound, func(ctx context.Context) (answer[T], error) {
		start := time.Now()
		return heard(ctx, conn, subject, req, func(reply *nats.Msg) (answer[T], error) {
			a := answer[T]{took: time.Since(start)}
			if err := leaderless(reply); err != nil {
				return a, err
			}
			a.heard = true
			var err error
			a.v, err = read(reply)
			return a, err
		})
	}, nil)
}

// noLeaderCode is how an API answer spells [server.JSClusterNotAvailErr].
var noLeaderCode = fmt.Appendf(nil, `"err_code":%d`, server.JSClusterNotAvailErr)

// leaderless is reply's answer that the group it asked, or the metadata group,
// has no leader (503, err_code 10008), as the error [jsprovision.Leaderless]
// reads, so the hedge waits the election out inside its caller's deadline
// rather than hand the caller an answer about nobody; nil for any other reply,
// which its caller decodes. Decoded here only when the reply spells the code.
func leaderless(reply *nats.Msg) error {
	if reply == nil || !bytes.Contains(reply.Data, noLeaderCode) {
		return nil
	}
	// A reply that does not decode is its caller's to refuse, as any other.
	var resp server.ApiResponse
	if json.Unmarshal(reply.Data, &resp) == nil && resp.Error != nil &&
		server.IsNatsErr(resp.Error, server.JSClusterNotAvailErr) {
		return ClientError(resp.Error)
	}
	return nil
}

// page asks the metadata leader for one page of a listing, given term, and decodes
// its answer into resp.
func page(ctx context.Context, conn requester, subject string, req any, term, bound time.Duration, resp any) error {
	body, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("jsapi: encode the page request: %w", err)
	}
	a, err := askTimed(ctx, conn, subject, body, term, bound, whole)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(a.v.Data, resp); err != nil {
		return fmt.Errorf("jsapi: decode the page: %w", err)
	}
	return nil
}

// sorted walks a listing its leader cuts into pages out of a list sorted anew
// per request, calling visit with each page's entries no earlier page held,
// until the list's end or an error from visit. fetch asks for the page at
// offset, answering its entries by key and the list's size when it was cut.
//
// An entry REMOVED before a boundary moves the next one back into a page
// already read, which offset paging alone never reads. So each later page is
// asked from ONE ENTRY BEFORE where the last ended and must begin at or before
// that entry; one that begins after was cut after a removal and is asked again
// from further back, the step doubling. A repeat is not visited again.
func sorted[T any](fetch func(offset int) (entries map[string]T, total int, err error),
	visit func(fresh map[string]T) error) error {

	var (
		// last is the greatest key a page so far held, and read whether a
		// page has been taken.
		last string
		read bool
		// back is how much further back the next page is asked from,
		// should this one have been cut after a removal.
		back = 1
	)
	for offset := 0; ; {
		entries, total, err := fetch(offset)
		if err != nil {
			return err
		}
		least, greatest := bounds(entries)
		if read && offset > 0 && (len(entries) == 0 || least > last) {
			// CUT AFTER A REMOVAL: an entry between the one the last
			// page ended on and this page's first may be in neither.
			offset = max(offset-back, 0)
			back *= 2
			continue
		}
		fresh := entries
		if read {
			fresh = make(map[string]T, len(entries))
			for key, v := range entries {
				if key > last {
					fresh[key] = v
				}
			}
		}
		if len(fresh) > 0 {
			if err := visit(fresh); err != nil {
				return err
			}
		}
		switch {
		case len(entries) == 0 || offset+len(entries) >= total:
			return nil
		case len(entries) == 1:
			// A page of one entry short of the list's end is no page a
			// leader cuts — each holds hundreds at least — and the next
			// could never overlap it.
			return fmt.Errorf("jsapi: a listing's leader answered a page of one entry "+
				"from %d of %d, short of the list's end", offset, total)
		}
		if !read || greatest > last {
			last, read = greatest, true
		}
		// One entry back: the overlap that shows a removal.
		offset += len(entries) - 1
		back = 1
	}
}

// bounds is the least and the greatest of entries' keys, both empty for none.
func bounds[T any](entries map[string]T) (least, greatest string) {
	first := true
	for key := range entries {
		if first || key < least {
			least = key
		}
		if first || key > greatest {
			greatest = key
		}
		first = false
	}
	return least, greatest
}

// outlasted records that one of l's subjects pages went unanswered for took, and
// ended with err: a page takes at least that long, so the term the next page is
// given beside the read term rises to it — and never falls for it, since a page
// that went unanswered for less than the last one took says nothing that one did
// not. Only an answered page lowers it ([Leader.Subjects]).
//
// A PAGE THAT ENDED AS NO LEADER'S SAYS NOTHING of how long one takes: nobody was
// there ("no responders"), or it met an election.
func (l *Leader) outlasted(took time.Duration, err error) {
	if errors.Is(err, nats.ErrNoResponders) || jsprovision.Leaderless(err) {
		return
	}
	for {
		was := l.paged.Load()
		if int64(took) <= was || l.paged.CompareAndSwap(was, int64(took)) {
			return
		}
	}
}

// Subjects calls visit with the subjects under filter that the stream's
// LEADER holds a message on, each with its count, a page at a time, until the
// last page or an error from visit. Every subject held throughout is visited
// once ([sorted]). A page met by an election is asked again within its own bound
// ([Leader.answerTo]), and the pages before it are kept.
//
// A page's term is what its answer takes: the leader sorts EVERY subject under
// the filter to cut each (BenchmarkASubjectListing: 0.13 s a page at 100,000
// subjects, 1.26 at a million, 4.22 at three million). A page gets the read
// term beside the round trip of the last page answered (the read term alone for
// a reader's first ever); one nobody answered counts as at least as long as it
// was asked for ([Leader.outlasted]).
func (l *Leader) Subjects(ctx context.Context, filter string, visit func(map[string]uint64) error) error {
	_, err := l.SubjectsSince(ctx, filter, visit)
	return err
}

// SubjectsSince is [Leader.Subjects], answering besides the stream's last
// sequence as the leader stated it on the listing's FIRST page, the earliest
// the listing read: a message stored while later pages were read may be counted
// on one of them but is never left out of a later listing's sequence, so two
// listings' sequences differ for every message stored between their first
// pages. From a later page, a message stored on an earlier page's subject plus
// one let go from it would leave count and sequence as the next listing finds
// them. Within a page the leader states the sequence before it counts the
// subjects (jsStreamInfoRequest), which errs the same way.
func (l *Leader) SubjectsSince(ctx context.Context, filter string,
	visit func(map[string]uint64) error) (uint64, error) {

	index, err := l.Index(ctx, filter, visit)
	return index.Last, err
}

// Index is what a stream's leader said of itself on the first page of a listing of its
// subjects ([Leader.Index]).
type Index struct {
	// Last is the stream's last sequence ([Leader.SubjectsSince]).
	Last uint64
	// Settled is a leader that lately heard from EVERY other member ([heardFrom]). A member that
	// answers it leads no more, so whoever answers as the stream's leader now is this one.
	// While one is away nobody can say so: a leader that was replaced while its disk hung
	// goes on answering as one, for as long as that lasts.
	//
	// It can't see a member taken OUT of the group while it hangs, which no answer names any
	// more. The engine refuses to remove one that holds a live presence, unless it is forced.
	Settled bool
}

// Index is [Leader.SubjectsSince] with what the leader said of itself.
func (l *Leader) Index(ctx context.Context, filter string, visit func(map[string]uint64) error) (Index, error) {
	var (
		index Index
		first = true
	)
	term := jsprovision.ReadTerm + time.Duration(l.paged.Load())
	err := sorted(func(offset int) (map[string]uint64, int, error) {
		info, took, heard, err := l.subjectsPage(ctx, filter, offset, term)
		if !heard {
			// A PAGE NOBODY ANSWERED IS A MEASUREMENT TOO: whatever kept
			// it — a sort longer than its bound, or a member that dropped
			// it — it was not answered in took, so the next listing's
			// first page is given at least that ([Leader.outlasted]).
			// Kept only from the answered pages, a page that outgrew its
			// bound left every listing after it starting from the read
			// term alone, asking the page that cannot be answered in
			// time at none, two and four seconds — three sorts of every
			// subject in flight on the leader where one was enough —
			// for as long as the stream stayed that size.
			l.outlasted(took, err)
		}
		if err != nil {
			return nil, 0, err
		}
		// The next page is the same work, asked of the same leader a
		// moment later — and so is the next listing's first.
		term = jsprovision.ReadTerm + took
		l.paged.Store(int64(took))
		if first {
			index, first = Index{Last: info.State.LastSeq, Settled: settled(info.Cluster)}, false
		}
		return info.State.Subjects, info.Total, nil
	}, visit)
	if err != nil {
		return Index{}, err
	}
	return index, nil
}

// subjectsPage asks the stream's leader for the page at offset of the subjects
// under filter, given term, answering besides it how long the page took and
// whether anybody answered it ([Leader.answerTo]).
func (l *Leader) subjectsPage(ctx context.Context, filter string, offset int, term time.Duration) (
	info *server.JSApiStreamInfoResponse, took time.Duration, heard bool, err error) {

	info, took, heard, err = l.answerTo(ctx, server.JSApiStreamInfoRequest{
		ApiPagedRequest: server.ApiPagedRequest{Offset: offset}, SubjectsFilter: filter}, term, led)
	if err != nil {
		return nil, took, heard, fmt.Errorf("jsapi: list %s's subjects under %q from its leader: %w",
			l.stream, filter, err)
	}
	return info, took, heard, nil
}

// answerTo is the leader's answer to req, the stream's info, given term: with whether
// anybody answered, and how long it took: the round trip of the request that was
// answered, or where none was how long it was asked for.
//
// AN INFO THAT NAMES NO LEADER ([refused]) IS ASKED AGAIN within the read's one
// bound, as a refused read of a leader is: as a server leaves or comes back, a group
// can be without one for under a tenth of a second, and a read that ended there
// failed for want of one more request.
func (l *Leader) answerTo(ctx context.Context, req server.JSApiStreamInfoRequest, term time.Duration,
	read func(*nats.Msg) (*server.JSApiStreamInfoResponse, error)) (
	info *server.JSApiStreamInfoResponse, took time.Duration, heard bool, err error) {

	body, err := json.Marshal(req)
	if err != nil {
		return nil, 0, false, fmt.Errorf("encode the request: %w", err)
	}
	start := time.Now()
	a, err := askTimed(ctx, l.conn, l.info, body, term, l.timeout, read)
	if !a.heard {
		return nil, time.Since(start), false, err
	}
	return a.v, a.took, true, err
}

// stated reads a reply to a request for the stream's info, an error where it states
// no leader's reading of it ([refused]).
func stated(reply *nats.Msg) (*server.JSApiStreamInfoResponse, error) {
	resp := new(server.JSApiStreamInfoResponse)
	if err := json.Unmarshal(reply.Data, resp); err != nil {
		return nil, fmt.Errorf("decode the answer: %w", err)
	}
	return resp, refused(resp)
}

// led is [stated] by a leader that still led as it answered. One cut off from its group
// does not notice for up to twenty seconds (nats-server raft.go, lostQuorumInterval and
// lostQuorumCheck), and answers from its own copy meanwhile, while the others elect
// another and store on: that is a group without a leader, as far as it can say.
func led(reply *nats.Msg) (*server.JSApiStreamInfoResponse, error) {
	resp, err := stated(reply)
	if err == nil && !leads(resp.Cluster) {
		err = LeaderlessInfo()
	}
	return resp, err
}

// leads reports whether the leader that gave cluster had heard from a majority of its
// group ([heardFrom]).
func leads(cluster *server.ClusterInfo) bool {
	if cluster == nil {
		return true
	}
	hears := 1 // itself
	for _, peer := range cluster.Replicas {
		if heardFrom(peer) {
			hears++
		}
	}
	return hears > (len(cluster.Replicas)+1)/2
}

// settled reports whether the leader that gave cluster had heard from every other member
// of its group ([Index.Settled]).
func settled(cluster *server.ClusterInfo) bool {
	return cluster == nil || !slices.ContainsFunc(cluster.Replicas,
		func(peer *server.PeerInfo) bool { return !heardFrom(peer) })
}

// heardFrom reports whether the leader that gave peer had heard from it within [heardWithin]
// and since its own election, at which it forgets what it heard before (nats-server
// raft.go, updateLeader). NO TIME AT ALL IS TWO THINGS (jetstream_cluster.go, clusterInfo):
// a peer heard from as it answered, and one never heard from, a member PENDING to join
// among them. That one holds nothing as far as the leader knows, and so is not current; of
// a majority each is, or nothing was stored.
func heardFrom(peer *server.PeerInfo) bool {
	return peer.Active < heardWithin && (peer.Active > 0 || peer.Current)
}

// heardWithin is how lately a leader must have heard from a member. Three seconds rest on
// two of the server's own (nats-server raft.go): LESS than the four that a member which
// hears nothing from its leader waits before it stands for election (minElectionTimeout), so
// a leader cut off from all the others is out before they have another; and MORE than the two
// that the heartbeats of a group which is well can lie apart (hbInterval, and one left out
// where an entry was stored within it, notActive). For as long as those two seconds a leader
// cut off ONLY from the member elected in its place leads beside it, until one that both
// reach refuses its next heartbeat; and one whose machine was paused, for its first moment.
// TestTheBoundsOnALeadersWordRestOnTheServersClock goes red where a server's differ.
const heardWithin = 3 * time.Second

// refused is why an answer to a request for the stream's info states no leader's
// reading of it, nil where it does.
func refused(resp *server.JSApiStreamInfoResponse) error {
	switch {
	case resp.Error != nil:
		return ClientError(resp.Error)
	case resp.StreamInfo == nil:
		return errNothingStated
	case resp.Cluster != nil && resp.Cluster.Leader == "":
		return LeaderlessInfo()
	}
	return nil
}

// errNothingStated is an answer to a request for a stream's info that brings none.
var errNothingStated = errors.New("it answered with neither a stream nor an error")

// Info is the stream's info as its LEADER states it, in the client's own type: what the stream
// holds, how it is configured, and the leader's clock. The client's own request takes the first
// answer, which may be a member's reading of a copy that stopped ([ErrLeaderless]).
func (l *Leader) Info(ctx context.Context) (*jetstream.StreamInfo, error) {
	a, err := askTimed(ctx, l.conn, l.info, nil, jsprovision.ReadTerm, l.timeout, clientsInfo)
	if err != nil {
		return nil, fmt.Errorf("jsapi: read %s's info from its leader: %w", l.stream, err)
	}
	return a.v, nil
}

// clientsInfo reads a reply to a request for the stream's info as [stated] does, in the
// client's type.
func clientsInfo(reply *nats.Msg) (*jetstream.StreamInfo, error) {
	var resp struct {
		Error *server.ApiError `json:"error"`
		*jetstream.StreamInfo
	}
	switch err := json.Unmarshal(reply.Data, &resp); {
	case err != nil:
		return nil, fmt.Errorf("decode the answer: %w", err)
	case resp.Error != nil:
		return nil, ClientError(resp.Error)
	case resp.StreamInfo == nil:
		return nil, errNothingStated
	case resp.Cluster != nil && resp.Cluster.Leader == "":
		return nil, LeaderlessInfo()
	}
	return resp.StreamInfo, nil
}

// LookupStream is [LookupStreamWith] at the production cadences, which no topology changes.
func LookupStream(ctx context.Context, js jetstream.JetStream, name string) (*jetstream.StreamInfo, error) {
	return LookupStreamWith(ctx, jsprovision.Clustered(false).Timing(), js, name)
}

// LookupStreamWith is [Leader.Info] of the stream named name, for a caller with no reader of it: at
// t's cadences, and held to its lookup ceiling where ctx has no deadline, never to one request's
// bound. [jetstream.ErrStreamNotFound] is a stream that isn't there. EVERY LOOKUP OF A STREAM GOES
// THROUGH HERE OR [SettledStream], never the client's own Stream, whose handle holds the first
// answer: a member whose copy stopped while it led gives one that names no leader, or a refusal.
func LookupStreamWith(ctx context.Context, t jsprovision.Timing, js jetstream.JetStream, name string) (*jetstream.StreamInfo, error) {
	return lookedUp(js, name, t, func(t jsprovision.Timing, one infoAsk) (*jetstream.StreamInfo, error) {
		return jsprovision.ReadWith(ctx, t, one, nil)
	})
}

// SettledStream is [LookupStreamWith] of a stream that was just made, by this node or a peer, and may
// not be visible here yet: asked again for t's read-back window ([jsprovision.SettleWith]).
func SettledStream(ctx context.Context, t jsprovision.Timing, js jetstream.JetStream, name string) (*jetstream.StreamInfo, error) {
	return lookedUp(js, name, t, func(t jsprovision.Timing, one infoAsk) (*jetstream.StreamInfo, error) {
		return jsprovision.SettleWith(ctx, t, one)
	})
}

// infoAsk is one question for a stream's info.
type infoAsk = func(context.Context) (*jetstream.StreamInfo, error)

// lookedUp is what asked makes of the question for name's info, put to its leader through js at t's
// cadences.
func lookedUp(js jetstream.JetStream, name string, t jsprovision.Timing,
	asked func(jsprovision.Timing, infoAsk) (*jetstream.StreamInfo, error)) (*jetstream.StreamInfo, error) {

	leader, err := NewLeader(js, name)
	if err != nil {
		return nil, err
	}
	if nc, ok := leader.conn.(*nats.Conn); ok {
		t = t.On(Renewing(nc))
	}
	info, err := asked(t, func(ctx context.Context) (*jetstream.StreamInfo, error) {
		return heard(ctx, leader.conn, leader.info, nil, clientsInfo)
	})
	if err != nil {
		return nil, fmt.Errorf("jsapi: read %s's info from its leader: %w", name, err)
	}
	return info, nil
}

// Removed is the stream's state as its leader states it, with the sequences it lacks from
// between its ends (Deleted), in one answer of about listBytes, given the time those
// take to arrive at pace ([Delivering]).
//
// THE CALLER BOUNDS THE LIST FIRST, by the count a plain reading of the stream gives: the
// leader names every one in this one answer, and one past the transport's limit closes a
// leaf's whole link ([ReplyBytes]).
func (l *Leader) Removed(ctx context.Context, listBytes int, pace time.Duration) (server.StreamState, error) {
	body, err := json.Marshal(server.JSApiStreamInfoRequest{DeletedDetails: true})
	if err != nil {
		return server.StreamState{}, fmt.Errorf("jsapi: encode the request for what %s lacks: %w", l.stream, err)
	}
	handling := Delivering(listBytes, 0)
	crossing := Delivering(listBytes, pace) - handling
	timing := l.timed(jsprovision.Clustered(false).Timing(), handling, crossing)
	state, err := jsprovision.ThroughElection(ctx, l.stream, func(ctx context.Context) (server.StreamState, error) {
		resp, askErr := ask(ctx, l.conn, l.info, body, timing, l.timeout+handling+crossing, stated)
		if askErr != nil {
			return server.StreamState{}, askErr
		}
		return resp.State, nil
	})
	if err != nil {
		return server.StreamState{}, fmt.Errorf("jsapi: read what %s lacks from its leader: %w", l.stream, err)
	}
	return state, nil
}

// Names reports whether the leader's subject index names anything under filter,
// so whether the stream holds a message there. THE INDEX IS IN THE SERVER'S
// MEMORY, whole, while a message is read from a file: what it names stays named
// while the file does not open. A member that lost a file and leads has an index
// without its messages: nothing here tells those from never written.
//
// COUNTED, NOT LISTED: asked for the page past the last, the leader states how
// many it names and names none, so the reply crosses any link.
func (l *Leader) Names(ctx context.Context, filter string) (bool, error) {
	info, err := l.stated(ctx, filter)
	if err != nil {
		return false, err
	}
	return info.Total > 0, nil
}

// stated is the leader's info of the stream, which counts the subjects under filter,
// if any, and lists none.
func (l *Leader) stated(ctx context.Context, filter string) (*server.JSApiStreamInfoResponse, error) {
	ctx, cancel := l.within(ctx)
	defer cancel()
	info, _, _, err := l.subjectsPage(ctx, filter, math.MaxInt32, jsprovision.ReadTerm)
	return info, err
}

// SubjectCount is how many subjects under filter the stream's LEADER holds a
// message on, and the stream's last sequence as it stated it in the same
// answer. The sequence is stated before the subjects are counted
// (jsStreamInfoRequest), so every subject whose newest message is at or before
// it, and still held, is one of those counted.
//
// ONE PAGE WHATEVER THE SUBJECTS, asked past their end, where [Leader.Subjects]
// asks one per hundred thousand and the leader sorts them all for each. It is
// given a page's term, and what it took counts for the next page's.
func (l *Leader) SubjectCount(ctx context.Context, filter string) (held int, last uint64, err error) {
	info, took, heard, err := l.subjectsPage(ctx, filter, math.MaxInt32,
		jsprovision.ReadTerm+time.Duration(l.paged.Load()))
	if err != nil {
		if !heard {
			l.outlasted(took, err)
		}
		return 0, 0, err
	}
	l.paged.Store(int64(took))
	return info.Total, info.State.LastSeq, nil
}

// Meta reads the listings only the METADATA leader answers (the streams, a
// stream's consumers), each page its own read.
//
// The pages go on the client's connection unless the client answers requests
// itself (RequestWithContext, the one call a page makes). No client the engine
// builds does (each is made by [API.Client], and a test holds that); a TEST'S
// FAKE does, so a case can be the metadata leader inside a synctest bubble:
// no broker's reply can reach a request made in one, and a claim about the
// clock is exact only there. The seam is BELOW the hedge, so a page's term,
// bound, re-asks and paging are this package's own under a fake; whether a
// caller's reads are asked again at all is proved at the broker ([jsapitest]).
type Meta struct {
	// conn is what the pages are put on: the client's connection, or the
	// client itself where it answers requests ([requesterOf]).
	conn  requester
	names string
	api   API
	// timeout bounds a page whose context has no deadline — the client's
	// own default, as a [Leader]'s reads are bounded.
	timeout time.Duration
}

// NewMeta addresses the metadata leader's listings in the API js speaks, on
// js's connection — or on js, where js answers requests itself ([Meta]).
func NewMeta(js jetstream.JetStream) (*Meta, error) {
	api, err := Of(js)
	if err != nil {
		return nil, err
	}
	//metaterm:bound a listing's page, hedged at the read term (ReadBoundedWith; this file's head)
	names, err := api.Subject(server.JSApiStreams)
	if err != nil {
		return nil, err
	}
	return &Meta{conn: requesterOf(js), names: names, api: api, timeout: js.Options().DefaultTimeout}, nil
}

// StreamNames calls visit with every stream's name, in the leader's order,
// until visit returns an error, which StreamNames then returns. One page holds
// 1,024 names, and every stream that exists throughout the listing is visited
// once (see this file's head).
func (m *Meta) StreamNames(ctx context.Context, visit func(name string) error) error {
	return named(func(offset int) ([]string, int, error) {
		var resp server.JSApiStreamNamesResponse
		if err := page(ctx, m.conn, m.names,
			server.JSApiStreamNamesRequest{ApiPagedRequest: server.ApiPagedRequest{Offset: offset}},
			jsprovision.ReadTerm, m.timeout, &resp); err != nil {
			return nil, 0, fmt.Errorf("jsapi: list the streams from the metadata leader: %w", err)
		}
		if resp.Error != nil {
			return nil, 0, fmt.Errorf("jsapi: list the streams from the metadata leader: %w",
				resp.Error)
		}
		return resp.Streams, resp.Total, nil
	}, visit)
}

// ConsumerNames is [Meta.StreamNames] of the consumers stream holds, and
// [ErrNoStream] where the metadata leader does not hold the stream.
//
// NO CONSUMER'S OWN LEADER IS ASKED, as [Meta.Consumers] asks each: the metadata
// leader answers from its own record, so a consumer whose member is away is named
// at once, and nothing but its name is known of any.
func (m *Meta) ConsumerNames(ctx context.Context, stream string, visit func(name string) error) error {
	//metaterm:bound a listing's page, hedged at the read term (ReadBoundedWith; this file's head)
	subject, err := m.api.Subject(fmt.Sprintf(server.JSApiConsumersT, stream))
	if err != nil {
		return err
	}
	return named(func(offset int) ([]string, int, error) {
		var resp server.JSApiConsumerNamesResponse
		if err := page(ctx, m.conn, subject,
			server.JSApiConsumersRequest{ApiPagedRequest: server.ApiPagedRequest{Offset: offset}},
			jsprovision.ReadTerm, m.timeout, &resp); err != nil {
			return nil, 0, fmt.Errorf("jsapi: list the names of %s's consumers from the metadata leader: %w",
				stream, err)
		}
		switch {
		case resp.Error != nil && server.IsNatsErr(resp.Error, server.JSStreamNotFoundErr):
			return nil, 0, fmt.Errorf("jsapi: list the names of %s's consumers: %w", stream, ErrNoStream)
		case resp.Error != nil:
			return nil, 0, fmt.Errorf("jsapi: list the names of %s's consumers from the metadata leader: %w",
				stream, resp.Error)
		}
		return resp.Consumers, resp.Total, nil
	}, visit)
}

// named is [sorted] over a listing of names alone.
func named(fetch func(offset int) (names []string, total int, err error), visit func(name string) error) error {
	return sorted(func(offset int) (map[string]struct{}, int, error) {
		page, total, err := fetch(offset)
		names := make(map[string]struct{}, len(page))
		for _, name := range page {
			names[name] = struct{}{}
		}
		return names, total, err
	}, func(fresh map[string]struct{}) error {
		for _, name := range slices.Sorted(maps.Keys(fresh)) {
			if err := visit(name); err != nil {
				return err
			}
		}
		return nil
	})
}

// Consumer is one consumer a stream's listing named: its info, or — for one
// the broker holds but cannot run — the reason it gave instead.
type Consumer struct {
	Name string
	// Info is the consumer's info, nil for an Offline one. With every server that holds
	// the consumer away it is the metadata leader's own record of it: what the consumer
	// was made with, and nothing of where it stands.
	Info *jetstream.ConsumerInfo
	// Offline is why the broker will not run the consumer — one a server
	// newer than this one made with what this server does not support —
	// and empty for every other.
	Offline string
}

// UnreadError is a consumers page that named consumers whose own leaders did
// not answer the metadata leader within its wait ([leadersWait]): the
// listing cannot say what they are, so it is no listing.
type UnreadError struct {
	Stream    string
	Consumers []string
}

func (e *UnreadError) Error() string {
	return fmt.Sprintf("jsapi: the metadata leader listed %d consumer(s) of %s whose own "+
		"leaders did not answer it (%s); list again", len(e.Consumers), e.Stream,
		strings.Join(e.Consumers, ", "))
}

// Consumers calls visit with every consumer of stream, in the leader's order,
// until visit returns an error, which Consumers then returns. One page holds
// 256, and every consumer that exists throughout the listing is visited once
// (see this file's head). A stream the metadata leader does not hold is
// [ErrNoStream].
//
// A CONSUMER WHOSE LEADER DID NOT ANSWER fails the listing ([UnreadError])
// rather than being left out of it: the metadata leader names it missing and
// carries no info for it, and the client's own lister dropped it and then
// counted its pages by the infos they carried, so the consumer after it was
// listed twice and the one it stood for not at all.
func (m *Meta) Consumers(ctx context.Context, stream string, visit func(Consumer) error) error {
	//metaterm:bound a listing's page, hedged at the read term (ReadBoundedWith; this file's head)
	subject, err := m.api.Subject(fmt.Sprintf(server.JSApiConsumerListT, stream))
	if err != nil {
		return err
	}
	type entry struct {
		Consumer
		unread bool
	}
	return sorted(func(offset int) (map[string]entry, int, error) {
		var resp consumerList
		if err := page(ctx, m.conn, subject,
			server.JSApiConsumersRequest{ApiPagedRequest: server.ApiPagedRequest{Offset: offset}},
			jsprovision.ReadTerm+leadersWait, m.timeout, &resp); err != nil {
			return nil, 0, fmt.Errorf("jsapi: list %s's consumers from the metadata leader: %w",
				stream, err)
		}
		switch {
		case resp.Error != nil && server.IsNatsErr(resp.Error, server.JSStreamNotFoundErr):
			return nil, 0, fmt.Errorf("jsapi: list %s's consumers: %w", stream, ErrNoStream)
		case resp.Error != nil:
			return nil, 0, fmt.Errorf("jsapi: list %s's consumers from the metadata leader: %w",
				stream, resp.Error)
		}
		// Every name the page covered is answered with an info, named
		// offline, or named missing — one that is missing and still
		// listed is a consumer every peer of which is offline, its info
		// built from the leader's own record of it, which names it in
		// its configuration alone. A consumer a solo server is closing
		// is answered with none of them, so a page covers what it names
		// and its size is never read: one that names fewer than it
		// covered is asked on from earlier, which an overlap only
		// repeats.
		entries := make(map[string]entry, len(resp.Consumers)+len(resp.Missing))
		for _, info := range resp.Consumers {
			if info == nil {
				continue
			}
			if info.Name == "" {
				info.Stream, info.Name = stream, cmp.Or(info.Config.Name, info.Config.Durable)
			}
			if info.Name != "" {
				entries[info.Name] = entry{Consumer: Consumer{Name: info.Name, Info: info}}
			}
		}
		for _, name := range resp.Missing {
			if _, listed := entries[name]; listed {
				continue
			}
			if reason, offline := resp.Offline[name]; offline {
				entries[name] = entry{Consumer: Consumer{Name: name, Offline: reason}}
				continue
			}
			entries[name] = entry{Consumer: Consumer{Name: name}, unread: true}
		}
		return entries, resp.Total, nil
	}, func(fresh map[string]entry) error {
		names := slices.Sorted(maps.Keys(fresh))
		var unread []string
		for _, name := range names {
			if fresh[name].unread {
				unread = append(unread, name)
			}
		}
		if len(unread) > 0 {
			return &UnreadError{Stream: stream, Consumers: unread}
		}
		for _, name := range names {
			if err := visit(fresh[name].Consumer); err != nil {
				return err
			}
		}
		return nil
	})
}

// consumerList is a CONSUMER.LIST page, its infos in the CLIENT's shape — the
// server's and the client's are one wire format, and every caller reads the
// client's.
type consumerList struct {
	server.ApiResponse
	server.ApiPaged
	Consumers []*jetstream.ConsumerInfo `json:"consumers"`
	Missing   []string                  `json:"missing,omitempty"`
	Offline   map[string]string         `json:"offline,omitempty"`
}
