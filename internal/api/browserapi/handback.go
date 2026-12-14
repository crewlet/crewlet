package browserapi

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/plainjson"
)

// handBackRoute is the hand-back's route (the package doc's "Handing it
// back").
const handBackRoute = "POST /executors/{turn_id}/browser/control/hand-back"

// MaxHandBackBodyBytes bounds a hand-back's body: two ids, an epoch and a
// result, under 160 bytes, and a note of browser.MaxNoteChars characters at
// its longest as JSON may write it, twelve bytes a character past the Basic
// Multilingual Plane escaped as a surrogate pair, 6,000 bytes, so 8 KiB
// refuses no note within its bound but one padded with characters the bound
// strips.
const MaxHandBackBodyBytes = 8 << 10

// Inputs asks the node holding a seat to carry out a person's input to its
// browser (control.Inputs): what the holder answered, or Answered false where
// nobody holding the seat answered within browser.InputBudget. An error is
// ctx ending.
type Inputs interface {
	Ask(ctx context.Context, in control.Input) (control.InputHeard, error)
}

// NoteDelivery is what became of a hand-back's note, as its 200 says.
type NoteDelivery string

// What a hand-back's 200 says of its note.
const (
	// NoteDelivered is the note kept by the node holding the seat, whose own
	// end of the tenure tells it to the agent.
	NoteDelivered NoteDelivery = "delivered"
	// NoteUndelivered is the tenure ended by the node serving the person,
	// nobody holding the seat having answered: the note is lost.
	NoteUndelivered NoteDelivery = "undelivered"
	// NoteUnknown is the tenure found handed back already where nobody
	// holding the seat answered: whoever ended it may have kept the note.
	NoteUnknown NoteDelivery = "unknown"
	// NoteNone is a hand-back with no note.
	NoteNone NoteDelivery = "none"
)

// NoteDeliveries is every value a hand-back's 200 says of its note.
func NoteDeliveries() []NoteDelivery {
	return []NoteDelivery{NoteDelivered, NoteUndelivered, NoteUnknown, NoteNone}
}

// Valid reports whether d is a value a hand-back's 200 says.
func (d NoteDelivery) Valid() bool { return slices.Contains(NoteDeliveries(), d) }

// handBackBody is a hand-back's body: the tenure, named as a renewal names
// it, what the person says they did, and their note to the agent.
type handBackBody struct {
	LaunchID uuid.UUID              `json:"launch_id"`
	Take     uuid.UUID              `json:"take"`
	Epoch    int64                  `json:"epoch"`
	Result   browser.HandBackResult `json:"result"`
	Note     string                 `json:"note" untrusted:"fence"`
}

// handedBack is a hand-back's 200: what became of its note.
type handedBack struct {
	Note NoteDelivery `json:"note"`
}

// serveHandBack hands the caller's own live tenure of the path's run back to
// the agent, saying what they did, with their note: the package doc's
// "Handing it back", in its order.
func (s *Service) serveHandBack(w http.ResponseWriter, r *http.Request) {
	p, ok := signedInPerson(w, r)
	if !ok {
		return
	}
	turn, ok := turnOf(w, r)
	if !ok {
		return
	}
	var body handBackBody
	if !readHandBackBody(w, r, &body) {
		return
	}
	owner := coord.BrowserControlOwner{Person: p.ID, Credential: p.Via, Take: body.Take}
	g, ok := s.ownTenure(w, r, p, gesture{turn: turn, launch: body.LaunchID, epoch: body.Epoch,
		result: body.Result, noted: body.Note != ""}, owner)
	if !ok {
		return
	}
	// SEEN THROUGH APART FROM THE REQUEST from the ask on: the holder may
	// carry it out whether or not the caller waits for the answer, so this
	// node hears what it did, ends the tenure itself where nobody did, and
	// records the end, within the ask's budget and the store's own bounds.
	// The ask's one error is its ctx ending, which this one never does: an
	// ask that heard nothing is settled as silence is.
	ctx := context.WithoutCancel(r.Context())
	heard, _ := s.o.Inputs.Ask(ctx, control.Input{Seat: g.agent, Turn: turn.String(), Launch: g.launch,
		Owner: owner, Epoch: g.epoch, HandBack: control.HandBack{Result: body.Result, Note: body.Note}})
	switch {
	case heard.Answered && (heard.Result == control.InputDelivered || heard.Result == control.InputNone):
		// THE HOLDER'S OWN COMPARE-AND-SET ENDED THE TENURE, this gesture's
		// change, told after its record whether or not the caller still waits.
		s.recordRead(ctx, g, owner)
		s.tell(g.launch, true)
		s.noteSaid(w, body, NoteDelivered)
	case heard.Answered && heard.Result == control.InputControlNotHeld:
		notHeld(w, tenureEnd(s.recordRead(ctx, g, owner), owner, g.epoch))
	case heard.Answered && (heard.Result == control.InputUnavailable || heard.Result == control.InputUndeclared):
		log.WarnContext(ctx, "executor_browser_hand_back_unavailable", "turn_id", turn.String(),
			"launch_id", g.launch.String(), "node", heard.Node, "result", string(heard.Result), "why", heard.Why)
		httpjson.Unavailable(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(controlRetry))
	case heard.Answered && heard.Result == control.InputInvalid:
		log.ErrorContext(ctx, "executor_browser_hand_back_invalid", "turn_id", turn.String(),
			"launch_id", g.launch.String(), "node", heard.Node, "why", heard.Why)
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
	default:
		s.handBackHere(ctx, w, g, owner, body, heard)
	}
}

