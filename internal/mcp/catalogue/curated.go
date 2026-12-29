package catalogue

import "sync"

// Curated is every server the catalogue offers, in the order the add flow
// lists them: the vendors' own remote servers first, then the local ones. A
// copy: the table itself is read-only.
//
// AN APP THAT AN INTEGRATION CONNECTS IS NOT HERE, since its tools come with
// the integration, for each agent under its own account. Expo is: its server
// signs in as a person, so its module brings none of it.
func Curated() []Entry {
	table := curated()
	out := make([]Entry, len(table))
	for i := range table {
		out[i] = table[i].clone()
	}
	return out
}

// Each entry's facts are what its vendor's own page said on ReadAt, and a
// local server's what its Release did.
var (
	tavilyReads       = []string{"tavily_search", "tavily_extract", "tavily_crawl", "tavily_map", "tavily_research"}
	readsTheOpenWorld = Hints{ReadOnly: yes(), OpenWorld: yes()}
)

func yes() *bool { v := true; return &v }

// curated is the table, built once.
var curated = sync.OnceValue(func() []Entry {
	tavily := map[string]Hints{}
	for _, tool := range tavilyReads {
		tavily[tool] = readsTheOpenWorld
	}
	return []Entry{
		{
			ID: "linear", Name: "linear", Title: "Linear", Vendor: "linear",
			Description: "Issues, projects, cycles and documents.",
			Transport:   TransportHTTP, URL: "https://mcp.linear.app/mcp",
			Headers: []Input{{Name: "Authorization", Required: true, Secret: true,
				Format: "Bearer <API key>", Description: "A Linear API key."}},
			Auth:        []AuthMethod{AuthOAuth, AuthHeaders},
			OAuthClient: ClientCIMD,
			Docs:        "https://linear.app/docs/mcp",
			ReadAt:      "2026-11-01",
			recognise:   hostIs("mcp.linear.app"),
		},
		{
			ID: "notion", Name: "notion", Title: "Notion", Vendor: "notion",
			Description: "Pages, databases and comments.",
			Transport:   TransportHTTP, URL: "https://mcp.notion.com/mcp",
			Headers:     []Input{},
			Auth:        []AuthMethod{AuthOAuth},
			OAuthClient: ClientCIMD,
			Docs:        "https://developers.notion.com/docs/mcp",
			ReadAt:      "2026-11-01",
			recognise:   hostIs("mcp.notion.com"),
		},
		{
			ID: "sentry", Name: "sentry", Title: "Sentry", Vendor: "sentry",
			Description: "Issues, events, traces and releases.",
			Transport:   TransportHTTP, URL: "https://mcp.sentry.dev/mcp",
			Headers:     []Input{},
			Auth:        []AuthMethod{AuthOAuth},
			OAuthClient: ClientCIMD,
			Docs:        "https://mcp.sentry.dev/",
			ReadAt:      "2026-11-01",
			recognise:   hostIs("mcp.sentry.dev"),
		},
		{
			ID: "stripe", Name: "stripe", Title: "Stripe", Vendor: "stripe",
			Description: "Customers, payments, subscriptions and the Stripe documentation.",
			Transport:   TransportHTTP, URL: "https://mcp.stripe.com",
			Headers: []Input{{Name: "Authorization", Required: true, Secret: true,
				Format: "Bearer <agent API key>",
				Description: "An agent API key, the kind the Stripe Dashboard badges Agent. From December " +
					"2026 Stripe refuses any other secret or restricted key here."}},
			Auth:        []AuthMethod{AuthOAuth, AuthHeaders},
			OAuthClient: ClientDCR,
			Docs:        "https://docs.stripe.com/mcp",
			ReadAt:      "2026-11-01",
			recognise:   hostIs("mcp.stripe.com"),
		},
		{
			// OAUTH ONLY, AND NO SEAT BINDING: the server is its own
			// authorization server (scope mcp:access), and whether it takes an
			// Expo access token as a bearer is undocumented.
			ID: "expo", Name: "expo", Title: "Expo", Vendor: "expo",
			Description: "EAS builds, submissions, workflows and updates, app store and crash reports, and the " +
				"Expo documentation, through Expo's own server.",
			Transport: TransportHTTP, URL: "https://mcp.expo.dev/mcp",
			Headers:     []Input{},
			Auth:        []AuthMethod{AuthOAuth},
			OAuthClient: ClientCIMD,
			Prerequisite: "Sign in with an Expo account that is a member of the company's account. " +
				"search_documentation needs an Expo paid plan, and the simulator tools start billed sessions.",
			Docs:      "https://docs.expo.dev/eas/ai/mcp/",
			ReadAt:    "2026-11-02",
			recognise: hostIs("mcp.expo.dev"),
		},
		{
			ID: "tavily", Name: "tavily", Title: "Tavily",
			Description: "Web search, page extraction, crawling and research.",
			Transport:   TransportStdio, Command: "npm", Args: []string{"exec", "--yes", "--", "tavily-mcp@0.2.22"},
			Env: []Input{{Name: "TAVILY_API_KEY", Required: true, Secret: true,
				Description: "The company's Tavily API key."}},
			// It declares no hint on any of its five tools, each of which
			// only reads the web.
			ToolAnnotations: tavily,
			Auth:            []AuthMethod{AuthNone},
			Docs:            "https://github.com/tavily-ai/tavily-mcp",
			ReadAt:          "2026-10-13",
			// Read at this release: its bin's name and TAVILY_API_KEY, the one
			// variable it is passed, and its five tools, which the annotations
			// above name: that they are the five it lists and that none of
			// them advertises an annotation.
			Release:   "0.2.22",
			Package:   "tavily-mcp",
			recognise: launches("tavily-mcp"),
		},
		{
			ID: "postgres", Name: "postgres", Title: "PostgreSQL", Vendor: "postgresql",
			Description: "Schemas, read-only queries, query plans and index advice for one database, " +
				"through Postgres MCP Pro.",
			Transport: TransportStdio, Command: "uvx",
			Args: []string{"postgres-mcp==0.3.0", "--access-mode=restricted"},
			Env: []Input{{Name: "DATABASE_URI", Required: true, Secret: true,
				Format:      "postgresql://user:password@host:5432/database",
				Description: "The database's connection string, for an account that may only read."}},
			Auth:   []AuthMethod{AuthNone},
			Docs:   "https://github.com/crystaldba/postgres-mcp",
			ReadAt: "2026-11-01",
			// Read at this release, from its package description: its bin's
			// name, DATABASE_URI and the restricted access mode.
			Release:   "0.3.0",
			Package:   "postgres-mcp",
			recognise: launches("postgres-mcp"),
		},
	}
})
