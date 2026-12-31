package mcpbridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHETHER A RUN IS HELD OPEN: a box whose main agent rests with sub-agents or
// shells of its own still running asks here what to do, behind the run's own
// token, routed as every route under the prefix is. The bridge reads the
// report and answers what the session says; [sandbox.RunHold] decides.

// HoldPattern is the hold route's mux pattern, under the bridge's own prefix
// so every gate that covers the bridge covers it, as [SteerPattern] is.
const HoldPattern = PathPrefix + "{token}/hold"

// holdSuffix joins a job's endpoint to its hold route.
const holdSuffix = "/hold"

// HoldURL is the hold route of the job whose endpoint is given: what the
// engine hands the job's box. "" for none.
func HoldURL(endpoint string) string {
	if endpoint == "" {
		return ""
	}
	return endpoint + holdSuffix
}

// holdReportBody bounds a report: [sandbox.MaxHeldWork] pieces of work named
// by command lines of a few KiB each.
const holdReportBody = 256 << 10

// holdReport is a box's report as it posts it.
type holdReport struct {
	Work  []reportedWork `json:"work"`
	Said  int            `json:"said"`
	Tells bool           `json:"tells"`
	// Untold is the ids of what ended and nobody told the agent of.
	Untold []string `json:"untold"`
	// StepsLeft is absent for a run with no cap.
	StepsLeft *int `json:"steps_left"`
	Deaf      bool `json:"deaf"`
	Working   bool `json:"working"`
}

// reportedWork is one piece of a report's work.
type reportedWork struct {
	sandbox.HeldWork
	// TurnAgeMS is how many milliseconds before the report was sent the main
	// agent's turn that started it opened ([sandbox.HoldReport.TurnAges]): absent
	// where the box can't tell.
	TurnAgeMS *int64 `json:"turn_age_ms"`
	// Wakes is a shell whose end wakes a sub-agent ([sandbox.HoldReport.Wakes]).
	Wakes bool `json:"wakes"`
}

// maxTurnAge bounds an age read: past any turn's, and far from what a
// [time.Duration] holds.
const maxTurnAge = 365 * 24 * time.Hour

// HoldWord is what the box is told to do next.
type HoldWord struct {
	Do sandbox.HoldDo `json:"do"`
	// Say is the message to put in front of the main agent, and Said its
	// number, which the box reports once the turn it opened ends.
	Say  string `json:"say,omitempty"`
	Said int    `json:"said"`
	// WaitSeconds is the longest the box goes before it reports again, zero only
	// where it is told to end: one whose agent has a turn says so (`working`), and
	// one whose agent rests reports at once when what is running changes.
	WaitSeconds int `json:"wait_seconds"`
	// Why is why a box is told to end, so its run's record can say a check went
	// unanswered rather than that its agent chose to end; empty for a run that
	// was over already.
	Why sandbox.HoldWhy `json:"why,omitempty"`
}

// HoldHandler serves the hold route ([HoldPattern]).
func (b *Bridge) HoldHandler() http.Handler { return b.routed(b.serveHold, nil) }

