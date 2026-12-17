package browserapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsonwhole"
)

// inputRoute is a person's input's route (the package doc's "Acting in it").
const inputRoute = "POST /executors/{turn_id}/browser/input"

// batchRetry is the wait a batch's 503 names where the seat's holder took it
// and cannot say yet what became of it, or found no room for it beside the
// batches waiting for the box: a box answers a batch in well under a second,
// so a second on, its retry finds the outcome the box recorded, or room.
const batchRetry = time.Second

// inputBody is a batch of a person's input as their panel sends it: the
// tenure it is given under, named as a renewal names it, the batch, and how
// fast the tenure's earlier batches showed, as the panel measured them.
type inputBody struct {
	LaunchID uuid.UUID `json:"launch_id"`
	Take     uuid.UUID `json:"take"`
	Epoch    int64     `json:"epoch"`
	browser.Batch
	Latency []browser.LatencySample `json:"latency,omitzero"`
}

// played is a batch's 200: whether the box applied it whole or refused one of
// its events, how many it applied, where it stopped and why, the field it
// found unknown, how many characters of a text it typed before it refused
// it, and the text a copy read and whether it was cut.
type played struct {
	Result  browser.BatchResult   `json:"result"`
	Applied int                   `json:"applied"`
	Index   *int                  `json:"index,omitempty"`
	Reason  browser.RefusalReason `json:"reason,omitempty"`
	Field   string                `json:"field,omitempty"`
	//wiregate:absent-is-zero no character of a text typed before a refusal
	Typed     int    `json:"typed,omitempty"`
	Copied    string `json:"copied,omitempty" untrusted:"fence"`
	CopiedCut bool   `json:"copied_cut"`
}

// serveInput is a batch of the caller's input to the browser of the path's
// run, under their own live tenure: the package doc's "Acting in it", in its
// order. The seat's holder decides the tenure, from its own read of the lease;
// this node decides the verb at every batch, on the run as named and then on
// its sealed seat.
func (s *Service) serveInput(w http.ResponseWriter, r *http.Request) {
	p, ok := signedInPerson(w, r)
	if !ok {
		return
	}
	turn, ok := turnOf(w, r)
	if !ok {
		return
	}
	var body inputBody
	if !readInputBody(w, r, &body) {
		return
	}
	// A CALLER WHO LEADS NOBODY is refused as their take is, before the run's
	// record is read, ending nothing: a tenure they took before their lead
	// went ends at their next renewal, which decides on the seat.
	if d, named := s.asNamed(r.Context(), p, turn.String(), authz.DecidedAt(r.Context(), s.o.Clock)); !named {
		refusedBy(d)(w, r)
		return
	}
	owner := coord.BrowserControlOwner{Person: p.ID, Credential: p.Via, Take: body.Take}
	g, ok := s.seatDecided(w, r, p, gesture{turn: turn, launch: body.LaunchID, epoch: body.Epoch}, owner)
	if !ok {
		return
	}
	heard, err := s.o.Inputs.Ask(r.Context(), control.Input{Seat: g.agent, Turn: turn.String(), Launch: g.launch,
		Owner: owner, Epoch: g.epoch, Batch: &body.Batch, Latency: body.Latency})
	if err != nil {
		// THE CALLER LEFT: nothing is answered; their retry is answered from
		// the record the box keeps of the batch.
		return
	}
	s.answerBatch(w, r, g, owner, body.Seq, heard)
}

