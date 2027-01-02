package meet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/named"
)

// Store is the meets' store, on the FLEET's coordination store (package doc,
// "The whole company agrees on it now"). A store that cannot be read is an
// error, never an empty answer: "no meet" refuses a message, and "could not
// read" is a round to retry.
type Store struct{ meets coord.Meets }

// NewStore wraps the fleet's meet records.
func NewStore(meets coord.Meets) *Store { return &Store{meets: meets} }

// Create records a new meet, the record a [Meet.Call] made. An id already
// recorded is a retried write of one call, so it writes nothing and is no
// error: ids are minted per call.
func (s *Store) Create(ctx context.Context, m Meet) error {
	rec, err := toRecord(m)
	if err != nil {
		return err
	}
	if _, err := s.meets.CreateMeet(ctx, rec); err != nil {
		return fmt.Errorf("meet: record meet %s: %w", m.ID, err)
	}
	return nil
}

// Get reads one meet, [ErrNoMeet] where there is none and [coord.ErrMeetUnreadable] where its
// record does not decode.
func (s *Store) Get(ctx context.Context, id uuid.UUID) (Meet, error) {
	rec, found, err := s.meets.Meet(ctx, id)
	if err != nil {
		return Meet{}, fmt.Errorf("meet: read meet %s: %w", id, err)
	}
	if !found {
		return Meet{}, ErrNoMeet
	}
	return fromRecord(rec)
}

// Update writes apply's answer to the stored meet under a compare-and-swap,
// asked again on a conflict, and returns what it wrote: apply is a
// transition, and may be called more than once, each time with the meet as it
// then stands. Its error ([ErrNoChange], [ErrClosed], ...) writes nothing and
// is returned as it is; a meet not there is [ErrNoMeet].
func (s *Store) Update(ctx context.Context, id uuid.UUID, apply func(Meet) (Meet, error)) (Meet, error) {
	var refused error
	rec, found, err := s.meets.UpdateMeet(ctx, id, func(stored coord.Meet) (coord.Meet, error) {
		refused = nil
		m, err := fromRecord(stored)
		if err == nil {
			m, err = apply(m)
		}
		if err != nil {
			refused = err
			return stored, err
		}
		m.ID = id
		return toRecord(m)
	})
	switch {
	case refused != nil && errors.Is(err, refused):
		return Meet{}, refused
	case err != nil:
		return Meet{}, fmt.Errorf("meet: update meet %s: %w", id, err)
	case !found:
		return Meet{}, ErrNoMeet
	}
	return fromRecord(rec)
}

// OpenMeets returns every meet still open, by id.
func (s *Store) OpenMeets(ctx context.Context) ([]Meet, error) {
	recs, err := s.meets.OpenMeets(ctx)
	if err != nil {
		return nil, fmt.Errorf("meet: list the open meets: %w", err)
	}
	return fromRecords(recs, func(Meet) bool { return true })
}

// UnsettledMeets returns every meet open or owing somebody a word, by id.
func (s *Store) UnsettledMeets(ctx context.Context) ([]Meet, error) {
	recs, err := s.meets.UnsettledMeets(ctx)
	if err != nil {
		return nil, fmt.Errorf("meet: list the unsettled meets: %w", err)
	}
	return fromRecords(recs, func(Meet) bool { return true })
}

// AllMeets returns every meet the store still holds, open and closed, by id.
func (s *Store) AllMeets(ctx context.Context) ([]Meet, error) {
	recs, err := s.meets.AllMeets(ctx)
	if err != nil {
		return nil, fmt.Errorf("meet: list the meets: %w", err)
	}
	return fromRecords(recs, func(Meet) bool { return true })
}

// OpenFor returns the open meets seat still takes part in (called or joined)
// through any of its participants, the seat's own or one of its runs', by id:
// what a hold on the seat marks every one of them left in.
func (s *Store) OpenFor(ctx context.Context, seat string) ([]Meet, error) {
	recs, err := s.meets.OpenMeets(ctx)
	if err != nil {
		return nil, fmt.Errorf("meet: list the open meets of %s: %w", seat, err)
	}
	return fromRecords(recs, func(m Meet) bool {
		return slices.ContainsFunc(m.Participants, func(p Participant) bool { return p.Seat == seat && p.State.in() })
	})
}

// Purge deletes the meets closed before cutoff, answering how many; an open
// meet is never purged. The sweep passes now less [Retention].
func (s *Store) Purge(ctx context.Context, cutoff time.Time) (int64, error) {
	n, err := s.meets.PurgeMeets(ctx, cutoff)
	if err != nil {
		return n, fmt.Errorf("meet: purge the meets closed before %s: %w", cutoff.Format(time.RFC3339), err)
	}
	return n, nil
}

