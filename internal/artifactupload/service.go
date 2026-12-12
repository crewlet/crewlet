package artifactupload

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/artifactupload/lint"
	"github.com/crewlet/crewlet/internal/artifactupload/vendor"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objectives"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// Reservations is the fleet's account of reserved bytes, as this package uses
// it: internal/coord's UploadReservations.
type Reservations interface {
	UploadLedger(ctx context.Context) ([]byte, uint64, error)
	SwapUploadLedger(ctx context.Context, value []byte, revision uint64) (uint64, error)
	UploadRecord(ctx context.Context, upload string) ([]byte, uint64, error)
	SwapUploadRecord(ctx context.Context, upload string, value []byte, revision uint64) (uint64, error)
	DeleteUploadRecord(ctx context.Context, upload string, revision uint64) (bool, error)
}

// Leases is the coordination store's leases as the pipeline holds them: one
// keyed finalize at a time on its record, and an upload's window, each ended
// by the store on its own clock (coord.Backend; the package doc, "No node's
// clock decides a claim").
type Leases interface {
	TryAcquire(ctx context.Context, resource string, opts coord.AcquireOptions) (*coord.Lease, coord.Refusal, error)
	Renew(ctx context.Context, resource, owner string, epoch int64, ttl time.Duration) (bool, error)
	Release(ctx context.Context, resource, owner string, epoch int64) (bool, error)
	Get(ctx context.Context, resource string) (*coord.Lease, error)
	Now(ctx context.Context, class coord.Class) (time.Time, error)
}

// Writes is the artifacts domain's write side as the pipeline calls it, this
// node's own or a data node's through the estate router.
type Writes interface {
	Create(ctx context.Context, c artifactsdomain.Call, in artifactsdomain.CreateInput) (artifactsdomain.Published, error)
	Publish(ctx context.Context, c artifactsdomain.Call, in artifactsdomain.PublishInput) (artifactsdomain.Published, error)
	AddAsset(ctx context.Context, c artifactsdomain.Call, in artifactsdomain.AssetInput) (artifactsdomain.Asset, artifactsdomain.Written, error)
	AdoptBrand(ctx context.Context, c artifactsdomain.Call, in artifactsdomain.BrandAdoptInput) (artifactsdomain.Written, error)
}

// Reads is the artifacts domain's read side as the pipeline asks it.
type Reads interface {
	Artifact(ctx context.Context, id artifacts.ID, fresh statelog.Freshness) (artifactsdomain.Head, statelog.Position, error)
	Version(ctx context.Context, id artifacts.ID, number int) (artifactsdomain.Version, error)
	// CarriedVersion is a version whose entries a publish carries on — a
	// patch's base, a version a file is carried from: read whole or refused
	// where this node's build would drop part of an entry (estate's
	// artifacts.version_carried), never carried on short.
	CarriedVersion(ctx context.Context, id artifacts.ID, number int) (artifactsdomain.Version, error)
	HeldObjects(ctx context.Context, id artifacts.ID, hashes []objstore.Hash) (map[objstore.Hash]objstore.Object, error)
	// Landed is what a publish operation landed on an artifact, read at
	// fresh: a keyed retry asks it before refusing a moved head (estate's
	// artifacts.landed).
	Landed(ctx context.Context, id artifacts.ID, opID string, fresh statelog.Freshness) (artifactsdomain.Landed, error)
	Usage(ctx context.Context) (artifactsdomain.Usage, error)

	// Brand is the company's adopted brand, false when none is adopted:
	// what a file copied from the brand ([FileSpec.Brand]) and a deck begun
	// in it are copied from.
	Brand(ctx context.Context, fresh statelog.Freshness) (artifactsdomain.Adoption, bool, error)
}

// Presigner signs a put a client makes straight to the bucket: the object
// store, where its backend proved it enforces what a presigned put relies on.
type Presigner interface {
	PresignPut(ctx context.Context, k objstore.Key, r objstore.PresignRequest) (objstore.Presigned, error)
}

// Releases is the versions of one embedded tree this build serves: the page
// runtime contracts (the tree the artifact origin answers `/_crewlet/runtime/`
// from) or the artifact kit's releases ([artifacts.KitPrefix]).
type Releases interface {
	// Latest is the newest version served, empty when the build serves
	// none.
	Latest() string

	// Serves reports whether an exact version is one this build serves.
	Serves(version string) bool

	// Ships reports whether a version this build serves ships file, a path
	// inside the version's directory, so a link to a file the release never
	// had is told apart from a working one.
	Ships(version, file string) bool
}

// Meter is where the pipeline's measurements go: the node's metrics recorder.
type Meter interface {
	Add(name string, n uint64, attrs metrics.Attrs)
	Observe(name string, d time.Duration, attrs metrics.Attrs)
	Set(name string, v float64, attrs metrics.Attrs)
}

