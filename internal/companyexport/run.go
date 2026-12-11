package companyexport

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/platformmail"
)

// Run takes up builds and forgets expired exports until ctx ends: at once,
// then every [pollEvery] and whenever a start on this node wakes it.
func (x *Exporter) Run(ctx context.Context) {
	for {
		x.Pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-x.wake:
		case <-time.After(pollEvery):
		}
	}
}

// Pass is one look at every export: an ended one past its expiry and the
// longest read of a part is forgotten, and a building one nobody holds is
// taken up where this node builds archives.
func (x *Exporter) Pass(ctx context.Context) {
	all, err := x.o.Exports.ListCompanyExports(ctx)
	if err != nil {
		log.WarnContext(ctx, "company_export_unread", "error", err.Error())
		return
	}
	now := x.o.Now()
	var sections []Section
	if x.o.Sections != nil {
		sections = x.o.Sections()
	}
	for _, e := range all {
		held := e.Holder != "" && now.Before(e.HeldUntil)
		switch {
		case e.State == coord.CompanyExportBuilding && !held && now.After(e.RequestedAt.Add(BuildWithin)):
			x.fail(ctx, e, FailureTimedOut)
		case e.State == coord.CompanyExportBuilding && !held && e.Attempts >= MaxAttempts:
			x.fail(ctx, e, FailureNodeLost)
		case e.State != coord.CompanyExportBuilding:
			// A DOWNLOAD BEGUN AT THE LAST MOMENT finishes: the parts stay
			// named for the longest read of one.
			if now.After(e.ExpiresAt.Add(objstore.ReadBudget(PartBytes))) {
				if _, err := x.o.Exports.DeleteCompanyExport(ctx, e); err != nil {
					log.WarnContext(ctx, "company_export_unforgotten", "export", e.ID, "error", err.Error())
				}
			}
		case sections == nil, held:
		default:
			x.takeUp(ctx, e, sections)
		}
	}
}

// takeUp claims a building export nobody holds and builds it, or fails it
// visibly once [MaxAttempts] builds have begun.
func (x *Exporter) takeUp(ctx context.Context, e coord.CompanyExport, sections []Section) {
	claim := e
	claim.Holder, claim.HeldUntil = x.o.Node, x.o.Now().Add(ClaimHold).UTC()
	claim.Attempts++
	claim.Parts = nil // a build begins again from the start; the collector takes what the last left
	held, won, err := x.o.Exports.UpdateCompanyExport(ctx, claim)
	if err != nil || !won {
		return
	}
	log.InfoContext(ctx, "company_export_building", "export", held.ID, "attempt", held.Attempts)
	x.build(ctx, held, sections)
}

// claimed is a build's record as last written, shared by the build and the
// renewal that keeps its claim.
type claimed struct {
	mu   sync.Mutex
	e    coord.CompanyExport
	lost bool
}

// write applies change to the record at the version last written, and
// reports whether the claim still held.
func (c *claimed) write(ctx context.Context, x *Exporter, change func(*coord.CompanyExport)) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lost {
		return false
	}
	next := c.e
	next.Parts = append([]objstore.Object(nil), c.e.Parts...)
	change(&next)
	stored, won, err := x.o.Exports.UpdateCompanyExport(ctx, next)
	if err != nil || !won {
		c.lost = true
		return false
	}
	c.e = stored
	return true
}

