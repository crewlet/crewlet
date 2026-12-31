package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/prompts"
	"github.com/crewlet/crewlet/internal/agent/runner"
	"github.com/crewlet/crewlet/internal/agent/steer"
	"github.com/crewlet/crewlet/internal/agent/turn"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/keyring"
	"github.com/crewlet/crewlet/internal/meet"
	"github.com/crewlet/crewlet/internal/origin"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/workkey"
)

// A wake handed to a running run: somebody's message about its job's work,
// filed on the run's record as an item of that job ([sandbox.RunNote.Wake]),
// signed in a domain of its own ([SteerWakeDomain]) and opened before use, read
// between the job's steps as a note is but rendered in its writer's fence, and
// recorded worked in the completion ledger once a step read it, so its own
// delivery runs no turn of its own. The sandbox package doc's "A wake joins a
// running run" and ADR-0067's wake amendment hold the decisions.

// steerJoinedNamespace derives the one id every agent_turn_joined record of a
// wake is published under, from the turn and the wake, whatever its outcome
// and whoever reports it, so a wake is reported once; but what follows the
// wake's read under one of its own ([steerHandedBackNamespace],
// [steerStoppedNamespace]): the event stream stores the first of one id alone
// within its window ([queue.EventRepeatWindow]).
var steerJoinedNamespace = uuid.MustParse("6b1f3c2e-9a4d-5e7f-8c1b-2d3e4f5a6b7c")

// steerHandedBackNamespace derives the id of a wake's handed_back record, from
// the turn and the wake, so a hand-back is reported once beside its read.
var steerHandedBackNamespace = uuid.MustParse("0c6d8e2a-4b1f-5a3c-9d7e-1f2a3b4c5d6e")

// steerStoppedNamespace derives the id of a wake's stopped record, as
// [steerHandedBackNamespace] a handed_back one's.
var steerStoppedNamespace = uuid.MustParse("3f9a7c15-6e2d-5b84-a1c3-7d8e9f0a1b2c")

// wakeSealBody is the body a wake's seal covers. A FIXED STRUCT AND NO
// omitempty, so the bytes are a function of the values alone.
type wakeSealBody struct {
	TurnID       string             `json:"turn_id"`
	Job          string             `json:"job"`
	ID           string             `json:"id"`
	Triggers     []string           `json:"triggers"`
	Keys         []string           `json:"keys"`
	By           string             `json:"by"`
	ByKind       string             `json:"by_kind"`
	WorkingFor   string             `json:"working_for"`
	Conversation string             `json:"conversation"`
	Partition    string             `json:"partition"`
	Label        provenance.Label   `json:"label"`
	OwesAnswer   bool               `json:"owes_answer"`
	At           time.Time          `json:"at"`
	Owes         string             `json:"owes"`
	Seen         string             `json:"seen"`
	Title        string             `json:"title" untrusted:"name"`
	On           string             `json:"on" untrusted:"name"`
	Unplaced     bool               `json:"unplaced"`
	Given        bool               `json:"given"`
	HandedOver   bool               `json:"handed_over"`
	Brief        string             `json:"brief"`
	Text         string             `json:"text" untrusted:"fence"`
	Cut          int                `json:"cut"`
	Relation     steer.Relation     `json:"relation"`
	OtherPin     bool               `json:"other_pin"`
	Name         string             `json:"name" untrusted:"name"`
	Platform     string             `json:"platform"`
	Account      string             `json:"account" untrusted:"name"`
	WritesFor    steer.Principal    `json:"writes_for"`
	RunsFor      steer.Principal    `json:"runs_for"`
	Message      string             `json:"message"`
	Earlier      []steer.EarlierRun `json:"earlier"`
	Meet         string             `json:"meet"`
	Seq          int                `json:"seq"`
	MeetSince    int                `json:"meet_since"`

	MeetKind   types.MeetMessageKind    `json:"meet_kind"`
	MeetAwaits types.MeetAwaits         `json:"meet_awaits"`
	Happened   *types.NotificationEvent `json:"happened,omitempty"`
}

// errNoWakeSeal is a wake sealed by run steers built with no wake seal.
var errNoWakeSeal = errors.New("engine: these run steers hold no seal for a wake")

