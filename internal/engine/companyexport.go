package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/companyexport"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/version"
)

// buildExports builds the company's exporter (internal/companyexport) where
// this node can make exports: a link needs `api.external_url`, an archive
// the object store, its record the fleet's coordination store and its sealed
// recipient a keyring. Nil otherwise, and the export routes say so.
func (e *Engine) buildExports(boot *config.Bootstrap) error {
	if boot == nil || boot.API.ExternalBase() == "" || e.objects == nil || e.backends == nil ||
		e.backends.Fleet == nil || e.cipher == nil {
		return nil
	}
	o := companyexport.Options{Exports: e.backends.Fleet, Objects: e.objects.store.Unlimited(),
		Cipher: e.cipher, Company: e.companyName, ExternalURL: boot.API.ExternalBase(),
		Node: e.selfNode(), EngineVersion: version.String(), Sections: e.exportSections,
		Ready: e.exportsReady}
	if mail := e.PlatformMail(); mail != nil {
		o.Mail, o.Recipients = mail, e
	}
	x, err := companyexport.New(o)
	if err != nil {
		return err
	}
	e.exports = x
	return nil
}

// ExportRecipient is the address the identity directory holds for person
// while they may be sent a company export's link (companyexport.MayReceive),
// opened from its seal: where the link goes, read as it goes. Anyone else, or
// nobody, is companyexport.ErrNotRecipient; a node without `data` answers
// [store.ErrNoEstate].
func (e *Engine) ExportRecipient(ctx context.Context, person string) (string, error) {
	reader, sealer := e.IAM(), e.PersonSealer()
	if reader == nil || sealer == nil {
		return "", fmt.Errorf("engine: this node holds no identity directory; ask a node with the "+
			"data role: %w", store.ErrNoEstate)
	}
	row, err := reader.Person(ctx, person)
	switch {
	case errors.Is(err, iamdomain.ErrNotFound):
		return "", fmt.Errorf("%w: the directory holds no person %s", companyexport.ErrNotRecipient, person)
	case err != nil:
		return "", err
	case !companyexport.MayReceive(row.Kind, row.Stage, row.Grants):
		return "", fmt.Errorf("%w: person %s", companyexport.ErrNotRecipient, person)
	}
	address, err := sealer.Open(row.ID, iamdomain.FieldEmail, string(row.EmailSealed))
	switch {
	case err != nil:
		return "", fmt.Errorf("engine: open the address of person %s: %w", row.ID, err)
	case address == "":
		return "", fmt.Errorf("%w: person %s holds no address", companyexport.ErrNotRecipient, person)
	}
	return address, nil
}

// Exports is this node's exporter, nil where it makes none.
func (e *Engine) Exports() *companyexport.Exporter {
	if e == nil {
		return nil
	}
	return e.exports
}

// companyName is the name of the company this node runs, empty before one.
func (e *Engine) companyName() string {
	if c := e.Company(); c != nil && c.Config != nil {
		return c.Config.Name
	}
	return ""
}

// exportSections is what an archive holds, read on this node: none where it
// runs no workers, holds no copy of the estate or runs no company, so only a
// data node with workers builds.
func (e *Engine) exportSections() []companyexport.Section {
	c := e.Company()
	if !e.profile.RunsWorkers() || e.core.Load() == nil || c == nil || c.Config == nil {
		return nil
	}
	now := time.Now()
	sections := []companyexport.Section{companyexport.DocumentSection(c.Config, now),
		companyexport.AgentsSection(c.Config, now)}
	if pages := e.Pages(); pages != nil {
		sections = append(sections, companyexport.PagesSection(pages))
	}
	if files := e.Tracker(); files != nil {
		sections = append(sections, companyexport.FilesSection(files, e.objects.store),
			companyexport.WorkSection(files))
	}
	if chat := e.Chat(); chat != nil {
		sections = append(sections, companyexport.ChatSection(chat))
	}
	if history := e.History(); history != nil {
		sections = append(sections, companyexport.HistorySection(history, c.Config))
	}
	if artifacts, data := e.ArtifactsReader(), e.ArtifactDataReader(); artifacts != nil && data != nil {
		sections = append(sections, companyexport.ArtifactsSection(artifacts, data, func(handle string) string {
			if c.Org == nil {
				return handle
			}
			if seat := c.Org.SeatByHandle(handle); seat != nil && seat.Name != "" {
				return seat.Name
			}
			return handle
		}, e.objects.store))
	}
	return sections
}

// startExports runs the exporter's loop on every node that makes exports,
// until [Engine.stopExports]: a node with workers builds archives, and one
// with a mail hook mails a ready export's link, so an export a start on this
// node was admitted for (its hook checked) is mailed wherever it was built.
func (e *Engine) startExports(ctx context.Context) {
	if e.exports == nil {
		return
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.exports.Run(runCtx)
	}()
	e.endExports = func() {
		cancel()
		<-done
	}
}

// stopExports ends the exporter's loop, a build under way included, which
// it hands back for a peer to take up. Safe where none started.
func (e *Engine) stopExports() {
	if e.endExports != nil {
		e.endExports()
	}
}

// exportsReady says why no export may start yet, or "" once one may: the
// collector's last pass on this store must have run on a build that keeps an
// export's parts (ADR-0206). During a rolling upgrade the duty may still sit
// with an older build, which deletes a part a day after it was stored. The
// last pass alone is judged, never every node's build: the ADR says what a
// collector passing back to an older build costs.
func (e *Engine) exportsReady(ctx context.Context) (string, error) {
	report, found, err := e.backends.ObjectCollection(ctx)
	switch {
	case err != nil:
		return "", err
	case !found:
		return "The object collector has not yet run a pass on this store, which an export's " +
			"parts are kept by. Ask again within the hour.", nil
	case !report.ReadsExports:
		return "The object collector last ran on a build that does not keep an export's parts " +
			"(a rolling upgrade is under way). Ask again once it has run a pass on a node running " +
			"this build, within the hour.", nil
	}
	return "", nil
}
