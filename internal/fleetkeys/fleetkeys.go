// Package fleetkeys is the fleet's own keys: what each node seals and signs under. The nodes make them, the coordination store
// keeps them, and a node reads them into the rings ([keyring.Source]) that whatever it seals or signs goes by.
//
// # Two kinds of key
//
// The keys in a node's file (`secrets.keys`) are a person's. They open the fleet's, and nothing else is under them. So a person
// changes the key in the files without anything being sealed anew but a few keys, and the fleet's own are renewed while it works:
// no file changes, nothing restarts, and a node that is away reads them with the key in its file once it is back.
//
// Each of the fleet's is sealed by itself, once under every key that a node's file held for it, and any one of those opens it. As a
// key joins the files, it is added to the entry of each key itself; the ones that say what is in use stay as they were written.
//
// # The set only grows
//
// A key that went would take with it whatever is still under it, and nobody can say for sure that nothing is: a dozen kinds of
// things are sealed or signed, and the first kind that somebody forgets to count is lost. One that stays costs nothing.
//
// So there is no wrong set to agree on. A store that lost some of them, or that came back from an older copy, gets them back from
// what each node keeps by itself ([Copy]), and one that a command made with the engine stopped joins those that there are.
//
// # Which of them is gone by
//
// The last that came into use seals and signs. Each of them opens and verifies. What has to stay as it is when a key is renewed is
// derived from the first one that did.
//
// # How one comes into use
//
// THAT ONE IS IN USE IS AN ENTRY OF ITS OWN, under a number ([coord.FleetKey.Use]). The store takes one under each, which nothing
// writes over. So nodes that start together, each with a key of its own, come to go by the same one: whoever is refused reads
// whose was taken. The first use hangs on nothing that was read before it, so this holds for one that comes late too, and for a
// store that took the place of one that was lost.
//
// EACH LATER ONE NAMES THE STORE THAT IT IS FOR ([coord.FleetKey.Store]), as the first one there named it. It hangs on what the
// nodes said that ran by then. It may come to another store, where others run that nobody asked, and counts for nothing there.
//
// IT HAS THE WHOLE KEY WITH IT. A name alone could come to be in a store that lacks the key, and there no node would start.
//
// Where none is in use, a node brings the one that it went by last, or else the newest that there is, or else one that it makes.
// THAT IS FOR A NEW FLEET ALONE ([Config.New]). Where a fleet lost all of its keys, nothing that it sealed would open under
// another, and each part of it would find that out by itself. So the node doesn't start, and says why.
//
// Any other that a node brings is not in use, or that node would seal under it before the others have read it.
//
// # How they are renewed
//
// A node makes a key of the next rank, which is in no use ([Keys.Renew]). Each of them reads it, keeps it, and says that it has it
// ([Said]). ONCE EVERY NODE THAT RUNS HAS SAID SO THE KEY COMES INTO USE, so that none is handed anything under one that it lacks.
// Whoever doesn't run then reads the keys as it starts. What was sealed before stays under the key that it is under.
//
// The next one is the newest of those whose rank is above that of the one in use, but for any that a sign-out ended (below). So of two
// that were made at once, one comes into use, and the other never does. Nothing hangs on who takes a step, or on how many do at a
// time: each is an entry that the store takes once.
//
// A NODE THAT CAN'T OPEN THE NEXT ONE HOLDS THE RENEWAL UP. A person who changed the key in the files and left one out would find that
// out from a node that can't open what the others seal, months after everything seemed well. A next one that nobody can open any more,
// as where the only file with its key is gone, gives way to another.
//
// # Where somebody else may have one
//
// No key is ever taken out, so what is signed under one that got out would count for good. A KEY MAY SIGN EVERYBODY OUT
// ([Keys.SignOut]): once it is in use, or one that came after it, nothing counts that any other signed for a person
// ([Keys.SignIns]), and none of the others comes into use again.
//
// EACH KEY SAYS WHICH ONE THAT DID SO IT CAME AFTER: the last that its maker had read ([coord.FleetKey.After]). One that was anywhere
// before says so of none, whatever its rank and however late it comes: as where it was made at the same moment, or where a node that was
// away brings it back out of a store that was lost.
//
// IT IS OVER ONCE EACH NODE THAT RUNS HAS SAID THAT IT GOES BY THAT USE, by its number and the store's name. Whoever brings the next use
// has read the last one, so that each later one only leaves less that counts. What a node said of another store says nothing of this one.
//
// A NODE THAT CAN'T OPEN THE ONE IN USE LETS NOBODY IN BY ONE THAT WAS ENDED EITHER: it signs people in under a key that no other has.
//
// Where the store took the place of a lost one, a node that was away since before may be the first to bring a key into use there. What
// was ended counts again then, until a key that came after the sign-out is back in use. What somebody made with it that outlasts a session, as a
// machine token, ends once everybody is signed out again.
//
// What a run in a box, a check or another node shows still counts under every key. A box's token counts for its own run alone, and a
// node is heard over the broker, which the key in the files lets in and none of the fleet's does.
//
// # What a node keeps by itself
//
// It writes its copy before it goes by them, so whatever it sealed opens for as long as the store or its own disk is there. What
// the store turns out to lack it puts back, as it starts and as it runs. A command that is run while the engine is stopped goes by
// the copy alone ([Kept]).
//
// ADR-4456 records what the rest of the engine is held to by it.
package fleetkeys

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/keyring"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/words"
)

