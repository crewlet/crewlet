package engine

import (
	"context"
	"time"

	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/provision"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/setup"
)

// Provisioning a third-party app from the API. The reconcile loop runs each
// pass with no sink and no webhook base, since minting a credential and
// registering a hook are not a timer's decisions; a pass here supplies both
// because a person asked. The pass function is the loop's own: an adapter
// only resolves the config, builds the client and hands over the two.

// setupPasses are the third-party apps this build can provision over the API.
//
// The agents' own SSH access is the access sync's alone.
func (e *Engine) setupPasses() []setup.Pass {
	return []setup.Pass{
		&sshPass{engine: e},
	}
}

// ownSurfaces is what the loop looks at of this build's own: each one's pass, paired with
// the seam that removes the surface.
func (e *Engine) ownSurfaces() []integration.Registration {
	drop := e.disconnectors()
	out := make([]integration.Registration, 0, len(integration.Kinds))
	for _, pass := range e.setupPasses() {
		out = append(out, integration.Registration{
			Reconciler:   &passConverger{pass: pass, engine: e},
			Disconnector: drop[pass.Kind()],
		})
	}
	return out
}

// SetupRunner is the pass runner this node serves, built once
// ([Engine.setupRunner]), or nil on an Engine with no fleet store (a test's
// hand-built one; [New] refuses that). A second runner in the engine would be
// a second in-process claim map, leaving the loop and the dashboard unguarded
// against each other; a caller wanting its own clock uses [setup.NewRunner].
func (e *Engine) SetupRunner() *setup.Runner {
	if e == nil || e.setupRunner == nil {
		return nil
	}
	return e.setupRunner()
}

// newSetupRunner builds the one runner. Called through a [sync.OnceValue]
// installed by the constructor.
func (e *Engine) newSetupRunner() *setup.Runner {
	if e.backends == nil || e.backends.Fleet == nil {
		return nil
	}
	return setup.NewRunner(e.setupPasses(), e.setupDuty, nil).WithConnections(e.connectionPass)
}

// holdSurface takes the guard an operator's pass takes in
// [setup.Runner.Execute] (the in-process claim and the fleet lease) for the
// writers that bypass it: the reconcile worker around a whole visit, and a
// disconnect's teardown. So all three exclude each other.
//
// Work must run on the returned context: it carries [setup.PassDeadline],
// strictly inside [setup.LeaseTTL], and the lease is never renewed mid-pass.
// With no runner ([Engine.SetupRunner]) held is true, the deadline still
// applies, and release is the cancel.
func (e *Engine) holdSurface(
	ctx context.Context, kind integration.Kind,
) (context.Context, func(), bool, error) {
	// A nil runner takes [setup.Runner.Hold]'s nil-receiver branch: the rule
	// for an unguarded hold lives with the guard.
	return e.SetupRunner().Hold(ctx, kind)
}

// setupDutyName is the ONE lease name a surface's provisioning is serialized
// under, by the dashboard's pass and the reconcile loop alike: leases are
// keyed by name, so two spellings would be two locks excluding nothing. The
// loop's singleton name stays separate; it answers which node runs the loop,
// not who is writing at this surface.
func setupDutyName(kind integration.Kind) string {
	return "setup-provision-" + string(kind)
}

// setupDuty is the fleet lease held while anything writes at one integration:
// an operator's pass, a reconcile tick or a disconnect. Two overlapping could
// create an account the other is deleting, or remove a webhook being
// registered. The TTL is a backstop for a node that died mid-run, not the
// work's deadline; the lease is given back when the work ends.
func (e *Engine) setupDuty(kind integration.Kind) setup.Duty {
	hold := e.workerHold(setupDutyName(kind), setup.LeaseTTL)
	if hold == nil {
		return nil
	}
	return setup.Duty(hold)
}

// SetupSink is the recorder a pass writes minted credentials through, each
// durable before the next is minted.
//
// by is who the run is for (the person who pressed Connect, or [loopActor]
// for a timer's pass), recorded on every sealed row and on the revision the
// rebuild writes. It errs only for an engine with no company secret store,
// which [New] never builds: a caller reports that as a wiring fault, never
// carries on with nothing sealed.
func (e *Engine) SetupSink(by iam.Actor) (provision.TokenSink, error) {
	seal, err := e.sealer(by)
	if err != nil {
		return nil, err // never a typed nil, which reads as a sink
	}
	return seal, nil
}

// SetupSecrets is the company's sealed store as a person's setup form is saved
// to it.
//
// WHAT IT SEALS THIS NODE READS AT ONCE, as it does what a pass seals
// ([refreshingSink]), where every other node reads it with the revision the save
// ends in. An agent's own secret is named by no document, so the answer to a save
// could not say that it is there, nor the sync the save starts sign in with it.
func (e *Engine) SetupSecrets(store *fleetsecrets.Store) FormSecrets {
	return FormSecrets{Store: store, engine: e}
}

// FormSecrets is [Engine.SetupSecrets]: the fleet's store, read and removed
// from as it is, whose writes this node takes up at once.
type FormSecrets struct {
	*fleetsecrets.Store
	engine *Engine
}

// Set implements [setup.Secrets].
func (s FormSecrets) Set(ctx context.Context, name, value string, by secrets.Author,
	source secrets.Source, now time.Time) error {

	if err := s.Store.Set(ctx, name, value, by, source, now); err != nil {
		return err
	}
	s.engine.refreshSecrets(ctx)
	return nil
}

