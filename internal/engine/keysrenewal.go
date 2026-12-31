package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// THE FLEET'S OWN KEYS ARE RENEWED BY THEMSELVES, once the one in use has been for [fleetkeys.Every]. internal/fleetkeys holds the rule by
// which another comes into use. Here is what that goes by, which nodes run and which keys each says that it has ([Engine.keysStatus]), and
// what moves to the new one afterwards.
//
// NOTHING THAT A RENEWAL NEEDS IS KEPT ONLY HERE, so a holder that dies in the middle is followed by one that goes on from the fleet's store.

// fleetKeysDutyName is the fleet singleton that sees to it, on the `worker:{duty}` lease ([Engine.workerDuty]): a node with the company's
// data, in whose rows people's values are. Two at once do no harm ([fleetkeys.Keys.Renew]).
const fleetKeysDutyName = "fleet-keys"

const (
	// fleetKeysLook is how often each such node looks while nothing is under way. A change of the keys ends the wait.
	fleetKeysLook = 30 * time.Second

	// fleetKeysStep is how often the holder looks while a renewal comes nearer, and fleetKeysQuiet how long it may not have before it looks as
	// often as ever: a node says which keys it has as soon as it has read them.
	fleetKeysStep  = time.Second
	fleetKeysQuiet = time.Minute

	// fleetKeysAsk bounds a claim of the duty, and fleetKeysPass a renewal, which is over before the lease of the last claim is.
	fleetKeysAsk  = 10 * time.Second
	fleetKeysPass = 45 * time.Second

	// fleetKeysMoved is how long after a pass that moved what was sealed under an older key the next one looks for more: a node that hadn't
	// heard of the new one yet may have sealed something in between. fleetKeysRetry is how soon one that failed is run again, twice as
	// long after each that fails too, up to fleetKeysRetryMost.
	fleetKeysMoved     = 24 * time.Hour
	fleetKeysRetry     = time.Minute
	fleetKeysRetryMost = time.Hour

	// fleetKeysDutyTTL is three looks, the ratio every singleton here uses.
	fleetKeysDutyTTL = 3 * fleetKeysLook

	// maxResealSaid is how much of what kept values from moving a line of the log takes: past the first few it is the same of each.
	maxResealSaid = 2048
)

// keysRenewal is this node's part in it: the duty while it holds it.
type keysRenewal struct {
	claimedDuty // left to another where [Engine.declinesKeys] says why

	keys   *fleetkeys.Keys
	renews func(ctx context.Context, clock fleettime.Clock, age time.Duration, others othersKeys) ([]fleetkeys.Waiting, error)
	others othersKeys
	clock  func() fleettime.Clock

	// said is what the renewal waited for as of the last look, "" for nothing, since when that was so by this machine's clock, and whether
	// the log has it. waits is the same for its alarm.
	said   string
	since  time.Time
	logged bool
	waits  *atomic.Pointer[keysWait]

	// under is the key that this node seals under, and to the one that whatever is sealed is to move to: "" while another node sees to that,
	// or this one doesn't seal under the one in use. The looks set it, and moves goes by it, beside them: a pass may take its time.
	under  func() string
	to     atomic.Pointer[string]
	reseal func(ctx context.Context) (resealed, error)
	moved  movedKeys

	loop, moves *wakeful
}

// othersKeys answers which keys each other node that runs said last that it has.
type othersKeys = func(ctx context.Context) ([]fleetkeys.Said, error)

// keysWait is what a renewal waits for, and for how long it has.
type keysWait struct {
	past time.Duration
	says string
}

// movedKeys is how far the passes have come that move what is sealed under an older key.
type movedKeys struct {
	to     string    // the key that the last one moved it to
	due    time.Time // when the next one is, by this machine's clock
	failed int       // how many failed in a row
	said   string    // with what, as the log has it
}

