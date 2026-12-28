package connection

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/knowledge"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/textindex"
)

// Wiki is a connection to the app that the company's pages are in: the engine searches it
// ([knowledge.Searcher]), and reads the space of its tool skills there.
//
// WHO MAY SEARCH WHAT IS DECIDED HERE, by the rule of every knowledge base
// ([knowledge.Permitted]): the module's program is told as whom to search and where.
type Wiki struct {
	of   *Connection
	with WikiOptions

	// read are the pages of the skills' space as they were read last, by id, and never
	// changed: a list has others. One whose version is still the same is not read again.
	mu   sync.Mutex
	read map[string]ask.WikiPage
}

var _ knowledge.Searcher = (*Wiki)(nil)

// WikiOptions is what a [Wiki] reads with.
type WikiOptions struct {
	Asker *ask.Asker

	// Agents is who each agent of the company's is at the connection, and false until this
	// node has read it.
	Agents func() ([]deliver.Agent, bool)

	// Skills is the key of the space that the company's tool skills are in, empty for none.
	// NO SEARCH FINDS THEM: an agent that is told to read one would follow what was written
	// for another moment.
	Skills string
}

// NewWiki is the wiki that c is a connection to, whose module does that job
// ([module.Jobs]).
func NewWiki(c *Connection, with WikiOptions) *Wiki {
	return &Wiki{of: c, with: with, read: map[string]ask.WikiPage{}}
}

// Of is the connection.
func (w *Wiki) Of() *Connection { return w.of }

// Skills is the key of the space of the company's tool skills, empty for none.
func (w *Wiki) Skills() string { return w.with.Skills }

// Backend implements [knowledge.Searcher]: a page's id is an address at this connection.
func (w *Wiki) Backend() string { return w.of.Name }

// CanSearch implements [knowledge.Searcher].
func (w *Wiki) CanSearch(seat *org.Role, o *org.Organization) bool {
	allowed, _ := knowledge.Permitted(readScope(o), w.itself(seat))
	return allowed
}

func readScope(o *org.Organization) []string {
	if o == nil {
		return nil
	}
	return knowledge.Scope(o.KnowledgeScope)
}

// itself reports an agent that can search with an account of its own: one that works with
// it, known to this node, and at an app whose requests an agent's own can sign.
func (w *Wiki) itself(seat *org.Role) bool {
	if seat == nil || !slices.ContainsFunc(w.of.Module.Auths, func(a module.Auth) bool { return a.ForAgent() }) {
		return false
	}
	agents, _ := w.with.Agents() // One that nobody read yet has no account of its own here.
	return w.of.HasOwn(seat.Handle()) && slices.ContainsFunc(agents, func(a deliver.Agent) bool {
		return a.Handle == seat.Handle() && len(a.IDs) > 0
	})
}

// overfetch is how many pages a search asks for beyond those it shows, since the tool
// skills among them are left out afterwards.
const overfetch = 5

// Search implements [knowledge.Searcher]. A PAGE IS NOBODY'S WORD THAT THE SEARCH CAN NAME:
// what was found is an outsider's, as at every wiki that is not the engine's own.
func (w *Wiki) Search(ctx context.Context, q knowledge.Query) knowledge.Result {
	out := knowledge.Result{Coverage: knowledge.Coverage{Nodes: []knowledge.NodeCoverage{}}}
	scope, self := readScope(q.Org), w.itself(q.Seat)
	if allowed, _ := knowledge.Permitted(scope, self); !allowed || strings.TrimSpace(q.Text) == "" {
		return out
	}
	search := ask.PageSearch{Text: q.Text, Within: scope, Most: q.Hits() + overfetch}
	if self {
		search.Agent = q.Seat.Handle()
	}
	pages, err := w.with.Asker.SearchPages(ctx, search)
	if no, refused := errors.AsType[*ask.Refused](err); refused {
		out.Refused = &knowledge.Refusal{Own: self, App: w.of.Module.Title, Said: no.Said, Remedy: strings.TrimSpace(no.Remedy + " " + no.URL)}
		return out
	}
	if err != nil {
		log.WarnContext(ctx, "module_search_failed", "connection", w.of.Name, "error", err,
			"detail", "whoever searched is told that the knowledge base could not be searched")
		return out
	}
	terms := textindex.QueryTerms(q.Text)
	for _, p := range pages {
		if len(out.Hits) == q.Hits() {
			break
		}
		if w.with.Skills != "" && strings.EqualFold(p.Space, w.with.Skills) || len(scope) > 0 && !slices.ContainsFunc(scope,
			func(key string) bool { return strings.EqualFold(key, p.Space) }) {
			continue
		}
		shown := textindex.Show(p.Title, p.Text, terms, knowledge.SnippetLimit)
		out.Hits = append(out.Hits, knowledge.Hit{
			Title: p.Title, URL: p.URL, Container: p.Space, PageID: p.ID, Ancestors: p.Above, Backend: w.of.Name,
			Snippet: shown.Snippet, Matched: shown.Matched,
			Provenance: provenance.Label{Source: provenance.SourcePageBody, Trust: provenance.TrustFor("", nil)},
		})
	}
	out.Coverage.Complete = true
	return out
}

