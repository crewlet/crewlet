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

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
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
	// Outcome is where the outcome put to the meet is, absent until one is.
	Outcome *MeetOutcome `json:"outcome,omitempty"`
	// ClosedBy is the key of the participant that closed it on the others (its
	// seat's handle, or `<seat>/<turn id>` for a run), empty when the engine did.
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

// MeetOutcome is the outcome standing in a meet: the number of the message that puts
// it, the key of the participant that did, and when.
type MeetOutcome struct {
	Seq int    `json:"seq"`
	By  string `json:"by"`
	At  string `json:"at"`
}

// MeetParticipant is one called seat, or one run of the caller's seat.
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
	Waiting  string `json:"waiting"`
	TurnID   string `json:"turn_id"`
	LaunchID string `json:"launch_id"`
	// Done is whether it is done with the outcome standing in the meet.
	Done bool `json:"done"`
}

// MeetAnswer is `meet{id}`: one meet's record and what crossed it.
type MeetAnswer struct {
	// Meet is nil when the record holds no such meet; its rows may outlive
	// it (kept 30 days against the record's 7), and are answered all the same.
	Meet      *MeetRow `json:"meet"`
	Available bool     `json:"available"`
	Note      string   `json:"note,omitempty"`
	// Messages are oldest first, in the meet's own order (`seq`).
	Messages []MeetMessage `json:"messages"`
	// Cut is true when the log held more of the meet than one read carries.
	Cut      bool              `json:"cut"`
	Coverage eventfan.Coverage `json:"coverage"`
}

// MeetMessage is one message of a meet, as its audit row recorded it.
type MeetMessage struct {
	Seq int    `json:"seq"`
	At  string `json:"at"`
	// From is the key of the participant that wrote it (as ClosedBy), empty
	// for the engine's own word. Where a person wrote it, whom no participant is,
	// FromKind says so, `human` with their seat's handle and `operator` with the
	// login of one who holds none.
	From     string `json:"from"`
	FromKind string `json:"from_kind,omitempty"`
	// To is whom it was addressed to, by key or a person's name, empty for everyone
	// in the meet.
	To    []string `json:"to"`
	Words string   `json:"words" untrusted:"fence"`
	// Kind is what the message does toward the meet's end, empty for one that only
	// says something ([types.MeetMessageKind]): the last `outcome` is the one that
	// stands, which a purged record no longer names.
	Kind       string `json:"kind"`
	AsksAnswer bool   `json:"asks_answer"`
	EventID    string `json:"event_id"`
	TurnID     string `json:"turn_id"`
}

