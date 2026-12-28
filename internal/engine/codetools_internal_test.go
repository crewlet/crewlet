package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/authz/orgchart"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/tools"
)

// THE CODE TOOLS ARE OFFERED WHERE GITLET IS SERVED, on [OperatorCode]'s
// terms: a company whose runtime serves its repositories holds the reads and
// code_search in every seat's registry (equipped at the apply), and the deps
// resolve a change's mentions against the chart; a company hosting no code,
// or a node with no runtime, is given none.
//
// Mutation: CodeToolDeps ignoring OperatorCode → the company hosting none
// holds the tools, red; equip dropping deps.Code, or CodeToolDeps leaving out
// the requesters or the chart → the company hosting code holds none, red;
// leaving out the search → no code_search, red; leaving out the mentions'
// resolver → a change's mentions resolve to nobody, red.
func TestTheCodeToolsAreOfferedWhereGitletIsServed(t *testing.T) {
	t.Parallel()
	t.Run("hosting code", func(t *testing.T) {
		t.Parallel()
		e := newSandboxNode(t, parseCompany(t, gitletHostCompany))
		if deps := CodeToolDeps(e); deps.Code == nil || deps.CloneURL == nil || deps.Requesters == nil ||
			deps.Chart == nil || deps.Searcher == nil || deps.Connected == nil {
			t.Fatalf("a node serving Gitlet offers no code tools, none decided again for whoever "+
				"woke a turn, no search, or none that knows the company's connections: %+v", deps)
		}
		for _, name := range append(builtin.CodeToolNames(), builtin.CodeSearchTool) {
			if _, ok := e.Company().Tools.Lookup(name); !ok {
				t.Errorf("a seat of a company hosting code holds no %s", name)
			}
		}
		// AND WHOM A CHANGE'S TEXT MENTIONS, resolved against the chart: the
		// seat the company holds, and not a handle it does not.
		if deps := CodeToolDeps(e); deps.Mentions == nil ||
			!slices.Equal(deps.Mentions.Mentions("@ceo, and @nobody"), []string{"ceo"}) {
			t.Error("a change write's mentions resolve to no seat of the company")
		}
	})
	t.Run("hosting none", func(t *testing.T) {
		t.Parallel()
		e := newSandboxNode(t, parseCompany(t, nativeCleanupCompany))
		if deps := CodeToolDeps(e); deps.Code != nil || deps.Searcher != nil {
			t.Error("a node of a company hosting no code offers the code tools")
		}
		for _, name := range append(builtin.CodeToolNames(), builtin.CodeSearchTool) {
			if _, ok := e.Company().Tools.Lookup(name); ok {
				t.Errorf("a seat of a company hosting no code holds %s", name)
			}
		}
	})
	if deps := CodeToolDeps(nil); deps.Code != nil {
		t.Error("no engine offered the code tools")
	}
	if deps := CodeToolDeps(&Engine{}); deps.Code != nil {
		t.Error("an engine running no runtime offered the code tools")
	}
}

// A PERSON'S CLONE URL IS THE ONE THE CLI CONFIGURES GIT WITH:
// `api.external_url` plus the repository's path, and nothing where the
// deployment names no address.
func TestAClonesURLIsTheDeploymentsGitAddress(t *testing.T) {
	t.Parallel()
	e := &Engine{externalBase: "https://crewlet.example.com"}
	if got, want := e.cloneURL("site"), "https://crewlet.example.com/git/site.git"; got != want {
		t.Errorf("clone URL = %q, want %q", got, want)
	}
	if got := (&Engine{}).cloneURL("site"); got != "" {
		t.Errorf("a deployment with no external url handed out the clone URL %q", got)
	}
}