// sealWake is w as a run's record holds it for job, sealed to turnID, job and
// w's id, and measured as the run is shown it ([wakeUnits]): its words held to
// [steer.MaxWakeRunes], and halved again until it fits one wake item both ways
// ([sandbox.MaxWakeItemBytes], [maxWakeItemUnits]), every character cut counted in
// what the run is told is left out ([steer.Wake.Cut]).
func (s *runSteers) sealWake(turnID, job string, w steer.Wake) (_ sandbox.SealedWake, err error) {
	defer origin.Stamp(&err)
	if s.wake == nil {
		return sandbox.SealedWake{}, errNoWakeSeal
	}
	if w.At.IsZero() {
		w.At = s.now()
	}
	runes := []rune(w.Text)
	if over := len(runes) - steer.MaxWakeRunes; over > 0 {
		w.Cut, runes = w.Cut+over, runes[:steer.MaxWakeRunes]
	}
	for {
		w.Text = string(runes)
		body, marshalErr := json.Marshal(wakeSealBody{
			TurnID: turnID, Job: job, ID: w.ID, Triggers: w.Triggers, Keys: w.Keys, By: w.By,
			ByKind: string(w.ByKind), WorkingFor: w.WorkingFor, Conversation: w.Conversation,
			Partition: w.Partition, Label: w.Label, OwesAnswer: w.OwesAnswer, At: w.At.UTC(),
			Owes: w.Owes, Seen: w.Seen, Title: w.Title, On: w.On, Unplaced: w.Unplaced, Given: w.Given,
			HandedOver: w.HandedOver, Brief: w.Brief, Text: w.Text, Cut: w.Cut, Relation: w.Relation,
			OtherPin: w.OtherPin, Name: w.Name, Platform: w.Platform, Account: w.Account,
			WritesFor: w.WritesFor, RunsFor: w.RunsFor,
			Message: w.Message, Earlier: w.Earlier, Meet: w.Meet, Seq: w.Seq, MeetSince: w.MeetSince,
			MeetKind: w.MeetKind, MeetAwaits: w.MeetAwaits, Happened: w.Happened,
		})
		if marshalErr != nil {
			return sandbox.SealedWake{}, fmt.Errorf("engine: sealing wake %s to turn %s: %w", w.ID, turnID,
				marshalErr)
		}
		sealed, units := s.wake.signer.Seal(body), wakeUnits(w)
		if len(sealed) <= sandbox.MaxWakeItemBytes && units <= maxWakeItemUnits || len(runes) == 0 {
			return sandbox.SealedWake{ID: w.ID, Sealed: sealed, Units: units}, nil
		}
		keep := len(runes) / 2
		w.Cut, runes = w.Cut+len(runes)-keep, runes[:keep]
	}
}

// openWake is one sealed wake of a wake item for job on turnID's record,
// opened, and whether it opened: said once where it does not, at WARN where
// this node lacks the key it is sealed under, at ERROR where it does not
// verify or opens as another turn's, job's or wake's.
func (s *runSteers) openWake(turnID, job string, sealed sandbox.SealedWake) (steer.Wake, bool) {
	pair := s.wake
	if pair == nil {
		return steer.Wake{}, false
	}
	raw, verdict := pair.verifier.Open(sealed.Sealed)
	switch verdict {
	case recordseal.Verified:
	case recordseal.KeyUnknown:
		s.warnOnce(turnID, "wake:"+sealed.ID, func() {
			log.Warn("steer_wake_key_unknown", "turn_id", turnID, "wake_id", sealed.ID,
				"held_keys", pair.verifier.KeyIDs(),
				"detail", "the wake is sealed under a key this node does not hold, so it waits until this "+
					"node has it or one that does hands the wake over; "+keyring.Shut)
		})
		return steer.Wake{}, false
	default:
		s.wakeUnverified(turnID, sealed.ID, "the frame does not verify under the key it names")
		return steer.Wake{}, false
	}
	var body wakeSealBody
	if err := json.Unmarshal(raw, &body); err != nil {
		s.wakeUnverified(turnID, sealed.ID, "the sealed body does not decode")
		return steer.Wake{}, false
	}
	if body.TurnID != turnID || body.Job != job || body.ID != sealed.ID {
		s.wakeUnverified(turnID, sealed.ID, fmt.Sprintf("it was sealed as wake %q of job %q of turn %q",
			body.ID, body.Job, body.TurnID))
		return steer.Wake{}, false
	}
	return steer.Wake{ID: body.ID, Triggers: body.Triggers, Keys: body.Keys, By: body.By,
		ByKind: iam.ActorKind(body.ByKind), WorkingFor: body.WorkingFor, Conversation: body.Conversation,
		Partition: body.Partition, Label: body.Label, OwesAnswer: body.OwesAnswer, At: body.At,
		Owes: body.Owes, Seen: body.Seen, Title: body.Title, On: body.On, Unplaced: body.Unplaced,
		Given: body.Given, HandedOver: body.HandedOver, Brief: body.Brief, Text: body.Text, Cut: body.Cut,
		Relation: body.Relation, OtherPin: body.OtherPin, Name: body.Name,
		Platform: body.Platform, Account: body.Account, WritesFor: body.WritesFor, RunsFor: body.RunsFor,
		Message: body.Message, Earlier: body.Earlier, Meet: body.Meet, Seq: body.Seq, MeetSince: body.MeetSince,
		MeetKind: body.MeetKind, MeetAwaits: body.MeetAwaits, Happened: body.Happened,
		HandedBack: sealed.HandedBack != nil, Answered: sealed.Answered}, true
}