var log = logging.Get("fleetkeys")

// The time between two tries to hear of the keys, doubled from the first up to the most.
const (
	againFirst = time.Second
	againMost  = time.Minute
)

// ErrShut is a key of the fleet that none in this node's file opens.
var ErrShut = errors.New("no key in this node's file opens one of the fleet's")

// Records is where the fleet's keys are ([coord.FleetKeyRecords]).
type Records interface {
	FleetKeys(ctx context.Context) ([]coord.FleetKey, error)
	CreateFleetKey(ctx context.Context, k coord.FleetKey) (coord.FleetKey, bool, error)
	UpdateFleetKey(ctx context.Context, k coord.FleetKey) (coord.FleetKey, bool, error)
}

// Keeper is where a node keeps them by itself ([Copy]).
type Keeper interface {
	FleetKeys(ctx context.Context) ([]coord.FleetKey, error)
	KeepFleetKeys(ctx context.Context, keys []coord.FleetKey) error
}

// Config is what a node goes by the fleet's keys with.
type Config struct {
	Records Records

	// Copy is where the node keeps them by itself. Nil is nowhere, as for a command that reads the store alone.
	Copy Keeper

	// File is the keys in the node's file.
	File secrets.Keyring

	// New refuses, saying why, where this can't be a new fleet. It is asked where there is no key at all, before one is made.
	New func(ctx context.Context) error

	// Node is the node's name.
	Node string
}

// Keys is the fleet's keys as one node goes by them. Its rings are safe for concurrent use.
type Keys struct {
	cfg     Config
	under   map[string]secrets.Cipher // what seals under each key in the node's file, by its name
	reading chan struct{}             // holds one while they are read, which one caller does at a time
	opened  map[string][]byte         // each of the fleet's keys that the node ever opened or made, by its name. The reader's

	sealing *keyring.Live[secrets.Keyring]
	signing *keyring.Live[recordseal.Keyring]
	tokens  *keyring.Live[runtoken.Material]
	signIns *keyring.Live[runtoken.Material]
	last    atomic.Pointer[asRead] // what came of the last time that they were read. Behind the rings, never ahead of them

	lone runtoken.KeyMaterial // what it signs people in under where nothing that it opens counts for that. No other node has it
}

// asRead is what a node knows of them once it has read them.
type asRead struct {
	stands Standing
	says   Said
	needs  []string // the keys of which its file needs one to open the key in use, nil where it does
	lacks  []string // those that nothing in its file opens, and that something may be under
}

// Open reads the fleet's keys, does what is left to do about them, and keeps them on this node. It refuses with [ErrShut] where
// one doesn't open, having written nothing.
func Open(ctx context.Context, cfg Config) (*Keys, error) {
	k, err := newKeys(cfg)
	if err != nil {
		return nil, err
	}
	if _, err := k.read(ctx, true); err != nil {
		return nil, err
	}
	return k, nil
}

