package queries

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/named"
	"github.com/crewlet/crewlet/internal/store"
)

// MeetRecords is the meets the coordination store keeps, as this surface reads
// them: the two listings and one meet by id. [meet.Store] is the implementation.
type MeetRecords interface {
	// OpenMeets is the sweep's listing; AllMeets keeps the closed ones to
	// their purge, which a read surface needs or a closed meet is unshowable.
	OpenMeets(ctx context.Context) ([]meet.Meet, error)
	AllMeets(ctx context.Context) ([]meet.Meet, error)
	// Get answers [meet.ErrNoMeet] for an id the record does not hold.
	Get(ctx context.Context, id uuid.UUID) (meet.Meet, error)
}

var _ MeetRecords = (*meet.Store)(nil)

// MaxMeets bounds one page of the record. The open set is bounded by the calls
// in flight; the closed set is kept until the purge, a busy company's is
// thousands of meets, and a listing of all of them would page the coordination
// bucket through this process to draw one screen.
const MaxMeets = 200

// meetStates is what `state=` selects.
var meetStates = map[string]func(meet.Meet) bool{
	"open":   meet.Meet.Open,
	"closed": func(m meet.Meet) bool { return !m.Open() },
	"all":    func(meet.Meet) bool { return true },
}

// MeetsAnswer is `meets`: the record's meets, most recently active first.
type MeetsAnswer struct {
	Meets []MeetRow `json:"meets"`
	// Available is false when the record could not be read, which is not "no
	// meets": Note then says why, and State is absent.
	Available bool   `json:"available"`
	State     string `json:"state,omitempty"`
	Truncated bool   `json:"truncated"`
	Note      string `json:"note,omitempty"`
}

// MeetRow is one meet's record as a screen draws it. It holds no words but
// the summary, written redacted (`internal/meet`).
type MeetRow struct {
	ID           string            `json:"id"`
	Summary      string            `json:"summary" untrusted:"name"`
	Work         *named.Ref        `json:"work,omitempty"`
	Depth        int               `json:"depth"`
	Caller       MeetCaller        `json:"caller"`
	Participants []MeetParticipant `json:"participants"`
	Status       string            `json:"status"`
	Budget       int               `json:"budget"`
	Used         int               `json:"used"`
	// ClosedBy is the key of the participant that closed it (its seat's
	// handle, or `<seat>/<turn id>` for a run), empty when the engine did.
	ClosedBy      string     `json:"closed_by"`
	CloseReason   string     `json:"close_reason"`
	OutcomePosted *named.Ref `json:"outcome_posted,omitempty"`
	OpenedAt      string     `json:"opened_at"`
	LastAt        string     `json:"last_at"`
	ClosedAt      string     `json:"closed_at"`
}

// MeetCaller is who called the meet, and whom its run works for.
type MeetCaller struct {
	Seat     string `json:"seat"`
	TurnID   string `json:"turn_id"`
	LaunchID string `json:"launch_id"`
	WorksFor string `json:"works_for"`
}

// MeetParticipant is one called seat, or one run of the caller's seat, with a
// seat's answer to the outcome folded in from the record's confirmations: a
// run gives none (meet.ErrRunAnswers).
type MeetParticipant struct {
	Seat string `json:"seat"`
	// Run is a run participant's turn id, empty for a seat's own place.
	Run    string `json:"run"`
	Needed bool   `json:"needed"`
	State  string `json:"state"`
	How    string `json:"how"`
	Reason string `json:"reason"`
	At     string `json:"at"`
	// Waiting is `held` while its run holds a wait on the meet, `parked`
	// while it is parked on one, and empty otherwise.
	Waiting   string `json:"waiting"`
	TurnID    string `json:"turn_id"`
	LaunchID  string `json:"launch_id"`
	Verdict   string `json:"verdict"`
	VerdictAt string `json:"verdict_at"`
}

// MeetAnswer is `meet{id}`: one meet's record and what crossed it.
type MeetAnswer struct {
	// Meet is nil when the record holds no such meet; its rows may outlive
	// it (kept 30 days against the record's 7), and are answered all the same.
	Meet      *MeetRow `json:"meet"`
	Available bool     `json:"available"`
	Note      string   `json:"note,omitempty"`
	// Messages are oldest first, in the meet's own order (`seq`).
	Messages   []MeetMessage   `json:"messages"`
	Objections []MeetObjection `json:"objections"`
	Outcome    string          `json:"outcome" untrusted:"fence"`
	// Cut is true when the log held more of the meet than one read carries.
	Cut      bool              `json:"cut"`
	Coverage eventfan.Coverage `json:"coverage"`
}

