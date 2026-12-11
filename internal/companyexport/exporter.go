package companyexport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/platformmail"
	"github.com/crewlet/crewlet/internal/secrets"
)

var log = logging.Get("company_export")

// The export's bounds and clocks.
const (
	// Lifetime is how long an ended export's link and status stay: a week,
	// long enough to fetch an archive mailed over a weekend.
	Lifetime = 7 * 24 * time.Hour
	// Kept is the most live exports the company keeps; a start past it
	// expires the oldest ended one. Three: a failed or repeated export never
	// takes the last good archive's link away at once, and the store keeps
	// at most three archives a new download may begin on.
	Kept = 3
	// ClaimHold is how long a build's claim holds without a renewal, and
	// renewEvery how often the building node renews it: four renewals a
	// hold, so a slow store write never lets a live build lapse.
	ClaimHold  = 2 * time.Minute
	renewEvery = ClaimHold / 4
	// MaxAttempts is how many builds an export begins and does not get back
	// before it fails: a node that dies mid-build is taken over, an archive
	// that kills every node that builds it is not tried for ever.
	MaxAttempts = 3
	// pollEvery is how often a node looks for a build to take up and an
	// export to forget, besides being woken by a start of its own: a
	// quarter of ClaimHold, so a build whose node died is taken up within
	// the hold and two looks, for one read of a few small records a node.
	pollEvery = ClaimHold / 4
)

// The words a failed export says why with.
const (
	FailureTooLarge = "too_large"
	FailureNodeLost = "node_lost"
	FailureBuild    = "build_failed"
	// FailureTimedOut is a build not ended within [BuildWithin] of the ask.
	FailureTimedOut = "timed_out"
	// FailureNoRoom is an archive the store had no room for.
	FailureNoRoom = "no_room"
	// FailureLost is a ready archive whose parts the store no longer holds.
	FailureLost = "lost"
	// FailureRecipient is a ready archive whose recipient was no longer an
	// active administrator when its link was to be mailed.
	FailureRecipient = "recipient_not_admin"
	// FailureMailRefused is a ready archive whose link's mail the hook's
	// rules refuse (its address, say), so no later pass could send it.
	FailureMailRefused = "mail_refused"
)

// BuildWithin bounds an export from its ask to its archive: a part's key may
// be named on the record only within objstore.RecordWithin of its minting, and
// an export nobody can build (no data node, every build stopped) fails then
// instead of waiting for ever, so its parts go with its record.
const BuildWithin = objstore.RecordWithin

// Sentinels a caller turns into answers.
var (
	ErrRunning  = errors.New("companyexport: an export is already being built")
	ErrNotFound = errors.New("companyexport: no such export")
	ErrExpired  = errors.New("companyexport: the export has expired")
	ErrNotReady = errors.New("companyexport: the export is not ready")
	// ErrNotYet is a start refused while the fleet cannot keep an archive;
	// it wraps the sentence saying why.
	ErrNotYet = errors.New("companyexport: no export can start yet")
)

// Mailer queues a ready export's mail through the platform mail hook.
type Mailer interface {
	QueueExportReady(ctx context.Context, e platformmail.ExportReady) error
}

// Recipients says where an export's link goes when it is mailed: the address
// the identity directory holds for person while they [MayReceive] it, or
// [ErrNotRecipient] where they no longer may. Read as the link goes, never
// at the start, since the mail may go hours later.
type Recipients interface {
	ExportRecipient(ctx context.Context, person string) (string, error)
}

// ErrNotRecipient is a person an export's link may not go to: unknown,
// removed, not active, or holding no admin.
var ErrNotRecipient = errors.New("companyexport: the person is not an active administrator")

// MayReceive reports whether a principal of kind, stage and grants may be
// sent an export's link: an active person who holds admin, since the archive
// is the whole company's work.
func MayReceive(kind iam.Kind, stage iam.Stage, grants []iam.Grant) bool {
	return kind == iam.KindPerson && stage == iam.StageActive && slices.Contains(grants, iam.GrantAdmin)
}

