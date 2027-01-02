package api

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/statelog"
)

// GateAnswer is what the eviction and readmission routes answer once the
// gesture is past its judgement: one entry per identity-claiming log, and
// whether every one of them now holds the record.
//
// One typed value, because hand copies drift: the route renders through
// [RenderGate] only, the command line's tests serve what it returns, and the
// dashboard's suite reads the golden file this package's test writes
// (`internal/api/testdata/gate_answer.json`), so a change here fails a test on
// both sides. EXPORTED only so another package's test can serve the rendering.
type GateAnswer struct {
	Node    string `json:"node"`
	Evicted bool   `json:"evicted"`

	// OpID is the GESTURE's operation id — the caller's, or one minted for
	// a caller that brought none — which is what finishes it: the same
	// request sent again with it.
	OpID string `json:"op_id"`

	// Complete reports whether every log holds the record durably.
	Complete bool `json:"complete"`

	// GivesUp says of an eviction as of when it is known what the node had
	// read, or that it isn't: what no log's own GivesUp can name is given up
	// too. Absent where no log took the eviction. Of a readmission it is the
	// refusal that the force flag went past, which says what that costs, and
	// absent where it went past nothing.
	GivesUp string `json:"gives_up,omitempty"`

	Domains []GateDomainAnswer `json:"domains"`
}

// GateDomainAnswer is one log's answer to a gesture.
//
// Either an Outcome, or an Error with the Reason that names it — never both,
// because a refusal is not one of the three outcomes — and Actions with Hint
// on the logs the gesture did not finish.
type GateDomainAnswer struct {
	Domain string `json:"domain"`
	Stream string `json:"stream"`
	OpID   string `json:"op_id"`

	// Outcome is the write's own three-valued answer, and ABSENT on a log
	// whose write answered with an error.
	Outcome statelog.Outcome `json:"outcome,omitempty"`

	// Unvouched is set on an `unknown` this node CANNOT settle: its
	// operation ledger may have lost the row the operation needs, so it
	// published nothing and answers the same way to the same gesture every
	// time. Absent otherwise. A surface says so beside the outcome — "the
	// record may or may not be on the log" is true of both, and only this
	// one is not finished here.
	Unvouched bool `json:"unvouched,omitempty"`

	// Position is where the record is durable, and NIL FOR UNKNOWN — which
	// is the whole content of unknown: a zero position reads as a record
	// at the log's origin, and the gesture may never have reached the log.
	Position *statelog.Position `json:"position,omitempty"`

	// GivesUp says what the evicted node had read of this log that the log
	// doesn't hold, which its eviction gives up. Of a forced readmission it says what the flag went past, what that costs and what comes
	// next. Absent where there is none.
	GivesUp string `json:"gives_up,omitempty"`

	// ReanchorGivesUp says what a re-anchor on the node that answers gives up of what this log HOLDS, once the node is evicted. NOT THE
	// EVICTION'S OWN PRICE, so it stands apart from it. Absent where no re-anchor there waits for that.
	ReanchorGivesUp string `json:"reanchor_gives_up,omitempty"`

	// Error is why the log gave no outcome, and Reason the refusal's name
	// in the vocabulary every write refusal uses, so a caller can tell
	// `log_full` from `evicted` without reading the sentence. Reason is
	// absent for a failure that was not a refusal.
	Error  string          `json:"error,omitempty"`
	Reason statelog.Reason `json:"reason,omitempty"`

	// Actions is what the operator does about a log the gesture did not
	// finish — [statelog.GateRetrySameOp] where the same request again
	// with the gesture's op_id finishes it — and Hint the sentence saying
	// why, in no surface's vocabulary. Both absent on a finished log, but
	// for the Hint of a `pending` one this node applies only once it is
	// re-anchored; beside an Error, a Hint with no Actions is a condition
	// no gesture clears.
	Actions []statelog.GateAction `json:"actions,omitempty"`
	Hint    string                `json:"hint,omitempty"`

	// Past is, beside [statelog.GateNameRecord], each record to name: sent back as `past`, once each, with the gesture's op_id.
	Past []string `json:"past,omitempty"`
}

// EvictionCheckAnswer is what the eviction route answers `dry_run=true` with: what evicting the node comes to, in the words that the
// eviction's own answer then says it. Nothing is written for it, and the facts can change until somebody evicts the node.
type EvictionCheckAnswer struct {
	Node string `json:"node"`

	// GivesUp is [GateAnswer.GivesUp].
	GivesUp string `json:"gives_up,omitempty"`

	// AllRead is that everything was read in time, so that a log which names nothing isn't known to lose anything. False says that of none.
	AllRead bool `json:"all_read"`

	// Domains is every log that the eviction would be written to.
	Domains []EvictionCheckDomain `json:"domains"`
}