// MeetMessage is one message of a meet, as its audit row recorded it.
type MeetMessage struct {
	Seq int    `json:"seq"`
	At  string `json:"at"`
	// From is the key of the participant that wrote it (as ClosedBy), empty
	// for the engine's own word.
	From string `json:"from"`
	// To is the keys it was addressed to, empty for everyone in the meet.
	To         []string `json:"to"`
	Words      string   `json:"words" untrusted:"fence"`
	AsksAnswer bool     `json:"asks_answer"`
	Closing    bool     `json:"closing"`
	EventID    string   `json:"event_id"`
	TurnID     string   `json:"turn_id"`
}

// MeetObjection is a seat's objection to the outcome, with its reason, which
// only its `meet_confirmed` row holds.
type MeetObjection struct {
	Seat   string `json:"seat"`
	Reason string `json:"reason" untrusted:"fence"`
	At     string `json:"at"`
}

// meets answers the record's meets, by state and by seat.
//
// `available` is the load-bearing field: a record this node could not read is
// said so, never answered as a company with no meets.
func (s Sources) meets(ctx context.Context, p Params) (any, error) {
	state := cmp.Or(p.String("state"), "open")
	keep, known := meetStates[state]
	if !known {
		return nil, badParams("state", state, slices.Sorted(maps.Keys(meetStates)))
	}
	seat := strings.TrimSpace(p.String("seat"))
	read := s.Meets.OpenMeets
	if state != "open" {
		read = s.Meets.AllMeets
	}
	all, err := read(ctx)
	if err != nil {
		//nolint:nilerr // A read for a screen: the failure is the answer's own note.
		return MeetsAnswer{Meets: []MeetRow{}, Note: err.Error()}, nil
	}
	rows := make([]MeetRow, 0, len(all))
	for _, m := range all {
		// The caller is the record's first participant, and a run joins only
		// its caller's meet, so a seat is matched by its own key alone.
		if _, in := m.Participant(seat); keep(m) && (seat == "" || in) {
			rows = append(rows, meetRow(m))
		}
	}
	// Most recently active first, cut after the sort so a page is the newest N.
	slices.SortStableFunc(rows, func(a, b MeetRow) int { return cmp.Compare(b.LastAt, a.LastAt) })
	limit := Clamp(p.Int("limit", 0), MaxMeets, MaxMeets)
	truncated := len(rows) > limit
	if truncated {
		rows = rows[:limit]
	}
	return MeetsAnswer{Meets: rows, Available: true, State: state, Truncated: truncated}, nil
}

// meetByID answers one meet's record and every row the log holds of it.
//
// TWO SOURCES, answered apart: a record that could not be read is
// `available: false` beside whatever rows the log gave, and one it does not
// hold is `meet: null` beside them, so a purged meet's words stay readable.
func (s Sources) meetByID(ctx context.Context, p Params) (any, error) {
	id, err := uuid.Parse(strings.TrimSpace(p.String("id")))
	if err != nil {
		return nil, fmt.Errorf("%w: the id parameter is a meet's id", ErrBadParams)
	}
	ans := MeetAnswer{Available: true, Messages: []MeetMessage{}, Objections: []MeetObjection{}}
	switch m, readErr := s.Meets.Get(ctx, id); {
	case errors.Is(readErr, meet.ErrNoMeet):
	case readErr != nil:
		ans.Available, ans.Note = false, readErr.Error()
	default:
		row := meetRow(m)
		ans.Meet = &row
	}
	detail, coverage, err := s.Events.Meet(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("queries: read meet %s's events: %w", id, err)
	}
	ans.Cut, ans.Coverage = detail.Cut, coverage
	for _, rec := range detail.Rows {
		if err := ans.add(rec); err != nil {
			return nil, fmt.Errorf("queries: decode meet %s's event %s: %w", id, rec.ID, err)
		}
	}
	return ans, nil
}

