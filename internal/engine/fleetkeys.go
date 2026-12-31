package engine

import (
	"context"
	"errors"
	"fmt"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleetkeys"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/words"
)

// THE FLEET'S OWN KEYS are what this node seals and signs under ([fleetkeys]). It reads them with the keys in its file as it opens
// its stores, before anything is sealed, signed or opened, and hears of each that is made from then on.

// ErrKeysLost reports a fleet that has something under its keys, and none of them.
var ErrKeysLost = errors.New("engine: none of the fleet's keys is left")

// openKeys has out go by the fleet's keys, as the node called id that b configures. Its coordination store and its database are
// open, and js is the broker's.
//
// ONE WINDOW FOR ALL THAT IT ASKS, as for the buckets before it ([attachCoordination]): how much that is grows with the keys there
// are, and in a new fleet with the logs that are looked for.
func openKeys(ctx context.Context, b *config.Bootstrap, id string, out *Backends, js natsjs.JetStream) error {
	file, err := keysIn(b)
	if err != nil {
		return err
	}
	clustered := jsprovision.Clustered(clusteredStream(b))
	ctx, cancel := context.WithTimeout(ctx, clustered.SequenceBudget())
	defer cancel()
	out.Keys, err = fleetkeys.Open(ctx, fleetkeys.Config{Records: out.Fleet, Copy: fleetkeys.NewCopy(out.Store), File: file, Node: id,
		New: func(ctx context.Context) error { return newFleet(ctx, clustered.Timing(), out.Fleet, js) }})
	if err != nil {
		return fmt.Errorf("engine: the fleet's keys: %w", err)
	}
	return nil
}

// newFleet refuses a fleet that has something under its keys already: what it activated, a secret, or a log, each of which a node
// makes only once it has the keys.
//
// ASKED ONLY WHERE THE NODE HAS NO KEY AT ALL, so a fleet that lost all of its keys and kept its logs isn't refused at a node that a
// command gave a company, and with it a key, before its first start. A key that no use names can't be told from one whose node
// stopped before it wrote the use down, and that one may be all that is left of the fleet's.
func newFleet(ctx context.Context, at jsprovision.Timing, fleet coord.Fleet, js natsjs.JetStream) error {
	var has []words.Said
	_, active, err := fleet.Target(ctx)
	if err != nil {
		return fmt.Errorf("read the activation pointer: %w", err)
	}
	if active {
		has = append(has, "a company")
	}
	kept, err := fleet.SecretValues(ctx)
	if err != nil {
		return fmt.Errorf("read the company's secrets: %w", err)
	}
	if len(kept) > 0 {
		has = append(has, words.Said(words.Count(len(kept), "secret", "secrets")))
	}
	logs := 0
	for _, name := range registeredStreams() {
		_, err := jsapi.SettingsOf(ctx, at, js, name)
		switch {
		case err == nil:
			logs++
		case !jsprovision.StreamAbsent(err):
			return fmt.Errorf("look for the stream %s: %w", name, err)
		}
	}
	if logs > 0 {
		has = append(has, words.Said(words.Count(logs, "log", "logs")))
	}
	if len(has) == 0 {
		return nil
	}
	return fmt.Errorf("%w: its broker has %s, which no new key would open. Start a node that ran before, which puts them back from "+
		"its own database, or restore a backup", ErrKeysLost, words.And(has))
}

// followKeys has this node go by each change of them from now on, until [Engine.stopFollowingKeys], say which of them it has as soon as it has
// read them, and look then whether a renewal goes on, where it sees to that ([keysRenewal]).
//
// WHOEVER IS IN IS DECIDED AGAIN THEN: a page that is open was let in once, as it opened, and by a key that may have ended since.
func (e *Engine) followKeys(ctx context.Context) {
	keys, fleet, moved := e.backends.Keys, e.backends.Fleet, newWakeful()
	e.keysMoved = moved
	e.keysFollowed = startRunning(ctx, func(ctx context.Context) {
		keys.Follow(ctx, fleet.WatchFleetKeys, func() {
			e.identityMoved(iamdomain.Moved{Recheck: true})
			e.statusRowsMoved()
			// While it takes no work, its entry among the nodes away says so. ONCE THE START IS OVER, which sets that beside this: until then
			// the entry has it at the next beat.
			if !e.starting() && e.away != nil {
				e.away.wake()
			}
			moved.wake()
		})
	})
}

// keysStatus is which of them this node has, nil where nothing gave it any.
func (e *Engine) keysStatus() *coord.KeysStatus {
	if e.backends == nil || e.backends.Keys == nil {
		return nil
	}
	is := e.backends.Keys.Says()
	return &coord.KeysStatus{Newest: is.Newest, Store: is.Store, Use: is.Use, Shut: is.Shut}
}

// stopFollowingKeys has it go by those that it has from now on. Nil-safe.
func (e *Engine) stopFollowingKeys() {
	if e.keysFollowed != nil {
		e.keysFollowed.stop()
	}
}