// wakeUnverified says once that a wake on turnID's record does not open.
func (s *runSteers) wakeUnverified(turnID, wakeID, why string) {
	s.warnOnce(turnID, "wake:"+wakeID, func() {
		log.Error("steer_wake_unverified", "turn_id", turnID, "wake_id", wakeID, "detail",
			why+"; it is never handed to a model nor recorded worked, and its delivery runs as a turn of its own")
	})
}

// openWakes is every wake of item n that opens, oldest first: none for a note
// or a late call's item.
func (s *runSteers) openWakes(turnID string, n sandbox.RunNote) []steer.Wake {
	if !n.IsWake() {
		return nil
	}
	var out []steer.Wake
	for _, sealed := range n.Wake.Wakes {
		if w, ok := s.openWake(turnID, n.For, sealed); ok {
			out = append(out, w)
		}
	}
	return out
}

// wakeKeyUnknown reports whether a wake item n carries a wake sealed under a
// key this node does not hold ([runSteers.waitsForItsKey]).
func (s *runSteers) wakeKeyUnknown(n sandbox.RunNote) bool {
	if !n.IsWake() {
		return false
	}
	if s.wake == nil {
		return false
	}
	return slices.ContainsFunc(n.Wake.Wakes, func(w sandbox.SealedWake) bool {
		_, verdict := s.wake.verifier.Open(w.Sealed)
		return verdict == recordseal.KeyUnknown
	})
}

// fileWake seals w for job, the job turnID's run works as, and files it on the
// run's record ([sandbox.PendingStore.FileWake]): what the engine's router
// files a wake through. A refusal the store names ([sandbox.ErrWakeClosed],
// [sandbox.ErrWakesSpent], [sandbox.ErrWakeTooLarge]) leaves the wake to a
// turn of its own.
func (s *runSteers) fileWake(ctx context.Context, turnID, job string, w steer.Wake) error {
	sealed, err := s.sealWake(turnID, job, w)
	if err != nil {
		return err
	}
	_, err = s.store.FileWake(ctx, turnID, sandbox.WakeFiling{Launch: job, Wake: sealed, Room: roomOfWake(w), Emails: w.Emails})
	return err
}

// roomOfWake is what of a run's room w may fill: a meet's message its meet's,
// whoever said it, and else the kept part for the requester's and a lead's.
func roomOfWake(w steer.Wake) sandbox.WakeRoom {
	switch {
	case w.InAMeet():
		return sandbox.RoomMeet
	case redirects(w):
		return sandbox.RoomKept
	}
	return sandbox.RoomShared
}

// redirects reports whether w is the word of whom its run works for or of who
// leads its seat, or work another run gave this one, which is shown before anybody
// else's. AN EVENT NEVER IS, whoever caused it: one push can fail ten checks.
func redirects(w steer.Wake) bool {
	return w.HandedOver ||
		w.Happened == nil && (w.Relation == steer.RelationRequester || w.Relation == steer.RelationLead)
}