// add files one of the meet's rows: a message, an objection or the outcome.
// The rest (the call, joins, leaves) are the record's to state.
func (a *MeetAnswer) add(rec store.EventRecord) error {
	at := isoOrEmpty(rec.Time)
	switch rec.Type {
	case types.MeetMessageSent{}.EventType():
		var e types.MeetMessageSent
		if err := json.Unmarshal(rec.Payload, &e); err != nil {
			return err
		}
		a.Messages = append(a.Messages, MeetMessage{
			Seq: e.Seq, At: at, From: e.Sender, To: nonNil(e.To), Words: e.Content,
			AsksAnswer: e.AsksAnswer, Closing: e.Closing, EventID: rec.ID, TurnID: e.TurnID,
		})
	case types.MeetConfirmed{}.EventType():
		var e types.MeetConfirmed
		if err := json.Unmarshal(rec.Payload, &e); err != nil {
			return err
		}
		if e.Verdict == string(meet.VerdictObject) {
			a.Objections = append(a.Objections, MeetObjection{Seat: e.Seat, Reason: e.Reason, At: at})
		}
	case types.MeetClosed{}.EventType():
		var e types.MeetClosed
		if err := json.Unmarshal(rec.Payload, &e); err != nil {
			return err
		}
		a.Outcome = e.Outcome
	case types.MeetOutcomePosted{}.EventType():
		var e types.MeetOutcomePosted
		if err := json.Unmarshal(rec.Payload, &e); err != nil {
			return err
		}
		// THE RECORD SAYS WHERE, and the row what a line names the place by.
		if a.Meet != nil && a.Meet.OutcomePosted != nil && e.On.Text != "" &&
			a.Meet.OutcomePosted.Kind == e.On.Kind && a.Meet.OutcomePosted.ID == e.On.ID {
			a.Meet.OutcomePosted.Text = e.On.Text
		}
	}
	return nil
}

// meetRow is the record as the wire carries it: the one place this surface
// reads the record's fields.
func meetRow(m meet.Meet) MeetRow {
	verdicts := make(map[string]meet.Confirmation, len(m.Confirmations))
	for _, c := range m.Confirmations {
		verdicts[c.Seat] = c
	}
	parts := make([]MeetParticipant, 0, len(m.Participants))
	for _, p := range m.Participants {
		var v meet.Confirmation
		if p.Run == "" {
			v = verdicts[p.Seat]
		}
		parts = append(parts, MeetParticipant{
			Seat: p.Seat, Run: p.Run, Needed: p.Needed, State: string(p.State), How: string(p.How),
			Reason: string(p.Reason), At: isoOrEmpty(p.At), Waiting: waitingOf(p.Waiting),
			TurnID: p.TurnID, LaunchID: p.LaunchID, Verdict: string(v.Verdict), VerdictAt: isoOrEmpty(v.At),
		})
	}
	status := "closed"
	if m.Open() {
		status = "open"
	}
	worksFor := ""
	if m.WorkingFor != nil {
		worksFor = m.WorkingFor.Seat
	}
	return MeetRow{
		ID: m.ID.String(), Summary: m.Summary, Work: placeOf(m, &m.Work), Depth: m.Depth,
		Caller:       MeetCaller{Seat: m.Caller.Seat, TurnID: m.Caller.TurnID, LaunchID: m.Caller.LaunchID, WorksFor: worksFor},
		Participants: parts, Status: status, Budget: m.Budget, Used: m.Used,
		ClosedBy: m.ClosedBy, CloseReason: string(m.CloseReason), OutcomePosted: placeOf(m, m.OutcomePosted),
		OpenedAt: isoOrEmpty(m.OpenedAt), LastAt: isoOrEmpty(m.LastAt), ClosedAt: isoOrEmpty(m.ClosedAt),
	}
}

// placeOf is r, an object m names, as a line names it: m's own item by the key
// the meet's turns are charged under, since an id is no word a person knows it
// by.
func placeOf(m meet.Meet, r *meet.Ref) *named.Ref {
	if item := m.WorkItem; item != nil && r != nil && r.Kind == named.WorkItem && r.ID == item.ID {
		ref := named.Item(item.ID, item.Key)
		return &ref
	}
	return refOf(r)
}

// refOf is a record's reference as a line names one, or nil for none. Its
// words are its id: the dashboard asks `references` for a title.
func refOf(r *meet.Ref) *named.Ref {
	if r == nil || r.Kind == "" || r.ID == "" {
		return nil
	}
	return &named.Ref{Kind: r.Kind, ID: r.ID, Text: r.ID}
}

// waitingOf is how a participant's run waits on the meet: a zero Until is a
// park, any other a held call.
func waitingOf(w *meet.Waiting) string {
	switch {
	case w == nil:
		return ""
	case w.Until.IsZero():
		return "parked"
	default:
		return "held"
	}
}
