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
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/platformmail"
	"github.com/crewlet/crewlet/internal/store"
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
			if now.After(forgetAt(e)) {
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

// forgetAt is when an ended export's record goes, and the collector may take
// its parts: at its expiry, or where a download began, once that download
// can have read every part ([readGrace]) with the stamping node's clock and
// this one's up to twice objstore.AssumedClockSkew apart. So the store keeps
// an archive past its expiry only while somebody may be fetching it, never
// for a grace sized to the slowest download of an archive nobody fetches.
func forgetAt(e coord.CompanyExport) time.Time {
	at := e.ExpiresAt
	if e.State == coord.CompanyExportReady && !e.DownloadedAt.IsZero() {
		if read := e.DownloadedAt.Add(readGrace(e) + 2*objstore.AssumedClockSkew); read.After(at) {
			at = read
		}
	}
	return at
}

// readGrace is the longest a download may read an export: each part in turn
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

// write applies change to the record at the version last written. A store
// that failed (a leader election) leaves the claim standing and says so, for
// the caller to try again. A lost compare-and-set is read again: where the
// record still names this build (a lost answer can hide a write that landed),
// change is applied afresh, so it must hold when applied twice; once another
// node holds it, or none, it is [errClaimLost].
func (c *claimed) write(ctx context.Context, x *Exporter, change func(*coord.CompanyExport)) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for range writeTries {
		if c.lost {
			return errClaimLost
		}
		next := c.e
		next.Parts = append([]objstore.Object(nil), c.e.Parts...)
		change(&next)
		stored, won, err := x.o.Exports.UpdateCompanyExport(ctx, next)
		if err != nil {
			return fmt.Errorf("companyexport: write the export's record: %w", err)
		}
		if won {
			c.e = stored
			return nil
		}
		held, found, err := x.o.Exports.CompanyExport(ctx, c.e.Seq)
		if err != nil {
			return fmt.Errorf("companyexport: read the export's record: %w", err)
		}
		if !found || !c.names(held) {
			c.lost = true
			return errClaimLost
		}
		c.e = held
	}
	return fmt.Errorf("companyexport: the export's record moved under %d writes in a row", writeTries)
}

// writeTries bounds a write's lost compare-and-sets: only this build writes
// its record while it holds it, so one moves under it only where an earlier
// answer was lost, and three tries are room for that twice.
const writeTries = 3

// names reports whether held is still this build's: building, held by this
// claim's node, at this attempt. A claim held by nobody (an end a pass makes,
// a mail's mark) is never carried on.
func (c *claimed) names(held coord.CompanyExport) bool {
	return c.e.Holder != "" && held.State == coord.CompanyExportBuilding && held.Holder == c.e.Holder &&
		held.Attempts == c.e.Attempts
}

// retrying writes change until it lands, the claim is lost or ctx ends,
// every renewEvery and at most tries times (0: until ctx ends): a store that
// fails for a while never costs a build it holds.
func (x *Exporter) retrying(ctx context.Context, c *claimed, tries int, change func(*coord.CompanyExport)) error {
	for n := 1; ; n++ {
		err := c.write(ctx, x, change)
		if err == nil || errors.Is(err, errClaimLost) || ctx.Err() != nil || n == tries {
			return err
		}
		log.WarnContext(ctx, "company_export_record_unwritten", "export", c.e.ID, "error", err.Error())
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(x.renewEvery):
		}
	}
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
			case <-time.After(x.renewEvery):
			}
			// A RENEWAL THE STORE REFUSED is tried again at the next: only a
			// claim another node holds stops the build.
			err := c.write(ctx, x, func(n *coord.CompanyExport) { n.HeldUntil = x.o.Now().Add(ClaimHold).UTC() })
			switch {
			case errors.Is(err, errClaimLost):
				cancel()
				return
			case err != nil && ctx.Err() == nil:
				log.WarnContext(ctx, "company_export_claim_unrenewed", "export", e.ID, "error", err.Error())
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
		err := x.retrying(ctx, c, 0, func(n *coord.CompanyExport) {
			if x.o.Now().Sub(part.Key.Minted()) <= objstore.RecordWithin && !slices.Contains(n.Parts, part) {
				n.Parts = append(n.Parts, part)
			}
		})
		if err == nil && !c.named(part) {
			// A STORE THAT HELD THE NAMING BACK until the key went stale
			// landed a write without it: the build stops, never ends short.
			return ErrStalePart
		}
		return err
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

// named reports whether the record as last written names part.
func (c *claimed) named(part objstore.Object) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Contains(c.e.Parts, part)
}

// end records a build's outcome, ready or failed with why, and mails a ready
// export's link where this node runs a mail hook; where it runs none, a pass
// on a node that does mails it.
func (x *Exporter) end(ctx context.Context, c *claimed, failure string, cause error) {
	ctx = context.WithoutCancel(ctx)
	now := x.o.Now().UTC()
	tries := 1 // an end a pass or a read makes, the next makes again
	if c.e.Holder != "" {
		tries = int(ClaimHold / renewEvery) // a build's, while its claim may hold
	}
	err := x.retrying(ctx, c, tries, func(n *coord.CompanyExport) {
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

// mail queues a ready export's link through this node's hook to the address
// the directory holds for its recipient now, and marks the record mailed. A
// recipient no longer an active administrator fails the export, so the link
// never goes to them, as does a mail the hook's rules refuse (an address it
// never takes), which no later pass could send. A node holding no directory
// (no `data` role) leaves the mail to one that does; a full queue or an
// unread directory is logged and the next pass on any node with a hook tries
// again, the mail's key (exp-<id>) keeping a repeat one mail. An export with
// no recipient owes none.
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
	if s.Recipient == "" {
		return
	}
	address, err := x.o.Recipients.ExportRecipient(ctx, s.Recipient)
	switch {
	case errors.Is(err, ErrNotRecipient):
		x.end(ctx, c, FailureRecipient, err)
		return
	case errors.Is(err, store.ErrNoEstate):
		log.DebugContext(ctx, "company_export_mailed_elsewhere", "export", e.ID, "error", err.Error())
		return
	case err != nil:
		log.ErrorContext(ctx, "company_export_unmailed", "export", e.ID, "error", err.Error())
		return
	}
	err = x.o.Mail.QueueExportReady(ctx, platformmail.ExportReady{ID: e.ID.String(), To: address,
		CompanyName: x.o.Company(), Link: Link(x.o.ExternalURL, e.ID, s.Secret), ExpiresAt: e.ExpiresAt,
		SizeBytes: e.Size()})
	switch {
	case errors.Is(err, platformmail.ErrRefused):
		x.end(ctx, c, FailureMailRefused, err)
		return
	case err != nil:
		log.ErrorContext(ctx, "company_export_unmailed", "export", e.ID, "error", err.Error())
		return
	}
	now := x.o.Now().UTC()
	if err := c.write(ctx, x, func(n *coord.CompanyExport) { n.MailedAt = now }); err != nil &&
		!errors.Is(err, errClaimLost) { // a peer that marked it first, or an end since
		log.WarnContext(ctx, "company_export_unmarked", "export", e.ID, "error", err.Error())
	}
}