// Kept is the ring that a command seals with while the engine is stopped: the fleet's keys as [Config.Copy] has them, with nothing
// asked of the store. The last that came into use seals, or else the newest. It refuses with [ErrShut] where none of them opens,
// since one that does is enough for what is under it. Where there is none, and [Config.New] allows one, it makes one, WHICH IS IN
// NO USE YET: that is the fleet's to say, once the node brings it as it starts.
func Kept(ctx context.Context, cfg Config) (keyring.Source[secrets.Keyring], error) {
	k, err := newKeys(cfg)
	if err != nil {
		return nil, err
	}
	own, err := k.kept(ctx)
	if err != nil {
		return nil, err
	}
	k.open(own, nil)
	if err := k.shut(own); err != nil && len(k.opened) == 0 {
		return nil, err
	}
	if len(own) == 0 {
		if err := cfg.New(ctx); err != nil {
			return nil, err
		}
		made, err := k.makes(coord.FleetKey{Rank: 1, MadeAt: beside()})
		if err != nil {
			return nil, err
		}
		own = []coord.FleetKey{made}
		if err := k.keep(ctx, own); err != nil {
			return nil, err
		}
	}
	// With none in use that opens, the newest goes as if it were.
	if last := slices.MaxFunc(slices.DeleteFunc(slices.Clone(own), k.closed), byUse); last.Use == 0 {
		last.Use = 1
		own = append(own, last)
	}
	k.goesBy(ctx, own)
	return k.sealing, nil
}

// newKeys is the keys before anything is read of them.
func newKeys(cfg Config) (*Keys, error) {
	if err := cfg.File.Validate(); err != nil {
		return nil, fmt.Errorf("fleetkeys: the keys in this node's file: %w", err)
	}
	k := &Keys{cfg: cfg, under: map[string]secrets.Cipher{}, reading: make(chan struct{}, 1), opened: map[string][]byte{},
		sealing: keyring.NewLive(secrets.Keyring{}), signing: keyring.NewLive(recordseal.Keyring{}),
		tokens: keyring.NewLive(runtoken.Material{}), signIns: keyring.NewLive(runtoken.Material{})}
	k.last.Store(&asRead{})
	id, key, err := draws()
	if err != nil {
		return nil, err
	}
	k.lone = runtoken.KeyMaterial{ID: id, Material: secrets.EncodeKey(key)}
	for name := range cfg.File.Keys {
		cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: name, Keys: cfg.File.Keys})
		if err != nil {
			return nil, fmt.Errorf("fleetkeys: the key %s in this node's file: %w", name, err)
		}
		k.under[name] = cipher
	}
	return k, nil
}

// Sealing is the ring that whatever is encrypted goes by.
func (k *Keys) Sealing() keyring.Source[secrets.Keyring] { return k.sealing }

// Signing is the ring that the logs' records are signed under. It has the same keys.
func (k *Keys) Signing() recordseal.Source { return k.signing }

// Tokens is the ring that what a run in a box or a check shows is signed under. It has the same keys.
func (k *Keys) Tokens() runtoken.Source { return k.tokens }

// SignIns is the ring that whatever lets a person in is signed under: of the same keys, those that came after everybody was signed out last.
func (k *Keys) SignIns() runtoken.Source { return k.signIns }

// Look has the node read them now, instead of once it hears of a change. AFTERWARDS IT HAS EACH KEY THAT WAS IN USE AS IT WAS
// CALLED and that its file opens. So whoever meets something under a key that the node lacks calls this before that key counts as
// unknown.
func (k *Keys) Look(ctx context.Context) error {
	_, err := k.read(ctx, false)
	return err
}

// Follow has the node go by each change of them until ctx ends, hearing of it from watch ([coord.FleetKeyRecords]), and calls moved,
// nil for nobody, each time it has read them. While it can't hear of any, it goes on with what it has, and tries again.
func (k *Keys) Follow(ctx context.Context, watch func(context.Context) (<-chan coord.FleetKeyUpdate, error), moved func()) {
	if moved == nil {
		moved = func() {}
	}
	for tries := 1; ; tries++ {
		read, err := k.follow(ctx, watch, moved)
		if ctx.Err() != nil {
			return
		}
		if read {
			tries = 1
		}
		log.WarnContext(ctx, "fleet_keys_watch_ended", "error", err,
			"detail", "this node goes on with the keys that it has, and looks again")
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff.Doubling(tries, againFirst, againMost)):
		}
	}
}

