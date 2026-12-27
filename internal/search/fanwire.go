package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// THE FAN-OUT'S WIRE, and why it is its own encoding rather than an event.
//
// A scattered slice request is not an event: nothing subscribes to it, nothing
// replays it, no node needs to know it happened, and it must leave no trace at
// all — see [queue.EventQueue.Ask]. So it carries its own small JSON payload
// on the ephemeral verbs rather than an [events.Event] on the durable ones.
//
// EVOLUTION IS ADDITIVE, on the event envelope's terms and for the same
// reason: a rolling upgrade puts two builds on one broker, and a peer that
// cannot decode a request answers nothing — which the coordinator reports as a
// missing assignment rather than as a failure, so an upgrade degrades a
// ranking instead of breaking a search.

// slicePayload is one scattered request.
type slicePayload struct {
	// Version is what the ASKER is speaking. A peer that does not know it
	// answers nothing, which is exactly a missing assignment.
	Version int `json:"version"`

	Text       string   `json:"text"`
	Containers []string `json:"containers,omitempty"`
	Sources    []string `json:"sources,omitempty"`

	// Table is the whole assignment, so a node reads its OWN row and
	// answers only for that. Sent whole rather than per node because a
	// scatter reaches every node on one subject, and a node not named here
	// stays silent.
	Table []Assigned `json:"table"`
}

// sliceReply is one participant's answer on the wire.
type sliceReply struct {
	Version int   `json:"version"`
	Slice   Slice `json:"slice"`
}

// sliceProtocol is the fan-out's payload version.
//
// IT MOVES ONLY FOR A RESHAPE. A new FIELD needs no bump: an older peer
// ignores what it does not know and answers over the buckets it was given,
// which is a slightly worse ranking rather than a missing slice. 2 is a slice
// of one ranked list: a build reading a list a method would find this one's
// empty, and merge the range as scanned with nothing in it.
const sliceProtocol = 2

// SliceSubject is where a slice request is scattered.
//
// ONE SUBJECT FOR THE WHOLE FLEET, not one per node: every node serves it,
// every node receives every request, and the assignment table inside decides
// who answers. A subject per node would make the coordinator's roster the
// thing that has to be right rather than the thing it merely proposes.
const SliceSubject = topics.SearchSlice

// Broker is [Peers] over the queue's ephemeral scatter.
type Broker struct{ Queue queue.EventQueue }

// Scatter asks the fleet for its assignments and returns what arrived.
func (b Broker) Scatter(ctx context.Context, q FanQuery, table []Assigned) ([]Slice, error) {
	if b.Queue == nil || len(table) == 0 {
		return nil, nil
	}
	request, err := json.Marshal(slicePayload{
		Version: sliceProtocol,
		Text:    q.Text, Containers: q.Containers, Sources: q.Sources,
		Table: table,
	})
	if err != nil {
		return nil, fmt.Errorf("search: encode a slice request: %w", err)
	}
	replies, err := b.Queue.Ask(ctx, SliceSubject, request, len(table))
	if errors.Is(err, queue.ErrNobodyServes) {
		return nil, nil // No peer was there, so each is missing from the answer as a silent one is.
	}
	if err != nil {
		// NOT A SEARCH FAILURE. The coordinator holds the whole corpus
		// and has already scanned its own assignment; a broker that
		// could not be asked costs the answer the peers' buckets, which
		// is what the partial report is for.
		return nil, err
	}
	out := make([]Slice, 0, len(replies))
	for _, raw := range replies {
		var reply sliceReply
		if err := json.Unmarshal(raw, &reply); err != nil || reply.Version != sliceProtocol {
			// AN UNREADABLE REPLY IS A MISSING ONE. It came from a
			// build this one does not speak, and guessing at its
			// fields would put a ranking nobody can reproduce into
			// an answer.
			continue
		}
		out = append(out, reply.Slice)
	}
	return out, nil
}