// answerBatch answers a batch as its holder answered it (the package doc's
// "Acting in it"): what the box played, 200; a refusal of the tenure or the
// browser, 409; too fast, 429; and 503 where nothing can be said of it yet,
// an unknown outcome where the holder may have queued it.
func (s *Service) answerBatch(w http.ResponseWriter, r *http.Request, g gesture, owner coord.BrowserControlOwner,
	seq int64, heard control.InputHeard) {

	ctx := r.Context()
	switch result := heard.Result; {
	case heard.Holder == "":
		// NOBODY HOLDS THE SEAT, or its lease could not be read: nobody was
		// asked, so nothing was queued.
		httpjson.Unavailable(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(controlRetry))
	case !heard.Answered || result == control.InputPending:
		httpjson.UnknownOutcome(w, httpjson.RetrySeconds(batchRetry), "", false,
			httpjson.Detail{"epoch": g.epoch, "seq": seq})
	case result == control.InputApplied || result == control.InputRefused:
		p := heard.Played
		httpjson.Write(w, http.StatusOK, played{Result: browser.BatchResult(result), Applied: p.Applied,
			Index: p.Index, Reason: p.Reason, Field: p.Field, Typed: p.Typed, Copied: p.Copied,
			CopiedCut: p.CopiedCut})
	case result == control.InputOutOfOrder:
		httpjson.FailWithFields(w, http.StatusConflict, httpjson.CodeOutOfOrder,
			httpjson.Detail{"expected": heard.Played.Expected})
	case result == control.InputControlNotHeld:
		notHeld(w, s.endedBy(ctx, g, owner))
	case result == control.InputArming:
		httpjson.FailWithFields(w, http.StatusConflict, httpjson.CodeControlArming, nil)
	case result == control.InputNotRunning:
		refusalOf(&screen.Unwatchable{Outcome: screen.OutcomeNotRunning}).write(w)
	case result == control.InputControlUnavailable:
		httpjson.FailWithFields(w, http.StatusConflict, httpjson.CodeControlUnavailable,
			httpjson.Detail{"why": "box", "play": string(browser.PlayBatch)})
	case result == control.InputTooFast:
		httpjson.ThrottledWith(w, httpjson.CodeTooFast, heard.RetryAfter, nil)
	case result == control.InputBusy:
		httpjson.Unavailable(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(batchRetry))
	case result == control.InputUnavailable || result == control.InputUndeclared || result == control.InputMoved:
		log.InfoContext(ctx, "executor_browser_input_unavailable", "turn_id", g.turn.String(),
			"launch_id", g.launch.String(), "epoch", g.epoch, "seq", seq, "node", heard.Node,
			"result", string(result), "why", heard.Why)
		httpjson.Unavailable(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(controlRetry))
	default:
		// THE HOLDER REFUSED A BATCH THIS NODE READ WHOLE, or gave a result
		// no holder gives a batch: a build whose bounds differ, or a defect.
		// The seat may move to a node of this build, so it is retried.
		log.ErrorContext(ctx, "executor_browser_input_invalid", "turn_id", g.turn.String(),
			"launch_id", g.launch.String(), "epoch", g.epoch, "seq", seq, "node", heard.Node,
			"result", string(result), "why", heard.Why)
		httpjson.Unavailable(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(controlRetry))
	}
}

// endedBy is how the store holds the caller's tenure at g's epoch ended, read
// once its holder answered that it is not theirs, and recorded where a
// gesture of theirs ended it, as a renewal's read is ([Service.recordEnd]): ""
// where it holds none of theirs ended, or could not be read, which is logged.
func (s *Service) endedBy(ctx context.Context, g gesture, owner coord.BrowserControlOwner) coord.BrowserControlEnd {
	c, _, err := s.o.Controls.BrowserControl(ctx, g.launch)
	if err != nil {
		log.WarnContext(ctx, "executor_browser_control_unread", "turn_id", g.turn.String(),
			"launch_id", g.launch.String(), "error", err.Error(),
			"detail", "how the tenure ended is neither named to its person nor recorded")
		return ""
	}
	s.recordEnd(ctx, g, c, owner)
	return tenureEnd(c, owner, g.epoch)
}

// readInputBody reads a batch's body: declared JSON, within
// browser.MaxBatchBytes, one object of its own members at every depth, naming
// a job, a take and an epoch from 1, and a batch and its latency samples
// within browser.CheckBatch's bounds. A refusal is 400 invalid_body naming the
// event at fault, where one is, and why (browser.BatchFault), never what the
// body carried: a decoder's own message can quote a value.
func readInputBody(w http.ResponseWriter, r *http.Request, body *inputBody) bool {
	if !httpjson.DeclaresJSON(r.Header.Get("Content-Type")) {
		httpjson.FailWithFields(w, http.StatusUnsupportedMediaType, httpjson.CodeUnsupportedMediaType,
			httpjson.Detail{"detail": "the body must be declared Content-Type: application/json"})
		return false
	}
	raw, err := httpjson.ReadBody(w, r, browser.MaxBatchBytes)
	if err != nil {
		httpjson.Refuse(w, err)
		return false
	}
	refused := &browser.BatchRefusal{Index: -1}
	switch at := jsonwhole.FirstUndeclared[inputBody](raw); {
	case !bytes.HasPrefix(bytes.TrimLeft(raw, " \t\r\n"), []byte("{")) || json.Unmarshal(raw, body) != nil:
		refused.Why = browser.FaultBody
	case at != "":
		refused.Index, refused.Why = eventAt(at), browser.FaultKeys
	case body.LaunchID == uuid.Nil || body.Take == uuid.Nil:
		refused.Why = browser.FaultMissing
	case body.Epoch < 1:
		refused.Why = browser.FaultBounds
	default:
		if refused = browser.CheckBatch(body.Batch, body.Latency); refused == nil {
			return true
		}
	}
	detail := httpjson.Detail{"why": refused.Why}
	if refused.Index >= 0 {
		detail["index"] = refused.Index
	}
	httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeInvalidBody, detail)
	return false
}

// eventAt is the index of the event a JSON pointer into a batch's body names
// a member of, -1 where it names one outside every event.
func eventAt(pointer string) int {
	rest, inEvent := strings.CutPrefix(pointer, "/events/")
	index, _, _ := strings.Cut(rest, "/")
	if i, err := strconv.Atoi(index); inEvent && err == nil {
		return i
	}
	return -1
}
