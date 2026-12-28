package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/turnctx"
	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifacts/manifest"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE FILES AN AGENT NAMES IN A CALL THAT SENDS THEM TO AN APP ([manifest.FileRef]), found as
// that agent may read their artifacts. Its refusals are a [growth.Refusal], which says why
// and leaves out that nothing was sent: the caller knows that.

// agentFile is one that was found. None of its bytes is read.
type agentFile struct {
	artifacts.Entry
	artifact artifacts.ID
	version  int // which of the artifact's has it, 0 for an asset
}

// agentArtifacts is the artifacts' read side.
type agentArtifacts interface {
	Artifact(ctx context.Context, id artifacts.ID, fresh statelog.Freshness) (artifactsdomain.Head,
		statelog.Position, error)
	Version(ctx context.Context, id artifacts.ID, number int) (artifactsdomain.Version, error)
	Assets(ctx context.Context, id artifacts.ID) ([]artifactsdomain.Asset, error)
}

// agentObjects streams a stored object, its every byte checked against the
// digest its row carries (objstore.Store.Open).
type agentObjects interface {
	Open(ctx context.Context, o objstore.Object) (io.ReadCloser, error)
}

// agentFiles finds them, made per call from the running company.
type agentFiles struct {
	artifacts    agentArtifacts
	objects      agentObjects
	chart        authz.Chart
	org          *org.Organization
	manageOthers bool
	clock        fleettime.Clock
	// ceiling is the requester ceiling bound to the call
	// (builtin.CallCeiling), false outside any agent's turn.
	ceiling func(ctx context.Context) (authz.Ceiling, bool, error)
}

func (e *Engine) agentFiles() (agentFiles, error) {
	objects := e.Objects()
	if e.router == nil || objects == nil {
		return agentFiles{}, growth.Refuse(growth.RefusedUnavailable, "this node reads no artifacts.")
	}
	return agentFiles{artifacts: e.router.Artifacts(), objects: objects, chart: ChartAuthorityOf(e),
		org: e.currentOrg(), manageOthers: e.artifactsManageOthers(), clock: e.FleetTime(), ceiling: builtin.CallCeiling}, nil
}

// find is the file that ref names, of at most limit bytes, decided as get_artifact
// decides a read: for the seat and whoever its turn works for, so nobody has an
// agent send what they may not open. The ask and the apply run inside the
// seat's turn; the card an administrator opens finds the file outside any, to
// show its digest, and is decided for the seat alone. An administrator's
// override admits no file: it is a person's read, never an agent's.
func (r agentFiles) find(ctx context.Context, handle, ref string, limit int64) (agentFile, error) {
	id, file, err := manifest.ParseFileRef(ref)
	if err != nil {
		return agentFile{}, growth.Refuse(growth.RefusedInvalid, fmt.Sprintf("%q names no file of an artifact: write %s.",
			ref, manifest.FileRef))
	}
	h, _, err := r.artifacts.Artifact(ctx, id, statelog.Freshness{
		Level: statelog.DefaultReadLevel(statelog.SurfaceSeat)})
	switch {
	case errors.Is(err, artifactsdomain.ErrNotFound), errors.Is(err, artifactsdomain.ErrPurged):
		return agentFile{}, noArtifact(ref)
	case err != nil:
		return agentFile{}, fmt.Errorf("engine: read artifact %s for a file to send: %w", id, err)
	}
	if err = r.mayRead(ctx, handle, h, ref); err != nil {
		return agentFile{}, err
	}
	if h.Status == artifactsdomain.StatusTrashed || !h.PurgeBegunAt.IsZero() {
		return agentFile{}, growth.Refuse(growth.RefusedConflict, fmt.Sprintf("artifact %s is in the "+
			"trash, and nothing of it is sent until its owner (%s) restores it.", id, h.Owner))
	}
	f, err := r.entry(ctx, h, file)
	if err != nil {
		return agentFile{}, err
	}
	if f.Object.Size > limit {
		return agentFile{}, growth.Refuse(growth.RefusedInvalid, fmt.Sprintf("%s is %d bytes, more than the %d that are "+
			"sent.", ref, f.Object.Size, limit))
	}
	f.ContentType = cmp.Or(f.ContentType, "application/octet-stream")
	return f, nil
}

// mayRead refuses a seat that may not read h, in the same words as an
// artifact nothing holds, so an id is no oracle.
func (r agentFiles) mayRead(ctx context.Context, handle string, h artifactsdomain.Head, ref string) error {
	var seat *org.Role
	if r.org != nil {
		seat = r.org.AgentSeatByHandle(handle)
	}
	if seat == nil {
		return noArtifact(ref)
	}
	ceiling := authz.Ceiling{Kind: authz.CeilingNone}
	if r.ceiling != nil {
		bound, ok, err := r.ceiling(ctx)
		if err != nil {
			return growth.Refuse(growth.RefusedUnavailable, "who this turn works for could not be read right now. Call again.")
		}
		if ok {
			ceiling = bound
		}
	}
	object := authz.Object{Kind: authz.KindArtifact, ID: h.ID.String(), Owner: h.Owner, Shares: h.Shares,
		OwnerIsAgent: h.OwnerKind == iam.ActorAgent, AgentsManageOthers: r.manageOthers}
	dec := authz.DecideWithin(ctx, turnctx.SeatPrincipal(r.org, seat), ceiling, authz.ActionArtifactRead, object,
		r.chart, r.clock)
	switch {
	case dec.Unknown():
		return growth.Refuse(growth.RefusedUnavailable, "access to the artifact could not be checked right now. Call again.")
	case dec.Elevated:
		return growth.Refuse(growth.RefusedForbidden, "the artifact is not shared with this agent, so it is not "+
			"sent. Ask its owner to share it with the agent.")
	case !dec.Allowed:
		return noArtifact(ref)
	}
	return nil
}

// entry is the file at path: one of the live version's files, else an asset
// named so.
func (r agentFiles) entry(ctx context.Context, h artifactsdomain.Head, path string) (agentFile, error) {
	if h.HeadNumber > 0 {
		v, err := r.artifacts.Version(ctx, h.ID, h.HeadNumber)
		if err != nil && !errors.Is(err, artifactsdomain.ErrNotFound) {
			return agentFile{}, fmt.Errorf("engine: read artifact %s's live version: %w", h.ID, err)
		}
		if e, ok := manifest.EntryAt(v.Manifest, path); err == nil && ok {
			return agentFile{Entry: e, artifact: h.ID, version: h.HeadNumber}, nil
		}
	}
	assets, err := r.artifacts.Assets(ctx, h.ID)
	if err != nil {
		return agentFile{}, fmt.Errorf("engine: read artifact %s's assets: %w", h.ID, err)
	}
	for _, a := range assets {
		if a.Name == path {
			return agentFile{Entry: artifacts.Entry{Path: a.Name, ContentType: a.ContentType, Object: a.Object}, artifact: h.ID}, nil
		}
	}
	return agentFile{}, growth.Refuse(growth.RefusedNotFound, fmt.Sprintf("artifact %s holds no file %q in "+
		"its live version or its assets; %s lists its files.", h.ID, path, authz.ActionArtifactRead))
}

// noArtifact is the one answer for an artifact nothing holds and one the seat
// may not open.
func noArtifact(ref string) error {
	return growth.Refuse(growth.RefusedNotFound, fmt.Sprintf("there is no artifact file %q this agent can open. "+
		"Check the id, or find it with %s.", ref, authz.ActionArtifactList))
}
