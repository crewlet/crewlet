package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/codesearch"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/recordseal"
)

// THE CODE SEARCH SCATTER, wired (internal/codesearch): every Gitlet node
// answers topics.CodeSearch for the repositories a request assigns it, through
// its own git reads (internal/gitlet/query) as the request's asker; any node
// asks ([Engine.CodeSearch]). Registered with the host and withdrawn before it
// stops ([Engine.buildGitletHost], [native.stopGitletHost]): a node with no
// host answers nothing, which the asker names in its coverage. SIGNED, unlike
// the status answerer, because a node acts as the asker it names: the
// envelopes are a signedask channel built once from the fleet keyring
// ([Engine.codeSearchWire]).

// serveCodeSearch makes this node an answerer of topics.CodeSearch over its
// git reads, bounded by its seat git-work share of units units, and answers
// what withdraws it — and, on a node with no broker, keeps the answerer as the
// one its own searches are handed to, its fleet being itself. The withdrawal
// closes the answerer ([codesearch.Server.Close]), after it stops answering:
// a failed start, retried, serves another, and the first one's ids would
// otherwise stay in the ids_held count for as long as the node runs.
func (e *Engine) serveCodeSearch(ctx context.Context, nodeID string, reads codesearch.Reads,
	units int) (queue.Unsubscribe, error) {
	srv, err := codesearch.NewServer(e.codeSearchWire, nodeID, reads, units, e.answerBudget, idsHeld(e.metrics))
	if err != nil {
		return nil, err
	}
	if e.backends == nil || e.backends.Queue == nil {
		e.codeSearchLocal.Store(srv)
		return func(context.Context) error {
			e.codeSearchLocal.CompareAndSwap(srv, nil)
			srv.Close()
			return nil
		}, nil
	}
	stop, err := e.backends.Queue.Serve(ctx, topics.CodeSearch, queue.ConcurrentAnswers, srv.Answer)
	if err != nil {
		srv.Close()
		return nil, err
	}
	return func(ctx context.Context) error {
		defer srv.Close()
		return stop(ctx)
	}, nil
}

// errNoCodeSearch is a search asked of a node that cannot ask one: its
// runtime hosts no code, or it holds no envelopes to sign one with.
var errNoCodeSearch = errors.New("engine: this node does not serve Gitlet, so it searches no code")

// CodeSearch answers a code search over every Gitlet node of the fleet
// ([codesearch.Searcher.Search]): one repository through the keyed walk, more
// in one signed scatter on topics.CodeSearch. The code_search tool and route
// ask it.
func (e *Engine) CodeSearch(ctx context.Context, q codesearch.Query) (codesearch.Answer, error) {
	seam, ok := OperatorCode(e)
	if !ok || e.codeSearchWire == nil {
		return codesearch.Answer{}, errNoCodeSearch
	}
	s, err := codesearch.New(codesearch.Options{Estate: seam, Placement: e.router, Ask: e.askCodeSearch,
		Wire: e.codeSearchWire, Metrics: e.metrics, Log: log})
	if err != nil {
		return codesearch.Answer{}, err
	}
	return s.Search(ctx, q)
}

// askCodeSearch scatters one sealed request on topics.CodeSearch, or, on a
// node with no broker, hands it to this node's own answerer.
func (e *Engine) askCodeSearch(ctx context.Context, request []byte, each func([]byte) bool) error {
	if e.backends != nil && e.backends.Queue != nil {
		err := e.backends.Queue.AskEach(ctx, topics.CodeSearch, request, each)
		if errors.Is(err, queue.ErrNobodyServes) {
			return nil // As no answerer is below.
		}
		return err
	}
	srv := e.codeSearchLocal.Load()
	if srv == nil {
		// NO ANSWERER IS NO ANSWER: every
		// repository is named in the coverage as unanswered.
		return nil
	}
	reply, err := srv.Answer(ctx, request)
	if err != nil {
		// AN ERROR ANSWERS NOTHING, as a server that was down does
		// ([queue.AnswerFunc]), logged as the queue's answerers log it.
		log.Debug("scatter_answer_failed", "subject", topics.CodeSearch, "error", err.Error())
		return nil //nolint:nilerr // an answer not given is no reply, never the ask's failure (queue.AnswerFunc)
	}
	each(reply)
	return nil
}

// newCodeSearchWire builds this node's scatter envelopes over the fleet
// keyring every state-log record is signed under.
func newCodeSearchWire(ring recordseal.Keyring) (*codesearch.Wire, error) {
	wire, err := codesearch.NewWire(ring)
	if err != nil {
		return nil, fmt.Errorf("engine: the code search channel's envelopes: %w", err)
	}
	return wire, nil
}