// Objectives is where the pipeline's service objective events go: the node's
// objective meter ([objectives.Meter]), which judges each against its bound.
type Objectives interface {
	Record(n objectives.Name, elapsed time.Duration, answered bool)
	Abandon(n objectives.Name, elapsed time.Duration)
}

// Deps is what a [Service] is built from.
type Deps struct {
	// Objects is the fleet's object store, the one every byte lands in.
	Objects *objstore.Store

	// Reservations is the fleet's account of reserved bytes.
	Reservations Reservations

	// Leases holds a keyed finalize's run and an upload's window.
	Leases Leases

	// FinalizeTTL is a keyed finalize's lease TTL: the deployment's seat
	// lease TTL, the bound a dead node's work moves in, so a retry of a
	// run whose node died waits that long and no longer.
	FinalizeTTL time.Duration

	// Holder is this engine process's incarnation, which every finalize
	// lease it takes is owned under beside the run's own id.
	Holder string

	// Writes and Reads are the artifacts domain, local or routed.
	Writes Writes
	Reads  Reads

	// Presign is nil unless the object store's backend proved direct
	// upload (an S3 bucket whose boot probe passed): every transfer is then
	// streamed through the engine.
	Presign Presigner

	// Limits are the Tier A quotas in force on this node.
	Limits func() artifacts.Limits

	// Vendor copies allowlisted CDN files; nil turns copying off, and a
	// page referencing one is refused.
	Vendor *vendor.Cache

	// Hosts is the CDN allowlist the linter holds pages to.
	Hosts lint.Allowlist

	// Runtimes are the runtime contracts a page may pin.
	Runtimes Releases

	// Kits are the artifact kit releases a page may link, which the
	// publish judges a page's kit links against.
	Kits Releases

	// Meter records the pipeline's measurements; nil records none.
	Meter Meter

	// Objectives counts every create and publish into the publish
	// objectives ([objectives.PublishSuccess], [objectives.PublishApplied]);
	// nil counts none.
	Objectives Objectives

	// Now is the clock every key is minted on and an upload's window is
	// timed by; nil is the wall clock.
	Now func() time.Time

	// Clock is the fleet's time a hold's lapse is minted and judged on, the
	// engine's FleetTime(): every node reads the one ledger ([holdClock]).
	Clock fleettime.Clock

	// Monotonic is the clock a finalize's exclusive window is held on, never
	// compared with another machine's; nil is the wall clock with its
	// monotonic reading.
	Monotonic func() time.Time
}

// Service is the upload and publish pipeline: one per node.
type Service struct {
	objects *objstore.Store
	// held is objects for the bytes a hold reserves, which the company's
	// storage limit counts through the ledger and so never again at the put.
	held     *objstore.Store
	res      Reservations
	leases   Leases
	ttl      time.Duration
	holder   string
	writes   Writes
	reads    Reads
	presign  Presigner
	limits   func() artifacts.Limits
	vendor   *vendor.Cache
	hosts    lint.Allowlist
	runtimes Releases
	kits     Releases
	meter    Meter
	judged   Objectives
	now      func() time.Time
	fleet    fleettime.Clock
	mono     func() time.Time
	turns    *turnGuard
}

// New builds the pipeline.
func New(deps Deps) (*Service, error) {
	switch {
	case deps.Objects == nil:
		return nil, errors.New("artifactupload: the object store is required: every byte " +
			"an artifact holds is an object")
	case deps.Reservations == nil:
		return nil, errors.New("artifactupload: the reservation store is required: no byte " +
			"moves before it is reserved")
	case deps.Leases == nil || deps.FinalizeTTL <= 0 || deps.Holder == "":
		return nil, errors.New("artifactupload: the coordination store's leases, a finalize TTL and " +
			"the process's incarnation are required: a keyed publish runs once at a time, and an " +
			"upload's window closes, on the store's clock")
	case deps.FinalizeTTL > coord.MaxDutyTTL:
		return nil, fmt.Errorf("artifactupload: a finalize TTL of %v is past coord.MaxDutyTTL (%v), "+
			"which the store refuses", deps.FinalizeTTL, coord.MaxDutyTTL)
	case deps.Writes == nil || deps.Reads == nil:
		return nil, errors.New("artifactupload: the artifacts domain's reads and writes are " +
			"required: a version is decided there")
	case deps.Limits == nil:
		return nil, errors.New("artifactupload: the quota limits are required: every " +
			"reservation and record is held to them")
	case deps.Runtimes == nil:
		return nil, errors.New("artifactupload: the runtime contracts are required: a page " +
			"pins one at publish")
	case deps.Kits == nil:
		return nil, errors.New("artifactupload: the kit releases are required: a page's " +
			"links to the kit are judged against them at publish")
	case len(deps.Hosts.Hosts) == 0:
		return nil, errors.New("artifactupload: the CDN allowlist is required: the linter " +
			"holds every page's scripts to it")
	case deps.Clock.IsZero():
		return nil, errors.New("artifactupload: Deps.Clock is unset; pass the engine's FleetTime(): " +
			"every node judges a hold's lapse")
	}
	s := &Service{
		objects: deps.Objects, res: deps.Reservations, leases: deps.Leases, ttl: deps.FinalizeTTL,
		holder: deps.Holder, writes: deps.Writes, reads: deps.Reads,
		presign: deps.Presign, limits: deps.Limits, vendor: deps.Vendor, hosts: deps.Hosts,
		runtimes: deps.Runtimes, kits: deps.Kits, meter: deps.Meter, judged: deps.Objectives, now: deps.Now,
		fleet: holdClock(deps.Clock),
	}
	if s.now == nil {
		s.now = func() time.Time { return time.Now().UTC() }
	}
	s.held = s.objects.Unlimited()
	if s.mono = deps.Monotonic; s.mono == nil {
		s.mono = time.Now
	}
	s.turns = newTurnGuard(s.now)
	return s, nil
}