// build streams the archive into the store's parts, naming each on the record
// as it lands, while a renewal keeps the claim; a lost claim stops it, and
// the node that holds it then has the build.
func (x *Exporter) build(ctx context.Context, e coord.CompanyExport, sections []Section) {
	ctx, cancel := context.WithTimeout(ctx, e.RequestedAt.Add(BuildWithin).Sub(x.o.Now()))
	c := &claimed{e: e}
	var renewal sync.WaitGroup
	renewal.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(renewEvery):
			}
			if !c.write(ctx, x, func(n *coord.CompanyExport) { n.HeldUntil = x.o.Now().Add(ClaimHold).UTC() }) {
				cancel()
				return
			}
		}
	})
	defer func() {
		cancel()
		renewal.Wait()
	}()

	pr, pw := io.Pipe()
	go func() {
		_, err := Write(ctx, pw, x.o.Company(), x.o.EngineVersion, x.o.Now(), sections)
		_ = pw.CloseWithError(err)
	}()
	err := putParts(ctx, x.o.Objects, pr, PartBytes, coord.MaxCompanyExportParts, func(part objstore.Object) error {
		// ADR-0206: a part is named only within objstore.RecordWithin of its
		// key's minting, or the collector may have judged it already.
		if x.o.Now().Sub(part.Key.Minted()) > objstore.RecordWithin {
			return ErrStalePart
		}
		if !c.write(ctx, x, func(n *coord.CompanyExport) { n.Parts = append(n.Parts, part) }) {
			return errClaimLost
		}
		return nil
	})
	_ = pr.CloseWithError(errClaimLost)
	switch {
	case c.isLost() || errors.Is(err, errClaimLost):
		log.WarnContext(ctx, "company_export_claim_lost", "export", e.ID)
		return
	case errors.Is(err, ErrTooLarge):
		x.end(ctx, c, FailureTooLarge, err)
		return
	case errors.Is(err, ErrNoRoom), errors.Is(err, objstore.ErrFull):
		x.end(ctx, c, FailureNoRoom, err)
		return
	case errors.Is(err, ErrStalePart), errors.Is(err, context.DeadlineExceeded):
		x.end(ctx, c, FailureTimedOut, err)
		return
	case err != nil:
		x.end(ctx, c, FailureBuild, err)
		return
	}
	x.end(ctx, c, "", nil)
}

var errClaimLost = errors.New("companyexport: another node holds the build")

func (c *claimed) isLost() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lost
}

// end records a build's outcome, ready or failed with why, and mails a ready
// export's link where its recipient was given and a mail hook runs.
func (x *Exporter) end(ctx context.Context, c *claimed, failure string, cause error) {
	ctx = context.WithoutCancel(ctx)
	now := x.o.Now().UTC()
	ok := c.write(ctx, x, func(n *coord.CompanyExport) {
		n.Holder, n.HeldUntil = "", time.Time{}
		n.EndedAt, n.ExpiresAt = now, now.Add(Lifetime)
		n.State = coord.CompanyExportReady
		if failure != "" {
			n.State, n.Failure = coord.CompanyExportFailed, failure
		}
	})
	if !ok {
		return
	}
	if failure != "" {
		log.ErrorContext(ctx, "company_export_failed", "export", c.e.ID, "failure", failure, "error", cause.Error())
		return
	}
	log.InfoContext(ctx, "company_export_ready", "export", c.e.ID, "bytes", c.e.Size(), "parts", len(c.e.Parts))
	x.mail(ctx, c.e)
}

// fail ends an export nobody can build, saying why.
func (x *Exporter) fail(ctx context.Context, e coord.CompanyExport, failure string) {
	x.end(ctx, &claimed{e: e}, failure, errors.New("every build begun stopped before it ended"))
}

// mail queues the ready export's link to whoever asked, where a hook runs.
func (x *Exporter) mail(ctx context.Context, e coord.CompanyExport) {
	s, err := open(x.o.Cipher, e.ID, e.Sealed)
	if err != nil || s.MailTo == "" || x.o.Mail == nil {
		if err != nil {
			log.ErrorContext(ctx, "company_export_unmailed", "export", e.ID, "error", err.Error())
		}
		return
	}
	err = x.o.Mail.QueueExportReady(ctx, platformmail.ExportReady{ID: e.ID.String(), To: s.MailTo,
		CompanyName: x.o.Company(), Link: Link(x.o.ExternalURL, e.ID, s.Secret), ExpiresAt: e.ExpiresAt,
		SizeBytes: e.Size()})
	if err != nil {
		log.ErrorContext(ctx, "company_export_unmailed", "export", e.ID, "error", err.Error())
	}
}
