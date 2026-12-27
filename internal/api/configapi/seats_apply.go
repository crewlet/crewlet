package configapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
)

// Writing SEVERAL SEATS AS ONE REVISION, and rewriting the stored document
// itself: what an in-process caller needs beyond a merge patch or an entity.
//
// AN AGENTS TAB SAVE CHANGES MANY SEATS AT ONCE, as one decision. One write
// per seat would be many activations, and a failure part way would leave half
// the save. So every seat is changed on one decoded copy of the fleet's
// revision, spliced into the stored bytes, and activated once.
//
// A MIGRATION READS WHAT THIS BUILD CANNOT REPRESENT: a retired key is dropped
// from the struct and carried back on every write ([config.CarryUnknown]), so
// a migration reads a retired value from the stored tree and removes the key
// there, or the next write restores it.

// SeatEdit is one seat's change in a [Service.ApplySeats] write.
type SeatEdit struct {
	// Handle is the seat's handle, its address in the document.
	Handle string

	// Edit changes the seat in place. It is handed this build's decoded
	// seat, on a copy of the fleet's revision; an error refuses the whole
	// write and nothing is stored.
	Edit func(*config.Role) error
}

// ApplySeatsRequest is one write of several seats.
type ApplySeatsRequest struct {
	// Seats are the seats the write changes, each named once.
	Seats []SeatEdit

	// Summary is the audit sentence stored on the revision.
	Summary string

	// By is who the revision records as its author; see [ApplyRequest.By].
	By iam.Actor

	// Expect is the revision the caller built this edit on, empty for
	// unconditional. See [ApplyRequest.Expect].
	Expect string

	// Stated is Expect having come from the request's If-Match header, so a
	// race it loses is a failed precondition (412) rather than a conflict
	// (409). See [ApplyRequest.Stated].
	Stated bool
}

// ErrSeatNamedTwice reports a write naming one seat in two edits, which would
// leave the second edit judging a seat the first already changed.
var ErrSeatNamedTwice = errors.New("configapi: a seat is named twice in one write")

// ApplySeats changes every seat the request names on one copy of the fleet's
// revision and activates the result as ONE revision.
//
// The refusals are the write's: a [*RacedError] for a stale Expect, an
// [*EntityError] for a seat the document does not carry, and a
// [*ValidationError] for a company the change leaves invalid.
func (s *Service) ApplySeats(ctx context.Context, req ApplySeatsRequest) (Applied, error) {
	prepared, err := s.prepareSeats(ctx, req)
	if err != nil {
		return Applied{}, err
	}
	return s.commit(ctx, prepared, req.Summary)
}

// SeatsCheck is a dry run of [Service.ApplySeats]: the company the write would
// store, the revision it was built on, and its warnings, each marked with
// whether the write introduces it. Nothing is stored.
type SeatsCheck struct {
	Company  *config.Company
	Base     string
	Warnings []config.CheckedWarning
}

// CheckSeats is [Service.ApplySeats] judged and not stored: the same draft, the
// same rules, in the same order, so a check cannot answer "valid" for a write
// the save would refuse.
func (s *Service) CheckSeats(ctx context.Context, req ApplySeatsRequest) (SeatsCheck, error) {
	prepared, err := s.prepareSeats(ctx, req)
	if err != nil {
		return SeatsCheck{}, err
	}
	return SeatsCheck{Company: prepared.company, Base: prepared.base.ID,
		Warnings: checkedWarnings(prepared)}, nil
}