// handBackHere ends the tenure `handed_back` from this node, where nobody
// holding the seat was heard carrying the hand-back out: nobody holds it, its
// lease could not be read, its holder was silent, said moved again, holds no
// open job, or could not tell whether its own write landed, keeping nothing
// (control.InputUnsettled). A write that ended it lost the note, and is told
// to the views after its record; one that found it handed back already does
// not know what became of it, an answer perhaps lost, and tells nothing, as
// any other end, 409, does not. A write the store did not answer is read
// back, as an end whose answer was lost may have landed, and is 503 only
// where that read finds the tenure not ended.
func (s *Service) handBackHere(ctx context.Context, w http.ResponseWriter, g gesture,
	owner coord.BrowserControlOwner, body handBackBody, heard control.InputHeard) {

	log.InfoContext(ctx, "executor_browser_hand_back_unheard", "turn_id", g.turn.String(),
		"launch_id", g.launch.String(), "holder", heard.Holder, "answered", heard.Answered,
		"result", string(heard.Result), "why", heard.Why,
		"detail", "nobody holding the seat was heard carrying the hand-back out, so this node ends the tenure itself")
	c, ended, err := s.o.Controls.EndBrowserControl(ctx, g.launch, owner, g.epoch, coord.ControlHandedBack)
	if err != nil {
		read, _, readErr := s.o.Controls.BrowserControl(ctx, g.launch)
		if readErr != nil || tenureEnd(read, owner, g.epoch) == "" {
			unavailable(ctx, w, "executor_browser_control_unhanded", err, g.turn.String(), g.launch)
			return
		}
		c, ended = read, false
	}
	s.recordEnd(ctx, g, c, owner)
	s.tell(g.launch, ended)
	switch by := tenureEnd(c, owner, g.epoch); {
	case ended:
		s.noteSaid(w, body, NoteUndelivered)
	case by == coord.ControlHandedBack:
		s.noteSaid(w, body, NoteUnknown)
	default:
		notHeld(w, by)
	}
}

// recordRead reads g's tenure as the store holds it once its holder answered,
// recording its end where a gesture of the caller's ended it: the record
// read, empty where the store could not be read, which is logged.
func (s *Service) recordRead(ctx context.Context, g gesture, owner coord.BrowserControlOwner) coord.BrowserControl {
	c, _, err := s.o.Controls.BrowserControl(ctx, g.launch)
	if err != nil {
		log.ErrorContext(ctx, "executor_browser_control_unaudited", "phase", "handed_back",
			"launch_id", g.launch.String(), "epoch", g.epoch, "error", err.Error(),
			"detail", "the store could not be read once the seat's holder answered, so how the tenure ended "+
				"is not recorded")
		return coord.BrowserControl{}
	}
	s.recordEnd(ctx, g, c, owner)
	return c
}

// noteSaid answers a hand-back 200, saying what became of its note: d, or
// none where it carried none.
func (s *Service) noteSaid(w http.ResponseWriter, body handBackBody, d NoteDelivery) {
	if body.Note == "" {
		d = NoteNone
	}
	httpjson.Write(w, http.StatusOK, handedBack{Note: d})
}

// readHandBackBody reads a hand-back's body: declared JSON, within
// [MaxHandBackBodyBytes], one object of its own fields, naming a job, a take
// and an epoch from 1, a result this build knows and a note of at most
// browser.MaxNoteChars characters once every control character but the line
// feed is stripped, as it then is.
func readHandBackBody(w http.ResponseWriter, r *http.Request, body *handBackBody) bool {
	if !httpjson.DeclaresJSON(r.Header.Get("Content-Type")) {
		httpjson.FailWithFields(w, http.StatusUnsupportedMediaType, httpjson.CodeUnsupportedMediaType,
			httpjson.Detail{"detail": "the body must be declared Content-Type: application/json"})
		return false
	}
	raw, err := httpjson.ReadBody(w, r, MaxHandBackBodyBytes)
	if err != nil {
		httpjson.Refuse(w, err)
		return false
	}
	why, note := "", ""
	switch err := httpjson.DecodeStrict(raw, body); {
	case err != nil:
		why = plainjson.Unreadable("the body", err) + ". Send one JSON object of launch_id, take, epoch, " +
			"result and, if you have one, note"
	case body.LaunchID == uuid.Nil || body.Take == uuid.Nil || body.Epoch < 1:
		why = "launch_id is the job's id and take the take's, UUIDs, and epoch the tenure's, from 1"
	case !body.Result.Valid():
		why = `result is "done" where you did what you took the browser for, else "couldnt"`
	default:
		var short bool
		if note, short = browser.NoteOf(body.Note); !short {
			why = fmt.Sprintf("note runs past its bound of %d characters", browser.MaxNoteChars)
		}
	}
	if why != "" {
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeInvalidBody, httpjson.Detail{"detail": why})
		return false
	}
	body.Note = note
	return true
}