// maxWakeItemUnits is the most UTF-16 units one wake item's message may take
// ([wakeItemMessage]): the engine's one item bound ([maxLateItemUnits]), so a
// note and a wake always share one answer, and what the store holds an item to
// as it files one, which the line below it checks as it compiles.
const maxWakeItemUnits = maxLateItemUnits

var _ = [1]struct{}{}[maxWakeItemUnits-sandbox.MaxWakeItemUnits]

// A MEET'S WHOLE BUDGET FITS ONE RUN'S RECORD, every message at its widest, which
// this holds as it compiles: a message the record has no room for reaches its run no
// other way. The budget is what its members start with: what people say comes on top
// ([meet.Meet.Steer]), and one past the room is told to its writer as not delivered.
var _ [sandbox.MaxMeetWakeBytes - meet.MessageBudget*sandbox.MaxWakeItemBytes]struct{}

// wakeUnits is how long w is as the run's model is shown it, the longer of the
// two ways its heading places it: in the turn's conversation, or another.
func wakeUnits(w steer.Wake) int {
	b := provenance.NewBoundary()
	return max(executor.UTF16Len(prompts.WakeMessage(w, b, w.Conversation)),
		executor.UTF16Len(prompts.WakeMessage(w, b, "")))
}

// wakeItemMessage is the wakes of one item as the inbox hands them to the
// model of the job they are for, oldest first ([prompts.WakeMessage]), under b
// and naming conversation as the turn's. EVERY ONE IS SHOWN, since the read of
// the item claims every one: the store files no more on it than fit
// [maxWakeItemUnits], and were one ever past that, the longest words are halved
// until it fits, a requester's or a lead's last ([redirects]), every character
// cut counted in its line ([steer.Wake.Cut]).
func wakeItemMessage(wakes []steer.Wake, b provenance.Boundary, conversation string) string {
	wakes = slices.Clone(wakes)
	for {
		shown, longest := make([]string, len(wakes)), -1
		for i, w := range wakes {
			shown[i] = prompts.WakeMessage(w, b, conversation)
			if w.Text != "" && (longest < 0 || shortensFirst(w, wakes[longest])) {
				longest = i
			}
		}
		text := strings.Join(shown, "\n\n")
		if executor.UTF16Len(text) <= maxWakeItemUnits || longest < 0 {
			return text
		}
		w, runes := &wakes[longest], []rune(wakes[longest].Text)
		keep := len(runes) / 2
		w.Cut, w.Text = w.Cut+len(runes)-keep, string(runes[:keep])
	}
}

// shortensFirst reports whether a's words are cut before b's
// ([wakeItemMessage]).
func shortensFirst(a, b steer.Wake) bool {
	if redirects(a) != redirects(b) {
		return redirects(b)
	}
	return len(a.Text) > len(b.Text)
}

// wakesHanded is how many wakes of each wake item of candidates their reader
// hands over, by id, as the record it rendered them from held them: what the
// serve's write pins each item to ([sandbox.HookServe.Wakes]), so a wake that
// joined an item since is never served unseen.
func wakesHanded(candidates []openedNote) map[string]int {
	var out map[string]int
	for _, c := range candidates {
		if !c.held.IsWake() {
			continue
		}
		if out == nil {
			out = map[string]int{}
		}
		out[c.held.ID] = len(c.held.Wake.Wakes)
	}
	return out
}

// wakeWriters is each of wakes' writer as a hook's transcript line names it
// ([executor.HookNote.Writers]): on one line and defused under b, as its
// heading names it, so no name can open a line the session reader takes for
// a heading.
func wakeWriters(wakes []steer.Wake, b provenance.Boundary) []string {
	if len(wakes) == 0 {
		return nil
	}
	out := make([]string, 0, len(wakes))
	for _, w := range wakes {
		out = append(out, prompts.WakeWriter(w, b))
	}
	return out
}

// joinedKey is the completion-ledger key that marks a delivery worked by a turn
// whose run read it as a wake, beside the delivery's own: what tells the drop
// of a joined wake's delivery from any other worked one ([skipJoined]).
func joinedKey(trigger string) string { return workkey.Derive([]string{"wake-joined", trigger}) }