// follow is one watch until it ends, and whether the node read the keys as it ran.
//
// THEY ARE READ ANEW FOR EACH THAT IT HEARS OF, since what there is to do about one hangs on all of them. The first time is where
// the watch has said what there is, so that nothing falls between that and what the node read before.
func (k *Keys) follow(ctx context.Context, watch func(context.Context) (<-chan coord.FleetKeyUpdate, error), moved func()) (
	read bool, err error) {

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	updates, err := watch(ctx)
	if err != nil {
		return false, err
	}
	current := false
	for u := range updates {
		current = current || u.Current
		if !current {
			continue
		}
		if _, err := k.read(ctx, false); err != nil {
			return read, err
		}
		read = true
		moved()
	}
	return read, nil
}

// alone runs do while nobody else reads the keys, or takes one of them for what it does.
func (k *Keys) alone(ctx context.Context, do func() error) error {
	select {
	case k.reading <- struct{}{}:
		defer func() { <-k.reading }()
		return do()
	case <-ctx.Done():
		return fmt.Errorf("fleetkeys: wait for another reading of the fleet's keys: %w", ctx.Err())
	}
}

// read reads them until nothing is left to do about them, keeps them, has the node go by them, and answers how they are stored. A
// node that starts is refused where one doesn't open, and one that runs goes by the others.
func (k *Keys) read(ctx context.Context, starts bool) (held []coord.FleetKey, err error) {
	err = k.alone(ctx, func() error {
		held, err = k.reads(ctx, starts)
		return err
	})
	return held, err
}

func (k *Keys) reads(ctx context.Context, starts bool) ([]coord.FleetKey, error) {
	own, err := k.kept(ctx)
	if err != nil {
		return nil, err
	}
	stored, err := k.settled(ctx, own, starts)
	if err != nil {
		return nil, err
	}
	// BEFORE ANYTHING IS SEALED UNDER ONE THAT IS NEW TO IT. One that it kept, and can't open, didn't go to the store, and stays.
	held := here(stored)
	kept := slices.Clone(held)
	for _, is := range each(own) {
		if !among(held, is) {
			kept = append(kept, is)
		}
	}
	if err := k.keep(ctx, kept); err != nil {
		return nil, err
	}
	k.goesBy(ctx, held)
	return stored, nil
}

// kept is what the node keeps of them by itself.
func (k *Keys) kept(ctx context.Context) ([]coord.FleetKey, error) {
	if k.cfg.Copy == nil {
		return nil, nil
	}
	own, err := k.cfg.Copy.FleetKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("fleetkeys: read what this node keeps of the fleet's keys: %w", err)
	}
	return own, nil
}

// keep has the node keep keys by itself, and nothing else.
func (k *Keys) keep(ctx context.Context, keys []coord.FleetKey) error {
	if k.cfg.Copy == nil {
		return nil
	}
	if err := k.cfg.Copy.KeepFleetKeys(ctx, keys); err != nil {
		return fmt.Errorf("fleetkeys: keep the fleet's keys on this node: %w", err)
	}
	return nil
}

// settled is the entries as they are stored once nothing is left to do about them: one key is in use, none that this node has is
// missing, and each is sealed under every key in its file.
//
// IT ENDS: a write is refused only for another one that was taken, which the next round reads.
func (k *Keys) settled(ctx context.Context, own []coord.FleetKey, starts bool) ([]coord.FleetKey, error) {
	var refused error
	for {
		stored, err := k.cfg.Records.FleetKeys(ctx)
		if err != nil {
			return nil, fmt.Errorf("fleetkeys: read the fleet's keys: %w", err)
		}
		held := here(stored)
		k.open(held, own)
		if starts {
			// NOT OVER ONE THAT NOTHING IS UNDER. Where it is still to come into use, it waits for this node ([Keys.Renew]).
			if err = k.shut(slices.DeleteFunc(slices.Clone(held), func(is coord.FleetKey) bool { return unused(held, is) })); err != nil {
				return nil, err
			}
		}
		writes, err := k.lacking(held, own)
		if err != nil {
			return nil, err
		}
		if len(writes) == 0 {
			if len(held) > 0 {
				return stored, nil
			}
			if refused != nil {
				return nil, refused
			}
			if refused = k.cfg.New(ctx); refused != nil {
				// ONE MORE LOOK. A node that made the first key since goes on to make what this one was refused for.
				continue
			}
			made, err := k.makes(coord.FleetKey{Rank: 1, MadeAt: beside()})
			if err != nil {
				return nil, err
			}
			first, err := k.comesIntoUse(made, 1, beside(), nil)
			if err != nil {
				return nil, err
			}
			writes = []coord.FleetKey{first}
		}
		for _, w := range writes {
			write := k.cfg.Records.UpdateFleetKey
			if w.Version == 0 {
				write = k.cfg.Records.CreateFleetKey
			}
			if _, _, err := write(ctx, w); err != nil {
				return nil, fmt.Errorf("fleetkeys: write the fleet's key %s: %w", w.Name(), err)
			}
		}
	}
}

