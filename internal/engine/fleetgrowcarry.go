package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/settingsfile"
)

// THE DATA MOVES WHILE NO ENGINE RUNS, and a server's own start is what moves it: one that finds that it is in the middle of a growth
// ([growNote]) does its part before it opens anything by its old file, and is started anew by the new one. So a crash or a reboot on
// the way needs nobody: the next start finds the same.
//
// THE TWO WAIT, as `crewlet restore -serve` does, and THE KEEPER MOVES: it takes a last backup of the company, once nobody writes any
// more, and restores that onto the three, as `crewlet restore` does.
//
// WHO GOES BACK IS THE KEEPER'S TO SAY, and only for as long as it knows that the restore isn't over ([growEnds]): it goes on with its
// old file then, in the same start. The two go back once its company says so. WHILE IT SAYS NOTHING THEY WAIT: that it is silent can mean
// that the data has moved, and a server which went back then would be one that three count on.

const (
	// growMeets bounds the keeper's wait for the two, which waited a moment ago: a reboot of one fits in, and the company stands
	// still meanwhile.
	growMeets = 5 * time.Minute

	// growAsks is how often a server that waits asks the company whether the growth still stands. Each is one read by a leaf.
	growAsks = 10 * time.Second

	// growAgain is how long one that couldn't wait, as where its port was taken, leaves before it tries again.
	growAgain = 15 * time.Second
)

// What [FleetGrowthPart.At] is told: what becomes of the company's data, or what the server does about it.
const (
	growBacksUp = "a last backup of it is taken"
	growPuts    = "it is put onto the three servers"
	growComes   = "this server waits for it"
)

// FleetGrowthPart is the start of a server that may be in the middle of a growth.
type FleetGrowthPart struct {
	Node     string
	Settings *SettingsFile
	// Boot is what the server goes by until then.
	Boot *config.Bootstrap
	// Backup takes a backup of the company, which this server alone keeps, into dir, while nobody writes to it.
	Backup func(ctx context.Context, dir string) error
	// At is told how far it is, in words that anybody may read.
	At func(doing string)
	// Says is told each line of the restore's own, for the server's log alone: one may name a path or an address.
	Says func(line string)
}

// Carry does this server's part in the growth that it is in the middle of, and nothing where it is in none. moved is that the server goes
// by another settings file now, and is to be started anew. Where it isn't, this start goes on with what it has. An error is that neither
// can be yet.
func (g FleetGrowthPart) Carry(ctx context.Context) (moved bool, err error) {
	note, err := growNoteOf(g.Settings, g.Node)
	if err != nil || note == nil || note.Step == growOver || note.Step == growFails {
		return false, err
	}
	if len(note.New) == 0 {
		return false, fmt.Errorf("engine: %s is in the middle of growth %s, which names no place for the data", g.Node, note.ID)
	}
	if g.Boot.Store.Path == note.New[0] { // It was ended between the two writes of arrives.
		return false, g.ends(note)
	}
	log.WarnContext(ctx, "fleet_growth_carried_on", "node", g.Node, "growth", note.ID, "keeper", note.Keeper, "part", string(note.Step))
	_, _, is, err := g.becomes(note)
	switch {
	case err != nil && note.Step == growEnds:
		return false, fmt.Errorf("engine: the company's data is on three servers now, and %s can't go by what it has to for that: %w", g.Node, err)
	case err != nil:
		return false, g.back(ctx, note, err)
	case note.Keeper == g.Node:
		err = g.moves(ctx, note, is)
	default:
		err = g.waits(ctx, note, is)
	}
	switch {
	case errors.Is(err, errFleetGrowthOff):
		return false, g.back(ctx, note, err)
	case err != nil:
		return false, err
	}
	return true, g.arrives(ctx, note, is)
}

// errFleetGrowthOff is that nothing comes of it, and the server goes on as before.
var errFleetGrowthOff = errors.New("the company goes on as before")

// becomes is the settings file with note's patch over it.
func (g FleetGrowthPart) becomes(note *growNote) (base, text []byte, is *config.Bootstrap, err error) {
	return g.Settings.become(settingsReader{node: g.Node}, func(*config.Bootstrap) (map[string]any, error) { return note.Patch, nil })
}