// serveHold answers one report on the opening that holds the job.
//
// A BOX ENDS ITS RUN ON A 404 OR A 401 AND ASKS AGAIN ON ANYTHING ELSE, so a
// seat on its way to another node and a store that did not answer are a 503:
// read as the run's end, either would cut work its agent chose to wait for. A box
// turned away so does not count towards [sandbox.HeldUnchecked]; a report that
// cannot be read (400) or recorded (500), each of which may be so every time, does.
func (b *Bridge) serveHold(w http.ResponseWriter, r *http.Request, opened *binding) {
	hold := opened.session.Hold
	if hold == nil {
		httpjson.Fail(w, http.StatusNotFound, httpjson.CodeNotFound)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		httpjson.Fail(w, http.StatusMethodNotAllowed, httpjson.CodeMethodNotAllowed)
		return
	}
	// A REPORT THAT CANNOT BE READ OR RECORDED may fail so every time, so its box is
	// told to wait a report's beat, not to ask again at once.
	again := func() {
		w.Header().Set("Retry-After", strconv.Itoa(httpjson.RetrySeconds(sandbox.HoldBeat)))
	}
	body, err := httpjson.ReadBody(w, r, holdReportBody)
	if err != nil {
		again()
		httpjson.Refuse(w, err)
		return
	}
	token := r.PathValue("token")
	report, nameless, err := readHold(body, func() []byte {
		// The job's own, and the same for both of its tokens.
		return b.signer.DeriveFor(token, "hold-work|"+opened.id+"|"+opened.session.RunID)
	})
	if err != nil {
		again()
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeInvalidBody, httpjson.Detail{"detail": err.Error()})
		return
	}
	if nameless > 0 && opened.nameless.CompareAndSwap(false, true) {
		log.WarnContext(r.Context(), "run_hold_work_without_id", "run_id", opened.session.RunID,
			"launch_id", opened.id, "count", nameless,
			"detail", "a box listed work still running and gave it no id, so the run is not held for it; "+
				"its harness's script gives each piece one. Said once for the job")
	}
	if fence := opened.session.Fence; fence != nil && fence() != nil {
		httpjson.Unavailable(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(askAgainRetry))
		return
	}
	word, err := hold(r.Context(), report)
	if err != nil {
		log.WarnContext(r.Context(), "run_hold_unanswered", "run_id", opened.session.RunID, "error", err.Error(),
			"detail", "the run stays open and its box asks again")
		if !errors.Is(err, coord.ErrUnavailable) {
			again()
			httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
			return
		}
		httpjson.Unavailable(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(askAgainRetry))
		return
	}
	httpjson.Write(w, http.StatusOK, word)
}

// readHold reads a report. Nothing about one piece of work refuses it, which
// would cost the box its hold: an id no agent could repeat is given a stand-in
// under key ([sandbox.WorkID]), work with none is left out and counted, and a
// kind this build does not know, a newer box's, is kept as [sandbox.WorkUnknown],
// as a key it does not know is left unread. Every name is a [sandbox.HeldName]
// from here on: the box's word that it redacted one is never taken.
func readHold(body []byte, key func() []byte) (sandbox.HoldReport, int, error) {
	var in holdReport
	if err := json.Unmarshal(body, &in); err != nil {
		return sandbox.HoldReport{}, 0, fmt.Errorf("a report is a JSON object of work, said, tells, untold, steps_left, deaf and working: %w", err)
	}
	named := make([]sandbox.HeldWork, 0, len(in.Work))
	var ages map[string]time.Duration // none where the box dates nothing
	var wakes map[string]bool
	for _, reported := range in.Work {
		work := reported.HeldWork
		if work.ID == "" {
			continue
		}
		work.Name = sandbox.HeldName(work.Name)
		if !sandbox.ValidWorkID(work.ID) {
			work.ID = sandbox.WorkID(work.ID, key())
		}
		if !work.Kind.Valid() {
			work.Kind = sandbox.WorkUnknown
		}
		named = append(named, work)
		if ms := reported.TurnAgeMS; ms != nil {
			if ages == nil {
				ages = map[string]time.Duration{}
			}
			ages[work.ID] = time.Duration(min(max(*ms, 0), maxTurnAge.Milliseconds())) * time.Millisecond
		}
		if reported.Wakes {
			if wakes == nil {
				wakes = map[string]bool{}
			}
			wakes[work.ID] = true
		}
	}
	// What ended is known by the id it was listed under.
	var untold []string
	for _, id := range in.Untold[:min(len(in.Untold), sandbox.MaxHeldWork)] {
		if id == "" {
			continue
		}
		if !sandbox.ValidWorkID(id) {
			id = sandbox.WorkID(id, key())
		}
		untold = append(untold, id)
	}
	left := -1
	if in.StepsLeft != nil {
		left = max(*in.StepsLeft, 0)
	}
	return sandbox.HoldReport{Work: named, TurnAges: ages, Wakes: wakes, Said: in.Said, Tells: in.Tells, Untold: untold, StepsLeft: left,
		Deaf: in.Deaf, Working: in.Working}, len(in.Work) - len(named), nil
}
