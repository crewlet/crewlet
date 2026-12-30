package configapi

import (
	"context"
	"fmt"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/words"
)

// Writing ONE entity: the draft PUT /config/{kind}/{id} applies.
//
// The route splices into a copy of the active revision (what the caller did not
// send stays as stored), refuses a rename, restores masks a redacted read
// handed back, and validates the WHOLE document. So it is a draft of its own,
// carried by [Service.prepare] and [Service.commit] like a whole-document write.
// A MERGE PATCH CANNOT DO THIS: RFC 7396 replaces an array wholesale.
//
// THE SAME DRAFT RUNS IN-PROCESS ([Service.ApplyEntity]): the setup surface and
// the reconcile loop each write ONE seat, and a reimplementation would be a
// second idea of how a seat is written.

// ApplyEntityRequest is one entity write.
type ApplyEntityRequest struct {
	// Kind is the collection: roles, units, llm-providers, mcp-servers.
	Kind string

	// ID is the entity's own identity within it, and the address: a
	// mismatch between this and the body's identity is refused rather than
	// coerced, because silently keeping the old one would land every other
	// edit and leave the caller believing a rename took.
	ID string

	// Body is the entity's JSON, whole.
	Body []byte

	Summary string

	// By is who the revision records as its author; see [ApplyRequest.By].
	By iam.Actor

	// Expect is the revision the caller built this edit on, empty for
	// unconditional. See [ApplyRequest.Expect].
	Expect string
}

// ApplyEntity splices one entity into the active revision and activates it.
func (s *Service) ApplyEntity(ctx context.Context, req ApplyEntityRequest) (Applied, error) {
	prepared, err := s.prepareEntity(ctx, req)
	if err != nil {
		return Applied{}, err
	}
	return s.commit(ctx, prepared, req.Summary)
}

// CheckApplyEntity is to [Service.ApplyEntity] what [Service.CheckApply] is to Apply.
func (s *Service) CheckApplyEntity(ctx context.Context, req ApplyEntityRequest) error {
	_, err := s.prepareEntity(ctx, req)
	return err
}

func (s *Service) prepareEntity(ctx context.Context, req ApplyEntityRequest) (*prepared, error) {
	d, err := entityDraft(req.Kind, req.ID, asText(req.Body), req.Expect, false)
	if err != nil {
		return nil, err
	}
	d.by = req.By
	return s.prepare(ctx, d)
}

// CheckEntity is a dry run of one entity write from inside this process: the
// entity spliced into a copy of the fleet's revision (replacing the one under
// id, or with create added beside the rest) and the whole document held to
// the rules a write is, exactly as `PUT /config/{kind}/{id}?dry_run=true`
// does. Nothing is stored. It answers the proposed company, which is what the
// model routes test a draft entry from (internal/api/llmapi): a model a person
// is creating or changing the sign-in of is tested as the document would run
// it before the document is written.
//
// The refusals are the write's: a [*ManagedError] for a credential a managed
// document refuses, an [*EntityError] for an entity the collection cannot
// take, and a [*ValidationError] for a company the entity leaves invalid.
func (s *Service) CheckEntity(ctx context.Context, kind, id string, body []byte,
	create bool, by iam.Actor) (*config.Company, error) {

	d, err := entityDraft(kind, id, asText(body), "", create)
	if err != nil {
		return nil, err
	}
	d.by = by
	prepared, err := s.prepare(ctx, d)
	if err != nil {
		return nil, err
	}
	return prepared.company, nil
}

// ActiveCompany is the fleet's company, UNREDACTED, and the revision it is.
// For an in-process caller that has to resolve what an entry reads (the model
// routes, which test and seal its credential); never answered to a caller as
// it stands. [ErrNoActiveRevision] when the fleet runs none.
func (s *Service) ActiveCompany(ctx context.Context) (*config.Company, string, error) {
	company, revision, err := s.activeCompany(ctx)
	if err != nil {
		return nil, "", err
	}
	return company, revision.ID, nil
}

// EntityError reports an entity write the document refused: no such entity,
// an identity mismatch, or a body this kind cannot read.
type EntityError struct{ Err error }

func (e *EntityError) Error() string { return "configapi: " + e.Err.Error() }
func (e *EntityError) Unwrap() error { return e.Err }

// entityDraft replaces the entity of one kind under one id — or, with create,
// adds one under an id the collection does not carry yet.
//
// Nothing to splice into is refused rather than treated as an empty company:
// building the first revision out of one entity is not what this write is for.
func entityDraft(kind, id string, body submitted, expect string, create bool) (draft, error) {
	access, ok := entityKinds[kind]
	if !ok {
		return draft{}, &EntityError{Err: fmt.Errorf("%w: %q isn't one of %s",
			ErrUnknownEntityKind, kind, words.Or(EntityKinds()))}
	}
	return draft{
		expect: expect, requireActive: true,
		// VALIDATED WHOLE, not just the entity. A seat naming a provider
		// that no longer exists is valid on its own and breaks the
		// company, and a per-entity surface is exactly where that gets
		// introduced.
		rules: authoredRules, authored: true,
		build: func(b base) (*config.Company, []byte, error) {
			// A SECOND COPY, so the splice lands on a document that still
			// has everything the caller did not send, and the prior stays
			// the unmodified side the mask restore reads from.
			spliced, err := config.DecodeCompany(b.document)
			if err != nil {
				return nil, nil, fmt.Errorf("configapi: decode the active revision: %w", err)
			}
			write := access.replace
			if create {
				write = access.create
			}
			if write == nil {
				return nil, nil, &EntityError{Err: ErrNotCreatable}
			}
			if refused := write(spliced, id, body); refused != nil {
				return nil, nil, &EntityError{Err: refused}
			}
			// THE IDENTITIES THE WHOLE-DOCUMENT WRITE WOULD HAVE WRITTEN
			// DOWN, before anything is matched by them: a member is read on
			// its own and the rest from the stored form, and neither mints,
			// so a seat added inside a unit's body was stored without its
			// handle and took a new one the first time its name was
			// corrected — a new agent id, an empty mailbox and memory.
			config.MintIdentities(spliced)
			// The masks the caller was shown come back as the values they
			// hide, against the revision they were shown FROM. A created
			// entity matches no member of that revision, so nothing in it
			// is restored: it was never shown, so it holds no mask.
			spliced.RestoreRedacted(b.prior)
			if access.synthesised != nil && access.synthesised(spliced, id) {
				return spliced, b.document, nil
			}
			entity, _ := access.find(spliced, id)
			document, err := spliceStored(b.document, access, id, entity, create)
			if err != nil {
				return nil, nil, err
			}
			return spliced, document, nil
		},
	}, nil
}
