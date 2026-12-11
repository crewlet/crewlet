package companyexport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/google/uuid"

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
	held := x.claims(all, now)
	for _, e := range all {
		held := held[e.ID]
		switch {
		case e.State == coord.CompanyExportBuilding && !held && now.After(e.RequestedAt.Add(BuildWithin)):
			x.fail(ctx, e, FailureTimedOut)
		case e.State == coord.CompanyExportBuilding && !held && e.Attempts >= MaxAttempts:
			x.fail(ctx, e, FailureNodeLost)
		case e.State != coord.CompanyExportBuilding:
			// A DOWNLOAD BEGUN AT THE LAST MOMENT finishes: the parts stay
			// named for the longest read of them all.
			if now.After(e.ExpiresAt.Add(readGrace(e))) {
				if _, err := x.o.Exports.DeleteCompanyExport(ctx, e); err != nil {
					log.WarnContext(ctx, "company_export_unforgotten", "export", e.ID, "error", err.Error())
				}
			} else if e.State == coord.CompanyExportReady && e.MailedAt.IsZero() && now.Before(e.ExpiresAt) {
				x.mail(ctx, &claimed{e: e})
			}
		case sections == nil, held:
		default:
			x.takeUp(ctx, e, sections)
		}
	}
}

// readGrace is how long an expired export's record outlives its expiry: the
// longest a download begun just before may still read, each part in turn
// under its own objstore.ReadBudget, as concat reads them. None for an export
// that is not ready, which nothing can download.
func readGrace(e coord.CompanyExport) time.Duration {
	if e.State != coord.CompanyExportReady {
		return 0
	}
	var d time.Duration
	for _, p := range e.Parts {
		d += objstore.ReadBudget(p.Size)
	}
	return d
}

// claims judges whether each record's claim holds ([Exporter.holds]), and
// forgets the sightings of records gone.
func (x *Exporter) claims(all []coord.CompanyExport, now time.Time) map[uuid.UUID]bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	held := make(map[uuid.UUID]bool, len(all))
	for _, e := range all {
		held[e.ID] = x.holds(e, now)
	}
	for id := range x.seen {
		if _, listed := held[id]; !listed {
			delete(x.seen, id)
		}
	}
	return held
}

// holds reports whether e's claim stands, on this node's own clock: it
// lapses once the record's version has stood unchanged for [ClaimHold] since
// this node first read it. The holder writes it every renewEvery, so a node
// whose clock runs ahead of the holder's never takes a live build, nor counts
// its attempts; HeldUntil is the holder's clock and never judged here.
func (x *Exporter) holds(e coord.CompanyExport, now time.Time) bool {
	if e.Holder == "" {
		delete(x.seen, e.ID)
		return false
	}
	s, ok := x.seen[e.ID]
	if !ok || s.version != e.Version {
		x.seen[e.ID] = sighting{version: e.Version, since: now}
		return true
	}
	return now.Sub(s.since) < ClaimHold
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

// write applies change to the record at the version last written. Once
// another node holds the claim it is [errClaimLost]; where ctx ended it is
// ctx's own error and the claim stands, for the caller to hand back or end;
// a store that failed otherwise leaves the claim to lapse.
func (c *claimed) write(ctx context.Context, x *Exporter, change func(*coord.CompanyExport)) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lost {
		return errClaimLost
	}
	next := c.e
	next.Parts = append([]objstore.Object(nil), c.e.Parts...)
	change(&next)
	stored, won, err := x.o.Exports.UpdateCompanyExport(ctx, next)
	switch {
	case err != nil && ctx.Err() != nil:
		return err
	case err != nil:
		c.lost = true
		return fmt.Errorf("companyexport: write the export's record: %w", err)
	case !won:
		c.lost = true
		return errClaimLost
	}
	c.e = stored
	return nil
}

