package engine

import (
	"context"
	"errors"

	"github.com/crewlet/crewlet/internal/agent/skills"
	"github.com/crewlet/crewlet/internal/agent/skillsync"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/knowledge/publish"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/connection"
)

// Knowledge is the company's knowledge-base searcher, or nil.
//
// EXACTLY ONE per company (`knowledge.backend` picks it), so trying Doclet first is
// a nil check, not a preference. Nil means none is wired, which consumers treat as
// "search nothing", never an error.
func (e *Engine) Knowledge() knowledge.Searcher {
	// Doclet is the router's on every node running it: a node with the
	// index answers from it, one without searches through one that has it.
	// A data node's runtime builds its searcher, so run.wiki implies one.
	if run := e.usedHalves(e.Company()); run.wiki && e.router != nil {
		return e.router.Knowledge()
	}
	// A NIL INTERFACE, never a typed nil: consumers check `searcher == nil`,
	// and a typed nil would answer like a search that found nothing.
	if wiki := e.moduleWiki(); wiki != nil {
		return wiki
	}
	return nil
}

// KnowledgeBase is where this company's pages are, as an administrator's import writes into
// it from this node.
//
// WHAT RUNS HERE decides, never the settings alone: a connection that isn't finished has
// nothing to write with, and says so.
func (e *Engine) KnowledgeBase() publish.Base {
	c := e.Company()
	if c == nil || c.Config == nil {
		return publish.Base{Closed: "This node runs no company yet."}
	}
	backend := c.Config.KnowledgeBackendFor()
	out := publish.Base{Backend: string(backend), Skills: e.SkillsContainer(c)}
	for _, app := range c.Config.KnowledgeChoices() {
		if app.Name == out.Backend {
			out.Title = app.Title
		}
	}
	switch backend {
	case config.KnowledgeNone:
		out.Title, out.Closed = "", "This company has no knowledge base: choose one with knowledge.backend."
	case config.KnowledgeDoclet:
		out.Closed = "This company's pages are in Doclet, where your own assistant publishes a folder: connect it to /operator/mcp, " +
			"and have it write each file with " + doclet.WritePageTool + "."
	default:
		wiki := e.moduleWiki()
		if wiki == nil || wiki.Backend() != out.Backend {
			out.Closed = "The connection " + out.Backend + " isn't ready on this node: finish connecting it."
			break
		}
		if err := wiki.Writes(); err != nil {
			out.Closed = out.Title + " can't be published to: " + err.Error() + "."
			break
		}
		out.Wiki = moduleShelf{wiki}
	}
	return out
}

// SkillSource is where this company's tool skills are read from on this node.
func (e *Engine) SkillSource() skillsync.Source { return e.skillSource(e.Company()) }

// moduleShelf is a module's wiki as [publish] writes into it.
type moduleShelf struct{ *connection.Wiki }

var _ publish.Wiki = moduleShelf{}

// Titled implements [publish.Wiki].
func (m moduleShelf) Titled(ctx context.Context, space string, titles ...string) ([]publish.Listed, error) {
	pages, err := m.Wiki.Titled(ctx, space, titles...)
	out := make([]publish.Listed, len(pages))
	for i, p := range pages {
		out[i] = publish.Listed{ID: p.ID, Title: p.Title, Version: p.Version}
	}
	return out, err
}

// Labelled implements [publish.Wiki].
func (m moduleShelf) Labelled(ctx context.Context, space, label string) ([]skills.Page, error) {
	pages, err := m.Wiki.Labelled(ctx, space, label)
	out := make([]skills.Page, len(pages))
	for i, p := range pages {
		out[i] = skillPageOf(p)
	}
	return out, err
}

// Write implements [publish.Wiki].
func (m moduleShelf) Write(ctx context.Context, d publish.Draft) (publish.Written, error) {
	page, err := m.Wiki.Write(ctx, ask.PageDraft(d))
	if errors.Is(err, ask.ErrPageMoved) {
		return publish.Written{}, publish.ErrMoved
	}
	return publish.Written{ID: page.ID, URL: page.URL, Labels: page.Labels}, err
}
