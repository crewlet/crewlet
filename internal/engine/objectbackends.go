package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
)

// WHERE THE COMPANY'S FILES ARE, as the fleet's record says it ([coord.ObjectBackends]) and as a node's `store.objects`
// does: each in the other's terms, and the two writes of the record there are, a new fleet's first one and the one that
// has it name another store.

// recordTries is how often a write of the record is judged anew against one that came first. Only a node's start, the
// last pass of a move and a restore write it, so a third time is already one nobody has seen.
const recordTries = 3

// errRecordContended is a write that others came before each time.
var errRecordContended = errors.New("others keep writing the fleet's record of where the company's files are. Try again")

// objectBackendOf is the object store that o names as the fleet's record has it ([config.StoreObjects.Recorded]).
func objectBackendOf(o config.StoreObjects) (coord.ObjectBackend, error) {
	settings, err := o.Recorded()
	if err != nil {
		return coord.ObjectBackend{}, fmt.Errorf("write down which object store %s is: %w", o.Identity(), err)
	}
	return coord.ObjectBackend{Settings: settings}, nil
}

// storeObjectsOf is b as a node's settings would name it.
func storeObjectsOf(b coord.ObjectBackend) (config.StoreObjects, error) {
	o, err := config.RecordedStoreObjects(b.Settings)
	if err != nil {
		return config.StoreObjects{}, fmt.Errorf("the fleet's record of where the company's files are names an object "+
			"store that this build can't read: %w", err)
	}
	return o, nil
}

// objectStoreNamed is which object store b is, whatever it says of how that is reached ([config.StoreObjects.Identity]).
func objectStoreNamed(b coord.ObjectBackend) (string, error) {
	o, err := storeObjectsOf(b)
	return o.Identity(), err
}

// objectsOnBroker is what the broker's own bucket is called where the company's files are in it.
var objectsOnBroker = config.StoreObjects{}.Identity()

// objectsIn is which object store the company's new files go into, as this node last heard, "" on one that has none.
func (b *Backends) objectsIn() string {
	if b == nil || b.Objects == nil {
		return ""
	}
	return b.Objects.Kept().In.Name
}

// agreeObjects has the fleet's record say that the company's files are where o says, unless it says already where they
// are, and answers what it says.
func agreeObjects(ctx context.Context, fleet coord.ObjectStores, o config.StoreObjects) (coord.ObjectBackends, error) {
	first, err := objectBackendOf(o)
	if err != nil {
		return coord.ObjectBackends{}, err
	}
	for range recordTries {
		held, found, err := fleet.ObjectBackends(ctx)
		if err != nil || found {
			return held, err
		}
		if held, found, err = fleet.SetObjectBackends(ctx, coord.ObjectBackends{In: first}); err != nil || found {
			return held, err
		}
	}
	return coord.ObjectBackends{}, errRecordContended
}

// pointObjects has the record say that the company's files are where to says. It must say that they are in from until
// then, or where to says already.
func pointObjects(ctx context.Context, fleet coord.ObjectStores, from string, to config.StoreObjects) error {
	next, err := objectBackendOf(to)
	if err != nil {
		return err
	}
	for range recordTries {
		held, found, err := fleet.ObjectBackends(ctx)
		if err != nil {
			return err
		}
		if !found {
			return errors.New("the fleet has no record of where the company's files are")
		}
		in, err := storeObjectsOf(held.In)
		if err != nil {
			return err
		}
		switch in.Identity() {
		case to.Identity():
			return nil
		case from:
		default:
			return fmt.Errorf("the fleet's record says by now that the company's files are in %s, no longer in %s",
				in.Identity(), from)
		}
		held.In, held.Also, held.Next, held.Closed = next, nil, nil, false
		if _, ok, err := fleet.SetObjectBackends(ctx, held); err != nil || ok {
			return err
		}
	}
	return errRecordContended
}
