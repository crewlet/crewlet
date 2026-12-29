// Package provision is the integration-agnostic half of minting credentials:
// where a pass over an integration records what it mints ([TokenSink]), and
// what a teardown stranded ([Removed]).
//
// It imports nothing of the engine but internal/secrets, so any layer may
// import it.
package provision

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/secrets"
)

// TokenSink records the credentials a pass mints.
//
// Every method takes a context because the store is REMOTE. Buffering and
// flushing at the end opens a window where a credential exists at the
// third-party app and nowhere else: a process dying there leaves a live,
// unrecorded token nobody knows to revoke. Write-through closes it.
type TokenSink interface {
	// Record persists one minted credential under the variable that
	// references it. It returns only after the value is durable.
	Record(ctx context.Context, name, value string) error

	// Forget removes values whose accounts have been removed: their sealed
	// credentials read like live ones. Not best effort: a failure must fail
	// the teardown, so the block stays, the surface holds in
	// PhaseDisconnecting and the next attempt retries; a swallowed one drops
	// the block with the credentials still sealed.
	//
	// ONLY WHAT A TEARDOWN NAMED: the names off a [Removed], a seat's OWN
	// credentials, never a company-level one, which survives a disconnect by
	// design and may be shared with another deployment.
	Forget(ctx context.Context, names ...string) error

	// Flush completes the run. Every Record was durable; what is left is for
	// the running company to read what the run recorded.
	Flush(ctx context.Context) error

	// Value reads back what this sink carries for a variable: the VALUE, not
	// a yes/no, because the honest test is using the credential. Without it
	// the only option is minting fresh on every run, an outage, since the
	// engine runs with the OLD value and rotating it revokes what every agent
	// uses.
	Value(ctx context.Context, name string) (string, bool, error)
}

// SecretStore is the encrypted store a minted credential is recorded in.
type SecretStore interface {
	Set(ctx context.Context, name, value string, by secrets.Author,
		source secrets.Source, now time.Time) error
	Get(ctx context.Context, name string) (string, error)
	Unset(ctx context.Context, name string) (bool, error)
}

// SecretStoreSink writes minted credentials into the encrypted secret store.
type SecretStoreSink struct {
	values SecretStore
	by     secrets.Author
}

// NewSecretStoreSink builds the sink, recording every value it seals under by:
// the party the run is for and the credential it came through.
func NewSecretStoreSink(values SecretStore, by secrets.Author) *SecretStoreSink {
	return &SecretStoreSink{values: values, by: by}
}

// Record implements [TokenSink], write-through, as [secrets.SourceProvision].
func (s *SecretStoreSink) Record(ctx context.Context, name, value string) error {
	return s.values.Set(ctx, name, value, s.by, secrets.SourceProvision, time.Now().UTC())
}

// Value implements [TokenSink].
func (s *SecretStoreSink) Value(ctx context.Context, name string) (string, bool, error) {
	value, err := s.values.Get(ctx, name)
	switch {
	case errors.Is(err, secrets.ErrNotFound):
		return "", false, nil
	case err != nil:
		// UNREADABLE IS NOT ABSENT. A store that cannot be read would
		// otherwise make every credential look missing, and the caller
		// would rotate the lot: the outage this exists to prevent,
		// arriving through the failure path instead.
		return "", false, err
	}
	value = strings.TrimSpace(value)
	return value, value != "", nil
}

// Forget implements [TokenSink]: it unsets each name in the sealed store.
//
// A NAME THAT IS NOT THERE IS NOT A FAILURE. [SecretStore.Unset] reports
// whether a row existed, and a teardown names the END STATE it established,
// so a retry after a partial deletion finds some names already gone and must
// read that as success, not as a reason to hold the disconnect open for ever.
func (s *SecretStoreSink) Forget(ctx context.Context, names ...string) error {
	var stuck []string
	for _, name := range names {
		if _, err := s.values.Unset(ctx, name); err != nil {
			stuck = append(stuck, name)
		}
	}
	if len(stuck) > 0 {
		return fmt.Errorf("provision: these secrets belong to accounts that "+
			"have been removed and could not be deleted, so they are still "+
			"sealed and still resolving: %s", strings.Join(stuck, ", "))
	}
	return nil
}

// Flush implements [TokenSink]. Nothing to do: every Record was durable.
func (s *SecretStoreSink) Flush(context.Context) error { return nil }
