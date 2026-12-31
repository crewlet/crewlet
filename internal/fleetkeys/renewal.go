package fleetkeys

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/words"
)

const (
	// Every is how long a key is in use before the next one is made without anybody asking for it.
	//
	// AT MOST 2^32 VALUES MAY BE ENCRYPTED UNDER ONE, where each has a nonce that is drawn (NIST SP 800-38D, section 8.3). In ninety
	// days that is more than 550 a second throughout, which no company comes near.
	Every = 90 * 24 * time.Hour

	// Anew is how long it is before whoever asks for it gets the next one: a request that comes twice, as where its answer was lost,
	// is one renewal.
	Anew = time.Minute

	// wild is how much later than now a key may say that it came into use. Past that a clock was wrong which said so, and a key
	// would go on until that time has come, and [Every] after it.
	wild = time.Hour
)

// Key is one of the fleet's keys, without what it is made of.
type Key struct {
	ID string

	// MadeAt is when it was made, and By which node made it.
	MadeAt fleettime.Started
	By     string

	// UsedSince is when it came into use, zero where it hasn't.
	UsedSince fleettime.Started
}

// Standing is how the fleet's keys stand in its store, as a node read them last.
type Standing struct {
	// InUse is the one that everything is sealed under now.
	InUse Key

	// Next is the one that comes into use after it, nil where none is made yet.
	Next *Key
}

// Due reports whether there is anything to do for whoever renews them at that age ([Keys.Renew]).
func (s Standing) Due(clock fleettime.Clock, age time.Duration) bool {
	since := s.InUse.UsedSince
	return s.Next != nil || since.IsZero() || since.Older(clock, age) || since.Ahead(clock, wild)
}

// Said is what a node says of them to the others. Of one that hasn't said anything yet there is its name alone.
type Said struct {
	Node string

	// Newest is the newest of the fleet's that it has, on its own disk too, of those that are in use or may still come to be.
	Newest string

	// Store and Use are the last use that it goes by ([coord.FleetKey]): it lets nobody in by what was ended until then.
	Store string
	Use   int

	// Shut names those that nothing in its file opens, of the one in use and the next one.
	Shut []string
}

// has reports whether it has said that is is there, the newest that there is.
func (s Said) has(is coord.FleetKey) bool { return s.Newest == is.ID }

// goesBy reports whether it has said that it goes by that use, or by a later one of the same store.
func (s Said) goesBy(use coord.FleetKey) bool { return s.Store == use.Store && s.Use >= use.Use }

// Waiting is a node that a renewal waits for.
type Waiting struct {
	Node string `json:"node"`

	// Needs names the keys of which its file needs one, as the other nodes have it. It is empty where the node only hasn't said yet
	// that it has the new key.
	Needs []string `json:"needs"`
}

// String says what is missing, for whoever can see to it.
func (w Waiting) String() string {
	if len(w.Needs) == 0 {
		return w.Node + " hasn't said yet that it has the new key"
	}
	return fmt.Sprintf("%s needs the key called %s in its secrets.keys, as the other nodes have it", w.Node, words.Or(w.Needs))
}

// Stands is how the keys stand, as this node read them last.
func (k *Keys) Stands() Standing { return k.last.Load().stands }

// Says is what this node says of them to the others. IT HAS WHAT IT SAYS THAT IT HAS: whatever comes to it under that key opens.
func (k *Keys) Says() Said { return k.last.Load().says }

// Needs is the keys of which this node's file needs one to open the key in use, nil where it does.
func (k *Keys) Needs() []string { return k.last.Load().needs }

// WaitsFor is whom the next key waits for now, nobody where none is made. others is [Keys.Renew]'s.
func (k *Keys) WaitsFor(ctx context.Context, others func(ctx context.Context) ([]Said, error)) ([]Waiting, error) {
	stored, err := k.read(ctx, false)
	if err != nil {
		return nil, err
	}
	_, next := last(here(stored))
	if next == nil {
		return nil, nil
	}
	said, err := heard(ctx, k.Says(), others)
	if err != nil {
		return nil, err
	}
	return behind(*next, said, Said.has), nil
}

// heard is what each node that runs has said of them, with mine for this one.
func heard(ctx context.Context, mine Said, others func(ctx context.Context) ([]Said, error)) ([]Said, error) {
	said, err := others(ctx)
	if err != nil {
		return nil, fmt.Errorf("fleetkeys: ask which keys the other nodes have: %w", err)
	}
	return append(said, mine), nil
}

