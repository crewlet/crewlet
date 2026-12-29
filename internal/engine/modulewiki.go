package engine

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/agent/skills"
	"github.com/crewlet/crewlet/internal/agent/skillsync"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/org"
)

// wireModuleWiki makes the connection that c names as its knowledge base the one that this
// node searches and reads tool skills from, or none.
//
// EVERY REVISION WIRES IT ANEW, as it does the code hosts: which agents are on there, and
// which space the skills are in, stands in it.
func (e *Engine) wireModuleWiki(ctx context.Context, c *Company) {
	wiki := e.wikiOf(ctx, c)
	e.connections.mu.Lock()
	e.connections.wiki = wiki
	e.connections.mu.Unlock()
}

func (e *Engine) wikiOf(ctx context.Context, c *Company) *connection.Wiki {
	name, named := c.Config.KnowledgeConnection()
	if !named {
		return nil
	}
	for _, conn := range connectionsTo(c.Config, func(d *module.Definition) bool { return d.Jobs.Knowledge != nil }) {
		if conn.Name != name {
			continue
		}
		by, err := e.moduleSender(conn)
		if err != nil {
			log.ErrorContext(ctx, "module_wiki_unwired", "connection", conn.Name, "error", err,
				"detail", "the company is running, and no agent can search its knowledge base")
			return nil
		}
		return connection.NewWiki(conn, connection.WikiOptions{Asker: by.asker, Agents: e.agentsOn(conn.Name), Skills: e.SkillsContainer(c)})
	}
	return nil
}

// moduleWiki is the connection that is the company's knowledge base, and nil where none is.
func (e *Engine) moduleWiki() *connection.Wiki {
	e.connections.mu.Lock()
	defer e.connections.mu.Unlock()
	return e.connections.wiki
}

// observeWritten hands a page that a delivery says is another than it was to the skill
// sync, which reads it back where it may hold a skill.
//
// WHATEVER SPACE IT IS IN: a page that left the skills' own is told of from its new one, and
// only the registry knows that it held a skill.
func (e *Engine) observeWritten(ctx context.Context, source string, w types.RawWebhook) {
	wiki := e.moduleWiki()
	if wiki == nil || wiki.Backend() != source {
		return
	}
	id, space, ok := wiki.Written(w)
	if !ok {
		return
	}
	if err := e.skillSync.PageChanged(ctx, skillsync.Change{Backend: source, Container: space, PageID: id}); err != nil {
		log.WarnContext(ctx, "module_page_unannounced", "connection", source, "error", err)
	}
}

// wikiSkillSource is the half of [Engine.skillSource] for a knowledge base that a module
// connects. named says that the company named the space of the skills itself: one that is
// not there is then a finding of the connection's ([namedSpaces]), and a failure here.
func (e *Engine) wikiSkillSource(src skillsync.Source, named bool) skillsync.Source {
	wiki := e.moduleWiki()
	if wiki == nil || wiki.Backend() != src.Backend {
		src.Unreadable = "the connection " + src.Backend + " is not wired on this node (see module_wiki_unwired in the log, " +
			"or finish connecting it)"
		return src
	}
	src.Location = wiki.Site(e.LookupSecret)
	src.Walk = func(ctx context.Context, space string) ([]skills.Page, error) {
		pages, err := wiki.SkillPages(ctx, space)
		if err != nil {
			if !named {
				// ASKED ONCE THE WALK FAILED, since most vendors say of a space that is
				// not there what they say of an address nobody serves.
				if lacks, no := wiki.Lacking(ctx, []string{space}); no == nil && len(lacks) > 0 {
					return nil, fmt.Errorf("%w: %w", skillsync.ErrNoContainer, err)
				}
			}
			return nil, err
		}
		out := make([]skills.Page, len(pages))
		for i, p := range pages {
			out[i] = skillPageOf(p)
		}
		return out, nil
	}
	src.Page = func(ctx context.Context, id string) (skillsync.PageRead, error) {
		page, err := wiki.SkillPage(ctx, id)
		if err != nil || page.Gone {
			return skillsync.PageRead{}, err
		}
		return skillsync.PageRead{Page: skillPageOf(page), Container: page.Space, Exists: true}, nil
	}
	return src
}

func skillPageOf(p ask.WikiPage) skills.Page {
	return skills.Page{ID: p.ID, Title: p.Title, Version: p.Version, Text: skills.FromMarkdown(p.Text), TooLong: p.Over}
}

// namedSpaces are the page spaces that c names anywhere, by key: of the units and agents of
// its chart, and in the settings of its knowledge base. NOT THOSE OF THE ENGINE'S OWN THAT
// IT LEFT AS THEY ARE: a company without tool skills has no space for them.
func namedSpaces(c *Company) []org.Declared {
	out := c.Org.Declares(org.SpaceScope)
	add := func(setting string, keys ...string) {
		for _, key := range keys {
			if key = org.NormalizeScope(key); key == "" {
				continue
			}
			i, there := slices.BinarySearchFunc(out, key, func(d org.Declared, key string) int { return cmp.Compare(d.Scope, key) })
			if !there {
				out = slices.Insert(out, i, org.Declared{Scope: key})
			}
			if !slices.Contains(out[i].By, setting) {
				out[i].By = append(out[i].By, setting)
			}
		}
	}
	set := c.Config.Knowledge
	add("knowledge.scope", set.KnowledgeScope...)
	if set.SkillsContainer != nil {
		add("knowledge.skills_container", *set.SkillsContainer)
	}
	if set.RootSpace != nil {
		add("knowledge.root_space", *set.RootSpace)
	}
	return out
}