// MaxOutstandingUploads is how many uploads one principal may hold
// reservations for at once, and a company [artifacts.CompanyPendingFactor]
// times as many.
//
// SIXTY-FOUR: eight times the eight full publishes the pending byte bound
// allows a principal, so no honest client meets it, while a client opening
// small uploads in a loop is refused long before the ledger of every hold (one
// coordination record the company shares) grows past a few tens of kilobytes.
const MaxOutstandingUploads = 64

// The hold a reservation keeps: until the object collector could have deleted
// every byte it answers for. A key is collected once both its minting and its
// storing are past the collector's grace, at the next pass; a pass already
// listing when that instant comes may not reach the key until the one after.
// So a hold lasts from the last instant a byte it answers for can be stored,
// through the grace, and two passes.
const holdTail = collect.PendingGrace + 2*collect.CollectInterval

// MaxHold is the longest a reservation holds bytes past its last write: the
// longest transfer window an intent is given, the pace of its largest file
// begun at the window's end, and [holdTail]. The coordination store keeps a
// reservation's records at least this long after their last write.
const MaxHold = objstore.MaxPresignTerm + time.Duration((artifacts.MaxTextFileBytes+objstore.MiB-1)/objstore.MiB)*objstore.MiBPace + holdTail

// holdIn is the end of a hold whose bytes are stored no later than last from
// now, stamped at the fleet's latest: no node drops it before the collector
// could have taken them (ADR-0203).
func (s *Service) holdIn(last time.Duration) fleettime.Deadline {
	return s.fleet.DeadlineIn(last + holdTail)
}

// holdClock is the fleet's time a hold is minted and judged on, held to
// [iam.WindowClockErr]: a hold is one of the windows ADR-0203 lists.
func holdClock(fleet fleettime.Clock) fleettime.Clock { return fleet.WithinAtMost(iam.WindowClockErr) }

// MaxReportWarnings bounds the warnings a publish answers: past fifty the
// author has the patterns (the linter reports ten of a kind a file), and the
// upload's record keeps them for a retry.
const MaxReportWarnings = 50

// MaxWarningBytes bounds one warning's message as answered: a warning quotes
// an author's URL whole, and 512 bytes keep a URL's host and path.
const MaxWarningBytes = 512

// Report is what a publish found and did beside the version it landed:
// the linter's warnings (its refusals are errors and never reach here), and
// where the version's files came from.
type Report struct {
	// Warnings are the linter's, as this run found them: none on a retry
	// answered with what its first attempt landed, whose lint was that
	// attempt's lost answer.
	Warnings []lint.Finding `json:"warnings,omitempty"`

	// Files counts the version's files by where their bytes came from, read
	// from the manifest that landed; nil where the pipeline holds none (a
	// rollback, whose files the domain copies from the version it restores,
	// and a retry answered with a version retention has retired).
	Files *FileCounts `json:"files,omitempty"`
}

// countsOf is m's files counted by where their bytes came from.
func countsOf(m artifacts.Manifest) *FileCounts {
	c := &FileCounts{}
	for _, e := range m.Files {
		if e.Carried {
			c.Carried++
		} else {
			c.Stored++
		}
	}
	return c
}

// FileCounts is one version's files by where their bytes came from.
//
// IT IS COUNTED FROM THE MANIFEST THAT LANDED, never from the upload intent:
// the intent judges a file by the digest of its author's bytes, while a page
// is stored in its linted form, so an unchanged page never matches what the
// artifact holds, is sent, and is then found held once linted. Only the
// manifest knows that.
type FileCounts struct {
	// Stored are the files whose bytes this publish stored as new objects.
	Stored int `json:"stored"`

	// Carried are the files whose bytes the artifact already held, however
	// they arrived: named as carried, or sent and then found held.
	Carried int `json:"carried"`
}