// Renewed is how far a renewal came.
type Renewed struct {
	// InUse is the key that this brought into use, "" where it brought none there. It stands beside an error too: nobody else says so of it.
	InUse string

	// Waits is whom the next key waits for, nobody where the renewal is over, or where none is due.
	Waits []Waiting
}

// Renew takes a renewal as far as it goes now, and answers how far that is. The next key is made where the one in use has been for
// longer than age ([Every], [Anew]), and comes into use once each node that runs has said that it has it.
//
// A NEXT ONE OF THAT AGE WHICH NO NODE THAT RUNS CAN OPEN gives way to another: what it was made under may be gone for good.
//
// A NODE THAT CAN'T OPEN THE ONE IN USE TAKES IT NO FURTHER, and answers with itself: its file is wrong, or that is another
// company's store.
//
// others is each node that runs but this one, with what it said last. IT IS ASKED ONCE THE KEYS WERE READ, so that whoever ran as
// the next one was made is asked too. A node that is found later has that key once it looks ([Keys.Look]).
func (k *Keys) Renew(ctx context.Context, clock fleettime.Clock, age time.Duration,
	others func(ctx context.Context) ([]Said, error)) (Renewed, error) {

	return k.renews(ctx, clock, age, "", others)
}

// SignOut is [Keys.Renew] for the operation called op, which signs everybody out. ONCE IT IS OVER NOTHING COUNTS THAT WAS SIGNED FOR A PERSON
// UNDER A KEY THAT WAS ANYWHERE BEFORE ([Keys.SignIns]), on no node that runs: it waits for each to go by the new use, too. One that starts reads
// it before it lets anybody in. A next key that was there gives way, whatever it was made for: whoever has the others may have that one as well.
//
// AN OPERATION DOES SO ONCE. Asked for again, however much later, it signs nobody out who has signed in since.
func (k *Keys) SignOut(ctx context.Context, clock fleettime.Clock, age time.Duration, op string,
	others func(ctx context.Context) ([]Said, error)) (Renewed, error) {

	return k.renews(ctx, clock, age, op, others)
}

// renews is [Keys.SignOut], and [Keys.Renew] where op is "".
func (k *Keys) renews(ctx context.Context, clock fleettime.Clock, age time.Duration, op string,
	others func(ctx context.Context) ([]Said, error)) (Renewed, error) {

	var did Renewed
	clock = clock.Pinned() // Or the key that came into use here could be old again before this is through.
	for {
		stored, err := k.read(ctx, false)
		if err != nil {
			return did, err
		}
		held, mine := here(stored), k.Says()
		inUse, next := last(held)
		if op != "" && next != nil && !signsOut(held, *next, op) {
			next = nil
		}
		switch {
		case op == "" && !standing(held).Due(clock, age):
			return did, nil
		case op != "" && signsOut(held, inUse, op):
			said, unsaid := heard(ctx, mine, others)
			did.Waits = behind(inUse, said, Said.goesBy)
			return did, unsaid
		case slices.Contains(mine.Shut, inUse.ID):
			did.Waits = []Waiting{{Node: mine.Node, Needs: sealers(inUse)}}
			return did, nil
		}
		if next != nil {
			said, unsaid := heard(ctx, mine, others)
			if unsaid != nil {
				return did, unsaid
			}
			waits := behind(*next, said, Said.has)
			switch {
			case next.MadeAt.Older(clock, age) && lost(*next, said):
				next = nil
			case len(waits) > 0:
				did.Waits = waits
				return did, nil
			}
		}
		var is coord.FleetKey
		err = k.alone(ctx, func() (err error) {
			if next == nil {
				is, err = k.makes(coord.FleetKey{Rank: slices.MaxFunc(held, byAge).Rank + 1, MadeAt: clock.Started(), SignsOut: op,
					After: lastOut(held, outBy(inUse))})
			} else {
				// UNDER THE NUMBER AFTER EACH THAT IS TAKEN, which may be by one that doesn't count here.
				is, err = k.comesIntoUse(*next, slices.MaxFunc(stored, byUse).Use+1, clock.Started(), held)
			}
			return err
		})
		if err != nil {
			return did, err
		}
		// ONE THAT ISN'T TAKEN WAS OVERTAKEN by a node that did the same, which the next round reads.
		_, taken, err := k.cfg.Records.CreateFleetKey(ctx, is)
		if err != nil {
			return did, fmt.Errorf("fleetkeys: write the fleet's key %s: %w", is.Name(), err)
		}
		if taken && used(is) {
			did.InUse = is.ID
			log.InfoContext(ctx, "fleet_key_in_use", "key", is.ID, "instead_of", inUse.ID)
		} else if taken {
			log.InfoContext(ctx, "fleet_key_made", "key", is.ID, "to_follow", inUse.ID, "signs_everybody_out", op != "")
		}
	}
}