// moves is the keeper's part: [errFleetGrowthOff] with what it failed by where the company goes on here, and any other error where it has
// moved and the keeper hasn't come after it.
func (g FleetGrowthPart) moves(ctx context.Context, note *growNote, is *config.Bootstrap) error {
	if note.Step != growEnds {
		g.At(growBacksUp)
		// WHAT AN EARLIER START LEFT of one may be half of it.
		err := os.RemoveAll(note.Backup)
		if err == nil {
			err = g.Backup(ctx, note.Backup)
		}
		if err != nil {
			return g.unmoved(ctx, fmt.Errorf("the last backup failed: %w", err))
		}
	}
	opts := RestoreOptions{From: note.Backup, Force: true, Progress: g.Says, ending: func() error {
		ends := *note
		ends.Step = growEnds
		if err := ends.keep(g.Settings, g.Node); err != nil {
			return err
		}
		note.Step = growEnds
		return nil
	}}
	if note.Step != growEnds {
		opts.meetWithin = growMeets
	}
	g.At(growPuts)
	_, err := Restore(ctx, is, opts)
	switch {
	case err == nil:
		return nil
	case note.Step == growEnds:
		return fmt.Errorf("engine: the company's data is on three servers now, and %s has yet to end that: %w", g.Node, err)
	}
	return g.unmoved(ctx, err)
}

// unmoved is err, by which the company hasn't moved: no reason to go back where somebody only ended this process, whose next one begins
// the move anew.
func (g FleetGrowthPart) unmoved(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fleetStays{err}
}

// fleetStays is what a growth came to nothing by, in its own words alone, and [errFleetGrowthOff] to whoever asks.
type fleetStays struct{ error }

func (fleetStays) Is(target error) bool { return target == errFleetGrowthOff }

func (s fleetStays) Unwrap() error { return s.error }

// waits is the part of each of the two.
func (g FleetGrowthPart) waits(ctx context.Context, note *growNote, is *config.Bootstrap) error {
	company := &companyLook{of: g.Boot}
	defer company.close()
	for {
		g.At(growComes)
		err := g.served(ctx, note, is, company)
		switch {
		case err == nil || errors.Is(err, errFleetGrowthOff):
			return err
		case ctx.Err() != nil:
			return ctx.Err()
		}
		log.WarnContext(ctx, "fleet_growth_not_waited", "node", g.Node, "growth", note.ID, "error", err.Error(),
			"detail", "this server couldn't wait for the company's data, and tries again")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(growAgain):
		}
		if company.off(ctx, note.ID) {
			return errFleetGrowthOff
		}
	}
}

// served is one wait, until the data is here, [errFleetGrowthOff] where the company says that none comes, or what the wait ended by.
func (g FleetGrowthPart) served(ctx context.Context, note *growNote, is *config.Bootstrap, company *companyLook) error {
	serve, end := context.WithCancelCause(ctx)
	asked := make(chan struct{})
	go func() {
		defer close(asked)
		for {
			select {
			case <-serve.Done():
				return
			case <-time.After(growAsks):
			}
			if company.off(serve, note.ID) {
				end(errFleetGrowthOff)
				return
			}
		}
	}()
	err := ServeRestore(serve, is, func(line string) { log.InfoContext(ctx, "fleet_growth_waits", "node", g.Node, "says", line) })
	end(nil)
	<-asked
	// ONCE THE RESTORE IS OVER HERE nothing that the company said before counts.
	if err != nil && errors.Is(context.Cause(serve), errFleetGrowthOff) {
		return errFleetGrowthOff
	}
	return err
}

// arrives has the server go by its new file from here on.
func (g FleetGrowthPart) arrives(ctx context.Context, note *growNote, is *config.Bootstrap) error {
	if err := nodestart.Beside(is.Store.Path).Take(nodestart.Beside(g.Boot.Store.Path)); err != nil {
		return err
	}
	for {
		base, text, _, err := g.becomes(note)
		if err != nil {
			return fmt.Errorf("engine: the company's data is here, and the settings file of %s can't be changed for it: %w", g.Node, err)
		}
		if err = g.Settings.File.Become(g.Node, base, text); errors.Is(err, settingsfile.ErrEdited) && ctx.Err() == nil {
			continue // By somebody, a moment ago: what they wrote stands.
		}
		if err != nil {
			return fmt.Errorf("engine: the company's data is here, and the settings file of %s wasn't changed for it: %w", g.Node, err)
		}
		log.WarnContext(ctx, "fleet_growth_arrived", "node", g.Node, "growth", note.ID, "old_places", note.Old,
			"detail", "the company's data is on three servers, and this one goes by its new places from here on")
		return g.ends(note)
	}
}