// handedBackKey is the completion-ledger key that says what came first of a
// delivery a run's read claimed: its hand-back (`hand_back_message`), detail the
// run's turn, or its drop as joined, detail [droppedAsJoined]. ONE KEY FOR BOTH,
// since the ledger is create-only: whichever of the two is recorded stands, so a
// hand-back never lets go of a message whose delivery is gone, and dispatch never
// drops one handed back, until [handedBackWorkedKey] says its own turn worked it
// ([Dispatcher.dropWorked]).
func handedBackKey(trigger string) string {
	return workkey.Derive([]string{"wake-handed-back", trigger})
}

// droppedAsJoined is [handedBackKey]'s detail where dispatch dropped the
// delivery first ([Dispatcher.dropJoined]). No turn is named so.
const droppedAsJoined = "dropped-as-joined"

// wasHandedBack reports whether by, a ledger read, says a run handed trigger's
// delivery back before dispatch dropped it.
func wasHandedBack(by map[string]string, trigger string) bool {
	turn, recorded := by[handedBackKey(trigger)]
	return recorded && turn != droppedAsJoined
}

// handedBackWorkedKey is the completion-ledger key that marks a handed-back
// delivery worked by its own turn, so a redelivery runs nothing twice.
func handedBackWorkedKey(trigger string) string {
	return workkey.Derive([]string{"wake-handed-back-worked", trigger})
}

// claim records every wake of wakes, read by a step of ident's run, as worked by
// its turn in the completion ledger: its join mark first ([joinedKey]), then
// every key its deliveries are dropped by ([steer.Wake.Keys]). Record is a
// create, so a claim made again changes nothing. A key the ledger does not
// take is said (steer_wake_unclaimed): that delivery runs as a turn of its
// own, the safe direction, and the ending claims it again. IT MOVES NO
// SEEN-THROUGH MARK (ADR-0120), a completed turn's alone to move: a wake the run's
// record refused can stand below one it took, and the mark would drop it unread.
// One another run handed back still runs its own turn, until this run's turn ends
// with it answered ([runSteers.takenOver]).
func (s *runSteers) claim(ctx context.Context, ident runIdentity, wakes []steer.Wake) {
	if s.completions == nil {
		return
	}
	at := s.now().UTC()
	for _, w := range wakes {
		if w.HandedBack {
			// ITS OWN TURN'S TO WORK: a claim landing after the hand-back marks
			// nothing.
			continue
		}
		keys := make([]string, 0, len(w.Triggers)+len(w.Keys))
		for _, trigger := range w.Triggers {
			keys = append(keys, joinedKey(trigger))
		}
		for _, key := range append(keys, w.Keys...) {
			if err := s.completions.Record(ctx, ident.turn.AgentHandle, key, ident.turn.TurnID, at); err != nil {
				log.WarnContext(ctx, "steer_wake_unclaimed", "turn_id", ident.turn.TurnID, "wake_id", w.ID,
					"error", err.Error(), "detail", "the run read the wake, and the completion ledger did not "+
						"record its delivery worked: that delivery runs as a turn of its own unless the turn's "+
						"ending records it")
				break
			}
		}
	}
}

