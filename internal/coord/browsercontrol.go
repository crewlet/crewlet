package coord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/words"
)

// BrowserControlTTL is how long a person's control of a run's browser lasts
// from each take or renewal ([BrowserControls]): 30 seconds. Its caller renews
// every [BrowserControlRenewEvery], so one lost renewal is survived, the next
// landing with a third to spare, and a closed tab frees the browser within
// half a minute. Two lost in a row are not: the third renewal reaches the
// store at the deadline at best, and a renewal at or past it is refused as
// lapsed. The verbs take a TTL so the contract suite can lapse a short one;
// every caller passes this.
const BrowserControlTTL = 30 * time.Second

// BrowserControlRenewEvery is how often a person's client renews their
// control of a run's browser: a third of [BrowserControlTTL], 10 seconds, the
// cadence its reason is written for. The take's answer hands it to the
// caller, which counts it on its own clock.
const BrowserControlRenewEvery = BrowserControlTTL / 3

// MaxBrowserControlEnds is how many ended tenures a browser control's record
// carries beside its newest: four, as many ends as a run's box keeps untold
// and its model is told of at once, so an end older than four later tenures
// is one nothing downstream still tells. At its worst the record then fits
// [MaxLeaseMetaBytes] (TestABrowserControlAtItsWorstFitsTheLeaseMetaBound).
const MaxBrowserControlEnds = 4

// MaxBrowserControlSpent is how many spent takes a browser control's record
// carries apart from its ends ([BrowserControl.Spent]): twelve, the most that
// leave a quarter of [MaxLeaseMetaBytes] spare at the record's worst, for a
// newer build's keys (TestABrowserControlAtItsWorstFitsTheLeaseMetaBound). A
// duplicate of a spent take is answered its end ([ControlEnded]) while the
// record carries it, and arrives within a proxy's timeouts, a minute or two:
// only a marked hold spends a take, so outrunning that takes twelve holds
// marked and ended in between, far past a person's pace, and no failed ask's
// withdrawn hold counts.
const MaxBrowserControlSpent = 12

// BrowserControlResource names the lease of one executor launch's browser
// control ([ClassBrowserControl]).
func BrowserControlResource(launch uuid.UUID) string {
	return ClassBrowserControl.Resource(launch.String())
}