// Watch streams the meet as it changes: its state now, then the newest state
// after each write, a state the reader has not taken yet replaced rather than
// queued. A meet not there is [ErrNoMeet]. The channel closes when ctx ends,
// the watch fails or the meet is purged; a closed channel says nothing about
// the meet, and the reader watches it again, which answers for one that is gone.
func (s *Store) Watch(ctx context.Context, id uuid.UUID) (<-chan Meet, error) {
	ctx, cancel := context.WithCancel(ctx)
	updates, err := s.meets.WatchMeet(ctx, id)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("meet: watch meet %s: %w", id, err)
	}
	first, ok := <-updates
	if !ok {
		cause := context.Cause(ctx)
		if cause == nil {
			cause = errors.New("the watch closed before its first state")
		}
		cancel()
		return nil, fmt.Errorf("meet: watch meet %s: %w", id, cause)
	}
	if !first.Found {
		cancel()
		return nil, ErrNoMeet
	}
	m, err := fromRecord(first.Meet)
	if err != nil {
		cancel()
		return nil, err
	}
	out := make(chan Meet, 1)
	out <- m
	go func() {
		defer cancel()
		defer close(out)
		for u := range updates {
			if !u.Found {
				return
			}
			m, err := fromRecord(u.Meet)
			if err != nil {
				continue // passed over: the reader keeps what it last had
			}
			select { // the newest state wins: one not taken yet is replaced
			case <-out:
			default:
			}
			out <- m
		}
	}()
	return out, nil
}

// toRecord is m as the fleet stores it.
func toRecord(m Meet) (coord.Meet, error) {
	item, err := rawOf(m.WorkItem)
	if err != nil {
		return coord.Meet{}, fmt.Errorf("meet: encode meet %s's work item: %w", m.ID, err)
	}
	by, err := rawOf(m.WorkingFor)
	if err != nil {
		return coord.Meet{}, fmt.Errorf("meet: encode whom meet %s works for: %w", m.ID, err)
	}
	rec := coord.Meet{ID: m.ID, Work: refRecord(m.Work), Summary: m.Summary, Conversation: m.Conversation,
		WorkItem: item, Basis: string(m.Basis), WorkingFor: by,
		Caller: coord.MeetCaller(m.Caller), Depth: m.Depth,
		Seq: m.Seq, Budget: m.Budget, Used: m.Used, Steered: m.Steered,
		ClosedBy: m.ClosedBy, CloseReason: string(m.CloseReason),
		OpenedAt: m.OpenedAt, LastAt: m.LastAt, ClosedAt: m.ClosedAt}
	if m.Outcome != nil {
		by := m.indexOf(m.Outcome.By)
		if by < 0 {
			return coord.Meet{}, fmt.Errorf("meet: meet %s's outcome is by %q: %w", m.ID, m.Outcome.By, ErrNotParticipant)
		}
		rec.Outcome = &coord.MeetOutcome{Seq: m.Outcome.Seq, By: by, At: m.Outcome.At}
	}
	if m.OutcomePosted != nil {
		posted := refRecord(*m.OutcomePosted)
		rec.OutcomePosted = &posted
	}
	for _, p := range m.Participants {
		stored := coord.MeetParticipant{Seat: p.Seat, Run: p.Run, Needed: p.Needed, State: string(p.State),
			How:    string(p.How),
			Reason: string(p.Reason), LaunchID: p.LaunchID, TurnID: p.TurnID, Session: p.Session,
			Since: p.Since, Spoke: p.Spoke, Asked: p.Asked, Done: p.Done, Unread: p.Unread, At: p.At}
		if p.ClaimedBy != nil {
			claim := coord.MeetClaim(*p.ClaimedBy)
			stored.ClaimedBy = &claim
		}
		if p.Waiting != nil {
			waiting := coord.MeetWaiting(*p.Waiting)
			stored.Waiting = &waiting
		}
		rec.Participants = append(rec.Participants, stored)
	}
	for _, p := range m.People {
		rec.People = append(rec.People, coord.MeetPerson{Kind: string(p.Kind), Name: p.Name, Spoke: p.Spoke, At: p.At,
			Request: p.Request, Asked: p.Asked, AskedAt: p.AskedAt})
	}
	for _, w := range m.Unsent {
		word, err := m.wordRecord(w)
		if err != nil {
			return coord.Meet{}, err
		}
		rec.Unsent = append(rec.Unsent, word)
	}
	return rec, nil
}