// joined claims every wake of items, read by a step of ident's run, ON THE PATH
// THAT READ THEM ([runSteers.claim]): a collection parks its run next, which
// lets the seat's inbox go, and a claim still on its way would leave the
// delivery to run a turn of its own. Then it publishes each delivered at its
// item's read off that path ([steer.Joined]). Each within [steerPublishBudget],
// under ctx stripped of its cancellation. THE ONE PUBLISH of a wake read,
// OpenCode's confirmation's and a collection's alike.
func (s *runSteers) joined(ctx context.Context, ident runIdentity, items []openedNote) {
	if len(items) == 0 {
		return
	}
	base := context.WithoutCancel(ctx)
	claiming, claimed := context.WithTimeout(base, steerPublishBudget)
	var wakes []steer.Wake
	for _, item := range items {
		s.claim(claiming, ident, item.wakes)
		for _, w := range item.wakes {
			if !w.HandedBack {
				wakes = append(wakes, w)
			}
		}
	}
	claimed()
	// AND A PERSON'S MESSAGE SHOWN QUEUED BEHIND THE SEAT is handed to the
	// running work now: its line moves to the turn's own (queued.go), and its
	// receipt says the running turn took it.
	if s.handedOver != nil && len(wakes) > 0 {
		s.handedOver(base, ident.turn.AgentHandle, tookWakes{turn: ident.turn.TurnID, as: chatlet.TakenJoined,
			wakes: wakes})
	}
	go func() {
		ctx, cancel := context.WithTimeout(base, steerPublishBudget)
		defer cancel()
		for _, item := range items {
			read := readingOf(*item.held.Read)
			for _, w := range item.wakes {
				if w.HandedBack {
					// A HANDED-BACK ONE was reported by its hand-back.
					continue
				}
				if err := s.publishJoined(ctx, ident, w, item.held.For, types.JoinDelivered, &read,
					read.At); err != nil {
					log.ErrorContext(ctx, "steer_wake_end_unrecorded", "turn_id", ident.turn.TurnID,
						"wake_id", w.ID, "outcome", string(types.JoinDelivered), "error", err.Error(),
						"detail", "the run read the wake, and no record says so")
				}
			}
		}
	}()
}

// publishJoined publishes what became of wake w, handed to job, under the one
// id its records take ([steerJoinedNamespace] and those beside it) and at when.
func (s *runSteers) publishJoined(ctx context.Context, ident runIdentity, w steer.Wake, job string,
	outcome types.JoinOutcome, at *steer.Reading, when time.Time) error {
	if s.pub == nil {
		return nil
	}
	ev := events.New(steer.Joined(ident.turn, w, job, outcome, at), ident.trace)
	namespace := steerJoinedNamespace
	switch outcome {
	case types.JoinHandedBack:
		namespace = steerHandedBackNamespace
	case types.JoinStopped:
		namespace = steerStoppedNamespace
	}
	ev.ID = uuid.NewSHA1(namespace, []byte(ident.turn.TurnID+"/"+w.ID))
	if !when.IsZero() {
		ev.Timestamp = when.UTC()
	}
	ev.Source, ev.Emails = ident.turn.Role, ident.emails.With(w.Emails)
	return s.pub.Publish(ctx, topics.Event(ev.Type), ev)
}

// endWakes reports what became of every wake of items as run's record knows it
// ([sandbox.RunNote.WakeEnd]), at at: a wake read is claimed again, its report
// made as it was read; one unconfirmed or unread is published so, its delivery
// left on the seat's inbox for a turn of its own; one handed back is neither,
// its ledger mark written before the record's ([runSteers.handBack]). An error
// is a publish's, for an ending to retry under the same ids.
func (s *runSteers) endWakes(ctx context.Context, run sandbox.PendingRun, items []sandbox.RunNote,
	at time.Time) error {
	ident := identityOfRun(run)
	for _, n := range items {
		outcome := n.WakeEnd()
		if outcome == "" {
			continue
		}
		wakes := s.openWakes(run.TurnID, n)
		if outcome == types.JoinDelivered {
			s.claim(ctx, ident, wakes)
			continue
		}
		step := servedStep(n)
		for _, w := range wakes {
			if w.HandedBack {
				continue
			}
			if err := s.publishJoined(ctx, ident, w, n.For, outcome, step, at); err != nil {
				return fmt.Errorf("engine: recording what became of wake %s of turn %s: %w", w.ID, run.TurnID, err)
			}
		}
	}
	return nil
}

// servedStep is the step an unconfirmed wake item n was handed over at: its
// live hook serve's, else the last of its serves its session may hold, else
// the step of the job a poll served it to; nil for one nothing served.
func servedStep(n sandbox.RunNote) *steer.Reading {
	if live, ok := n.LiveServe(); ok {
		at := servedAt(live)
		return &at
	}
	for i := len(n.Serves) - 1; i >= 0; i-- {
		if n.Serves[i].MayHold() {
			at := servedAt(n.Serves[i])
			return &at
		}
	}
	if n.Served != "" {
		return &steer.Reading{Phase: types.PhaseExecute, Round: 1, Boundary: types.SteerBoundaryStep,
			Launch: n.Served}
	}
	return nil
}

