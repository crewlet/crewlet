package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"sync"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifactupload"
	"github.com/crewlet/crewlet/internal/artifactupload/lint"
	"github.com/crewlet/crewlet/internal/artifactupload/vendor"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/static"
)

// THE ARTIFACT UPLOAD PIPELINE'S ENGINE WIRING: one per node, over the object
// store every node holds, the fleet's coordination store for reservations and
// the artifacts estate through the router, so a node without `data` takes
// uploads and publishes as a data node does. BUILT ON FIRST USE, not at boot:
// it needs the router and object store [New] builds, and no node's boot should
// wait on, or fail for, a surface nobody has asked for yet.

// artifactUploads is the node's pipeline, built once.
type artifactUploads struct {
	once    sync.Once
	service *artifactupload.Service
	err     error
}

// ErrNoUploads is a node that cannot take artifact uploads: it runs no object
// store, no coordination store or no estate router.
var ErrNoUploads = errors.New("engine: this node takes no artifact uploads")

// The embedded trees the pipeline reads its releases from, one directory per
// version: the page runtime's contracts (the tree the artifact origin serves
// `/_crewlet/runtime/` from) and the artifact kit's releases (served under
// [artifacts.KitPrefix]).
const (
	runtimeTree = "artifacts/runtime"
	kitTree     = "artifacts/kit"
)

// ArtifactUploads is this node's upload and publish pipeline: every surface
// that publishes an artifact (the API, the harness through it, the agent tools)
// calls this one.
func (e *Engine) ArtifactUploads() (*artifactupload.Service, error) {
	u := &e.uploads
	u.once.Do(func() { u.service, u.err = e.buildArtifactUploads() })
	return u.service, u.err
}

// buildArtifactUploads wires the pipeline from what the node runs.
func (e *Engine) buildArtifactUploads() (*artifactupload.Service, error) {
	switch {
	case e.objects == nil:
		return nil, fmt.Errorf("%w: it runs no object store", ErrNoUploads)
	case e.backends == nil || e.backends.Fleet == nil || e.backends.Coord == nil:
		return nil, fmt.Errorf("%w: it runs no coordination store to reserve bytes and hold uploads in",
			ErrNoUploads)
	case e.router == nil:
		return nil, fmt.Errorf("%w: it reaches no artifacts estate", ErrNoUploads)
	}
	runtimes, err := embeddedReleases(static.FS(), runtimeTree)
	if err != nil {
		return nil, err
	}
	kits, err := embeddedKits()
	if err != nil {
		return nil, err
	}
	hosts := lint.DefaultAllowlist()
	cache, err := vendor.New(vendor.Options{Hosts: hosts.Names()})
	if err != nil {
		return nil, fmt.Errorf("engine: the CDN copy cache: %w", err)
	}
	store := e.objects.store
	estate := e.router.Artifacts()
	// A KEYED FINALIZE'S LEASE at the seat lease TTL, the bound a dead node's
	// work moves in, so a retry after a node died waits that long; its release
	// is a step of the stop, as a duty's is ([holdLeases]).
	deps := artifactupload.Deps{
		Objects: store, Reservations: e.backends.Fleet, Writes: estate, Reads: estate,
		Leases:      holdLeases{Backend: e.backends.Coord, engine: e},
		FinalizeTTL: min(e.leaseTTL, coord.MaxDutyTTL), Holder: e.incarnation,
		Limits: e.artifactLimits, Vendor: cache, Hosts: hosts, Runtimes: runtimes, Kits: kits,
		Clock: e.FleetTime(),
	}
	// A DIRECT PUT ONLY WHERE THE BACKEND PROVED IT: the s3 backend's boot
	// probe decided it once, and the broker's own bucket never offers one.
	if direct, _ := store.DirectUpload(); direct {
		deps.Presign = store
	}
	if e.metrics != nil {
		deps.Meter = e.metrics
	}
	deps.Objectives = e.objectives
	service, err := artifactupload.New(deps)
	if err != nil {
		return nil, fmt.Errorf("engine: the artifact upload pipeline: %w", err)
	}
	return service, nil
}

// artifactLimits is the Tier A quotas this node stamps into every artifact
// write and holds every reservation to: the configured ones over their
// defaults, the defaults alone on an engine built with no Tier A.
func (e *Engine) artifactLimits() artifacts.Limits {
	if e.boot == nil {
		return config.Artifacts{}.Stamp()
	}
	return e.boot.Artifacts.Stamp()
}

// embeddedKits is the artifact kit releases this build embeds, read once: the
// tree is compiled into the binary.
var embeddedKits = sync.OnceValues(func() (artifactupload.ReleaseSet, error) {
	return embeddedReleases(static.FS(), kitTree)
})

// kitVersion is the newest artifact kit release this build embeds, the one
// version a page linked now is sure to be served at: what a seat's skill names
// as `${crewlet_kit_version}` and what get_company_brand answers. Empty, and
// logged, for a build whose kit tree cannot be read (the pipeline refuses one).
func kitVersion() string {
	kits, err := embeddedKits()
	if err != nil {
		log.Warn("artifact_kit_tree_unreadable", "error", err.Error(),
			"detail", "skills render ${crewlet_kit_version} literally and the brand tool "+
				"answers no kit version")
		return ""
	}
	return kits.Latest()
}

// embeddedReleases is the releases one tree of the embedded files holds: none,
// and no error, where the build embedded no such directory, as a plain `go
// build` may embed no page runtime (package static).
func embeddedReleases(embedded fs.FS, dir string) (artifactupload.ReleaseSet, error) {
	tree, err := fs.Sub(embedded, dir)
	if err != nil {
		return artifactupload.ReleaseSet{}, fmt.Errorf("engine: the embedded tree %s: %w", dir, err)
	}
	set, err := artifactupload.ReleasesIn(tree)
	if err != nil {
		return artifactupload.ReleaseSet{}, fmt.Errorf("engine: the embedded tree %s: %w", dir, err)
	}
	return set, nil
}