// Options builds an [Exporter].
type Options struct {
	// Exports is the company's export records. Required.
	Exports coord.CompanyExports
	// Objects is where the archive's parts go: the store's unlimited path,
	// since an export takes data out and never counts against the limit.
	// Required.
	Objects *objstore.Store
	// Cipher seals each export's recipient and secret. Required.
	Cipher secrets.Cipher
	// Company is the company's name, now. Required.
	Company func() string
	// ExternalURL is api.external_url, every link's base. Required.
	ExternalURL string
	// Mail queues a ready export's link to its recipient, and Recipients
	// says where that is; both nil where the node runs no mail hook.
	Mail       Mailer
	Recipients Recipients
	// Node is this node's id, what its claims name.
	Node string
	// Sections is what an archive holds, read on this node; nil, or a func
	// answering nil, where this node cannot read the company's state now and
	// so builds no archive.
	Sections func() []Section
	// Ready says why no export may start yet, "" once one may; nil admits
	// every start.
	Ready func(ctx context.Context) (string, error)
	// EngineVersion is written in each manifest.
	EngineVersion string
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Exporter starts, builds, serves and forgets the company's exports.
type Exporter struct {
	o    Options
	wake chan struct{}

	mu sync.Mutex
	// seen is each held record's version as this node first read it, and
	// when by its own clock ([Exporter.holds]).
	seen map[uuid.UUID]sighting

	// partBytes is [PartBytes] and renewEvery renewEvery, held on the value
	// so a test can cut an archive into several parts without gibibytes of
	// content, and renew a claim without waiting half a minute.
	partBytes  int64
	renewEvery time.Duration
}

// sighting is a record's version and when this node first read it.
type sighting struct {
	version uint64
	since   time.Time
}

// New builds an exporter.
func New(o Options) (*Exporter, error) {
	if o.Exports == nil || o.Objects == nil || o.Cipher == nil || o.Company == nil || o.ExternalURL == "" {
		return nil, errors.New("companyexport: an exporter needs its records, store, cipher, company " +
			"and api.external_url")
	}
	if o.Mail != nil && o.Recipients == nil {
		return nil, errors.New("companyexport: an exporter that mails needs its recipients")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Exporter{o: o, wake: make(chan struct{}, 1), seen: map[uuid.UUID]sighting{},
		partBytes: PartBytes, renewEvery: renewEvery}, nil
}

// Start asks for an export by by ([coord.CompanyExportByOperate] or a
// person's id), its link mailed to the person recipient names, by id, where
// that is set ([Recipients] says where, when it goes). A start while
// one builds is [ErrRunning]; past [Kept] the oldest ended export expires.
func (x *Exporter) Start(ctx context.Context, by, recipient string) (coord.CompanyExport, error) {
	if x.o.Ready != nil {
		why, err := x.o.Ready(ctx)
		if err != nil {
			return coord.CompanyExport{}, err
		}
		if why != "" {
			return coord.CompanyExport{}, fmt.Errorf("%w: %s", ErrNotYet, why)
		}
	}
	for range 3 {
		all, err := x.o.Exports.ListCompanyExports(ctx)
		if err != nil {
			return coord.CompanyExport{}, err
		}
		var seq uint64 = 1
		if n := len(all); n > 0 {
			if all[n-1].State == coord.CompanyExportBuilding {
				return all[n-1], ErrRunning
			}
			seq = all[n-1].Seq + 1
		}
		e, err := x.record(seq, by, recipient)
		if err != nil {
			return coord.CompanyExport{}, err
		}
		stored, won, err := x.o.Exports.StartCompanyExport(ctx, e)
		if err != nil {
			return coord.CompanyExport{}, err
		}
		if !won {
			continue // another start took the number: read again
		}
		x.expirePast(ctx, append(all, stored))
		select {
		case x.wake <- struct{}{}:
		default:
		}
		return stored, nil
	}
	return coord.CompanyExport{}, ErrRunning
}

// record is a new export's record, its secret minted and sealed.
func (x *Exporter) record(seq uint64, by, recipient string) (coord.CompanyExport, error) {
	id := uuid.Must(uuid.NewV7())
	secret := newSecret()
	token, err := seal(x.o.Cipher, id, sealed{Recipient: recipient, Secret: secret})
	if err != nil {
		return coord.CompanyExport{}, err
	}
	return coord.CompanyExport{Seq: seq, ID: id, State: coord.CompanyExportBuilding, By: by, Sealed: token,
		Verifier: verifier(id, secret), RequestedAt: x.o.Now().UTC()}, nil
}

// expirePast expires the oldest ended exports past [Kept] at once: their
// links stop working, a download already reading one finishes, and the sweep
// forgets them as it does any expired export ([forgetAt]).
func (x *Exporter) expirePast(ctx context.Context, all []coord.CompanyExport) {
	ctx = context.WithoutCancel(ctx)
	now := x.o.Now().UTC()
	for i := 0; len(all)-i > Kept; i++ {
		e := all[i]
		if e.State == coord.CompanyExportBuilding || !now.Before(e.ExpiresAt) {
			continue
		}
		e.ExpiresAt = now
		if e.ExpiresAt.Before(e.EndedAt) { // ended on a clock ahead of this node's
			e.ExpiresAt = e.EndedAt
		}
		if _, _, err := x.o.Exports.UpdateCompanyExport(ctx, e); err != nil {
			log.WarnContext(ctx, "company_export_unexpired", "export", e.ID, "error", err.Error())
		}
	}
}

// List is every export the company keeps, oldest first.
func (x *Exporter) List(ctx context.Context) ([]coord.CompanyExport, error) {
	return x.o.Exports.ListCompanyExports(ctx)
}

// Find is the export id names, or [ErrNotFound].
func (x *Exporter) Find(ctx context.Context, id uuid.UUID) (coord.CompanyExport, error) {
	all, err := x.o.Exports.ListCompanyExports(ctx)
	if err != nil {
		return coord.CompanyExport{}, err
	}
	for _, e := range all {
		if e.ID == id {
			return e, nil
		}
	}
	return coord.CompanyExport{}, ErrNotFound
}

// LinkOf is a ready export's link, for the person who asked to be shown it.
func (x *Exporter) LinkOf(e coord.CompanyExport) (string, error) {
	s, err := open(x.o.Cipher, e.ID, e.Sealed)
	if err != nil {
		return "", err
	}
	return Link(x.o.ExternalURL, e.ID, s.Secret), nil
}

// Download is a ready export's archive, read from its parts.
type Download struct {
	Export coord.CompanyExport
	// Name is the file name the archive is offered as.
	Name string
	Size int64
	Body io.ReadCloser
}

// Admit is the export id names if secret is its link's and its archive is
// whole: a wrong secret is [ErrNotFound], as an absent export is, so a guess
// learns nothing. An ended export past its expiry is [ErrExpired], one
// building or failed [ErrNotReady]. An archive the store no longer holds
// whole (a store move left its parts behind) fails the export visibly as
// lost, and is [ErrNotReady] too, so the link's screen says so before a
// download is asked for.
func (x *Exporter) Admit(ctx context.Context, id uuid.UUID, secret string) (coord.CompanyExport, error) {
	e, err := x.Find(ctx, id)
	if err != nil {
		return coord.CompanyExport{}, err
	}
	if !admits(e.Verifier, e.ID, secret) {
		return coord.CompanyExport{}, ErrNotFound
	}
	switch {
	case e.State != coord.CompanyExportBuilding && !x.o.Now().Before(e.ExpiresAt):
		return e, ErrExpired
	case e.State != coord.CompanyExportReady:
		return e, ErrNotReady
	}
	for _, p := range e.Parts {
		if _, err := x.o.Objects.Stat(ctx, p.Key); errors.Is(err, objstore.ErrNotFound) {
			x.end(ctx, &claimed{e: e}, FailureLost, fmt.Errorf("part %s is not in the store", p.Key))
			return e, ErrNotReady
		} else if err != nil {
			return e, err
		}
	}
	return e, nil
}

// Open is the archive of the export id names, for a holder of its link, as
// [Exporter.Admit] admits it. The record says when the download began before
// a byte is read ([forgetAt]): a sweep that read it earlier then fails its
// delete, and one that deleted it first leaves nothing to stamp, so no
// download reads parts whose record went.
func (x *Exporter) Open(ctx context.Context, id uuid.UUID, secret string) (Download, error) {
	for range stampTries {
		e, err := x.Admit(ctx, id, secret)
		if err != nil {
			return Download{}, err
		}
		begun := e
		begun.DownloadedAt = x.o.Now().UTC()
		stored, won, err := x.o.Exports.UpdateCompanyExport(ctx, begun)
		if err != nil {
			return Download{}, fmt.Errorf("companyexport: record the download: %w", err)
		}
		if !won {
			continue // a mark, an expiry or another download moved it: admit it again
		}
		name := fmt.Sprintf("export-%s.zip", stored.EndedAt.UTC().Format("2006-01-02"))
		return Download{Export: stored, Name: name, Size: stored.Size(),
			Body: concat(ctx, x.o.Objects, stored.Parts)}, nil
	}
	return Download{}, fmt.Errorf("companyexport: the export's record moved under %d downloads' stamps", stampTries)
}

// stampTries bounds a download's stamp against writes racing it: a ready
// record moves only by a mail's mark, an expiry or another download.
const stampTries = 3

// Mails reports whether this node mails a ready export's link.
func (x *Exporter) Mails() bool { return x.o.Mail != nil }