// resealed is what one pass moved.
type resealed struct {
	secrets fleetsecrets.Rekeyed
	people  iamdomain.ResealReport
	access  accessdomain.ResealReport
}

// unconfirmed says how many of the records of that pass nobody could confirm: whether what they are about has moved, the next one finds out.
func (r resealed) unconfirmed() error {
	if n := len(r.people.Unknown) + r.access.Unknown; n > 0 {
		return fmt.Errorf("nobody could confirm that %d records arrived, which move people's values and what the access log has", n)
	}
	return nil
}

// startKeysRenewal looks from now on, on every node that may hold the duty.
func (e *Engine) startKeysRenewal(ctx context.Context) {
	if e.backends == nil || e.backends.Keys == nil || e.IdentityKeyring() == nil || e.AccessKeyring() == nil {
		return
	}
	e.keysRenewal = e.keysRenewalHere()
	e.keysRenewal.start(ctx)
}

// keysRenewalHere is this node's part in it, which doesn't look yet.
func (e *Engine) keysRenewalHere() *keysRenewal {
	return &keysRenewal{claimedDuty: claimedDuty{of: fleetKeysDecline, every: fleetKeysLook, declines: e.declinesKeys,
		claim: e.workerDuty(fleetKeysDutyName, fleetKeysDutyTTL), giveBack: e.workerGiveBack(fleetKeysDutyName)},
		keys: e.backends.Keys, renews: e.renewKeys, others: e.keysSaid, clock: e.FleetTime, waits: &e.keysWaits,
		under: e.cipher.ActiveKeyID, reseal: e.resealHere, loop: cmp.Or(e.keysMoved, newWakeful()), moves: newWakeful()}
}

// stopKeysRenewal ends it, waiting out a look and a pass in flight. Nil-safe.
func (e *Engine) stopKeysRenewal() {
	if d := e.keysRenewal; d != nil {
		d.loop.stop()
		d.moves.stop()
		e.keysRenewal = nil
	}
}

// renewKeys is [fleetkeys.Keys.Renew] by this node, for the duty and for whoever asks for another key, and answers whom that waits for.
func (e *Engine) renewKeys(ctx context.Context, clock fleettime.Clock, age time.Duration, others othersKeys) ([]fleetkeys.Waiting, error) {
	did, err := e.backends.Keys.Renew(ctx, clock, age, others)
	e.keyCameIntoUse(ctx, did.InUse)
	return did.Waits, err
}

// keyCameIntoUse puts on record that this node brought the key called id into use, "" where it brought none, AS THE ENGINE'S: somebody may have
// asked for it long before, or nobody.
func (e *Engine) keyCameIntoUse(ctx context.Context, id string) {
	if id == "" {
		return
	}
	operator.Audit(ctx, e.backends.Queue, types.NewFleetKeyActed(types.FleetKeyActed{ActorName: fleetSettingsAuthor.Name,
		ActorKind: string(fleetSettingsAuthor.Kind), Action: types.FleetKeyUse, KeyID: id, Outcome: types.AuditApplied}))
}

// keysSaid is each other node that runs, with what it last said of the fleet's keys ([Engine.keysStatus]).
func (e *Engine) keysSaid(ctx context.Context) ([]fleetkeys.Said, error) {
	others, err := e.othersRunning(ctx, coord.NodeStatusRead{})
	if err != nil {
		return nil, err
	}
	out := make([]fleetkeys.Said, len(others))
	for i, n := range others {
		out[i].Node = n.id
		if is := n.says.Keys; is != nil {
			out[i].Newest, out[i].Store, out[i].Use, out[i].Shut = is.Newest, is.Store, is.Use, is.Shut
		}
	}
	return out, nil
}