// wakeItems is every wake item of notes, read or not.
func wakeItems(notes []sandbox.RunNote) []sandbox.RunNote {
	var out []sandbox.RunNote
	for _, n := range notes {
		if n.IsWake() {
			out = append(out, n)
		}
	}
	return out
}

// wakesEnded reports the wakes of a job a relaunch replaced that no step read
// ([sandbox.CoordinatorOptions.WakesEnded]), off the launch's path within
// [steerPublishBudget], at the instant the relaunch's write landed: a report
// lost is said (steer_wake_end_unrecorded), and the wake's delivery runs as a
// turn of its own all the same.
func (s *runSteers) wakesEnded(ctx context.Context, run sandbox.PendingRun, wakes []sandbox.RunNote) {
	if s == nil || len(wakes) == 0 {
		return
	}
	base := context.WithoutCancel(ctx)
	go func() {
		ctx, cancel := context.WithTimeout(base, steerPublishBudget)
		defer cancel()
		if err := s.endWakes(ctx, run, wakes, run.UpdatedAt); err != nil {
			log.WarnContext(ctx, "steer_wake_end_unrecorded", "turn_id", run.TurnID, "error", err.Error(),
				"detail", "a relaunch removed the wakes the job before it never read, and no record says "+
					"what became of them; each delivery runs as a turn of its own all the same")
		}
	}()
}

// endedWakes is every wake item of run's record as its ending reports it: one a
// brief read whose job never started was handed to nobody
// ([sandbox.PendingRun.BriefNeverRan]), so it is as it stood before.
func endedWakes(run sandbox.PendingRun) []sandbox.RunNote {
	out := wakeItems(run.Steer.Notes)
	for i, n := range out {
		if run.BriefNeverRan(n) {
			out[i].Read = nil
		}
	}
	return out
}

// briefedWakes reports delivered the meets' messages the brief of run's next job
// told, items by id, once that job started: their one record, as a step's read is
// ([runSteers.joined]). run is the record the brief was built from.
func (s *runSteers) briefedWakes(ctx context.Context, run sandbox.PendingRun, launch string, round int,
	items []string) {
	if s == nil || len(items) == 0 {
		return
	}
	var told []openedNote
	for _, n := range run.Steer.Notes {
		if !slices.Contains(items, n.ID) {
			continue
		}
		n.Read = briefRead(round)
		n.Read.At, n.Read.Launch = s.now().UTC(), launch
		told = append(told, openedNote{held: n, wakes: s.openWakes(run.TurnID, n)})
	}
	s.joined(ctx, identityOfRun(run), told)
}

// carriedWakes is every wake on run's record a session continued from it may
// hold, opened, in the order filed ([runner.Resume.Wakes]): each a step read,
// the turn's whichever job read it, at its read's place, and each its job was
// served and never shown reading, at its serve's; and every meet's message no step
// read, served or not, which the next brief tells ([runner.HeldWake.Item]): its
// delivery was settled as the run took it. Any other never served is left to a turn
// of its own and never told.
func (s *runSteers) carriedWakes(run sandbox.PendingRun) []runner.HeldWake {
	if s == nil {
		return nil
	}
	var out []runner.HeldWake
	for _, n := range run.Steer.Notes {
		end := n.WakeEnd()
		if end == "" || (end == types.JoinUnread && !n.Wake.Meet) {
			continue
		}
		held := runner.HeldWake{Place: n.Place}
		if n.Read == nil && n.Wake.Meet {
			held.Item, held.Unserved = n.ID, end == types.JoinUnread
		}
		if n.Read != nil {
			held.Place, held.Read, held.Restarted = n.Read.Order, true, n.Read.Restarted
			held.ToldSince = n.Read.ToldSince
			if held.Restarted && held.ToldSince == 0 {
				held.Item = n.ID
			}
			held.Hook = n.Read.Boundary == string(types.SteerBoundaryToolBatch) ||
				n.Read.Boundary == string(types.SteerBoundaryFinish)
		}
		for _, w := range s.openWakes(run.TurnID, n) {
			held.Wake = w
			out = append(out, held)
		}
	}
	return out
}