// codeTiersCompany is a company of three agent seats, one at each code tier:
// reader's left unset, which is read_only, reviewer's review and builder's
// full_access.
const codeTiersCompany = `
name: Acme
providers:
  sandbox: {fake: true}
  llm:
    zulu:
      model: claude-sonnet-5
roles:
  - name: Reader
    handle: reader
    llm: zulu
  - name: Reviewer
    handle: reviewer
    llm: zulu
    code: {access: review}
  - name: Builder
    handle: builder
    llm: zulu
    code: {access: full_access}
`

// unwrittenCode is Gitlet's writes as no case asks them: registering the code
// writes needs a writer, and a hold's recorder with it.
type unwrittenCode struct{ builtin.CodeWriter }

// unsearchedCode is Gitlet's search as no case asks it: the engine always wires
// it beside the reads, and the prompt's code section names it with them.
type unsearchedCode struct{ builtin.CodeSearcher }

// A SEAT'S MODEL IS SHOWN THE CODE WRITES ONLY WHERE ITS TIER REACHES THEM,
// and every read. The runner leaves off every write a tier below write caps,
// except a change's conversation (read_only comments; review also requests
// reviews, reviews and resolves its own findings), and the commit guidance with
// them; a human-only write (authz.HumanOnlyOf) reaches no seat. Read off what
// the executor sends its model: the epoch decides and the runner leaves out,
// and either alone could drop it.
//
// Mutation: withheldFrom leaving writes to the authority table → read_only and
// review are shown every write and the guidance, red; withholding at every
// tier → full_access is shown none, red; withholding all below write → review
// is shown no review, red.
func TestASeatsModelIsShownTheCodeWritesOnlyWhereItsTierReachesThem(t *testing.T) {
	t.Parallel()
	c, err := NewCompany(parseCompany(t, codeTiersCompany))
	if err != nil {
		t.Fatalf("NewCompany: %v", err)
	}
	e := &Engine{}
	e.epoch.current.Store(c)
	reg := tools.NewRegistry()
	if _, err := builtin.Register(reg, builtin.Deps{
		Authorize:  builtin.Decide(orgchart.Of(c.Org), fleettime.New(nil, nil)),
		Requesters: turnRequesters{engine: e},
		Code: builtin.CodeDeps{Clock: fleettime.New(nil, nil), Code: unreadCode{}, Searcher: unsearchedCode{},
			Writer: unwrittenCode{}, Holder: unwrittenCode{},
			Requesters: turnRequesters{engine: e}, Chart: orgchart.Of(c.Org)},
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	for _, name := range builtin.CodeWrites() {
		if _, ok := reg.Lookup(name); !ok {
			t.Fatalf("the premise: the registry holds no %s", name)
		}
	}
	const guidance = "A small change is committed there too."
	// WHAT EACH TIER BELOW WRITE IS SHOWN of a change's conversation.
	reads := []string{builtin.CodeCommentOnChangeTool}
	reviews := []string{builtin.CodeRequestReviewTool, builtin.CodeReviewChangeTool,
		builtin.CodeCommentOnChangeTool, builtin.CodeResolveFindingTool}
	for _, seat := range []struct {
		handle   string
		writes   bool
		converse []string
	}{{"reader", false, reads}, {"reviewer", false, reviews}, {"builder", true, nil}} {
		shown, prompt := shownExecutor(t, c, seat.handle, reg)
		for _, name := range builtin.CodeToolNames() {
			if !slices.Contains(shown, name) {
				t.Errorf("%s was not shown the read %s: %v", seat.handle, name, shown)
			}
		}
		for _, name := range builtin.CodeWrites() {
			want := seat.writes || slices.Contains(seat.converse, name)
			if human, _ := authz.HumanOnlyOf(authz.Action(name)); human {
				want = false
			}
			if slices.Contains(shown, name) != want {
				t.Errorf("%s (writes %v) was shown %s: %v", seat.handle, seat.writes, name,
					slices.Contains(shown, name))
			}
		}
		if strings.Contains(prompt, guidance) != seat.writes {
			t.Errorf("%s (writes %v) was told how to change the company's code: %v", seat.handle, seat.writes,
				strings.Contains(prompt, guidance))
		}
	}
}