// declinesKeys is why this node leaves the renewal to another now, the zero value where it doesn't: a copy that has people's values or the
// access log's words is out of service, or nothing in its file opens the key in use, while that of a node that may hold the duty does.
//
// WHERE NO OTHER CAN, OR NOBODY CAN TELL, IT STAYS HERE: somebody has to say what the renewal waits for.
func (e *Engine) declinesKeys(ctx context.Context) declineReason {
	domains := []string{iamdomain.Domain{}.Name(), accessdomain.Domain{}.Name()}
	if out := copyDeclineReason(ctx, fleetKeysDecline, e.copyOutOfService, domains); out.key != "" {
		return out
	}
	key := e.backends.Keys.Stands().InUse.ID
	if !slices.Contains(e.backends.Keys.Says().Shut, key) {
		return declineReason{}
	}
	others, err := e.othersRunning(ctx, coord.NodeStatusRead{})
	if err != nil {
		return declineReason{}
	}
	var can []words.Said
	for _, n := range others {
		if n.seesToData() && n.says.Keys != nil && !slices.Contains(n.says.Keys.Shut, key) {
			can = append(can, words.Said(n.id))
		}
	}
	if len(can) == 0 {
		return declineReason{}
	}
	return declineReason{key: "shut:" + key, attrs: []any{"reason", "shut", "key", key}, level: slog.LevelInfo, resumed: slog.LevelInfo,
		detail: fmt.Sprintf("nothing in this node's file opens the fleet's key %s, which is in use, and %s can, so it does not hold %s",
			key, words.AndMore(can, namesSaid), fleetKeysDecline.duty),
		resumedDetail: fmt.Sprintf("this node opens the fleet's key in use, or no other one does any more, so it claims %s again",
			fleetKeysDecline.duty)}
}

// start has it look from now on, and as soon as this node has read a change of the keys ([Engine.followKeys]).
func (d *keysRenewal) start(ctx context.Context) {
	said := ""
	d.loop.loop = startLoop(ctx, d.loop.wait, func(ctx context.Context) time.Duration {
		next, err := d.look(ctx)
		if ctx.Err() == nil {
			said = sayFailing(ctx, said, err, "fleet_keys_not_looked_at", "fleet_keys_looked_at_again",
				"the fleet goes on under the key in use until a node can look")
		}
		return next
	})
	d.moves.loop = startLoop(ctx, d.moves.wait, d.move)
}

// look takes one look, and answers when the next is due.
func (d *keysRenewal) look(ctx context.Context) (time.Duration, error) {
	asking, asked := context.WithTimeout(ctx, fleetKeysAsk)
	held, err := d.holds(asking)
	asked()
	if err != nil {
		return fleetKeysLook, err // WHOSE IT IS ISN'T KNOWN, so what this node moves goes on.
	}
	if !held {
		d.movesTo("")
		d.waitsFor(ctx, nil)
		return fleetKeysLook, nil
	}
	err = d.renew(ctx)
	is := d.keys.Stands().InUse.ID
	if is != d.under() {
		is = "" // It can't open that one, and would move everything to an older one.
	}
	d.movesTo(is)
	if d.said != "" && time.Since(d.since) < fleetKeysQuiet {
		return fleetKeysStep, err
	}
	return fleetKeysLook, err
}

// renew takes a renewal that is due as far as it goes now.
func (d *keysRenewal) renew(ctx context.Context) error {
	clock := d.clock()
	if !d.keys.Stands().Due(clock, fleetkeys.Every) {
		d.waitsFor(ctx, nil)
		return nil
	}
	ctx, over := context.WithTimeout(ctx, fleetKeysPass)
	defer over()
	waits, err := d.renews(ctx, clock, fleetkeys.Every, d.others)
	if err != nil {
		return err
	}
	d.waitsFor(ctx, waits)
	return nil
}