// ServeSlices makes this node an answerer for the fleet's slice requests.
//
// It answers ONLY for its own row in the table. A node that is up but not
// named — one that joined after the coordinator read its roster — stays
// silent rather than volunteering a range somebody else also holds, because
// two answers over one range would count those buckets twice and merge one
// document's score against itself.
//
// corpus is how many documents this node's index holds ([Indexer.Corpus]), which
// is what a slice weighs by.
func ServeSlices(ctx context.Context, q queue.EventQueue, self string, scan Scanner,
	corpus func(context.Context) (int, error), answers *queue.AnswerBudget) (queue.Unsubscribe, error) {
	if q == nil || scan == nil || corpus == nil || answers == nil {
		return nil, fmt.Errorf("search: serve slices with no queue, no scanner, no corpus or no answer budget")
	}
	return q.Serve(ctx, SliceSubject, queue.ConcurrentAnswers, func(ctx context.Context, raw []byte) ([]byte, error) {
		var req slicePayload
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, fmt.Errorf("search: decode a slice request: %w", err)
		}
		if req.Version != sliceProtocol {
			return nil, fmt.Errorf("search: slice request at version %d, this "+
				"build speaks %d", req.Version, sliceProtocol)
		}
		mine, named := Assignment{}, false
		for _, a := range req.Table {
			if a.Node == self {
				mine, named = a.Shards, true
				break
			}
		}
		if !named {
			return nil, errNotMine
		}
		// THE ASKER'S OWN BOUND, held here too: a scan reads a list a term.
		if err := knowledge.CheckQuery(req.Text); err != nil {
			return nil, fmt.Errorf("search: a slice request: %w", err)
		}
		docs, err := corpus(ctx)
		if err != nil {
			return nil, err
		}
		wait, cancel := context.WithTimeout(ctx, SliceAnswerWait)
		release, err := answers.Acquire(wait, queue.AnswerSlice, sliceWeight(docs, mine))
		cancel()
		if err != nil {
			return nil, fmt.Errorf("search: %w", err)
		}
		defer release()
		slice, err := scan.Scan(ctx, FanQuery{
			Text: req.Text, Containers: req.Containers, Sources: req.Sources,
		}, mine)
		if err != nil {
			return nil, err
		}
		slice.Node, slice.Shards = self, mine
		return json.Marshal(sliceReply{Version: sliceProtocol, Slice: slice})
	})
}

// sliceWeight is what a slice of a corpus of docs documents holds of the node's
// answer budget ([queue.AnswerBudget]) from its scan until its reply is written,
// from the code: each document of its range once, however many of the query's
// terms it holds, [matchHeldBytes] each at worst, and [sliceReplyBytes] for the
// reply. A third of 100 000 documents is some 6 MiB. A slice past the whole
// budget weighs all of it, and runs alone.
func sliceWeight(docs int, shards Assignment) int64 {
	held := int64(docs) * int64(shards.Width()) / SearchShards * matchHeldBytes
	return min(held+sliceReplyBytes, queue.AnswerBudgetBytes)
}

// matchHeldBytes is what one document a scan weighs holds at worst, from the
// code ([tally]): its key, "page:" or "task:" and a uuid, 41 bytes in the
// allocator's 48-byte class (48); the map's slot for it, 25 bytes at 7/8 load, up
// to twice that before the map grows (57); and its [Scored], 24 bytes in a slice
// that grows by a quarter beside the one it copies (54): 159 bytes, held at 192
// for each allocation's own overhead and for the list being read or looked up.
const matchHeldBytes = 192

// sliceReplyBytes is the reply's bound: [SliceDepth] scored keys, each key at
// most 128 bytes and its score, encoded with the slice's other fields: 64 KiB.
const sliceReplyBytes = 64 << 10

// SliceAnswerWait is the longest a slice waits for its weight of the node's
// answer budget: [ScanBudget], what a coordinator waits for its peers' slices
// by default ([FanOut.Budget]), so a slice admitted later is one nobody merges.
const SliceAnswerWait = ScanBudget

// errNotMine is how a node declines a request that named somebody else.
//
// AN ERROR RATHER THAN AN EMPTY SLICE, because those two are different facts
// and the coordinator counts them differently: an empty slice is a range that
// was scanned and matched nothing, while this is a range this node was never
// asked about.
var errNotMine = fmt.Errorf("search: this node is not in the assignment table")