// meets answers the record's meets, by state and by seat: one seat's to
// whoever reads that seat's trail, and every seat's to an admin
// ([Sources.listedSeat]).
//
// `available` is the load-bearing field: a record this node could not read is
// said so, never answered as a company with no meets.
func (s Sources) meets(ctx context.Context, p Params) (any, error) {
	state := cmp.Or(p.String("state"), "open")
	keep, known := meetStates[state]
	if !known {
		return nil, badParams("state", state, slices.Sorted(maps.Keys(meetStates)))
	}
	seat, principal, err := s.listedSeat(ctx, "meets", p)
	if err != nil {
		return nil, err
	}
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
			rows = append(rows, meetRow(m).as(principal))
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

// meetByID answers one meet's record and every row the log holds of it, to an
// admin and to whoever reads the trail of a seat it names ([Sources.meetFor]).
//
// TWO SOURCES, answered apart: a record that could not be read is
// `available: false` beside whatever rows the log gave, and one it does not
// hold is `meet: null` beside them, so a purged meet's words stay readable.
func (s Sources) meetByID(ctx context.Context, p Params) (any, error) {
	id, err := uuid.Parse(strings.TrimSpace(p.String("id")))
	if err != nil {
		return nil, fmt.Errorf("%w: the id parameter is a meet's id", ErrBadParams)
	}
	ans := MeetAnswer{Available: true, Messages: []MeetMessage{}}
	if err = s.meetFor(ctx, id, &ans); err != nil {
		return nil, err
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

// meetFor reads the record of meet id into ans for the caller, once it is theirs
// to read.
//
// The COMPANY-WIDE trail ([Sources.companyTrail]) reads every meet, whatever
// became of its record. Anybody else is decided on the record, which alone
// names its seats: ONE WHOSE TRAIL THEY READ is enough, since each seat that
// called it or was called reads all of it (`read_meet`), and `meets` lists it
// as that seat's. So a record that is gone refuses them in the same words as a
// meet of nobody they lead, and one that could not be read is unavailable,
// never a refusal.
func (s Sources) meetFor(ctx context.Context, id uuid.UUID, ans *MeetAnswer) error {
	principal, company, err := s.companyTrail(ctx, "meet")
	if err != nil {
		return err
	}
	if !company.Allowed {
		if err = s.maySeekTrail(ctx, principal, "meet", id.String()); err != nil {
			return err
		}
	}
	m, err := s.Meets.Get(ctx, id)
	gone := errors.Is(err, meet.ErrNoMeet)
	if err != nil && !gone {
		if !company.Allowed {
			return fmt.Errorf("%w: the record of meet %s, which names its seats, could not be read: %w",
				ErrUnavailable, id, err)
		}
		ans.Available, ans.Note = false, err.Error()
		return nil
	}
	if !company.Allowed {
		reads, err := s.readsOneOf(ctx, principal, m)
		if err != nil {
			return err
		}
		if !reads {
			return NewRefusal("meet", company)
		}
	}
	if !gone {
		row := meetRow(m).as(principal)
		ans.Meet = &row
	}
	return nil
}

// readsOneOf reports whether principal reads the trail of a seat m names, its
// caller's or one it called. An error is a seat this node cannot decide yet,
// which might be the one, where no other admits.
func (s Sources) readsOneOf(ctx context.Context, principal iam.Principal, m meet.Meet) (bool, error) {
	var undecided error
	for _, p := range m.Participants {
		err := s.mayRead(ctx, principal, authz.ActionSeatTrailRead, p.Seat)
		if err == nil {
			return true, nil
		}
		if errors.Is(err, ErrUnavailable) {
			undecided = err
		}
	}
	return false, undecided
}

// add files one of the meet's rows: a message, or where its outcome was posted. The
// rest (the call, joins, leaves, who is done, the close) are the record's to state.
func (a *MeetAnswer) add(rec store.EventRecord) error {
	at := isoOrEmpty(rec.Time)
	switch rec.Type {
	case types.MeetMessageSent{}.EventType():
		var e types.MeetMessageSent
		if err := json.Unmarshal(rec.Payload, &e); err != nil {
			return err
		}
		a.Messages = append(a.Messages, MeetMessage{
			Seq: e.Seq, At: at, From: e.Sender, FromKind: string(e.SenderKind), To: nonNil(e.To), Words: e.Content,
			Kind: string(e.Kind), AsksAnswer: e.AsksAnswer, EventID: rec.ID, TurnID: e.TurnID,
		})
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
	parts := make([]MeetParticipant, 0, len(m.Participants))
	for _, p := range m.Participants {
		parts = append(parts, MeetParticipant{
			Seat: p.Seat, Run: p.Run, Needed: p.Needed, State: string(p.State), How: string(p.How),
			Reason: string(p.Reason), At: isoOrEmpty(p.At), Waiting: waitingOf(p.Waiting),
			TurnID: p.TurnID, LaunchID: p.LaunchID, Done: m.IsDone(p),
		})
	}
	status := "closed"
	if m.Open() {
		status = "open"
	}
	var outcome *MeetOutcome
	if o := m.Outcome; o != nil {
		outcome = &MeetOutcome{Seq: o.Seq, By: o.By, At: isoOrEmpty(o.At)}
	}
	// Its own work with an outsider's words names the caller itself, and is for nobody.
	worksFor := ""
	if w := m.WorkingFor; w != nil && w.Seat != m.Caller.Seat {
		worksFor = w.Seat
	}
	return MeetRow{
		ID: m.ID.String(), Summary: m.Summary, Work: placeOf(m, &m.Work), Depth: m.Depth,
		Caller:       MeetCaller{Seat: m.Caller.Seat, TurnID: m.Caller.TurnID, LaunchID: m.Caller.LaunchID, WorksFor: worksFor},
		Participants: parts, Status: status, Budget: m.Budget, Used: m.Used, Outcome: outcome,
		ClosedBy: m.ClosedBy, CloseReason: string(m.CloseReason), OutcomePosted: placeOf(m, m.OutcomePosted),
		OpenedAt: isoOrEmpty(m.OpenedAt), LastAt: isoOrEmpty(m.LastAt), ClosedAt: isoOrEmpty(m.ClosedAt),
	}
}

// as is the row as p is shown it: what the meet is about, and where its outcome
// was posted, only where p uses the app the object is in (ADR-0033). A lead reads
// what their agents said whether or not they use Worklet, and a meet is no way
// into it.
func (r MeetRow) as(p iam.Principal) MeetRow {
	for _, ref := range []**named.Ref{&r.Work, &r.OutcomePosted} {
		if *ref != nil && !authz.Shows(p, objectOf((*ref).Kind)) {
			*ref = nil
		}
	}
	return r
}

// objectOf is the kind of object a reference names, as the authority table
// decides who is shown it ([authz.Shows]), or empty where it belongs to no app.
func objectOf(kind named.Kind) authz.ObjectKind {
	switch kind {
	case named.WorkItem:
		return authz.KindTask
	case named.Change:
		return authz.KindChange
	case named.Commit, named.Repository:
		return authz.KindRepository
	case named.Page:
		return authz.KindPage
	case named.Room:
		return authz.KindChannel
	}
	return ""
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