// EvictionCheckDomain is one log of it, each field as [GateDomainAnswer] has it.
type EvictionCheckDomain struct {
	Domain          string `json:"domain"`
	Stream          string `json:"stream"`
	GivesUp         string `json:"gives_up,omitempty"`
	ReanchorGivesUp string `json:"reanchor_gives_up,omitempty"`
}

// RenderEvictionCheck is the one rendering of what an eviction comes to.
func RenderEvictionCheck(found engine.EvictionCheck) EvictionCheckAnswer {
	out := EvictionCheckAnswer{Node: found.Node, GivesUp: readKnown(found.Node, found.ReadKnown), AllRead: found.AllRead,
		Domains: make([]EvictionCheckDomain, len(found.Domains))}
	for i, d := range found.Domains {
		out.Domains[i] = EvictionCheckDomain{Domain: d.Domain, Stream: d.Stream, GivesUp: gaveUp(found.Node, d), ReanchorGivesUp: givenUpThen(d)}
	}
	return out
}

// givenUpThen is [GateDomainAnswer.ReanchorGivesUp] of d.
func givenUpThen(d engine.DomainGate) string {
	if d.Then == nil {
		return ""
	}
	return d.Then.String()
}

// givesUp is [GateAnswer.GivesUp] of result.
func givesUp(result engine.GateResult) string {
	if past := result.WentPast; past != nil {
		return past.Forced()
	}
	return readKnown(result.Node, result.ReadKnown)
}

// readKnown says as of when it's known what node had read, or that it isn't, "" for nil.
func readKnown(node string, known *engine.ReadKnown) string {
	switch {
	case known == nil:
		return ""
	case known.Unread && !known.Report.IsZero():
		return fmt.Sprintf("%s's row can't be read, so what it had read is known by as much as this node knows of what that row last "+
			"said, at %s. Whatever else it read and the logs don't hold is given up too", node, known.Report.Format(time.RFC3339))
	case known.Unread:
		return fmt.Sprintf("What %s had read couldn't be looked up. Whatever the logs don't hold of it is given up with it", node)
	case known.Report.IsZero():
		return fmt.Sprintf("%s has no report of what it had read, so that isn't known. Whatever the logs don't hold of it is "+
			"given up with it", node)
	default:
		return fmt.Sprintf("What %s had read is known by its report of %s. Whatever it read after that and the logs don't hold "+
			"is given up too", node, known.Report.Format(time.RFC3339))
	}
}

// RenderGate is the one rendering of a gesture's result — see [GateAnswer].
func RenderGate(evict bool, result engine.GateResult) GateAnswer {
	out := GateAnswer{
		Node: result.Node, Evicted: evict, OpID: result.OpID,
		Complete: result.Complete(), GivesUp: givesUp(result),
		Domains: make([]GateDomainAnswer, 0, len(result.Domains)),
	}
	for _, d := range result.Domains {
		entry := GateDomainAnswer{Domain: d.Domain, Stream: d.Stream, OpID: d.OpID}
		if d.Err != nil {
			entry.Error = d.Err.Error()
			var refused *statelog.Unavailable
			if errors.As(d.Err, &refused) {
				entry.Reason = refused.Reason
				for _, at := range refused.Name {
					entry.Past = append(entry.Past, at.String())
				}
			}
		} else {
			// THE THREE-VALUED OUTCOME, whole. A gate the caller believes
			// landed and which is only `pending` is the difference between
			// a node that has stopped writing and one that is about to.
			entry.Outcome, entry.Unvouched = d.Outcome, d.Unvouched
			if d.Outcome != statelog.OutcomeUnknown {
				position := d.Position
				entry.Position = &position
			}
		}
		entry.GivesUp, entry.ReanchorGivesUp = gaveUp(result.Node, d), givenUpThen(d)
		// WHAT TO DO ABOUT A LOG THE GESTURE DID NOT FINISH, or one whose
		// record waits on a reanchor here — the engine's one judgement, so
		// this route and the command never advise two different things.
		if remedy := d.Remedy(); !remedy.IsZero() {
			entry.Actions, entry.Hint = remedy.Actions, remedy.Detail
		}
		out.Domains = append(out.Domains, entry)
	}
	return out
}

// GateRefusal is a gesture refused before anything was written: the status,
// the code and the facts the route answers with.
//
// IN THE ENGINE'S ENVELOPE, like every other refusal this surface writes — the
// code is on httpjson's table and carries its sentence as `message` — and a
// 503 carries the Retry-After its remedy implies. It was a bare map written
// with no sentence, whose one 503 (`eviction_unjudged`) said `retry_same_op`
// in its body and, by carrying no Retry-After, "do not come back" in its
// header.
type GateRefusal struct {
	Status int
	Code   httpjson.Code
	Fields httpjson.Detail

	// RetryAfter is the Retry-After in whole seconds, on a 503 whose cause
	// waiting can clear; zero writes none.
	RetryAfter int
}