// open opens each that the node hasn't yet: as it is stored, or as the node keeps it, which may be sealed under a key that the
// store's isn't.
func (k *Keys) open(held, own []coord.FleetKey) {
	for _, is := range slices.Concat(held, own) {
		if k.opened[is.ID] != nil {
			continue
		}
		for _, sealed := range is.Sealed {
			material, err := k.under[k.cfg.File.ActiveID].Decrypt(sealed, about(is))
			if err != nil {
				continue
			}
			if key, err := secrets.DecodeKey(material); err == nil {
				k.opened[is.ID] = key
				break
			}
		}
	}
}

// shut refuses the first of held that the node couldn't open, saying which key it takes.
func (k *Keys) shut(held []coord.FleetKey) error {
	held = each(held)
	i := slices.IndexFunc(held, k.closed)
	if i < 0 {
		return nil
	}
	has, takes := slices.Sorted(maps.Keys(k.under)), sealers(held[i])
	for _, name := range has {
		if slices.Contains(takes, name) {
			return fmt.Errorf("%w: %s is sealed under %s, and the key called %q in secrets.keys is another one than the "+
				"other nodes have: give this node theirs", ErrShut, held[i].ID, words.And(takes), name)
		}
	}
	return fmt.Errorf("%w: %s is sealed under %s, and secrets.keys has %s: put %s into it, as in the other nodes' files",
		ErrShut, held[i].ID, words.And(takes), words.And(has), words.Or(takes))
}

// closed reports whether is is a key that the node couldn't open.
func (k *Keys) closed(is coord.FleetKey) bool { return k.opened[is.ID] == nil }

// lacking is what is to be written next where held is stored and own is what the node keeps: while no key is in use, the first use
// of one, and after that whatever own has that held lacks, and whatever isn't sealed under each key in the node's file.
func (k *Keys) lacking(held, own []coord.FleetKey) ([]coord.FleetKey, error) {
	if !slices.ContainsFunc(held, used) {
		// THE ONE THAT THE NODE WENT BY LAST, which so do those that go on beside it.
		every := slices.DeleteFunc(slices.Concat(held, own), k.closed)
		if len(every) == 0 {
			return nil, nil
		}
		first, err := k.comesIntoUse(slices.MaxFunc(every, byUse), 1, beside(), every)
		return []coord.FleetKey{first}, err
	}
	var writes []coord.FleetKey
	for _, is := range slices.DeleteFunc(each(own), k.closed) {
		if among(held, is) {
			continue
		}
		is.Version = 0
		sealed, _, err := k.sealed(is)
		if err != nil {
			return nil, err
		}
		writes = append(writes, sealed)
	}
	for _, is := range slices.DeleteFunc(each(held), k.closed) {
		sealed, more, err := k.sealed(is)
		if err != nil {
			return nil, err
		}
		if more {
			writes = append(writes, sealed)
		}
	}
	return writes, nil
}

// beside is now, by this node's own clock: that of one which starts, or of a command, neither of which knows the fleet's time.
func beside() fleettime.Started { return fleettime.New(nil, nil).Started() }

// makes is a key that the node makes as is says, with a name of its own, sealed under each in its file.
func (k *Keys) makes(is coord.FleetKey) (coord.FleetKey, error) {
	id, key, err := draws()
	if err != nil {
		return coord.FleetKey{}, err
	}
	is.ID, is.By, k.opened[id] = id, k.cfg.Node, key
	made, _, err := k.sealed(is)
	return made, err
}

// draws is a new key and its name.
func draws() (id string, key []byte, err error) {
	if key, err = secrets.GenerateKey(); err != nil {
		return "", nil, fmt.Errorf("fleetkeys: make a key: %w", err)
	}
	if id, err = name(); err != nil {
		return "", nil, fmt.Errorf("fleetkeys: name a key: %w", err)
	}
	return id, key, nil
}

// name draws one, of a key or of a store.
func name() (string, error) {
	digits := make([]byte, 6)
	if _, err := rand.Read(digits); err != nil {
		return "", err
	}
	return hex.EncodeToString(digits), nil
}

