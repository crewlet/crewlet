package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/secrets"
)

const (
	// moduleRenewalClass is the lease a node holds while it fetches a value of a module's
	// with one that works once.
	moduleRenewalClass coord.Class = "module_renewal"

	// moduleRenewalReads bounds reading the store again once the lease is held, and
	// moduleRenewalTTL covers that and all that the lease is held for after it.
	moduleRenewalReads = 15 * time.Second
	moduleRenewalTTL   = moduleRenewalReads + call.Renewing

	// moduleRenewalWait is how long a request waits for another node's fetch before it fails,
	// to be made again: a sign-in's, for the same reason.
	moduleRenewalWait = oauthRenewalWait
)

// moduleRenewer is the engine's own name on what it seals here.
var moduleRenewer = secrets.Author{Name: "module", Kind: string(iam.ActorSystem)}

// moduleRenewals is the [call.Keeper] of one connection: what its module's requests fetch with
// a value that works once, sealed in the estate under the names of space, where no operator
// surface reads it.
type moduleRenewals struct {
	engine *Engine
	space  module.Space
}

// moduleRenewalResource is the lease on the row of that name, by a digest of it: up to four
// names that people chose stand in a row's, 180 bytes, twice the widest of any other lease's
// ([coord.MaxLeaseNameBytes]).
func moduleRenewalResource(row string) string {
	sum := sha256.Sum256([]byte(row))
	return moduleRenewalClass.Resource(hex.EncodeToString(sum[:]))
}

func (r moduleRenewals) Turn(ctx context.Context, name string) (func(), error) {
	row := r.space.Renewed(name)
	release, err := r.engine.holdShortLease(ctx, shortLease{resource: moduleRenewalResource(row), on: row,
		ttl: moduleRenewalTTL, wait: moduleRenewalWait})
	switch {
	case errors.Is(err, errLeaseHeld):
		return nil, errors.New("another node is fetching it; the next request asks again")
	case err != nil:
		return nil, fmt.Errorf("taking the lease on it: %w", err)
	}
	// WHAT A PERSON PASTED ON ANOTHER NODE may not have come to this one yet, and asking with
	// the last value would use up what the company's setup goes on from.
	reading, stop := context.WithTimeout(ctx, moduleRenewalReads)
	defer stop()
	if !r.engine.refreshSecrets(reading) {
		release()
		return nil, errors.New("what it is fetched with could not be read again")
	}
	return release, nil
}

func (r moduleRenewals) Held(ctx context.Context, name string) (string, uint64, error) {
	estate, err := r.engine.fleetReady()
	if err != nil {
		return "", 0, err
	}
	held, _, err := estate.Held(ctx, r.space.Renewed(name))
	return held.Value, held.Version, err
}

func (r moduleRenewals) Put(ctx context.Context, name, text string, version uint64) (bool, error) {
	estate, err := r.engine.fleetReady()
	if err != nil {
		return false, err
	}
	if version == 0 {
		return estate.Create(ctx, r.space.Renewed(name), text, moduleRenewer, secrets.SourceProvision, r.engine.now())
	}
	return estate.Swap(ctx, r.space.Renewed(name), text, version, moduleRenewer, secrets.SourceProvision, r.engine.now())
}

// dropRenewed deletes all that is kept so for the connection of that name, of a module it was
// to before as well: no operator surface shows a person what is left there.
func (e *Engine) dropRenewed(ctx context.Context, connection string) error {
	estate, err := e.fleetReady()
	if err != nil {
		return err
	}
	names, err := estate.Names(ctx, module.RenewedOwner)
	if err != nil {
		return err
	}
	for _, name := range names {
		if !module.RenewedAt(connection, name) {
			continue
		}
		if _, err := estate.Delete(ctx, name); err != nil {
			return err
		}
	}
	return nil
}