// Envelope is the refusal's body as the route sends it — [httpjson.Envelope]'s,
// so the golden file records exactly what a client reads. A server standing in
// for a node answers with [GateRefusal.Write] rather than encoding this itself,
// or its 503 goes out with no Retry-After.
func (g GateRefusal) Envelope() map[string]any { return httpjson.Envelope(g.Code, g.Fields) }

// Write answers the refusal: a 503 through [httpjson.UnavailableWith], which
// sets the header and the envelope together, and anything else through
// [httpjson.FailWithFields].
func (g GateRefusal) Write(w http.ResponseWriter) {
	if g.Status == http.StatusServiceUnavailable {
		httpjson.UnavailableWith(w, g.Code, g.RetryAfter, g.Fields)
		return
	}
	httpjson.FailWithFields(w, g.Status, g.Code, g.Fields)
}

// RenderGateRefusal renders err if it is one of the gate's refusals, reporting
// false for anything else — a failure the route answers `500 gate_failed`.
//
// EVERY REFUSAL CARRIES ITS REMEDY AS `actions` BESIDE `hint`: a closed set
// ([statelog.GateAction]) plus a sentence in no surface's vocabulary. `force`
// tells a surface with no -force flag, the dashboard, to offer `force=true`.
// Each also carries the `op_id` it was sent under: `retry_same_op` means the
// same request with it, and nothing was written under it, so reusing it and
// minting another are both safe.
//
// A MAP OF FACTS rather than a struct: a readmission refusal carries numbers
// whose zero is real (a node that never published), and omitempty would drop them.
func RenderGateRefusal(node, opID string, err error) (GateRefusal, bool) {
	var readmission *statelog.ReadmissionRefusal
	var eviction *statelog.EvictionRefusal
	var unjudged *engine.GateUnjudged
	var readmissionUnjudged *engine.ReadmissionUnjudged
	switch {
	case err == nil:
		return GateRefusal{}, false
	case errors.Is(err, engine.ErrInvalidGate):
		// A NODE ID NO NODE COULD RUN UNDER is a typo rather than a fault,
		// and it is the caller's to fix: nothing was judged and nothing
		// was written.
		return GateRefusal{Status: http.StatusBadRequest, Code: httpjson.CodeInvalidGate,
			Fields: withTold(httpjson.Detail{}, err)}, true
	case errors.As(err, &unjudged):
		// COORDINATION COULD NOT BE READ HERE, which is this node's
		// condition rather than the target's — so a 503 carrying the way
		// past it, not a 500 an operator reads as an engine bug. The
		// Retry-After is the UNDECIDED scale ([authz.RetryUndecidedSeconds]):
		// what the caller waits for is one read of where the node is
		// coming back, a store blip rather than an outage.
		remedy := unjudged.Remedy()
		return GateRefusal{Status: http.StatusServiceUnavailable,
			Code: httpjson.CodeEvictionUnjudged, RetryAfter: authz.RetryUndecidedSeconds,
			Fields: httpjson.Detail{
				"detail": unjudged.Tell(), "hint": remedy.Detail,
				"actions": remedy.Actions, "node": node, "op_id": opID,
			}}, true
	case errors.As(err, &readmissionUnjudged):
		// A READMISSION NOBODY COULD JUDGE, which is not the target's state
		// but a read on this node that failed — so a 503 carrying the way
		// past it, as an eviction's is, and never the 500 an operator reads
		// as an engine bug. Nothing was written. The Retry-After is the
		// undecided scale for the eviction's reason: what the caller waits
		// for is one read coming back.
		remedy := readmissionUnjudged.Remedy()
		fields := httpjson.Detail{
			"detail": readmissionUnjudged.Tell(), "hint": remedy.Detail,
			"actions": remedy.Actions, "node": node, "op_id": opID,
		}
		if readmissionUnjudged.Log != "" {
			fields["log"] = readmissionUnjudged.Log
		}
		wait := authz.RetryUndecidedSeconds
		if errors.Is(readmissionUnjudged, statelog.ErrNoPlace) {
			wait = 0 // no wait mends a damaged row
		}
		return GateRefusal{Status: http.StatusServiceUnavailable,
			Code: httpjson.CodeReadmissionUnjudged, RetryAfter: wait, Fields: fields}, true
	case errors.As(err, &readmission):
		// 409 WITH THE NUMBERS, because the inequality is the reason — an
		// operator told only "500 gate_failed" would read an engine problem
		// where there is a node still catching up.
		remedy := readmission.Remedy()
		fields := httpjson.Detail{
			"detail": readmission.Tell(),
			"hint":   remedy.Detail, "actions": remedy.Actions,
			"node": node, "op_id": opID, "domain": readmission.Domain,
			"published":        readmission.Published,
			"position":         readmission.Seq,
			"generation":       readmission.Generation,
			"floor":            readmission.Bound.Floor,
			"first_seq":        readmission.Bound.First,
			"floor_generation": readmission.Bound.Generation,
		}
		if readmission.Unplaced { // it has none to give, and a zero would be the log's beginning
			fields["position"], fields["generation"] = nil, nil
		}
		// THE NUMBERS ARE ONE LOG'S, and the flag goes past these too.
		if also := readmission.AlsoOver(); len(also) > 0 {
			fields["also"] = also
		}
		return GateRefusal{Status: http.StatusConflict, Code: httpjson.CodeReadmissionRefused, Fields: fields}, true
	case errors.As(err, &eviction):
		// A NODE THAT STILL RUNS OR COMES BACK, and nothing was written
		// anywhere.
		remedy := eviction.Remedy()
		return GateRefusal{Status: http.StatusConflict,
			Code: httpjson.CodeEvictionRefused, Fields: httpjson.Detail{
				"detail": eviction.Tell(), "hint": remedy.Detail,
				"actions": remedy.Actions, "node": node, "op_id": opID,
			}}, true
	}
	return GateRefusal{}, false
}