// prepareSeats builds and checks a several-seat write.
func (s *Service) prepareSeats(ctx context.Context, req ApplySeatsRequest) (*prepared, error) {
	handles := make([]string, 0, len(req.Seats))
	for _, edit := range req.Seats {
		handle := strings.TrimSpace(edit.Handle)
		if handle == "" || edit.Edit == nil {
			return nil, &EntityError{Err: fmt.Errorf("%w: a seat edit names no seat "+
				"or changes nothing", ErrNoSuchEntity)}
		}
		if slices.Contains(handles, handle) {
			return nil, &EntityError{Err: fmt.Errorf("%w: %q", ErrSeatNamedTwice, handle)}
		}
		handles = append(handles, handle)
	}
	access := entityKinds[EntityRoles]
	d := draft{
		expect: req.Expect, stated: statedPrecondition(req.Stated, req.Expect), requireActive: true, by: req.By,
		rules: authoredRules, authored: true,
		build: func(b base) (*config.Company, []byte, error) {
			// A SECOND COPY, as a one-entity write makes: the edits land on
			// a document that still holds everything they do not touch,
			// and the prior stays the unmodified side the mask restore
			// reads from.
			spliced, err := config.DecodeCompany(b.document)
			if err != nil {
				return nil, nil, fmt.Errorf("configapi: decode the active revision: %w", err)
			}
			if err = EditSeats(spliced, req.Seats); err != nil {
				return nil, nil, err
			}
			spliced.RestoreRedacted(b.prior)
			document := b.document
			for _, handle := range handles {
				entity, _ := access.find(spliced, handle)
				if document, err = spliceStored(document, access, handle, entity,
					false); err != nil {
					return nil, nil, err
				}
			}
			return spliced, document, nil
		},
	}
	return s.prepare(ctx, d)
}

// MigrateRequest rewrites the stored document of the fleet's revision.
type MigrateRequest struct {
	// Transform rewrites the stored document, decoded as a tree (objects,
	// lists and scalars, every number as the text it was stored as), in
	// place. It reports whether it changed anything: a migration that has
	// already run reports false, and nothing is written.
	Transform func(root map[string]any) (changed bool, err error)

	// Summary is the audit sentence stored on the revision.
	Summary string

	// By is the revision's author: the engine's own name for a migration
	// the engine runs.
	By iam.Actor

	// Expect is the revision the migration was planned on
	// ([Service.StoredDocument]), so what it moved before writing is what
	// the document it writes over names. A later revision is refused
	// [*RacedError], and the migration plans again.
	Expect string
}

// ErrNothingToMigrate reports a migration whose transform changed nothing,
// which is the answer every start after the first gets.
var ErrNothingToMigrate = errors.New("configapi: the document needs no migration")

// Migrate rewrites the fleet's revision through req.Transform and activates
// the result as one revision, held to req.Expect and built on the revision it
// read (a compare-and-set, so two nodes migrating at once store one revision
// and the other is refused [*RacedError]). [ErrNothingToMigrate] when the transform changed nothing, and
// [ErrNoActiveRevision] when the fleet runs no company.
//
// HELD TO THE RULES A RUNNING COMPANY DEPENDS ON, not to every rule an author
// is: the document is the company's own, migrated for it, and a migration
// refused over an unrelated advisory the company already carried would leave it
// on the shape this build no longer reads at all.
func (s *Service) Migrate(ctx context.Context, req MigrateRequest) (Applied, error) {
	if req.Transform == nil {
		return Applied{}, fmt.Errorf("configapi: a migration needs a transform")
	}
	d := draft{
		expect: req.Expect, requireActive: true, by: req.By,
		rules: runnableRules,
		build: func(b base) (*config.Company, []byte, error) {
			tree, err := decodeTree(b.document)
			if err != nil {
				return nil, nil, fmt.Errorf("configapi: decode the active revision: %w", err)
			}
			root, _ := tree.(map[string]any)
			if root == nil {
				return nil, nil, fmt.Errorf("configapi: the active revision is not a document")
			}
			changed, err := req.Transform(root)
			if err != nil {
				return nil, nil, err
			}
			if !changed {
				return nil, nil, ErrNothingToMigrate
			}
			document, err := json.Marshal(root)
			if err != nil {
				return nil, nil, fmt.Errorf("configapi: encode the migrated config: %w", err)
			}
			company, err := config.DecodeCompany(document)
			if err != nil {
				return nil, nil, fmt.Errorf("configapi: decode the migrated config: %w", err)
			}
			return company, document, nil
		},
	}
	// THE BASE IS THE REVISION THE TRANSFORM READ, whatever the pointer
	// names by the time it is stored: [Service.prepare] reads it, and
	// [Service.commit] names it in the compare-and-set.
	prepared, err := s.prepare(ctx, d)
	if err != nil {
		return Applied{}, err
	}
	return s.commit(ctx, prepared, req.Summary)
}