// waitsFor keeps whom the renewal waits for, nobody where it waits for none. The log has it once it has stood for a while: each node takes a
// moment.
func (d *keysRenewal) waitsFor(ctx context.Context, nodes []fleetkeys.Waiting) {
	said := make([]words.Said, len(nodes))
	for i, n := range nodes {
		said[i] = words.Said(n.String())
	}
	says := ""
	if len(said) > 0 {
		says = words.AndMore(said, namesSaid)
	}
	if says != d.said {
		d.said, d.since, d.logged = says, time.Now(), false
	}
	if says == "" {
		d.waits.Store(nil)
		return
	}
	if !d.logged && time.Since(d.since) >= fleetKeysQuiet {
		d.logged = true
		log.InfoContext(ctx, "fleet_key_waits", "waits_for", says)
	}
	d.waits.Store(&keysWait{waited(d.keys.Stands(), d.clock()), says})
}

// waited is for how long a renewal has: since the next key was made, and where none could be, since that was due.
func waited(is fleetkeys.Standing, clock fleettime.Clock) time.Duration {
	if is.Next != nil {
		return is.Next.MadeAt.Age(clock)
	}
	return max(is.InUse.UsedSince.Age(clock)-fleetkeys.Every, 0)
}

// keysReading fills the alarm reading with what a renewal of the fleet's keys waits for, on the node that sees to it.
func (e *Engine) keysReading(out *statelog.Reading) {
	if w := e.keysWaits.Load(); w != nil {
		out.KeyWaitsFor, out.KeyWaits = w.past, w.says
	}
}

// movesTo has whatever is sealed move to that key from now on, "" for none.
func (d *keysRenewal) movesTo(key string) {
	if was := d.to.Swap(&key); was == nil || *was != key {
		d.moves.wake()
	}
}

// move moves what is sealed under an older key to the one that it is to be under, unless a pass did a while ago, and answers how long until
// the next is due. A KEY THAT COMES INTO USE MEANWHILE is another one to move to, with a pass of its own.
func (d *keysRenewal) move(ctx context.Context) time.Duration {
	to := d.to.Load()
	if to == nil || *to == "" {
		d.moved = movedKeys{}
		return fleetKeysMoved
	}
	if left := time.Until(d.moved.due); d.moved.to == *to && left > 0 {
		return left
	}
	if d.moved.to != *to {
		d.moved.to, d.moved.failed = *to, 0
	}
	did, err := d.reseal(ctx)
	if ctx.Err() != nil {
		return 0
	}
	err = errors.Join(err, did.unconfirmed())
	if len(did.secrets.Moved)+did.secrets.EngineKeys+did.people.Values+did.access.Commands+did.access.Verdicts > 0 {
		log.InfoContext(ctx, "secrets_rekeyed", "key_id", *to, "moved", did.secrets.Moved, "engine_keys_moved", did.secrets.EngineKeys,
			"identity_people", len(did.people.People), "identity_values", did.people.Values,
			"access_commands", did.access.Commands, "access_verdicts", did.access.Verdicts)
	}
	again := fleetKeysMoved
	if err != nil {
		err = errors.New(coord.FitText(err.Error(), maxResealSaid))
		d.moved.failed++
		again = backoff.Doubling(d.moved.failed, fleetKeysRetry, fleetKeysRetryMost)
	}
	d.moved.said = sayFailing(ctx, d.moved.said, err, "secrets_rekey_incomplete", "secrets_rekey_complete",
		"what is named here stays under the older key that it is sealed under, which the fleet keeps")
	d.moved.due = time.Now().Add(again)
	return again
}

// resealHere moves all that can be moved to the key that this node seals under. A PART THAT FAILS KEEPS NO OTHER FROM MOVING.
func (e *Engine) resealHere(ctx context.Context) (out resealed, err error) {
	var secrets, people, access error
	out.secrets, secrets = fleetsecrets.New(e.backends.Fleet, e.cipher).Rekey(ctx)
	out.people, people = e.IdentityKeyring().Reseal(ctx)
	out.access, access = e.AccessKeyring().Reseal(ctx)
	return out, errors.Join(secrets, people, access)
}