// refRecord is r as the fleet's record holds it, and refOf the reverse: the
// record holds a kind as its code, which coord, below internal/named, cannot
// type.
func refRecord(r Ref) coord.MeetRef { return coord.MeetRef{Kind: string(r.Kind), ID: r.ID} }

func refOf(r coord.MeetRef) Ref { return Ref{Kind: named.Kind(r.Kind), ID: r.ID} }

// fromRecord is the meet the fleet stores. Its codes are read as written, a
// newer build's included; only JSON that does not decode is refused, and an
// outcome of nobody in the meet.
func fromRecord(rec coord.Meet) (Meet, error) {
	m := Meet{ID: rec.ID, Work: refOf(rec.Work), Summary: rec.Summary, Conversation: rec.Conversation,
		Basis: types.WorkItemBasis(rec.Basis), Caller: Caller(rec.Caller), Depth: rec.Depth,
		Seq: rec.Seq, Budget: rec.Budget, Used: rec.Used, Steered: rec.Steered,
		ClosedBy: rec.ClosedBy, CloseReason: CloseReason(rec.CloseReason),
		OpenedAt: rec.OpenedAt, LastAt: rec.LastAt, ClosedAt: rec.ClosedAt}
	if err := decodeRaw(rec.WorkItem, &m.WorkItem); err != nil {
		return Meet{}, fmt.Errorf("meet: meet %s holds a work item this build cannot read: %w: %w", rec.ID,
			coord.ErrMeetUnreadable, err)
	}
	if err := decodeRaw(rec.WorkingFor, &m.WorkingFor); err != nil {
		return Meet{}, fmt.Errorf("meet: meet %s holds whom it works for as this build cannot read it: %w: %w",
			rec.ID, coord.ErrMeetUnreadable, err)
	}
	if rec.OutcomePosted != nil {
		posted := refOf(*rec.OutcomePosted)
		m.OutcomePosted = &posted
	}
	for _, p := range rec.Participants {
		read := Participant{Seat: p.Seat, Run: p.Run, Needed: p.Needed, State: State(p.State),
			How:    How(p.How),
			Reason: Reason(p.Reason), LaunchID: p.LaunchID, TurnID: p.TurnID, Session: p.Session,
			Since: p.Since, Spoke: p.Spoke, Asked: p.Asked, Done: p.Done, Unread: p.Unread, At: p.At}
		if p.ClaimedBy != nil {
			claim := Claim(*p.ClaimedBy)
			read.ClaimedBy = &claim
		}
		if p.Waiting != nil {
			waiting := Waiting(*p.Waiting)
			read.Waiting = &waiting
		}
		m.Participants = append(m.Participants, read)
	}
	for _, p := range rec.People {
		m.People = append(m.People, Person{Kind: iam.ActorKind(p.Kind), Name: p.Name, Spoke: p.Spoke, At: p.At,
			Request: p.Request, Asked: p.Asked, AskedAt: p.AskedAt})
	}
	if o := rec.Outcome; o != nil {
		if o.By < 0 || o.By >= len(m.Participants) {
			return Meet{}, fmt.Errorf("meet: meet %s holds an outcome of its participant %d, of %d: %w: %w", rec.ID, o.By,
				len(m.Participants), coord.ErrMeetUnreadable, ErrNotParticipant)
		}
		m.Outcome = &Outcome{Seq: o.Seq, By: m.Participants[o.By].Key(), At: o.At}
	}
	for _, w := range rec.Unsent {
		m.Unsent = append(m.Unsent, m.wordOf(w))
	}
	return m, nil
}

// fromRecords is every record keep holds, read.
func fromRecords(recs []coord.Meet, keep func(Meet) bool) ([]Meet, error) {
	out := make([]Meet, 0, len(recs))
	for _, rec := range recs {
		m, err := fromRecord(rec)
		if err != nil {
			return nil, err
		}
		if keep(m) {
			out = append(out, m)
		}
	}
	return slices.Clip(out), nil
}

// rawOf is v as JSON, nil for a nil pointer.
func rawOf[T any](v *T) (json.RawMessage, error) {
	if v == nil {
		return nil, nil
	}
	return json.Marshal(v)
}

// decodeRaw reads raw into *into, leaving it nil for none.
func decodeRaw[T any](raw json.RawMessage, into **T) error {
	if len(raw) == 0 {
		return nil
	}
	v := new(T)
	if err := json.Unmarshal(raw, v); err != nil {
		return err
	}
	*into = v
	return nil
}