// SkillPages reads every page of the space, whole or not at all: what is missing from it is
// taken from every agent.
func (w *Wiki) SkillPages(ctx context.Context, space string) ([]ask.WikiPage, error) {
	listed, err := w.with.Asker.Pages(ctx, space)
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	before := w.read
	w.mu.Unlock()
	var changed []string
	for _, p := range listed {
		if had, read := before[p.ID]; !read || p.Version == "" || had.Version != p.Version || had.Title != p.Title {
			changed = append(changed, p.ID)
		}
	}
	read, err := w.with.Asker.ReadPages(ctx, changed)
	if err != nil {
		return nil, err
	}
	now := make(map[string]ask.WikiPage, len(listed))
	for _, p := range read {
		now[p.ID] = p
	}
	out := make([]ask.WikiPage, 0, len(listed))
	for _, p := range listed {
		page, again := now[p.ID]
		if !again {
			page = before[p.ID]
			now[p.ID] = page
		}
		// ONE THAT WENT, OR WAS MOVED AWAY, since the list was made is no page of the space.
		if !page.Gone && strings.EqualFold(page.Space, space) {
			out = append(out, page)
		}
	}
	w.mu.Lock()
	w.read = now
	w.mu.Unlock()
	return out, nil
}

// SkillPage reads one page as it is now, wherever it is.
func (w *Wiki) SkillPage(ctx context.Context, id string) (ask.WikiPage, error) {
	read, err := w.with.Asker.ReadPages(ctx, []string{id})
	if err != nil {
		return ask.WikiPage{}, err
	}
	return read[0], nil
}

// Writes is nil where an administrator's pages can be written there with the company's own
// account, and [ask.ErrAgentsAlone] at a module that has none.
func (w *Wiki) Writes() error { return w.with.Asker.Writes() }

// Lacking are those of these spaces that the app doesn't have.
func (w *Wiki) Lacking(ctx context.Context, spaces []string) ([]string, error) {
	return w.with.Asker.LackingSpaces(ctx, spaces)
}

// Titled are the pages of a space with one of these titles, in any case.
func (w *Wiki) Titled(ctx context.Context, space string, titles ...string) ([]ask.ListedPage, error) {
	return w.with.Asker.PagesTitled(ctx, space, titles...)
}

// Labelled reads the pages of a space that carry a label. One that went, or was moved away,
// since they were listed is none of them.
func (w *Wiki) Labelled(ctx context.Context, space, label string) ([]ask.WikiPage, error) {
	listed, err := w.with.Asker.PagesLabelled(ctx, space, label)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(listed))
	for i, p := range listed {
		ids[i] = p.ID
	}
	pages, err := w.with.Asker.ReadPages(ctx, ids)
	return slices.DeleteFunc(pages, func(p ask.WikiPage) bool { return p.Gone || !strings.EqualFold(p.Space, space) }), err
}

// Write makes or changes a page.
func (w *Wiki) Write(ctx context.Context, page ask.PageDraft) (ask.WrittenPage, error) {
	return w.with.Asker.WritePage(ctx, page)
}

// Delete takes a page away.
func (w *Wiki) Delete(ctx context.Context, id string) error { return w.with.Asker.DeletePage(ctx, id) }

// Written is the page that a delivery to the connection says is another than it was, and
// false for one that says so of none.
func (w *Wiki) Written(delivery types.RawWebhook) (id, space string, ok bool) {
	reading, ok := w.of.reading(delivery)
	if !ok {
		return "", "", false
	}
	return reading.Page()
}

// Site tells one site of the app from another, by all that the company answered but its
// secrets: a connection that is set to another one keeps its name.
func (w *Wiki) Site(read Lookup) string {
	values, d := map[string]any{}, w.of.Module
	add := func(half string, of *module.Party) {
		for i := range of.Settings {
			if s := &of.Settings[i]; s.Kind != module.SettingSecret {
				if v, ok, err := w.of.values(read, "")(half + s.Name); ok && err == nil {
					values[half+s.Name] = v
				}
			}
		}
	}
	add("company.", &d.Company)
	if d.Base != nil {
		add("base.", &d.Base.Company)
	}
	answers, _ := json.Marshal(values) // Texts, switches and lists of texts, which always can be.
	sum := sha256.Sum256(answers)
	return hex.EncodeToString(sum[:])
}

// Pages are how links to the pages of an app that keeps them are drawn
// ([module.Knowledge.Forms]), and none for any other.
func (c *Connection) Pages(read Lookup) (base string, forms []module.Form) {
	if c.Module.Jobs.Knowledge == nil {
		return "", nil
	}
	return c.Module.Jobs.Knowledge.Forms(c.values(read, ""))
}