// ends writes down that the server goes by its new file, whose old places go in time.
func (g FleetGrowthPart) ends(note *growNote) error {
	if note.Backup != "" {
		if err := os.RemoveAll(note.Backup); err != nil {
			log.Warn("fleet_growth_backup_left", "dir", note.Backup, "error", err.Error(), "detail", "the last backup from before the company grew can be removed")
		}
	}
	note.Step, note.Since, note.Patch = growOver, time.Now().UTC(), nil
	return note.keep(g.Settings, g.Node)
}

// back has the server go on as it was, for why, and nothing left of the new places. THE ROOM COMES FIRST: a disk that filled up is what it
// may have failed by, and a note needs some.
func (g FleetGrowthPart) back(ctx context.Context, note *growNote, why error) error {
	log.WarnContext(ctx, "fleet_growth_goes_back", "node", g.Node, "growth", note.ID, "error", why.Error(),
		"detail", "this server goes on by its settings file as it is")
	err := errors.Join(clearPlaces(note.New), os.RemoveAll(note.Backup))
	if err != nil {
		log.WarnContext(ctx, "fleet_growth_places_left", "places", note.New, "error", err.Error(), "detail", "they hold nothing that is needed, and can be removed")
	}
	if note.Keeper != g.Node {
		return g.Settings.File.SetMoving(g.Node, nil)
	}
	note.Step, note.Why = growFails, why.Error()
	if err = note.keep(g.Settings, g.Node); err != nil {
		// WITHOUT A WORD OF IT THE NEXT START WOULD MOVE THE COMPANY AGAIN.
		return errors.Join(err, g.Settings.File.SetMoving(g.Node, nil))
	}
	return nil
}

// companyLook is the company as a server whose engine is down asks it, by its old file.
type companyLook struct {
	of    *config.Bootstrap
	guest *jetstream.Coordination
}

// off reports whether the company says that nothing comes of the growth called id: that it failed, or that there is none. FALSE WHERE
// NOBODY ANSWERS.
func (c *companyLook) off(ctx context.Context, id string) bool {
	ctx, cancel := context.WithTimeout(ctx, growAsks)
	defer cancel()
	is, found, err := c.growth(ctx)
	if err != nil {
		c.close() // The next look dials anew.
		return false
	}
	return !found || is.ID != id || is.Step == coord.FleetGrowthFailed
}

func (c *companyLook) growth(ctx context.Context) (coord.FleetGrowth, bool, error) {
	if c.guest == nil {
		own := *c.of // A keyring kept in Vault is opened into it, which others read beside.
		if err := own.Secrets.OpenFromVault(ctx); err != nil {
			return coord.FleetGrowth{}, false, err
		}
		cfg, err := brokerOf(&own)
		if err != nil {
			return coord.FleetGrowth{}, false, err
		}
		if c.guest, err = jetstream.OpenGuest(ctx, cfg); err != nil {
			c.guest = nil
			return coord.FleetGrowth{}, false, err
		}
	}
	return kv.FindFleetGrowth(ctx, c.guest.JetStream(), coordinationStoresOf(c.of).fleet)
}

func (c *companyLook) close() {
	if c.guest != nil {
		c.guest.Close()
		c.guest = nil
	}
}

// OpenForLastBackup opens the engine that takes [FleetGrowthPart.Backup], of the node that opts would run. NOTHING BUT THE BACKUP HAPPENS
// THERE: it only keeps the data, so no agent runs and nothing is delivered, and no other server reaches it, whose writes the backup would lack.
// Whoever opens it never starts it, so it is no node of the fleet either.
func OpenForLastBackup(ctx context.Context, opts Options) (*Engine, error) {
	opts.Bootstrap = aloneWithItsData(opts.Bootstrap)
	return New(ctx, opts)
}

// aloneWithItsData is b for a process that only keeps what the server has, with no leaf listener: one that says where others find it needs a port.
func aloneWithItsData(b *config.Bootstrap) *config.Bootstrap {
	alone := *b
	alone.Node.Roles, alone.Stream.Leaf = []string{string(placement.RoleData)}, config.StreamLeaf{}
	return &alone
}

// backupDir is where the keeper of plan's growth takes its last backup, absolute, as [backup.Service.Take] asks for it.
func (p growPlan) backupDir(b *config.Bootstrap) (string, error) {
	return filepath.Abs(filepath.Join(filepath.Dir(b.Store.Path), "last-backup-"+p.ID[:growPlaceID]))
}
