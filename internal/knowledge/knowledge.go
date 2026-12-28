// Package knowledge is the backend-neutral seam the search_knowledge builtin
// and a person's knowledge search read the team knowledge base through.
//
// Exactly ONE backend per company, chosen by which integration is
// configured. Two would mean an agent's answer to "what do we already know
// about this" depends on which searcher happened to be asked, and neither
// would be wrong.
//
// # What the seam hides
//
// The container vocabulary. A caller passes a seat, a plain-text query and
// ancestor exclusions — never a CQL fragment, a space key or a project list.
//
// TWO IMPLEMENTATIONS SHIP, which is what the seam was built for and is now
// the argument for it rather than a promise about one: Doclet
// ([internal/doclet.Searcher], the default) and Confluence. The interface is
// declared by its CONSUMERS, so the second backend was one new implementation
// rather than a rewrite of everything that searches, and a caller that knew
// Confluence's own narrowing vocabulary would have been a caller to rewrite
// the day a company ran Doclet.
//
// [engine.Knowledge] is what picks between them, and it is a NIL CHECK rather
// than a preference: a company on `backend: confluence` has no Doclet
// searcher at all, and the config refuses a company that configures both.
//
// # The rules every backend honours
//
//   - SCOPE LIVES BEHIND THE SEAM, and is derived per call from the org, so a
//     live config edit to the read scope takes effect with no refresh hook.
//   - UNSCOPED IS NOT THE SAME AS UNBOUNDED. An empty scope plus a seat that
//     authenticates as its own backend user means an unscoped search, bounded
//     by that account's own ACLs. An empty scope plus a seat with no
//     credential of its own means NO results — searching the whole instance
//     on a shared engine credential is how one seat reads what its own
//     account never could.
//   - BEST EFFORT, NEVER SILENT. Search never fails the caller: every failure
//     path answers no hits and covers nothing ([Coverage.Searched]), which
//     every reader renders as "could not be searched" rather than "nothing
//     matched". A turn must not die because a wiki was slow, nor be told the
//     company has written nothing down because one did not answer.
//
// # A hit carries its own label
//
// [Hit.Provenance] (ADR-0040) is decided by the backend that found the page:
// Doclet's pages are a colleague's with nobody named ([doclet.HitLabel]; every
// write there is a company principal's and the index does not say which),
// Confluence's are external with nobody named ([confluence.HitLabel]; the site
// is not the company's alone). The label crosses the estate router's wire with
// the hit, since the node rendering it is often not the one that searched.
// [Render] is the ONE renderer of hits into a model's text, for the turn-start
// block and search_knowledge alike.
//
// # The rule every caller honours
//
// A QUERY IS BOUNDED, and the bound is declared here ([MaxQueryBytes]) for
// every one of the engine's ranked searches — this seam's, the tracker's item
// search, which shares this package's vocabulary, and chat's message search,
// which ranks its own corpus on the same terms. Every surface refuses a
// longer one in its own words before it reaches a backend, because best effort
// would answer "could not be searched" and send the asker back with the same
// paste; nothing cuts one, because a search on part of a question answers a
// different question.
package knowledge

import (
	"context"
	"strings"

	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/textcut"
)

// DefaultLimit is how many hits a search that names no limit asks for.
//
// Eight: past a handful the marginal hit is a page nobody will read. A
// knowledge base that cannot put something useful in eight results will not
// put it in twenty either — it will bury it.
const DefaultLimit = 8

// SnippetLimit bounds a hit's snippet, in bytes.
//
// One sentence's worth. A hit exists to tell its reader WHICH page to go
// and read, not to be the page — and a longer snippet buys nothing while
// multiplying by the hit count.
const SnippetLimit = 200

// Hit is one ranked page from a knowledge-base search.
type Hit struct {
	Title string

	// URL is a shareable human link, empty when the backend cannot build
	// one. Empty rather than a guess: a link that 404s costs an agent a
	// round to discover, where an absent one costs nothing.
	URL string

	// Container is the backend container the page lives in — a Confluence
	// space key today — named neutrally because the seam's whole job is
	// that a caller never learns which backend answered.
	Container string

	PageID  string
	Snippet string

	// Matched is what of the title and the page's text the query matched, as
	// they write it ([textindex.Shown]): what a screen marks in them. Never
	// shown to a model, which reads the snippet.
	Matched []string

	// Backend names the backend that answered — [Searcher.Backend]'s value,
	// stamped by the searcher on every hit. ON THE HIT rather than asked of
	// the searcher afterwards, because a caller holding a searcher resolved
	// per call (the engine's, across a config apply) could ask a DIFFERENT
	// one, and a page id is an address only inside the backend that minted
	// it.
	Backend string

	// Ancestors are the page's parent chain, outermost first: the
	// breadcrumb a reader places the page by. Empty on a backend with no
	// such chain.
	Ancestors []string

	// Provenance is what the hit's title and snippet are and who wrote them,
	// as a model reads them ([Render], ADR-0040) — DECIDED BY THE BACKEND
	// THAT FOUND THE PAGE, stamped on every hit like [Hit.Backend] and
	// carried with it between nodes, because only the backend knows who can
	// write there: a caller holds a hit and nothing else, and a hit read on
	// a node that did not search is a hit whose backend it cannot ask. A
	// backend that names nobody says so, and the trust says how far the
	// surface itself vouches for whoever wrote it.
	Provenance provenance.Label
}

