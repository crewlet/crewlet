package engine

import (
	"context"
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
		o.Mail, o.AddressOf = mail, e.personAddress
	}
	x, err := companyexport.New(o)
	if err != nil {
		return err
	}
	e.exports = x
	return nil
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
// holds no copy of the estate or runs no company, so only a data node builds.
func (e *Engine) exportSections() []companyexport.Section {
	c := e.Company()
	if e.core.Load() == nil || c == nil || c.Config == nil {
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
	if artifacts := e.ArtifactsReader(); artifacts != nil {
		sections = append(sections, companyexport.ArtifactsSection(artifacts, e.objects.store))
	}
	return sections
}

// startExports runs the exporter's builds and sweep on a node that runs
// workers, until [Engine.stopExports].
func (e *Engine) startExports(ctx context.Context) {
	if e.exports == nil || !e.profile.RunsWorkers() {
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

// stopExports ends the exporter's loop, a build under way included: its
// claim lapses and a peer takes the build up. Safe where none started.
func (e *Engine) stopExports() {
	if e.endExports != nil {
		e.endExports()
	}
}

// exportsReady says why no export may start yet, or "" once one may: the
// collector's last pass on this store must have run on a build that keeps an
// export's parts (ADR-0206). During a rolling upgrade the duty may still sit
// with an older build, which deletes a part a day after it was stored.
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
			"(a rolling upgrade is under way). Ask again once every data node runs this build.", nil
	}
	return "", nil
}

// personAddress opens the address of the person personID, which an export
// they ask for in the dashboard is mailed to.
func (e *Engine) personAddress(ctx context.Context, personID string) (string, error) {
	reader := e.IAM()
	if reader == nil {
		return "", fmt.Errorf("engine: this node holds no identity directory; ask a node "+
			"with the data role: %w", store.ErrNoEstate)
	}
	row, err := reader.Person(ctx, personID)
	if err != nil {
		return "", err
	}
	sealer, err := iamdomain.NewSealer(e.cipher)
	if err != nil {
		return "", err
	}
	return sealer.Open(personID, iamdomain.FieldEmail, string(row.EmailSealed))
}