// comesIntoUse is the entry that says that is did at that time, under that number, sealed under whatever any of entries has it
// under. One that did before, in a store that was lost, did so then. The first one names the store, and each later one has that name
// from entries.
func (k *Keys) comesIntoUse(is coord.FleetKey, number int, at fleettime.Started, entries []coord.FleetKey) (coord.FleetKey, error) {
	if is.UsedSince.IsZero() {
		is.UsedSince = at
	}
	is.Use, is.Store, is.Version, is.Sealed = number, storeOf(entries), 0, sealsOf(is, entries)
	if number == 1 {
		var err error
		if is.Store, err = name(); err != nil {
			return coord.FleetKey{}, fmt.Errorf("fleetkeys: name the store of the fleet's keys: %w", err)
		}
	}
	sealed, _, err := k.sealed(is)
	return sealed, err
}

// sealed is one that the node has opened, sealed under each key in its file, and whether it wasn't.
//
// WHERE THERE IS NO ROOM FOR MORE, the oldest seal goes that no key in the file opens: as many keys have joined the files since. Of
// a file with more keys than there is room for, the active one is always there.
func (k *Keys) sealed(is coord.FleetKey) (_ coord.FleetKey, more bool, err error) {
	is = is.Clone()
	for _, name := range slices.Sorted(maps.Keys(k.under)) {
		if slices.Contains(sealers(is), name) {
			continue
		}
		if len(is.Sealed) >= coord.MaxFleetKeySeals {
			i := slices.IndexFunc(is.Sealed, func(sealed string) bool {
				by, _ := secrets.EnvelopeKeyID(sealed)
				return k.under[by] == nil
			})
			if i < 0 && name != k.cfg.File.ActiveID {
				continue
			}
			is.Sealed = slices.Delete(is.Sealed, max(i, 0), max(i, 0)+1)
		}
		sealed, err := k.under[name].Encrypt(secrets.EncodeKey(k.opened[is.ID]), about(is))
		if err != nil {
			return coord.FleetKey{}, false, fmt.Errorf("fleetkeys: seal the fleet's key %s under %s: %w", is.ID, name, err)
		}
		is.Sealed, more = append(is.Sealed, sealed), true
	}
	return is, more, nil
}

// goesBy has the node go by held from now on, but for what it couldn't open. WITH NONE IN USE THAT IT OPENS IT STAYS WITH WHAT IT
// HAS, as where somebody put another company's keys into the store.
func (k *Keys) goesBy(ctx context.Context, held []coord.FleetKey) {
	sealing := secrets.Keyring{Keys: map[string][]byte{}}
	var signing recordseal.Keyring
	var tokens, signIns runtoken.Material
	inUse, _ := last(held)
	before, stands, out := k.last.Load(), standing(held), outBy(inUse)
	says := Said{Node: k.cfg.Node, Store: inUse.Store, Use: inUse.Use}
	var needs, lacks []string
	defer func() { k.last.Store(&asRead{stands, says, needs, lacks}) }()
	for _, is := range each(held) {
		key := k.opened[is.ID]
		if key == nil {
			if is.ID == stands.InUse.ID {
				needs = sealers(is)
			}
			if is.ID == stands.InUse.ID || stands.Next != nil && is.ID == stands.Next.ID {
				says.Shut = append(says.Shut, is.ID)
			}
			if unused(held, is) {
				continue
			}
			if lacks = append(lacks, is.ID); !slices.Contains(before.lacks, is.ID) {
				log.WarnContext(ctx, "fleet_key_shut", "key", is.ID, "sealed_under", sealers(is), "file_has", slices.Sorted(maps.Keys(k.under)),
					"detail", "this node can't open what is sealed under it: put one of those into secrets.keys")
			}
			continue
		}
		material := secrets.EncodeKey(key)
		sealing.Keys[is.ID] = key
		signing.Keys = append(signing.Keys, recordseal.Key{ID: is.ID, Material: material})
		tokens.Keys = append(tokens.Keys, runtoken.KeyMaterial{ID: is.ID, Material: material})
		if cameAfter(held, is, out) {
			says.Newest, signIns.Keys = is.ID, append(signIns.Keys, runtoken.KeyMaterial{ID: is.ID, Material: material})
		}
	}
	for _, is := range slices.SortedFunc(slices.Values(held), byUse) {
		if used(is) && !k.closed(is) {
			sealing.ActiveID, signing.ActiveID, tokens.ActiveID, signIns.ActiveID = is.ID, is.ID, is.ID, is.ID
			sealing.DerivesFrom = cmp.Or(sealing.DerivesFrom, is.ID)
		}
	}
	if sealing.ActiveID == "" {
		says.Newest, says.Store, says.Use = before.says.Newest, before.says.Store, before.says.Use
		return
	}
	if !slices.ContainsFunc(signIns.Keys, func(key runtoken.KeyMaterial) bool { return key.ID == signIns.ActiveID }) {
		signIns.Keys, signIns.ActiveID = append(signIns.Keys, k.lone), k.lone.ID
	}
	k.sealing.Replace(sealing)
	k.signing.Replace(signing)
	k.tokens.Replace(tokens)
	k.signIns.Replace(signIns)
}