// StoredDocument is the fleet's revision as stored, decoded as a tree (every
// number as the text it was stored as), UNREDACTED, and the revision it is:
// what a migration plans from before it writes ([Service.Migrate]).
// [ErrNoActiveRevision] when the fleet runs no company. For an in-process
// caller; never answered to a request.
func (s *Service) StoredDocument(ctx context.Context) (map[string]any, string, error) {
	cur, found, err := s.current(ctx)
	if err != nil {
		return nil, "", err
	}
	if !found {
		return nil, "", ErrNoActiveRevision
	}
	document, _, err := s.openDocument(cur)
	if err != nil {
		return nil, "", fmt.Errorf("configapi: open the active revision: %w", err)
	}
	tree, err := decodeTree(document)
	if err != nil {
		return nil, "", fmt.Errorf("configapi: decode the active revision: %w", err)
	}
	root, _ := tree.(map[string]any)
	if root == nil {
		return nil, "", fmt.Errorf("configapi: the active revision is not a document")
	}
	return root, cur.revision.ID, nil
}

// Managed reports a deployment whose company document only named systems
// write (`api.auth.company_writers`): an operator rendering it from its
// custom resources, typically. Every surface that writes the document answers
// such a deployment read-only, and says where a change is made instead.
func (s *Service) Managed() bool { return len(s.writers.CompanyWriters) > 0 }

// EditSeats applies edits to doc in place, each to the seat its handle names:
// the one way a seat edit lands, for a write and for a draft measured first.
func EditSeats(doc *config.Company, edits []SeatEdit) error {
	access := entityKinds[EntityRoles]
	for _, edit := range edits {
		found, ok := access.find(doc, strings.TrimSpace(edit.Handle))
		if !ok {
			return &EntityError{Err: fmt.Errorf("%w: no seat %q", ErrNoSuchEntity, edit.Handle)}
		}
		if err := edit.Edit(found.(*config.Role)); err != nil {
			return &EntityError{Err: err}
		}
	}
	return nil
}

// DisconnectRequest removes one integration's block from the company document.
type DisconnectRequest struct {
	// Kind is the integration, as `integrations.<kind>` names its block.
	Kind string

	// Summary is the audit sentence stored on the revision.
	Summary string

	// By is who the revision records as its author; see [ApplyRequest.By].
	By iam.Actor

	// Engine marks the engine's own write, made by its teardown once the
	// vendor's half has finished; see [ApplyRequest.Engine].
	Engine bool

	// Expect and Stated are the revision the caller built on and whether its
	// request named it in an If-Match header; see [ApplyRequest.Expect].
	Expect string
	Stated bool
}

// Disconnected is what a disconnect wrote: the revision, and the seats it
// turned off at the integration, by handle.
type Disconnected struct {
	Applied
	SeatsOff []string
	// Consent is what became of the integration's consent grant, nil where
	// it held none.
	Consent *ConsentRevocation
}

// ConsentRevocation is an integration's consent grant given up with its block:
// what its vendor was asked, and the sentence a person reads about it.
type ConsentRevocation struct {
	Revocation string `json:"revocation"`
	Said       string `json:"said"`
}