// BrowserControlLaunch recovers the launch from a browser control's resource.
// It reports false for another class's resource and for a name that is not a
// canonical uuid, for [SeatID]'s reason.
func BrowserControlLaunch(resource string) (uuid.UUID, bool) {
	name, ok := ClassBrowserControl.Name(resource)
	if !ok {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(name)
	if err != nil || id == uuid.Nil || id.String() != name {
		return uuid.Nil, false
	}
	return id, true
}

// BrowserControlEnd is why a tenure of a browser control ended: a closed list,
// so an unknown value read off a newer build's record is a value, not a panic.
// The node that ends a tenure writes its cause into the tombstone its release
// leaves, and the end's instant is the store's stamp on that write; a lapse is
// no write, the store reading it from its own clock at the deadline. Every
// later take carries the launch's [MaxBrowserControlEnds] newest ends forward,
// so how a past epoch ended can be read for at least a TTL and through four
// later tenures: as long as the node holding the seat can still be finding
// out, to tell the model. A generic Release names no cause and reads as
// released; nothing in the engine sends one.
type BrowserControlEnd string

// The ends of a browser control. Every one but [ControlLapsed] is written by
// the node that ends the tenure; a lapse is no write.
const (
	// ControlReleased is the person letting go.
	ControlReleased BrowserControlEnd = "released"
	// ControlHandedBack is the person handing the browser back to the run.
	ControlHandedBack BrowserControlEnd = "handed_back"
	// ControlLapsed is no renewal within the TTL, by the store's clock.
	ControlLapsed BrowserControlEnd = "lapsed"
	// ControlIdle is the person holding it without acting for too long.
	ControlIdle BrowserControlEnd = "idle"
	// ControlJobEnded is the run's job ending under it.
	ControlJobEnded BrowserControlEnd = "job_ended"
	// ControlRevoked is the person refused the browser at a renewal or an act.
	ControlRevoked BrowserControlEnd = "revoked"
)

// BrowserControlEnds are the six.
var BrowserControlEnds = []BrowserControlEnd{
	ControlReleased, ControlHandedBack, ControlLapsed, ControlIdle, ControlJobEnded, ControlRevoked,
}

// Valid reports whether an end is one this build knows.
func (e BrowserControlEnd) Valid() bool { return slices.Contains(BrowserControlEnds, e) }

// Written reports whether a writer may name this end: every one but a lapse,
// which the store reads from its own clock and nobody writes.
func (e BrowserControlEnd) Written() bool { return e.Valid() && e != ControlLapsed }

// CheckBrowserControlEnd refuses an end a writer may not name, before anything
// is sent: a lapse, or a value this build does not know.
func CheckBrowserControlEnd(by BrowserControlEnd) error {
	if by.Written() {
		return nil
	}
	var written []BrowserControlEnd
	for _, e := range BrowserControlEnds {
		if e.Written() {
			written = append(written, e)
		}
	}
	return fmt.Errorf("coord: a browser control cannot be ended as %q: a writer names one of %s, and a "+
		"lapse is the store's to read from its own clock", by, words.Or(written))
}

// BrowserControlOwner is who holds a browser control: a person, through the
// browser session they act in, under one take, a uuid their client mints per
// take gesture. Every tab of one session sends one cookie, so an owner of the
// person and the session alone would hand two tabs one epoch, and the box
// would answer one tab's input from its record of the other's.
type BrowserControlOwner struct {
	Person     uuid.UUID
	Credential string
	Take       uuid.UUID
}

// browserControlOwnerSeparator joins an owner's three parts in its key: none
// of them can hold it (a uuid, `session:` and a uuid, a uuid).
const browserControlOwnerSeparator = "/"

// Key is the owner as its lease names it, the parts joined by a separator none
// of them holds, so a key reads back as one owner: at most 118 characters.
func (o BrowserControlOwner) Key() string {
	return o.Person.String() + browserControlOwnerSeparator + o.Credential +
		browserControlOwnerSeparator + o.Take.String()
}

// Validate refuses an owner that breaks the class's rules, naming the field.
func (o BrowserControlOwner) Validate() error {
	switch {
	case o.Person == uuid.Nil:
		return errors.New("coord: a browser control's Owner.Person is the nil uuid: an owner is a person")
	case !iam.ValidSessionName(o.Credential):
		return fmt.Errorf("coord: a browser control's Owner.Credential %q names no browser session: control "+
			"is a person's own, in a dashboard session, so a credential is `session:<lineage>`", o.Credential)
	case o.Take == uuid.Nil:
		return errors.New("coord: a browser control's Owner.Take is the nil uuid: each take gesture mints one")
	}
	return nil
}

// BrowserControlHolder is who a browser control's owner is to everybody
// watching: the handle of the human seat they act as, the name [iam.ActorFor]
// writes a seated person down by, so a control, the watchers of a browser and
// the audit name a person alike. The record keeps no display name beside it:
// one copied onto a lease goes stale once its person renames themselves, so a
// reader that shows one reads it by this handle. Owner and holder ride the
// lease's Meta beside the launch, the turn and the seat, so a take, a renewal
// and an end each stay one write, and a reader gets them with the tenure.
type BrowserControlHolder struct {
	Seat string
}

// validate refuses a holder whose Seat is no seat handle
// ([iam.ValidSeatHandle]): at most [iam.MaxLogin] bytes of a grammar
// encoding/json writes byte for byte, which bounds the record.
func (h BrowserControlHolder) validate() error {
	if !iam.ValidSeatHandle(h.Seat) {
		return fmt.Errorf("coord: a browser control's Holder.Seat %q is no seat handle: a holder is named by "+
			"the handle of the human seat they act as, iam.ActorFor's name for them", h.Seat)
	}
	return nil
}

// BrowserControlTake is one take of a launch's browser: the launch, its turn
// and its seat, who takes it, and who they are to everybody watching.
type BrowserControlTake struct {
	Launch uuid.UUID
	Turn   uuid.UUID
	Seat   uuid.UUID
	Owner  BrowserControlOwner
	Holder BrowserControlHolder
}

// Validate refuses a take that breaks the record's rules, naming the field: a
// caller's bug, so an error and never a refusal.
func (t BrowserControlTake) Validate() error {
	switch {
	case t.Launch == uuid.Nil:
		return errors.New("coord: a browser control take's Launch is the nil uuid")
	case t.Turn == uuid.Nil:
		return errors.New("coord: a browser control take's Turn is the nil uuid")
	case t.Seat == uuid.Nil:
		return errors.New("coord: a browser control take's Seat is the nil uuid")
	}
	if err := t.Owner.Validate(); err != nil {
		return err
	}
	return t.Holder.validate()
}

// CheckBrowserControlLaunch refuses a launch a caller got wrong: the nil uuid,
// which names no launch.
func CheckBrowserControlLaunch(launch uuid.UUID) error {
	if launch == uuid.Nil {
		return errors.New("coord: a browser control's launch is the nil uuid")
	}
	return nil
}

// CheckBrowserControlTenure refuses a renewal's or an end's arguments a caller
// got wrong, before anything is sent: a launch, a valid owner, a real epoch.
func CheckBrowserControlTenure(launch uuid.UUID, owner BrowserControlOwner, epoch int64) error {
	if err := CheckBrowserControlLaunch(launch); err != nil {
		return err
	}
	if epoch < 1 {
		return fmt.Errorf("coord: a browser control's epoch %d names no tenure: a fencing token starts at 1", epoch)
	}
	return owner.Validate()
}

// BrowserControlTenure is one tenure of a browser control. Both instants are on
// the store's clock and for a person to read: nothing decides by them, as
// nothing decides by [Lease.AcquiredAt]. EndedBy is empty while it is live.
type BrowserControlTenure struct {
	Epoch   int64
	Owner   BrowserControlOwner
	Holder  BrowserControlHolder
	TakenAt time.Time
	EndedBy BrowserControlEnd
	// EndedAt is the instant of the write that ended it, or the deadline that
	// passed for a lapse.
	EndedAt time.Time
	// Answered reports a take of it answered to its caller, or about to be
	// ([BrowserControls]' AnswerBrowserControl): no withdrawal ends it, and
	// once it has ended no take of its owner's begins another ([ControlEnded]).
	Answered bool
}

// Ended reports whether the tenure has ended.
func (t BrowserControlTenure) Ended() bool { return t.EndedBy != "" }

// BrowserControl is one launch's browser control as the store read it, judged
// on the store's clock.
type BrowserControl struct {
	Launch uuid.UUID
	Turn   uuid.UUID
	Seat   uuid.UUID

	// Current is the newest tenure the record holds, live or ended, and nil
	// where it holds none (a take that is minting, or was given back).
	Current *BrowserControlTenure

	// Earlier is the ends carried forward, newest first, at most
	// [MaxBrowserControlEnds].
	Earlier []BrowserControlTenure

	// Spent is the spent takes carried forward, newest first, at most
	// [MaxBrowserControlSpent]: each tenure marked answered that a later take
	// replaced, as it ended. Only a take's answer reads them
	// ([BrowserControl.AnsweredEnd]), so Earlier's bound, the box's, bounds no
	// take, and what a holder tells of an end is unchanged by them.
	Spent []BrowserControlTenure
}

// Held is the tenure holding the browser: Current while it has not ended. It
// reads no clock: the store judged the record as it read it, so this is the
// store's word, as [Holder]'s is.
func (c BrowserControl) Held() (BrowserControlTenure, bool) {
	if c.Current == nil || c.Current.Ended() {
		return BrowserControlTenure{}, false
	}
	return *c.Current, true
}

// Of is how the tenure at epoch stands, live or ended, and false for an epoch
// the record no longer carries as its newest or an end: its spent takes answer
// a take alone ([BrowserControl.Spent]).
func (c BrowserControl) Of(epoch int64) (BrowserControlTenure, bool) {
	if c.Current != nil && c.Current.Epoch == epoch {
		return *c.Current, true
	}
	for _, t := range c.Earlier {
		if t.Epoch == epoch {
			return t, true
		}
	}
	return BrowserControlTenure{}, false
}

// AnsweredEnd is the newest tenure of owner's the record carries that was
// marked answered and has ended, its newest or a spent take, and false where
// it carries none: the end a take of owner's is answered with
// ([ControlEnded]). A take is one gesture, spent once a hold marked for it
// ends, whether or not the 202 the mark preceded reached anybody, which no
// store can tell. A tenure of owner's that ended unmarked (let go by an ask of
// the take, or lapsed before any ask marked it) answered nobody and spends
// nothing.
func (c BrowserControl) AnsweredEnd(owner BrowserControlOwner) (BrowserControlTenure, bool) {
	if c.Current != nil && c.Current.Owner == owner && c.Current.Answered && c.Current.Ended() {
		return *c.Current, true
	}
	for _, t := range c.Spent {
		if t.Owner == owner && t.Answered && t.Ended() {
			return t, true
		}
	}
	return BrowserControlTenure{}, false
}

// BrowserControlTaken is how a take was answered: a closed outcome.
type BrowserControlTaken string

const (
	// ControlTaken is a new tenure, at an epoch above every token the class's
	// counter minted before.
	ControlTaken BrowserControlTaken = "taken"
	// ControlKept is the owner's own live tenure, its epoch kept, so a retried
	// take is one take.
	ControlKept BrowserControlTaken = "kept"
	// ControlHeld is another owner's live tenure, which the answer's Current
	// names.
	ControlHeld BrowserControlTaken = "held"
	// ControlEnded is the owner's own tenure, marked answered and since ended,
	// which the answer's record carries ([BrowserControl.AnsweredEnd]):
	// nothing is taken, whoever holds the browser now, so a take asked again
	// once the hold marked for it is over begins no second one.
	ControlEnded BrowserControlTaken = "ended"
)

// Valid reports whether an outcome is one this build knows.
func (t BrowserControlTaken) Valid() bool {
	return t == ControlTaken || t == ControlKept || t == ControlHeld || t == ControlEnded
}

// BrowserControlOver is a take [BrowserControlTakeMeta] refuses: the record it
// would replace carries End, an answered end of the take's owner's, Control
// being that record as the store judged it, which the store answers the take
// with, [ControlEnded], never as an error. A claim's Meta is computed from the
// record it writes over, before anything is written, so the refusal is
// decided on that record and leaves nothing behind.
type BrowserControlOver struct {
	Control BrowserControl
	End     BrowserControlTenure
}

func (o *BrowserControlOver) Error() string {
	return fmt.Sprintf("coord: a take of launch %s is over: its tenure at epoch %d was answered and ended %s",
		o.Control.Launch, o.End.Epoch, o.End.EndedBy)
}

// BrowserControlRefused is a take's answer where its store refused it for
// another owner's live tenure, from control, the record that refused it:
// ended where that record carries the take's owner's answered end, whoever
// holds the browser now, else held.
func BrowserControlRefused(owner BrowserControlOwner, control BrowserControl) BrowserControlTaken {
	if _, over := control.AnsweredEnd(owner); over {
		return ControlEnded
	}
	return ControlHeld
}

// BrowserControlWrite is one write to a browser control a watch hears: its
// launch, and the epoch of the tenure the write left or ended (zero for a
// record the store removed, as [LeaseWrite.Epoch] says).
type BrowserControlWrite struct {
	Launch uuid.UUID
	Epoch  int64
}

// BrowserControls is a person's control of the browser an executor launch runs,
// certified by one suite (coordtest.RunBrowserControls): a lease per launch
// ([ClassBrowserControl]), taken and renewed by the node serving the person and
// followed by the node holding the seat. A LEASE, not a record of its own: one
// owner at a time by compare-and-set, a fencing epoch, and a lapse the store
// judges on its own clock. A record carrying a deadline its writer stamped, as
// [ModelChecks] does, is judged on its reader's clock, where a 30-second one
// lapses at once or late at skews far inside the two hours a fleet tolerates,
// and a second store-judged expiry would be a second copy of the rule
// (ADR-0008). Every error is UNKNOWN, and the safe direction is CLOSED: a
// control the store could not record is no control, and its caller asks again.
type BrowserControls interface {
	// TakeBrowserControl takes t's launch for its owner, holding it for ttl:
	// taken at a new epoch, kept at the owner's own live one, or held, its
	// Current the other owner's live tenure, read from the record that refused
	// it and never one that is not live. Where the owner holds no live tenure
	// and the record carries an answered end of theirs, it is ended, whoever
	// holds the browser, writing nothing: decided on the record the claim
	// would write over or was refused by, so a take racing that tenure's end
	// is kept or ended, never taken. An end the record no longer carries
	// ([MaxBrowserControlSpent], and its age, as BrowserControl says) is no
	// answer: the take is answered as any other, taken or held.
	TakeBrowserControl(ctx context.Context, t BrowserControlTake, ttl time.Duration) (BrowserControl,
		BrowserControlTaken, error)

	// RenewBrowserControl extends the owner's live tenure at epoch by ttl on the
	// store's clock, answering the record as written; false, with the record
	// read, where that tenure is not live for that owner. A lapse is never renewed.
	RenewBrowserControl(ctx context.Context, launch uuid.UUID, owner BrowserControlOwner, epoch int64,
		ttl time.Duration) (BrowserControl, bool, error)

	// EndBrowserControl ends the owner's live tenure at epoch as by, in one
	// write, answering the record as written; false, with the record read,
	// where that tenure is not live for that owner. A lapse is never written.
	EndBrowserControl(ctx context.Context, launch uuid.UUID, owner BrowserControlOwner, epoch int64,
		by BrowserControlEnd) (BrowserControl, bool, error)

	// AnswerBrowserControl marks the owner's live tenure at epoch answered, a
	// take of it about to be answered to its caller, in one write that holds
	// it for ttl on the store's clock, or in none where it is marked already,
	// answering the record as it then stands; false, with the record read,
	// where that tenure is not live for that owner. Every later write of the
	// tenure keeps the mark, so no withdrawal ends it.
	AnswerBrowserControl(ctx context.Context, launch uuid.UUID, owner BrowserControlOwner, epoch int64,
		ttl time.Duration) (BrowserControl, bool, error)

	// WithdrawBrowserControl ends the owner's live tenure at epoch
	// [ControlReleased] where it is not answered, in one write: a take let go
	// that no ask of it marked answered. False, with the record read, where
	// it is answered or not live for that owner. The mark and this end are
	// each one compare-and-set on the record, so whichever lands first refuses
	// the other, on whichever node each runs.
	WithdrawBrowserControl(ctx context.Context, launch uuid.UUID, owner BrowserControlOwner,
		epoch int64) (BrowserControl, bool, error)

	// BrowserControl reads a launch's record, false where it has none, judging
	// its newest tenure on the store's clock and handing out no deadline. A
	// record, its ends and its spent takes stay readable at least three hours
	// less a TTL after its last write: coord/kv's duty bucket ages a key out
	// three hours after it, and the twin forgets an ended record at that age.
	BrowserControl(ctx context.Context, launch uuid.UUID) (BrowserControl, bool, error)

	// WatchBrowserControls streams the launch of every write to the class made
	// after it returns, until ctx ends or the watch fails and the channel
	// closes: a hint, never an answer, as [Backend.WatchLive] is.
	WatchBrowserControls(ctx context.Context) (<-chan BrowserControlWrite, error)
}

// BrowserControlWrites maps a watch of the class's leases ([Backend.WatchLive])
// to the launches written: every store's WatchBrowserControls. It closes what
// it returns once writes closes or ctx ends, which ends its goroutine.
func BrowserControlWrites(ctx context.Context, writes <-chan LeaseWrite) <-chan BrowserControlWrite {
	out := make(chan BrowserControlWrite)
	go func() {
		defer close(out)
		for w := range writes {
			launch, ok := BrowserControlLaunch(w.Resource)
			if !ok {
				continue
			}
			select {
			case out <- BrowserControlWrite{Launch: launch, Epoch: w.Epoch}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out
}

// BrowserControlGranted is a take's answer where its store granted the lease:
// the control its record holds, live, taken where the grant began a new tenure
// and kept where it kept the owner's own.
func BrowserControlGranted(launch uuid.UUID, lease Lease, fresh bool) (BrowserControl, BrowserControlTaken,
	error) {

	control, err := DecodeBrowserControl(launch, lease.Meta, BrowserControlJudged{
		Epoch: lease.Epoch, TakenAt: lease.AcquiredAt, Live: true,
	})
	switch {
	case err != nil:
		return BrowserControl{}, "", err
	case fresh:
		return control, ControlTaken, nil
	}
	return control, ControlKept, nil
}

// --- the record --------------------------------------------------------------

// BrowserControlJudged is how the store holding a browser control's record
// judged the tenure it holds, on its own clock: what the codec cannot read from
// the record's Meta. Only a store builds one (coord/kv, coord/memory).
type BrowserControlJudged struct {
	// Epoch is the record's fencing token, 0 where it holds no tenure.
	Epoch int64
	// TakenAt is the tenure's start ([Lease.AcquiredAt]).
	TakenAt time.Time
	// Live reports a tenure the store holds live.
	Live bool
	// Lapsed reports one whose deadline passed with its owner still set.
	Lapsed bool
	// At is a lapse's deadline, or else the instant of the write that left the
	// record, which is an end's where the Meta names none.
	At time.Time
}

// The keys of a browser control's record, in its lease's Meta: short, since the
// record crosses on every renewal ([MaxLeaseMetaBytes]). Every value but a flag
// is a JSON string, an epoch included: the stores hand a Meta back as JSON
// decodes it ([Lease.Meta]), and a JSON number would round past 2^53. A flag is
// a JSON boolean, absent while it is false.
const (
	keyLaunch     = "launch"
	keyTurn       = "turn"
	keySeat       = "seat"
	keyTenure     = "tenure"
	keyEarlier    = "earlier"
	keySpent      = "spent"
	keyEpoch      = "epoch"
	keyTakenAt    = "taken_at"
	keyPerson     = "person"
	keyCredential = "credential"
	keyTake       = "take"
	keyHolderSeat = "holder_seat"
	keyEndedBy    = "ended_by"
	keyEndedAt    = "ended_at"
	keyAnswered   = "answered"
)

// BrowserControlTakeMeta is the Meta a take writes over prior, the Meta of the
// record it replaces, whose tenure the store judged as was: the take's own
// tenure, and the tenure prior held carried forward as an end before the ends
// prior carries, the newest [MaxBrowserControlEnds], and where it was marked
// answered as a spent take before the spent takes prior carries, the newest
// [MaxBrowserControlSpent]. A prior carrying an answered end of the take's
// owner's is refused [BrowserControlOver]: the take's gesture is over, and a
// store answers it so. THE RECORD KEEPS THE KEYS IT DOES NOT DECLARE, at every
// level, as every write of it does: each rewrites the record whole, so a build
// that kept only what it declares would strip what a newer one added on its
// first write during a rolling upgrade. So the codec edits the record it is
// handed rather than rebuilding it.
func BrowserControlTakeMeta(t BrowserControlTake, prior map[string]any, was BrowserControlJudged) (map[string]any, error) {
	if err := t.Validate(); err != nil {
		return nil, err
	}
	replaced, err := DecodeBrowserControl(t.Launch, prior, was)
	if err != nil {
		return nil, err
	}
	if end, over := replaced.AnsweredEnd(t.Owner); over {
		return nil, &BrowserControlOver{Control: replaced, End: end}
	}
	meta, err := copyRecord(prior)
	if err != nil {
		return nil, err
	}
	ends, spent, err := carriedEnds(meta, was)
	if err != nil {
		return nil, err
	}
	meta[keyLaunch], meta[keyTurn], meta[keySeat] = t.Launch.String(), t.Turn.String(), t.Seat.String()
	meta[keyTenure] = map[string]any{
		keyPerson: t.Owner.Person.String(), keyCredential: t.Owner.Credential, keyTake: t.Owner.Take.String(),
		keyHolderSeat: t.Holder.Seat,
	}
	setList(meta, keyEarlier, ends)
	setList(meta, keySpent, spent)
	return meta, nil
}

// setList sets meta's list at key, or removes the key for an empty one.
func setList(meta map[string]any, key string, list []any) {
	delete(meta, key)
	if len(list) > 0 {
		meta[key] = list
	}
}

// carriedEnds is the ends and the spent takes a take over meta carries: the
// tenure meta holds as judged, where it ended, before the ends meta carries,
// the newest [MaxBrowserControlEnds], and where it was marked answered before
// the spent takes meta carries, the newest [MaxBrowserControlSpent]. A record
// holding no tenure adds to neither.
func carriedEnds(meta map[string]any, was BrowserControlJudged) (ends, spent []any, err error) {
	if ends, err = listIn(meta, keyEarlier); err != nil {
		return nil, nil, err
	}
	if spent, err = listIn(meta, keySpent); err != nil {
		return nil, nil, err
	}
	if was.Epoch == 0 {
		return ends, spent, nil
	}
	if was.Live {
		return nil, nil, fmt.Errorf("coord: a take replaces no live tenure, and the record holds epoch %d live",
			was.Epoch)
	}
	tenure, err := tenureIn(meta)
	if err != nil {
		return nil, nil, err
	}
	by, at, err := endOf(tenure, was)
	if err != nil {
		return nil, nil, err
	}
	answered, err := flagIn(tenure, keyAnswered)
	if err != nil {
		return nil, nil, err
	}
	tenure[keyEpoch] = strconv.FormatInt(was.Epoch, 10)
	tenure[keyTakenAt] = stamp(was.TakenAt)
	tenure[keyEndedBy], tenure[keyEndedAt] = string(by), stamp(at)
	ends = append([]any{tenure}, ends...)
	if answered {
		spent = append([]any{maps.Clone(tenure)}, spent...)
	}
	return ends[:min(len(ends), MaxBrowserControlEnds)], spent[:min(len(spent), MaxBrowserControlSpent)], nil
}

// BrowserControlEndMeta is meta with its tenure marked ended as by, for the
// tombstone the end's write leaves: the instant is that write's own stamp.
func BrowserControlEndMeta(meta map[string]any, by BrowserControlEnd) (map[string]any, error) {
	if err := CheckBrowserControlEnd(by); err != nil {
		return nil, err
	}
	out, err := copyRecord(meta)
	if err != nil {
		return nil, err
	}
	tenure, err := tenureIn(out)
	if err != nil {
		return nil, err
	}
	tenure[keyEndedBy] = string(by)
	delete(tenure, keyEndedAt)
	return out, nil
}

// BrowserControlAnswerMeta is meta with its tenure marked answered, for the
// write that marks it ([BrowserControls]' AnswerBrowserControl).
func BrowserControlAnswerMeta(meta map[string]any) (map[string]any, error) {
	out, err := copyRecord(meta)
	if err != nil {
		return nil, err
	}
	tenure, err := tenureIn(out)
	if err != nil {
		return nil, err
	}
	tenure[keyAnswered] = true
	return out, nil
}

// BrowserControlKeptEnd is meta with how its tenure ended, as judged, written
// into it, for a write that clears the record's owner and moves its stamp
// without ending anything: a failed claim's give-back over it. Unmarked, a
// lapse would read afterwards as a release, and a lapse's or an end's instant
// as the give-back's; so this is the one place an end's instant is written,
// the moment a later write would move the stamp it was read from. A record
// holding no tenure, or a live one, is left as it is.
func BrowserControlKeptEnd(meta map[string]any, was BrowserControlJudged) (map[string]any, error) {
	if was.Epoch == 0 || was.Live || len(meta) == 0 {
		return meta, nil
	}
	out, err := copyRecord(meta)
	if err != nil {
		return nil, err
	}
	tenure, err := tenureIn(out)
	if err != nil {
		return nil, err
	}
	by, at, err := endOf(tenure, was)
	if err != nil {
		return nil, err
	}
	tenure[keyEndedBy], tenure[keyEndedAt] = string(by), stamp(at)
	return out, nil
}

// DecodeBrowserControl is the browser control launch's record holds: meta, its
// lease's Meta, with its tenure as the store judged it. An error is a record
// this class did not write, which no reader may take for an answer.
func DecodeBrowserControl(launch uuid.UUID, meta map[string]any, was BrowserControlJudged) (BrowserControl, error) {
	c := BrowserControl{Launch: launch}
	if len(meta) == 0 {
		if was.Epoch == 0 {
			return c, nil
		}
		return BrowserControl{}, recordErr("carries nothing at epoch %d", was.Epoch)
	}
	written, err := uuidIn(meta, keyLaunch)
	switch {
	case err != nil:
		return BrowserControl{}, err
	case written != launch:
		return BrowserControl{}, recordErr("names launch %s under %s's key", written, launch)
	}
	if c.Turn, err = uuidIn(meta, keyTurn); err != nil {
		return BrowserControl{}, err
	}
	if c.Seat, err = uuidIn(meta, keySeat); err != nil {
		return BrowserControl{}, err
	}
	if was.Epoch > 0 {
		var current BrowserControlTenure
		if current, err = currentOf(meta, was); err != nil {
			return BrowserControl{}, err
		}
		c.Current = &current
	}
	if c.Earlier, err = endedTenures(meta, keyEarlier); err != nil {
		return BrowserControl{}, err
	}
	if c.Spent, err = endedTenures(meta, keySpent); err != nil {
		return BrowserControl{}, err
	}
	return c, nil
}

// endedTenures decodes the ended tenures meta carries at key, nil for none.
func endedTenures(meta map[string]any, key string) ([]BrowserControlTenure, error) {
	list, err := listIn(meta, key)
	if err != nil {
		return nil, err
	}
	var tenures []BrowserControlTenure
	for _, end := range list {
		t, err := endedTenure(end.(map[string]any))
		if err != nil {
			return nil, err
		}
		tenures = append(tenures, t)
	}
	return tenures, nil
}

// currentOf is the tenure meta holds, at was's epoch and start, ended as judged.
func currentOf(meta map[string]any, was BrowserControlJudged) (BrowserControlTenure, error) {
	tenure, err := tenureIn(meta)
	if err != nil {
		return BrowserControlTenure{}, err
	}
	t := BrowserControlTenure{Epoch: was.Epoch, TakenAt: was.TakenAt.UTC()}
	if t.Owner, t.Holder, err = whoIn(tenure); err != nil {
		return BrowserControlTenure{}, err
	}
	if t.Answered, err = flagIn(tenure, keyAnswered); err != nil {
		return BrowserControlTenure{}, err
	}
	if !was.Live {
		if t.EndedBy, t.EndedAt, err = endOf(tenure, was); err != nil {
			return BrowserControlTenure{}, err
		}
	}
	return t, nil
}

// endOf is how tenure ended, as the store judged it: a lapse at its deadline
// where its owner is still set; otherwise the cause its record names (a
// generic Release names none, which reads as released) at the instant it names,
// or at the write that left the record.
func endOf(tenure map[string]any, was BrowserControlJudged) (BrowserControlEnd, time.Time, error) {
	if was.Lapsed {
		return ControlLapsed, was.At.UTC(), nil
	}
	by, err := stringIn(tenure, keyEndedBy, true)
	if err != nil {
		return "", time.Time{}, err
	}
	at, err := instantIn(tenure, keyEndedAt, true)
	if err != nil {
		return "", time.Time{}, err
	}
	if by == "" {
		by = string(ControlReleased)
	}
	if at.IsZero() {
		at = was.At.UTC()
	}
	return BrowserControlEnd(by), at, nil
}

// endedTenure decodes one end a record carries.
func endedTenure(end map[string]any) (BrowserControlTenure, error) {
	raw, err := stringIn(end, keyEpoch, false)
	if err != nil {
		return BrowserControlTenure{}, err
	}
	t := BrowserControlTenure{}
	if t.Epoch, err = strconv.ParseInt(raw, 10, 64); err != nil || t.Epoch < 1 {
		return BrowserControlTenure{}, recordErr("carries an end at epoch %q", raw)
	}
	if t.Owner, t.Holder, err = whoIn(end); err != nil {
		return BrowserControlTenure{}, err
	}
	if t.Answered, err = flagIn(end, keyAnswered); err != nil {
		return BrowserControlTenure{}, err
	}
	if t.TakenAt, err = instantIn(end, keyTakenAt, false); err != nil {
		return BrowserControlTenure{}, err
	}
	by, err := stringIn(end, keyEndedBy, false)
	if err != nil {
		return BrowserControlTenure{}, err
	}
	t.EndedBy = BrowserControlEnd(by)
	if t.EndedAt, err = instantIn(end, keyEndedAt, false); err != nil {
		return BrowserControlTenure{}, err
	}
	return t, nil
}

// whoIn is the owner and holder a tenure's map names.
func whoIn(tenure map[string]any) (BrowserControlOwner, BrowserControlHolder, error) {
	var (
		o   BrowserControlOwner
		h   BrowserControlHolder
		err error
	)
	if o.Person, err = uuidIn(tenure, keyPerson); err != nil {
		return o, h, err
	}
	if o.Credential, err = stringIn(tenure, keyCredential, false); err != nil {
		return o, h, err
	}
	if o.Take, err = uuidIn(tenure, keyTake); err != nil {
		return o, h, err
	}
	h.Seat, err = handleIn(tenure, keyHolderSeat)
	return o, h, err
}

// tenureIn is the map of the tenure meta holds, which a caller may edit: meta
// is the caller's own copy ([copyRecord]).
func tenureIn(meta map[string]any) (map[string]any, error) {
	tenure, ok := meta[keyTenure].(map[string]any)
	if !ok {
		return nil, recordErr("holds no tenure")
	}
	return tenure, nil
}

// listIn is the tenures meta carries at key, its ends or its spent takes, each
// checked to be a map, and nil for none.
func listIn(meta map[string]any, key string) ([]any, error) {
	raw, ok := meta[key]
	if !ok {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, recordErr("carries %q as %T", key, raw)
	}
	for _, end := range list {
		if _, ok := end.(map[string]any); !ok {
			return nil, recordErr("carries one of %q as %T", key, end)
		}
	}
	return list, nil
}

// stringIn is m's string at key; absent is "" where optional, else an error.
func stringIn(m map[string]any, key string, optional bool) (string, error) {
	raw, ok := m[key]
	switch {
	case !ok && optional:
		return "", nil
	case !ok:
		return "", recordErr("names no %q", key)
	}
	s, isString := raw.(string)
	if !isString {
		return "", recordErr("holds %q as %T", key, raw)
	}
	return s, nil
}

// flagIn is m's flag at key, false where it is absent.
func flagIn(m map[string]any, key string) (bool, error) {
	raw, ok := m[key]
	if !ok {
		return false, nil
	}
	flag, isBool := raw.(bool)
	if !isBool {
		return false, recordErr("holds %q as %T", key, raw)
	}
	return flag, nil
}

// uuidIn is m's uuid at key, which every record names.
func uuidIn(m map[string]any, key string) (uuid.UUID, error) {
	s, err := stringIn(m, key, false)
	if err != nil {
		return uuid.Nil, err
	}
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, recordErr("holds %q as %q, which is no uuid", key, s)
	}
	return id, nil
}

// handleIn is m's seat handle at key, which every tenure names its holder by.
func handleIn(m map[string]any, key string) (string, error) {
	s, err := stringIn(m, key, false)
	if err != nil {
		return "", err
	}
	if !iam.ValidSeatHandle(s) {
		return "", recordErr("holds %q as %q, which is no seat handle", key, s)
	}
	return s, nil
}

// instantIn is m's instant at key, in UTC; absent is the zero instant where
// optional, else an error.
func instantIn(m map[string]any, key string, optional bool) (time.Time, error) {
	s, err := stringIn(m, key, optional)
	if err != nil || s == "" {
		return time.Time{}, err
	}
	at, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, recordErr("holds %q as %q, which is no instant", key, s)
	}
	return at.UTC(), nil
}

// copyRecord is a copy of meta the caller may edit, made through the encoding
// a store writes it in, so nothing of the store's own map is shared and every
// value is the shape a store hands back.
func copyRecord(meta map[string]any) (map[string]any, error) {
	if len(meta) == 0 {
		return map[string]any{}, nil
	}
	raw, err := EncodeLeaseRecord(meta)
	if err != nil {
		return nil, fmt.Errorf("coord: a browser control's record does not encode: %w", err)
	}
	var out map[string]any
	if err = json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("coord: a browser control's record does not decode: %w", err)
	}
	return out, nil
}

// recordErr is a record this class did not write: UNKNOWN to every reader,
// since answering "not held" from it would invite a take of a live control.
func recordErr(format string, args ...any) error {
	return fmt.Errorf("%w: a browser control's record "+format, append([]any{ErrUnavailable}, args...)...)
}