// refreshingSink republishes what a run sealed, so the company runs on it.
//
// `${VAR}` resolves from a snapshot taken at apply time and minting advances
// no epoch, so without this a sealed value stays unresolved and the next
// tick mints again, for ever. After each Flush that wrote, it refreshes the
// snapshot (the value becomes resolvable), passes this node's held seats over
// their tool servers ([Engine.passHeldSeats]), the one rebuild a node can do
// alone, and requests a re-activation so everything that already resolved
// the old value is rebuilt ([Engine.rebuildForSealedSecrets]). After Flush,
// not per Record: a run rolled back leaves the snapshot where it was.
type refreshingSink struct {
	provision.TokenSink
	engine *Engine

	// store and author are the sink's own, for a value that must not
	// replace another ([refreshingSink.Create]).
	store  *fleetsecrets.Store
	author secrets.Author

	// by is who this run is for, so the revision the rebuild writes is
	// credited to them rather than the reconcile loop; the sink stamps the
	// same party on every secret record.
	by iam.Actor

	// changed is whether a value was sealed or cleared since the last Flush,
	// not since the run began: a pass flushes twice (its company work, then
	// its seats' access sync), and the second's seals must refresh too.
	changed bool
}

func (s *refreshingSink) Record(ctx context.Context, name, value string) error {
	if err := s.TokenSink.Record(ctx, name, value); err != nil {
		return err
	}
	s.changed = true
	return nil
}

// Replace is Record with a way back ([fleetsecrets.Store.Replace]).
func (s *refreshingSink) Replace(ctx context.Context, name, value string) (func(context.Context) error, error) {
	s.changed = true
	return s.store.Replace(ctx, name, value, s.author, secrets.SourceProvision, time.Now().UTC())
}

// Forget implements [provision.TokenSink], and marks the snapshot stale: a
// value cleared from the store still resolves from the snapshot until it is
// refreshed, and a seat turned off would go on starting its tool with the
// credential its off revoked.
func (s *refreshingSink) Forget(ctx context.Context, names ...string) error {
	err := s.TokenSink.Forget(ctx, names...)
	if len(names) > 0 {
		s.changed = true
	}
	return err
}

// ForgetWhile is [refreshingSink.Forget] for a teardown: everything sealed that
// match names, as long as still says so ([fleetsecrets.Store.UnsetWhile]).
func (s *refreshingSink) ForgetWhile(ctx context.Context, still func(context.Context) error, match func(name string) bool) error {
	s.changed = true
	return s.store.UnsetWhile(ctx, still, match)
}

func (s *refreshingSink) Flush(ctx context.Context) error {
	err := s.TokenSink.Flush(ctx)
	// Even on a failed Flush: a write-through sink already made its values
	// durable.
	if s.changed {
		s.changed = false
		// This node's held seats first, without waiting on a re-activation
		// that can fail; only when a snapshot was actually installed.
		if s.engine.refreshSecrets(ctx) {
			s.engine.passHeldSeats(ctx)
		}
		// No context on purpose: ctx is the pass's, bounded by
		// [setup.PassDeadline] inside the surface lease, while the
		// re-activation outlives the pass and needs no lease.
		// [republisher.startNow] runs it on a background context that
		// [Engine.rebuildForSealedSecrets] bounds itself.
		//nolint:contextcheck // detached by design; see [republisher.request]
		s.engine.republish.request(s.by, s.engine.rebuildForSealedSecrets)
	}
	return err
}

// rebuildForSealedSecrets re-activates the current revision so everything
// built at apply time (parsers, transports, provider clients, MCP
// children) is
// rebuilt against credentials a pass just sealed. A snapshot refresh reaches
// only what resolves from then on.
//
// Re-activating, not re-running the reconcilers here: every node built its
// own wiring, and moving the append-only activation pointer to an unchanged
// revision (the control plane's credential-rotation gesture) is what every
// node watches. Requests are coalesced by [republisher]: an apply brings a
// pass forward, and a pass that never converges would otherwise seal, and so
// rebuild, as fast as an apply completes.
func (e *Engine) rebuildForSealedSecrets(ctx context.Context, by iam.Actor) {
	writer := e.configWriterOrNil()
	if writer == nil {
		// No config surface (a worker-only node, or before the API is
		// wired): the values are durable and resolvable, and the next apply
		// from anywhere rebuilds.
		log.WarnContext(ctx, "sealed_credentials_not_republished",
			"detail", "this node cannot re-activate the revision, so anything "+
				"built at the last apply but this node's seat tool servers keeps "+
				"the credential it resolved then; POST /config/reload once a node "+
				"with the config surface is up")
		return
	}
	// Detached and bounded: the pass's context may be all but spent and is
	// cancelled when the pass ends, which would leave the stale wiring.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), setup.RecordDeadline)
	defer cancel()
	if by.Name == "" {
		by = loopActor()
	}
	if err := writer.Reload(ctx,
		"reload after provisioning sealed a credential", by); err != nil {
		log.ErrorContext(ctx, "sealed_credentials_not_republished", "error", err,
			"detail", "the credentials are sealed and resolvable, and this node's "+
				"seat tool servers are brought onto them, but the "+
				"parsers and transports built at the last apply — and every other "+
				"node's tool servers — still hold what they resolved then; "+
				"POST /config/reload")
		return
	}
	log.InfoContext(ctx, "sealed_credentials_republished",
		"detail", "the revision was re-activated so every node rebuilds against "+
			"the credentials this pass sealed")
}
