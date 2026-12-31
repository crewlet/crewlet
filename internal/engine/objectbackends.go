package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/secrets"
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

// reachedBy is the settings by which a node whose own file says own reaches store: what every node is told of it
// ([coord.ObjectBackend.Told]), or else what the file says, which has to name the same store, since the record leaves the credentials out.
//
// THE BROKER'S OWN BUCKET EACH NODE REACHES, whatever its file says: it needs nothing but the broker that the node runs on.
func reachedBy(store coord.ObjectBackend, own config.StoreObjects) (config.StoreObjects, error) {
	is, err := storeObjectsOf(store)
	switch configured, fleet := own.Identity(), is.Identity(); {
	case err != nil:
		return config.StoreObjects{}, err
	case is.BackendOrDefault() == config.ObjectBackendNATS:
		is.NatsMaxBytes = own.NatsMaxBytes // How much it may hold there is a setting of its own.
	case !store.Told && configured != fleet:
		return config.StoreObjects{}, &ObjectStoreMismatchError{Configured: configured, Fleet: fleet}
	case !store.Told:
		return own, nil
	}
	return is, nil
}

// filesAt is store as a node whose own file says own reaches it, or as the record has it where such a node doesn't.
func filesAt(store coord.ObjectBackend, own config.StoreObjects) (config.StoreObjects, error) {
	if is, err := reachedBy(store, own); err == nil {
		return is, nil
	}
	return storeObjectsOf(store)
}

// filesIn is each store that the company's files may be in ([filesAt]): those that the fleet's record names, but for one that they only go into
// next, or own itself where none was opened yet. One that this build can't read isn't among them.
func (b *Backends) filesIn(own config.StoreObjects) []config.StoreObjects {
	if b == nil || b.Objects == nil {
		return []config.StoreObjects{own}
	}
	var out []config.StoreObjects
	record := b.Objects.Record()
	for _, store := range append([]coord.ObjectBackend{record.In}, record.Also...) {
		if is, err := filesAt(store, own); err == nil {
			out = append(out, is)
		}
	}
	return out
}

// Over is boot with the store that the company's files go into in the place of the one that it names, which the fleet's record may have told every
// node of since: what this node says of itself is what it does.
func (b *Backends) Over(boot *config.Bootstrap) *config.Bootstrap {
	if b == nil || b.Objects == nil || boot == nil {
		return boot
	}
	is, err := filesAt(b.Objects.Record().In, boot.Store.Objects)
	if err != nil {
		return boot
	}
	out := *boot
	out.Store.Objects = is
	return &out
}

// bucketKeys is a bucket's credentials by the names that they are kept under, both empty for one that names none.
type bucketKeys struct {
	id, secret string
	kept       *fleetsecrets.Store
}

// bucketKeysOf is the credentials that is, a store that every node is told of, names ([config.StoreObjects.KeyNames]), of which the
// company's own are kept in of.
func bucketKeysOf(is config.StoreObjects, of *Backends) (bucketKeys, error) {
	id, secret, err := is.KeyNames()
	if err != nil || id == "" {
		return bucketKeys{}, err
	}
	cipher, err := secrets.NewCipher(of.Keys.Sealing())
	if err != nil {
		return bucketKeys{}, fmt.Errorf("the fleet's keys: %w", err)
	}
	return bucketKeys{id: id, secret: secret, kept: fleetsecrets.New(of.Fleet, cipher)}, nil
}

// read is what they are now.
func (k bucketKeys) read(ctx context.Context) (id, secret string, err error) {
	if k.id == "" {
		return "", "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, jsprovision.LookupBudget)
	defer cancel()
	if id, err = k.value(ctx, k.id); err != nil {
		return "", "", err
	}
	if secret, err = k.value(ctx, k.secret); err != nil {
		return "", "", err
	}
	return id, secret, nil
}

// value is what is kept under name: the company's own, or this node's environment's where that has none, as for every `${NAME}`
// ([config.WithStore]). A SECRET STORE THAT DOESN'T ANSWER HAS NONE THAT IS KNOWN OF, so that what the environment has isn't used for it.
func (k bucketKeys) value(ctx context.Context, name string) (string, error) {
	value, err := k.kept.Resolve(ctx, name)
	if errors.Is(err, secrets.ErrNotFound) {
		value, _ = config.EnvSource{}.Lookup(name)
		err = nil
	}
	switch {
	case err != nil:
		return "", fmt.Errorf("read the secret %s, which the company's files are reached with: %w", name, err)
	case value == "":
		return "", fmt.Errorf("the company's files are reached with the secret %s, which neither the company's secret store nor this "+
			"node's environment holds: set it with `crewlet secrets set %s`", name, name)
	}
	return value, nil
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

// pointObjects has the record say that the company's files are where to says, and nowhere else. It must say that new ones
// go into from until then, or where to says already.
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
		switch is := in.Identity(); {
		case held.In.Same(next) && len(held.Also) == 0 && held.Next == nil && !held.Closed && held.Emptying == nil:
			return nil
		case is != from && is != to.Identity():
			return fmt.Errorf("the fleet's record says by now that the company's files are in %s, no longer in %s", is, from)
		}
		held.In, held.Also, held.Next, held.Closed, held.Emptying = next, nil, nil, false, nil
		if _, ok, err := fleet.SetObjectBackends(ctx, held); err != nil || ok {
			return err
		}
	}
	return errRecordContended
}
