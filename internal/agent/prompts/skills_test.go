package prompts

import "testing"

// engineerServers are the MCP servers the engineer's surface holds a tool of,
// which is what a server-keyed skill fires on.
var engineerServers = []string{"atlassian", "github"}

// allSkills is the reference registry: one tool-keyed skill, one
// server-keyed, and one that fires on either of two servers. Inserted in an
// order that is NOT the key order, so the catalogue's own sort is what has to
// produce the rendered order.
func allSkills() *fakeCatalogue {
	return &fakeCatalogue{skills: []fakeSkill{
		{
			key: "skill:platform_mentions", mcpServer: "atlassian",
			summary: "Per-platform mention markup for the tracker and chat.",
			body:    "MENTIONS-BODY",
			phases:  []Phase{PhaseExecute, PhaseReview},
		},
		{
			key: "mcp:github", mcpServer: "github",
			summary: "GitHub MCP tools incl. Copilot delegation.",
			body:    "GITHUB-BODY",
			phases:  []Phase{PhaseExecute, PhaseReview},
		},
		{
			key: "tool:refresh_memory", tool: "refresh_memory",
			summary: "Search personal memory again after recon changed the picture.",
			body:    "MEMORY-BODY",
			phases:  []Phase{PhaseExecute, PhaseReview},
		},
	}}
}

// reviewer is the review prompt of a seat whose registry holds servers,
// cataloguing cat: the one phase whose prompt lists the company's skills, as
// the executor's are its harness's own.
func reviewer(seat Seat, cat SkillCatalogue, servers []string) string {
	return BuildReview(seat, ReviewInput{Skills: cat, MCPServers: servers}).Text
}

// THE EXECUTOR'S PROMPT LISTS NO TOOL SKILL, nor the loader: its skills are its
// harness's own, which lists each to its model and loads it with its own skill
// tool (internal/agent/runner, handedskills.go). A catalogue here would offer
// every skill twice and name a loader the harness is never listed.
func TestTheExecutorsPromptListsNoToolSkill(t *testing.T) {
	t.Parallel()
	p := BuildExecutor(engineer(), ExecutorInput{AvailableTools: []string{
		"refresh_memory", "load_tool_skill", "reflect_and_persist",
	}}).Text
	excludes(t, p, "## Tool skills", "load_tool_skill", "(required — load before use)")
}

// THE REVIEWER'S CATALOGUE IS ONE LINE PER SKILL, key and summary, under a
// header that asks it to weigh the work against them. Bodies are never
// inlined, and nothing names the loader: the reviewer's only tool is its
// submission, so an instruction to load is one it can only fail, and a
// required skill's marker would point at a tool it lacks.
//
// Mutation: inline a body, or mark a required skill, and this goes red.
func TestTheReviewersCatalogueNamesEachSkillAndLoadsNone(t *testing.T) {
	t.Parallel()
	p := reviewer(engineer(), allSkills(), engineerServers)
	contains(t, p, "## Tool skills", "weigh the work you are reviewing against these conventions",
		"- `mcp:github` — GitHub MCP tools incl. Copilot delegation.")
	excludes(t, p, "MENTIONS-BODY", "GITHUB-BODY", "MEMORY-BODY", "load_tool_skill",
		"(required — load before use)", "engine rejects calls")
}

// A SERVER SKILL FIRES ON THE SERVERS THE SURFACE HOLDS, the set the skill
// guard arms against, never on the seat's mcp_env keys: a block names
// credentials, not a reached server, so a turned-off server keeps its blocks
// and a shared one reaches every agent with none. A TOOL SKILL FIRES ON NONE:
// the reviewer holds no tool for one to name.
func TestAServerSkillFiresOnTheServersTheSurfaceHolds(t *testing.T) {
	t.Parallel()
	cat := allSkills()
	// The engineer declares mcp_env blocks for atlassian and github; its
	// surface holds neither, as when both are turned off.
	excludes(t, reviewer(engineer(), cat, nil), "mcp:github", "skill:platform_mentions")
	// The lead declares no block at all; its surface holds github, as a
	// shared server's tools are held.
	held := reviewer(lead(), cat, []string{"github"})
	contains(t, held, "mcp:github")
	excludes(t, held, "skill:platform_mentions", "tool:refresh_memory")
	contains(t, reviewer(lead(), cat, []string{"atlassian"}), "skill:platform_mentions")
}

// Deterministic key-sorted order is what keeps the prompt prefix byte-stable
// across turns. Sorted HERE rather than trusted from the registry: a
// catalogue answering in map order would move the prefix and nothing
// downstream would report it as anything but a larger bill.
func TestCatalogueOrdersEntriesByKey(t *testing.T) {
	t.Parallel()
	p := reviewer(engineer(), allSkills(), engineerServers)
	order(t, p, "- `mcp:github`", "- `skill:platform_mentions`")
}

// Operators routinely author summaries as YAML "|" literal blocks; an
// embedded newline would break the one-skill-per-line catalogue format.
func TestCatalogueCollapsesAMultilineSummary(t *testing.T) {
	t.Parallel()
	cat := &fakeCatalogue{skills: []fakeSkill{{
		key: "skill:multiline", mcpServer: "github", phases: []Phase{PhaseReview},
		summary: "First sentence here.\nSecond sentence here.\n",
	}}}
	p := reviewer(engineer(), cat, []string{"github"})
	contains(t, p, "- `skill:multiline` — First sentence here. Second sentence here.")
	excludes(t, p, "\nSecond sentence here.")
}

// ${var} references render with the registry's variables, so an
// operator-defined fact (a tenant URL) appears substituted in the catalogue
// rather than as the reference.
func TestCatalogueSubstitutesSkillVariables(t *testing.T) {
	t.Parallel()
	cat := &fakeCatalogue{
		skills: []fakeSkill{{key: "mcp:x", mcpServer: "x", phases: []Phase{PhaseReview},
			summary: "base is ${wiki_base_url}"}},
		vars: map[string]string{"wiki_base_url": "https://acme.example.com/wiki"},
	}
	p := reviewer(engineer(), cat, []string{"x"})
	contains(t, p, "base is https://acme.example.com/wiki")
	excludes(t, p, "${wiki_base_url}")
}

// The engine ships no skill prose of its own. A nil registry, or one that
// matches nothing, leaves the prompt with zero skill scaffolding — not an
// empty heading.
func TestNoRegistryMeansNoSkillScaffolding(t *testing.T) {
	t.Parallel()
	s := engineer()
	for name, p := range map[string]string{
		"executor": BuildExecutor(s, ExecutorInput{AvailableTools: []string{
			"reflect_and_persist", "query_knowledge", "refresh_memory",
		}}).Text,
		"review/nil":   reviewer(s, nil, engineerServers),
		"review/empty": reviewer(s, &fakeCatalogue{}, engineerServers),
	} {
		t.Run(name, func(t *testing.T) {
			excludes(t, p, "## Tool skills",
				"## Persisting durable facts",
				"## Mentioning teammates", "## GitHub tools")
		})
	}
}