// last is the entry of the last key that came into use, sealed under whatever any of held has it under, and the one that comes after
// it, nil where there is none: the newest of those of a higher rank that came after everybody was signed out last.
func last(held []coord.FleetKey) (inUse coord.FleetKey, next *coord.FleetKey) {
	inUse = slices.MaxFunc(held, byUse)
	inUse.Sealed = sealsOf(inUse, held)
	for _, is := range slices.Backward(each(held)) {
		if is.Rank > inUse.Rank && cameAfter(held, is, outBy(inUse)) {
			return inUse, &is
		}
	}
	return inUse, nil
}

// unused reports whether nothing is under is, one of held, as far as the store tells: it never came into use there, and its rank is
// above that of the first which did. WHERE THE STORE TOOK THE PLACE OF A LOST ONE it doesn't say which had been in use before that
// first one. Those are of a lower rank.
func unused(held []coord.FleetKey, is coord.FleetKey) bool {
	var first coord.FleetKey
	for _, use := range held {
		switch {
		case !used(use):
		case use.ID == is.ID:
			return false
		case !used(first) || use.Use < first.Use:
			first = use
		}
	}
	return used(first) && is.Rank > first.Rank
}

// standing is how they stand where held is stored.
func standing(held []coord.FleetKey) Standing {
	inUse, next := last(held)
	out := Standing{InUse: Key{inUse.ID, inUse.MadeAt, inUse.By, inUse.UsedSince}}
	if next != nil {
		out.Next = &Key{next.ID, next.MadeAt, next.By, next.UsedSince}
	}
	return out
}

// outBy names the key by which everybody was signed out last while is is in use: that one, or the one that it came after. It is "" where nobody
// ever was.
func outBy(is coord.FleetKey) string {
	if is.SignsOut != "" {
		return is.ID
	}
	return is.After
}

// lastOut names the newest of held that signs everybody out and came after the one called out, or else that one.
func lastOut(held []coord.FleetKey, out string) string {
	for _, is := range slices.Backward(each(held)) {
		if is.SignsOut != "" && cameAfter(held, is, out) {
			return is.ID
		}
	}
	return out
}

// cameAfter reports whether is is the key called out, or was made by somebody who had read that one, or one that came after it. SO NONE DID THAT
// WAS ANYWHERE BEFORE IT, whatever its rank.
func cameAfter(held []coord.FleetKey, is coord.FleetKey, out string) bool {
	for out != "" && is.ID != out && is.After != out {
		i := slices.IndexFunc(held, func(h coord.FleetKey) bool { return h.ID == is.After && h.Rank < is.Rank })
		if i < 0 {
			return false
		}
		is = held[i]
	}
	return true
}

// signsOut reports whether everybody is signed out for op once is is in use: whether it came after a key that was made for that.
func signsOut(held []coord.FleetKey, is coord.FleetKey, op string) bool {
	return slices.ContainsFunc(held, func(out coord.FleetKey) bool { return out.SignsOut == op && cameAfter(held, is, out.ID) })
}

// lost reports whether each of said has said that it can't open is.
func lost(is coord.FleetKey, said []Said) bool {
	return !slices.ContainsFunc(said, func(n Said) bool { return !slices.Contains(n.Shut, is.ID) })
}

// behind are those of said that haven't said yet what so asks of them about is.
func behind(is coord.FleetKey, said []Said, so func(Said, coord.FleetKey) bool) []Waiting {
	var out []Waiting
	for _, n := range said {
		if so(n, is) {
			continue
		}
		waits := Waiting{Node: n.Node}
		if slices.Contains(n.Shut, is.ID) {
			waits.Needs = sealers(is)
		}
		out = append(out, waits)
	}
	return out
}