// Disconnect removes an integration's block and turns off every seat that was
// on through the connection it held, as ONE revision.
//
// THE ONE WRITER OF A DISCONNECT, for the engine's teardown and a forced one
// alike. The merge patch `{"integrations":{kind:null}}` alone is refused where
// an agent is still on at an integration the company has not connected
// (Jira, Confluence, SSH), so the teardown would retry for ever.
// The seats go off in the same revision the block leaves in
// ([config.Company.TurnOffDisconnected]).
//
// The refusals are a write's: a [*RacedError] for a stale Expect and a
// [*ValidationError] for a company the change still leaves invalid.
func (s *Service) Disconnect(ctx context.Context, req DisconnectRequest) (Disconnected, error) {
	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		return Disconnected{}, &PatchError{Err: errEmptyPatch}
	}
	patch, encodeErr := json.Marshal(map[string]any{"integrations": map[string]any{kind: nil}})
	if encodeErr != nil {
		return Disconnected{}, fmt.Errorf("configapi: encode the disconnect of %s: %w", kind, encodeErr)
	}
	var off []string
	var prior *config.Company
	d := draft{
		expect: req.Expect, stated: statedPrecondition(req.Stated, req.Expect),
		requireActive: true, by: req.By, engine: req.Engine,
		rules: authoredRules, authored: true,
		build: func(b base) (*config.Company, []byte, error) {
			document, err := applyMergePatch(b.document, patch)
			if err != nil {
				return nil, nil, &PatchError{Err: err}
			}
			next, err := config.DecodeCompany(document)
			if err != nil {
				return nil, nil, fmt.Errorf("configapi: decode the disconnected config: %w", err)
			}
			next.RestoreRedacted(b.prior)
			prior = b.prior
			// THE SEATS ARE SPLICED INTO THE STORED BYTES one by one, as a
			// save of several seats is, so everything this build cannot
			// represent on a seat it turns off is carried. So is each seat
			// and unit a limit on the integration's tools goes from.
			off = next.TurnOffDisconnected(b.prior)
			seats, units := next.DropDisconnectedLimits(b.prior)
			for kind, changed := range map[string][]string{EntityRoles: append(seats, off...), EntityUnits: units} {
				access := entityKinds[kind]
				for _, id := range changed {
					entity, found := access.find(next, id)
					if !found {
						return nil, nil, &EntityError{Err: fmt.Errorf("%w: no %s %q", ErrNoSuchEntity, access.noun, id)}
					}
					if document, err = spliceStored(document, access, id, entity, false); err != nil {
						return nil, nil, err
					}
				}
			}
			return next, document, nil
		},
	}
	prepared, err := s.prepare(ctx, d)
	if err != nil {
		return Disconnected{}, err
	}
	applied, err := s.commit(ctx, prepared, req.Summary)
	if err != nil {
		return Disconnected{}, err
	}
	return Disconnected{Applied: applied, SeatsOff: off, Consent: s.giveUpConsent(ctx, prior, kind, req.By)}, nil
}

// giveUpConsent gives up kind's consent grant now that its block is gone,
// with the client the document before named. Nil where it held none. One the
// engine could not give up is `failed`, logged; the disconnect stands.
func (s *Service) giveUpConsent(ctx context.Context, prior *config.Company, kind string, by iam.Actor) *ConsentRevocation {
	revocation, said, held, err := s.grants.GiveUpIntegrationGrant(ctx, prior, kind)
	switch {
	case err != nil:
		log.WarnContext(ctx, "integration_grant_remove_failed", "integration", kind, "error", err,
			"by", by.Name, "operator", by.OperatorID,
			"detail", "the integration is disconnected; its sign-in could not be given up here")
		return &ConsentRevocation{Revocation: "failed", Said: "the engine could not give the sign-in up"}
	case !held:
		return nil
	}
	log.InfoContext(ctx, "integration_grant_removed", "integration", kind, "revocation", revocation,
		"by", by.Name, "operator", by.OperatorID)
	return &ConsentRevocation{Revocation: revocation, Said: said}
}