// about is what a key is sealed for: its name, its rank among the others, which one it came after and what it signs everybody out for, so
// that nobody passes it off as another.
func about(is coord.FleetKey) string {
	what := fmt.Sprintf("fleet key %s %d", is.ID, is.Rank)
	if is.After != "" {
		what += " after " + is.After
	}
	if is.SignsOut != "" {
		what += " signs out for " + is.SignsOut
	}
	return what
}

// here is what counts of entries in the store that they were read from. A USE THAT IS FOR ANOTHER ONE DOESN'T, but its key stays, in
// no use.
func here(entries []coord.FleetKey) []coord.FleetKey {
	store := storeOf(entries)
	out := slices.DeleteFunc(slices.Clone(entries), func(is coord.FleetKey) bool { return used(is) && is.Store != store })
	for _, is := range each(entries) {
		if !among(out, is) {
			out = append(out, is)
		}
	}
	return out
}

// storeOf is the name of the store that entries were read from, as the first use there drew it, "" where there is none.
func storeOf(entries []coord.FleetKey) string {
	for _, is := range entries {
		if is.Use == 1 {
			return is.Store
		}
	}
	return ""
}

// each is every key that entries are about, once and by their age: as its own entry, or what that is to be where it has none, and
// sealed under whatever any of them has it under.
func each(entries []coord.FleetKey) []coord.FleetKey {
	var out []coord.FleetKey
	for _, is := range slices.SortedFunc(slices.Values(entries), byUse) {
		if among(out, is) {
			continue
		}
		if used(is) {
			is.Use, is.UsedSince, is.Store, is.Version = 0, fleettime.Started{}, "", 0
		}
		is.Sealed = sealsOf(is, entries)
		out = append(out, is)
	}
	slices.SortFunc(out, byAge)
	return out
}

// sealsOf is is's seals, and those under other keys that any of entries has of the same key, for as long as there is room.
func sealsOf(is coord.FleetKey, entries []coord.FleetKey) []string {
	is = is.Clone()
	for _, other := range entries {
		if other.ID != is.ID {
			continue
		}
		for _, sealed := range other.Sealed {
			name, ok := secrets.EnvelopeKeyID(sealed)
			if ok && !slices.Contains(sealers(is), name) && len(is.Sealed) < coord.MaxFleetKeySeals {
				is.Sealed = append(is.Sealed, sealed)
			}
		}
	}
	return is.Sealed
}

// sealers names the keys that is is sealed under.
func sealers(is coord.FleetKey) []string {
	var out []string
	for _, sealed := range is.Sealed {
		if name, ok := secrets.EnvelopeKeyID(sealed); ok {
			out = append(out, name)
		}
	}
	return out
}

// among reports whether is is one of held.
func among(held []coord.FleetKey, is coord.FleetKey) bool {
	return slices.ContainsFunc(held, func(h coord.FleetKey) bool { return h.ID == is.ID })
}

// used reports whether is says that a key came into use.
func used(is coord.FleetKey) bool { return is.Use > 0 }

// byAge orders them from the oldest to the newest.
func byAge(a, b coord.FleetKey) int {
	return cmp.Or(cmp.Compare(a.Rank, b.Rank), strings.Compare(a.ID, b.ID))
}

// byUse orders the keys' own entries by their age, and after them the uses by their numbers.
func byUse(a, b coord.FleetKey) int { return cmp.Or(cmp.Compare(a.Use, b.Use), byAge(a, b)) }