// ReadPages is a ranked answer as a `knowledge_read` records it: each hit in
// the order it was shown, carrying its 1-based rank.
//
// The rank is the hit's position in what was SHOWN, which is why a hit with
// no page id keeps its place in the count while being left out: it was the
// third bullet whether or not it can be addressed.
func ReadPages(hits []Hit) []types.KnowledgeReadPage {
	out := make([]types.KnowledgeReadPage, 0, len(hits))
	for i, hit := range hits {
		if hit.PageID == "" {
			continue
		}
		out = append(out, types.KnowledgeReadPage{
			ID: hit.PageID, Container: hit.Container, Title: hit.Title, Rank: i + 1,
		})
	}
	return out
}

// Query is one search, in the only terms a caller may use.
type Query struct {
	// Text is plain language. Never a backend query fragment.
	Text string

	// Seat is who is searching; its credentials decide whether an
	// unscoped search is allowed at all. Nil is a search with no seat,
	// which is a search with no credential.
	Seat *org.Role

	// Org supplies the read scope, per call so a live config edit takes
	// effect without a refresh hook.
	Org *org.Organization

	// Limit caps the hits; zero takes [DefaultLimit].
	Limit int
}

// Hits is the number of results to ask for.
func (q Query) Hits() int {
	if q.Limit <= 0 {
		return DefaultLimit
	}
	return q.Limit
}

// Result is one knowledge search's answer.
type Result struct {
	Hits     []Hit
	Coverage Coverage

	// VendorStatus is a vendor's knowledge base refusing the searching
	// credential (401 or 403): nothing was searched. Zero otherwise.
	VendorStatus int `json:"-"`
	// VendorSelf says the refused credential was the seat's own, not the
	// company's connection the search falls back on.
	VendorSelf bool `json:"-"`

	// Refused is the same of a wiki that a module connects, whose program says why. Nil
	// otherwise.
	Refused *Refusal `json:"-"`
}

// Refusal is why the account that searched a module's wiki may not.
type Refusal struct {
	// Own says that it was the seat's own, not the company's.
	Own bool

	// App is what the app is called, and Said and Remedy are its module's program's words.
	App    string
	Said   string `untrusted:"fence"`
	Remedy string `untrusted:"fence"`
}

// Searcher is query-time search over a seat's accessible scope.
type Searcher interface {
	// Backend names the integration answering, for logs and for the
	// operator surface that reports which one a company wired.
	Backend() string

	// CanSearch is a cheap, NO-I/O pre-gate: could a search possibly hit
	// anything at all?
	//
	// Its only job is telling a seat whose search is a guaranteed no-op so
	// without a round trip (search_knowledge's answer that the knowledge
	// base is not searchable from this seat), so a gate that had to do I/O
	// of its own to answer would cost what it saves.
	CanSearch(seat *org.Role, o *org.Organization) bool

	// Search returns up to Limit ranked hits and what the search covered.
	//
	// BEST EFFORT: it never reports an error. A failure answers no hits and
	// covers nothing ([Coverage.Searched]), and a search that could not cover
	// the whole corpus says so. An empty text runs nothing.
	Search(ctx context.Context, q Query) Result
}

// Scope normalises an org-wide read scope: trimmed, uppercased, deduped,
// order preserved.
//
// ROLE-INDEPENDENT, deliberately. A unit's own space or project is its
// IDENTITY — where its webhooks route and where it writes — and letting an
// identity double as a read scope is how an agent ends up unable to read the
// page it was told to follow. An agent searches everything its own account
// can read, not just its team's corner.
//
// Order is preserved because it is the operator's, and a backend that
// renders the scope into a query puts it in front of a person eventually.
func Scope(containers []string) []string {
	if len(containers) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(containers))
	out := make([]string, 0, len(containers))
	for _, c := range containers {
		c = strings.ToUpper(strings.TrimSpace(c))
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Permitted reports whether a search may run at all, and with what scope.
//
// THE UNSCOPED-VS-NOTHING RULE, in one place rather than once per backend.
// An empty scope is not "search everything": it is "search everything THIS
// SEAT's own account can read", which is only meaningful when the seat has
// an account. A seat riding the shared engine credential and given an
// unscoped search reads whatever the engine can reach, which is how one seat
// sees a page its own account never could.
//
// selfAuth is the backend's own question — does this seat authenticate as
// itself here? — because only the backend knows which credential field
// carries it.
func Permitted(scope []string, selfAuth bool) (allowed bool, unscoped bool) {
	if len(scope) > 0 {
		return true, false
	}
	return selfAuth, selfAuth
}

// Snippet trims a page's text to `limit` bytes of plain summary.
//
// THE ONE PLACE a knowledge excerpt is shortened: the block it feeds says
// WHICH page to open and the page is re-readable in full, so the cut is a
// pointer that says it is one.
//
//   - ALWAYS MARKED: every cut ends in an ellipsis, the no-space fallback
//     included; an unmarked cut looks like a page that really ends there.
//   - NEVER THROUGH A RUNE: a byte slice would yield invalid UTF-8.
//   - LENGTH ONLY: never cut at the first newline or ". " first.
//
// A limit of zero or less is unbounded.
func Snippet(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if text == "" || limit <= 0 || len(text) <= limit {
		return text
	}
	head := text[:limit]
	// A sentence boundary inside the second half of the budget reads as a
	// summary rather than a cut, so it is preferred — and still marked,
	// because the page continues past it either way.
	if i := strings.LastIndexAny(head, ".!?"); i > limit/2 {
		return head[:i+1] + " …"
	}
	if i := strings.LastIndex(head, " "); i > 0 {
		return head[:i] + "…"
	}
	// No space at all — a URL, a CJK run. Back up to a rune boundary
	// rather than splitting one.
	return textcut.Bytes(text, limit) + "…"
}