// served is every other conversation run's turn served, in the order its wakes
// were filed ([sandbox.CoordinatorOptions.Served]): the conversation of each
// wake a step read and the run kept, not the run's own, at most
// [executordomain.MaxServed]; a handed-back wake's is its own turn's. Its
// end names them, and each conversation's next turn continues the session the
// turn kept, which holds what the wake said. A wake no step read is left to a
// turn of its own, whose end names it; one this node cannot open is said
// (steer_wake_key_unknown) and its conversation reads its own head.
func (s *runSteers) served(ctx context.Context, run sandbox.PendingRun) []string {
	if s == nil {
		return nil
	}
	var out []string
	for _, n := range run.Steer.Notes {
		if n.WakeEnd() != types.JoinDelivered {
			continue
		}
		for _, w := range s.openWakes(run.TurnID, n) {
			if w.HandedBack || w.Conversation == "" || w.Conversation == run.ConversationKey ||
				slices.Contains(out, w.Conversation) {
				continue
			}
			if len(out) == executordomain.MaxServed {
				log.WarnContext(ctx, "executor_end_served_bounded", "turn_id", run.TurnID, "wake_id", w.ID,
					"detail", "the turn's run read wakes of more conversations than its end names, so this "+
						"wake's conversation reads its own head rather than the session the turn kept")
				continue
			}
			out = append(out, w.Conversation)
		}
	}
	return out
}

// given is the conversation of each message run's seat gave it ([steer.Wake.Given]),
// or another run of the seat did ([steer.Wake.HandedOver]), that waits on its record
// for the job it works as: once a step reads it, it is one run served
// ([runSteers.served]). gaveBack is the conversation of each message run handed back,
// whatever tied the message to it.
func (s *runSteers) given(run sandbox.PendingRun) (given, gaveBack []string) {
	if s == nil {
		return nil, nil
	}
	for _, n := range run.Steer.Notes {
		for _, w := range s.openWakes(run.TurnID, n) {
			switch {
			case w.Conversation == "":
			case w.HandedBack:
				gaveBack = append(gaveBack, w.Conversation)
			case (w.Given || w.HandedOver) && n.Waiting() && n.For == run.LaunchID:
				given = append(given, w.Conversation)
			}
		}
	}
	return given, gaveBack
}

// heldWakes is every wake of run's record that ended as one of ends
// ([sandbox.RunNote.WakeEnd]) and the run has not handed back, as this node opens
// it, in the order they were filed.
func (s *runSteers) heldWakes(run sandbox.PendingRun, ends ...types.JoinOutcome) []steer.Wake {
	var out []steer.Wake
	for _, n := range run.Steer.Notes {
		if !slices.Contains(ends, n.WakeEnd()) {
			continue
		}
		for _, w := range s.openWakes(run.TurnID, n) {
			if !w.HandedBack {
				out = append(out, w)
			}
		}
	}
	return out
}

// turnReply is the obligation run's resumed turn answers: the one its turn
// parked with ([resumeReply]), held to every wake a step of the run read as
// well (ADR-3065), each one's own ([steer.Wake.Owes]) held beside the rest
// ([turn.Reply.With]), one per surface or item, so the delivery check and
// the review hold the turn to answering it. A wake no step read, or one the
// run handed back, owes this turn nothing: it runs as a turn of its own. A
// person's note owes none.
func (s *runSteers) turnReply(run sandbox.PendingRun) (turn.Reply, error) {
	reply, err := resumeReply(run)
	if err != nil || s == nil {
		return reply, err
	}
	for _, w := range s.heldWakes(run, types.JoinDelivered) {
		reply = reply.With(turn.ParseReply(w.Owes))
	}
	return reply, nil
}

// joinedTo reads the wakes turnID's run was handed while it works and has not handed
// back ([runner.Config.Joined]), off its record at each call: what [runSteers.turnReply]
// would hold the turn to, were the run over now, and every wake SERVED TOO, whose read
// its session has not shown yet, for its model may answer it only while it works. A
// run with no record was handed none. Nil on an engine that keeps no runs.
func (s *runSteers) joinedTo(turnID string) func(context.Context) ([]steer.Wake, error) {
	if s == nil {
		return nil
	}
	return func(ctx context.Context) ([]steer.Wake, error) {
		run, found, err := s.store.Get(ctx, turnID)
		if err != nil || !found {
			return nil, err
		}
		return s.heldWakes(run, types.JoinDelivered, types.JoinUnconfirmed), nil
	}
}
