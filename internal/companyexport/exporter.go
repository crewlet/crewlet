package companyexport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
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
	// Kept is the most exports the company keeps; a start past it forgets
	// the oldest ended one.
	Kept = 3
	// ClaimHold is how long a build's claim holds without a renewal, and
	// renewEvery how often the building node renews it: four renewals a
	// hold, so a slow store write never lets a live build lapse.
	ClaimHold  = 2 * time.Minute
	renewEvery = ClaimHold / 4
	// MaxAttempts is how many builds an export begins before it fails: a
	// node that stops mid-build is taken over, an archive that stops every
	// node that builds it is not tried for ever.
	MaxAttempts = 3
	// pollEvery is how often a node looks for a build to take up and an
	// export to forget, besides being woken by a start of its own.
	pollEvery = 30 * time.Second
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
	// Mail queues a ready export's link to the person who asked; nil where
	// the node runs no mail hook.
	Mail Mailer
	// Node is this node's id, what its claims name.
	Node string
	// Sections is what an archive holds, read on this node; nil, or a func
	// answering nil, where this node cannot read the company's state now and
	// so builds no archive.
	Sections func() []Section
	// AddressOf opens a person's address, where a ready export started by
	// them is mailed; required with Mail.
	AddressOf func(ctx context.Context, personID string) (string, error)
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
}

// New builds an exporter.
func New(o Options) (*Exporter, error) {
	if o.Exports == nil || o.Objects == nil || o.Cipher == nil || o.Company == nil || o.ExternalURL == "" {
		return nil, errors.New("companyexport: an exporter needs its records, store, cipher, company " +
			"and api.external_url")
	}
	if o.Mail != nil && o.AddressOf == nil {
		return nil, errors.New("companyexport: an exporter that mails needs to open a person's address")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Exporter{o: o, wake: make(chan struct{}, 1)}, nil
}

// Start asks for an export by by ([coord.CompanyExportByOperate] or a
// person's id), its link mailed to mailTo where that is set. A start while
// one builds is [ErrRunning]; past [Kept] the oldest ended export is forgotten.
func (x *Exporter) Start(ctx context.Context, by, mailTo string) (coord.CompanyExport, error) {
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
		e, err := x.record(seq, by, mailTo)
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
		x.forgetPast(ctx, append(all, stored))
		select {
		case x.wake <- struct{}{}:
		default:
		}
		return stored, nil
	}
	return coord.CompanyExport{}, ErrRunning
}

// StartFor asks for an export by the person personID, an administrator in the
// dashboard: its link is mailed to their own address where a mail hook runs,
// and otherwise shown to them alone ([Exporter.LinkOf]) once it is ready.
func (x *Exporter) StartFor(ctx context.Context, personID string) (coord.CompanyExport, error) {
	mailTo := ""
	if x.o.Mail != nil {
		address, err := x.o.AddressOf(ctx, personID)
		if err != nil {
			return coord.CompanyExport{}, fmt.Errorf("companyexport: open the address of %s: %w", personID, err)
		}
		if address == "" {
			return coord.CompanyExport{}, fmt.Errorf("%w: your account holds no address to mail the "+
				"link to; add one, then ask again", ErrNotYet)
		}
		mailTo = address
	}
	return x.Start(ctx, personID, mailTo)
}

// record is a new export's record, its secret minted and sealed.
func (x *Exporter) record(seq uint64, by, mailTo string) (coord.CompanyExport, error) {
	id := uuid.Must(uuid.NewV7())
	secret := newSecret()
	token, err := seal(x.o.Cipher, id, sealed{MailTo: mailTo, Secret: secret})
	if err != nil {
		return coord.CompanyExport{}, err
	}
	return coord.CompanyExport{Seq: seq, ID: id, State: coord.CompanyExportBuilding, By: by, Sealed: token,
		Verifier: verifier(x.o.Company(), id, secret), RequestedAt: x.o.Now().UTC()}, nil
}

// forgetPast deletes the oldest ended exports past [Kept]; their links stop
// working and the collector takes their parts.
func (x *Exporter) forgetPast(ctx context.Context, all []coord.CompanyExport) {
	for i := 0; len(all)-i > Kept; i++ {
		if all[i].State == coord.CompanyExportBuilding {
			continue
		}
		if _, err := x.o.Exports.DeleteCompanyExport(context.WithoutCancel(ctx), all[i]); err != nil {
			log.WarnContext(ctx, "company_export_unforgotten", "export", all[i].ID, "error", err.Error())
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

// Admit is the export id names if secret is its link's: a wrong secret is
// [ErrNotFound], as an absent export is, so a guess learns nothing. An ended
// export past its expiry is [ErrExpired], one building or failed
// [ErrNotReady].
func (x *Exporter) Admit(ctx context.Context, id uuid.UUID, secret string) (coord.CompanyExport, error) {
	e, err := x.Find(ctx, id)
	if err != nil {
		return coord.CompanyExport{}, err
	}
	if !admits(e.Verifier, x.o.Company(), e.ID, secret) {
		return coord.CompanyExport{}, ErrNotFound
	}
	switch {
	case e.State != coord.CompanyExportBuilding && !x.o.Now().Before(e.ExpiresAt):
		return e, ErrExpired
	case e.State != coord.CompanyExportReady:
		return e, ErrNotReady
	}
	return e, nil
}

// Open is the archive of the export id names, for a holder of its link. An
// archive the store no longer holds whole (a store move left its parts
// behind) fails the export visibly as lost, and the link answers not ready.
func (x *Exporter) Open(ctx context.Context, id uuid.UUID, secret string) (Download, error) {
	e, err := x.Admit(ctx, id, secret)
	if err != nil {
		return Download{}, err
	}
	for _, p := range e.Parts {
		if _, err := x.o.Objects.Stat(ctx, p.Key); errors.Is(err, objstore.ErrNotFound) {
			x.end(ctx, &claimed{e: e}, FailureLost, fmt.Errorf("part %s is not in the store", p.Key))
			return Download{}, ErrNotReady
		} else if err != nil {
			return Download{}, err
		}
	}
	name := fmt.Sprintf("export-%s.zip", e.EndedAt.UTC().Format("2006-01-02"))
	return Download{Export: e, Name: name, Size: e.Size(), Body: concat(ctx, x.o.Objects, e.Parts)}, nil
}

// Mails reports whether this node mails a ready export's link.
func (x *Exporter) Mails() bool { return x.o.Mail != nil }