// withTold is fields with the sentence err tells its operator as the detail
// ([statelog.Told]), and fields alone for an error that tells none, whose code
// says it in its own sentence: never the error's text, which names the
// package that wrote it.
func withTold(fields httpjson.Detail, err error) httpjson.Detail {
	if said, ok := statelog.Tell(err); ok {
		fields["detail"] = said
	}
	return fields
}

// logGateRefusal is the route's own line for a refusal it answered, naming who
// pressed as every other line on this surface does: the author and the
// credential they pressed it through.
func logGateRefusal(by iam.Actor, node string, err error) {
	var readmission *statelog.ReadmissionRefusal
	var eviction *statelog.EvictionRefusal
	var unjudged *engine.GateUnjudged
	var readmissionUnjudged *engine.ReadmissionUnjudged
	switch {
	case errors.As(err, &unjudged):
		log.Warn("retention_eviction_unjudged", "by", by.Name,
			"operator", by.OperatorID, "node", node, "error", unjudged.Err)
	case errors.As(err, &readmissionUnjudged):
		log.Warn("retention_readmission_unjudged", "by", by.Name,
			"operator", by.OperatorID, "node", node, "log", readmissionUnjudged.Log,
			"error", readmissionUnjudged.Err)
	case errors.As(err, &readmission):
		log.Info("retention_readmission_refused", "by", by.Name,
			"operator", by.OperatorID, "node", node, "domain", readmission.Domain, "also", readmission.AlsoOver(),
			"position", readmission.Seq, "floor", readmission.Bound.Held())
	case errors.As(err, &eviction):
		log.Info("retention_eviction_refused", "by", by.Name,
			"operator", by.OperatorID, "node", node, "detail", eviction.Detail)
	case errors.Is(err, engine.ErrInvalidGate):
		log.Info("retention_gate_invalid", "by", by.Name,
			"operator", by.OperatorID, "node", node, "detail", err.Error())
	}
}

// gaveUp is [GateDomainAnswer.GivesUp] of node's eviction on d. WHAT THE LOG LOST IS NAMED ONCE: with who else may hold it where that is known.
func gaveUp(node string, d engine.DomainGate) string {
	var said []string
	if read := d.GivesUp; read != nil && d.WentOn == nil && !slices.ContainsFunc(d.Lost, func(l statelog.GoesToo) bool { return l.Held == *read }) {
		said = append(said, fmt.Sprintf("%s had read %s up to %s, and the log doesn't hold that. What "+
			"it alone had read there is given up with it", node, d.Stream, read))
	}
	if on := d.WentOn; on != nil {
		said = append(said, fmt.Sprintf("%s had gone on in generation %d of %s after an earlier eviction, by its row of %s, "+
			"which can't be read now. What it wrote there since is given up with it", node, on.At.LastPlace().Generation, d.Stream,
			on.Said.Format(time.RFC3339)))
	}
	if goes := statelog.SayGoesToo(d.Lost); goes != "" {
		said = append(said, fmt.Sprintf("The eviction of %s %s", node, goes))
	} else if d.LostUnread {
		said = append(said, fmt.Sprintf("Whether %s lost records that only the rows of %s hold couldn't be read. Its eviction gives "+
			"those up", d.Stream, node))
	}
	return strings.Join(said, ". ")
}