// build streams the archive into the store's parts, naming each on the record
// as it lands, while a renewal keeps the claim; a lost claim stops it, and
// the node that holds it then has the build. Where parent ends first (this
// node stops) the build is handed back, never failed.
func (x *Exporter) build(parent context.Context, e coord.CompanyExport, sections []Section) {
	ctx, cancel := context.WithTimeout(parent, e.RequestedAt.Add(BuildWithin).Sub(x.o.Now()))
	defer cancel()
	c := &claimed{e: e}
	var running sync.WaitGroup
	running.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(renewEvery):
			}
			if c.write(ctx, x, func(n *coord.CompanyExport) { n.HeldUntil = x.o.Now().Add(ClaimHold).UTC() }) != nil {
				cancel()
				return
			}
		}
	})
	pr, pw := io.Pipe()
	running.Go(func() {
		_, err := Write(ctx, pw, x.o.Company(), x.o.EngineVersion, x.o.Now(), sections)
		_ = pw.CloseWithError(err)
	})
	err := putParts(ctx, x.o.Objects, pr, x.partBytes, coord.MaxCompanyExportParts, func(part objstore.Object) error {
		// ADR-0206: a part is named only within objstore.RecordWithin of its
		// key's minting, or the collector may have judged it already.
		if x.o.Now().Sub(part.Key.Minted()) > objstore.RecordWithin {
			return ErrStalePart
		}
		return c.write(ctx, x, func(n *coord.CompanyExport) { n.Parts = append(n.Parts, part) })
	})
	// THE BUILD'S GOROUTINES END BEFORE IT DOES: the writer at the closed
	// pipe, the renewal at the cancel, so no renewal follows the end.
	_ = pr.CloseWithError(errClaimLost)
	cancel()
	running.Wait()
	switch {
	case c.isLost() || errors.Is(err, errClaimLost):
		log.WarnContext(ctx, "company_export_claim_lost", "export", e.ID, "error", fmt.Sprint(err))
		return
	case err != nil && parent.Err() != nil:
		x.release(parent, c)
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

// release hands back a build this node stopped before it ended: the claim
// cleared, so a peer takes it up at its next pass, and its attempt with it,
// since the node stopped and the archive did not stop it. What it stored is
// the collector's.
func (x *Exporter) release(ctx context.Context, c *claimed) {
	ctx = context.WithoutCancel(ctx)
	err := c.write(ctx, x, func(n *coord.CompanyExport) {
		n.Holder, n.HeldUntil, n.Parts = "", time.Time{}, nil
		n.Attempts--
	})
	if err != nil {
		log.WarnContext(ctx, "company_export_unreleased", "export", c.e.ID, "error", err.Error())
		return
	}
	log.InfoContext(ctx, "company_export_released", "export", c.e.ID)
}

var errClaimLost = errors.New("companyexport: another node holds the build")

func (c *claimed) isLost() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lost
}

// end records a build's outcome, ready or failed with why, and mails a ready
// export's link where this node runs a mail hook; where it runs none, a pass
// on a node that does mails it.
func (x *Exporter) end(ctx context.Context, c *claimed, failure string, cause error) {
	ctx = context.WithoutCancel(ctx)
	now := x.o.Now().UTC()
	err := c.write(ctx, x, func(n *coord.CompanyExport) {
		n.Holder, n.HeldUntil = "", time.Time{}
		n.EndedAt, n.ExpiresAt = now, now.Add(Lifetime)
		n.State = coord.CompanyExportReady
		if failure != "" {
			// NOTHING CAN DOWNLOAD A FAILED EXPORT: its parts are the
			// collector's at once, never held a week against the store.
			n.State, n.Failure, n.Parts = coord.CompanyExportFailed, failure, nil
		}
	})
	if err != nil {
		if !errors.Is(err, errClaimLost) { // a peer that wrote first ended it
			log.WarnContext(ctx, "company_export_unended", "export", c.e.ID, "error", err.Error())
		}
		return
	}
	if failure != "" {
		log.ErrorContext(ctx, "company_export_failed", "export", c.e.ID, "failure", failure, "error", cause.Error())
		return
	}
	log.InfoContext(ctx, "company_export_ready", "export", c.e.ID, "bytes", c.e.Size(), "parts", len(c.e.Parts))
	x.mail(ctx, c)
}

// fail ends an export nobody can build, saying why.
func (x *Exporter) fail(ctx context.Context, e coord.CompanyExport, failure string) {
	x.end(ctx, &claimed{e: e}, failure, errors.New("every build begun stopped before it ended"))
}

// mail queues a ready export's link to whoever asked, through this node's
// hook, and marks the record mailed. A refusal is logged and the next pass on
// any node with a hook queues it again; the mail's key (exp-<id>) makes a
// repeat one mail. An export with no recipient owes none.
func (x *Exporter) mail(ctx context.Context, c *claimed) {
	if x.o.Mail == nil {
		return
	}
	e := c.e
	s, err := open(x.o.Cipher, e.ID, e.Sealed)
	if err != nil {
		log.ErrorContext(ctx, "company_export_unmailed", "export", e.ID, "error", err.Error())
		return
	}
	if s.MailTo == "" {
		return
	}
	err = x.o.Mail.QueueExportReady(ctx, platformmail.ExportReady{ID: e.ID.String(), To: s.MailTo,
		CompanyName: x.o.Company(), Link: Link(x.o.ExternalURL, e.ID, s.Secret), ExpiresAt: e.ExpiresAt,
		SizeBytes: e.Size()})
	if err != nil {
		log.ErrorContext(ctx, "company_export_unmailed", "export", e.ID, "error", err.Error())
		return
	}
	now := x.o.Now().UTC()
	if err := c.write(ctx, x, func(n *coord.CompanyExport) { n.MailedAt = now }); err != nil &&
		!errors.Is(err, errClaimLost) { // a peer that marked it first, or an end since
		log.WarnContext(ctx, "company_export_unmarked", "export", e.ID, "error", err.Error())
	}
}
