package outside

import (
	"regexp"
	"slices"
	"strings"
	"sync"
)

// consoleNames are the names a vendor's console goes by in prose, beside its
// home's own label: proper nouns, matched with their case.
var consoleNames = map[string][]string{
	"github":            {"GitHub"},
	"gitlab":            {"GitLab"},
	"datadog":           {"Datadog"},
	"cloudflare":        {"Cloudflare"},
	"expo":              {"Expo"},
	"digitalocean":      {"DigitalOcean"},
	"scaleway":          {"Scaleway"},
	"aws":               {"AWS", "CloudFormation"},
	"google_cloud":      {"Google Cloud", "Cloud Console", "Cloud console"},
	"meta_ads":          {"Meta Ads Manager", "Meta Business Suite", "Meta for Developers", "Business Manager"},
	"app_store_connect": {"App Store Connect"},
	"apple_ads":         {"Apple Ads", "Apple Search Ads"},
	"google_analytics":  {"Google Analytics"},
	"google_ads":        {"Google Ads"},
	"search_console":    {"Search Console"},
	"google_play":       {"Play Console", "Google Play"},
	"slack":             {"Slack"},
	"atlassian":         {"Atlassian Administration", "Atlassian admin"},
	"jira":              {"Jira"},
	"confluence":        {"Confluence"},
	"mattermost":        {"Mattermost", "System Console"},
}

// matcher is each vendor's names and hosts, and the shapes of a route told in
// words, compiled at first use.
type matcher struct {
	sentences *regexp.Regexp
	route     *regexp.Regexp
	vendors   []vendorNames
}

type vendorNames struct {
	kind  string
	names []*regexp.Regexp
	hosts []string
}

var mentions = sync.OnceValue(func() matcher {
	m := matcher{
		// A sentence ends at . ! or ? before a space or the end, or at a line
		// break, so a host's own dots never split one.
		sentences: regexp.MustCompile(`[.!?](?:\s+|$)|\n+`),
		route: regexp.MustCompile(`›|→|[A-Za-z)]\s*>\s*[A-Z]|(?i:\b(?:click|tab|go to|navigate|head to)\b)` +
			`|(?i:\bopen\b.*\bthen\b)|(?i:\bunder\b) [A-Z][^,]*, [A-Z]`),
	}
	for _, v := range Vendors() {
		names := slices.Clone(consoleNames[v.Kind])
		if len(v.Roots) > 0 && len(v.Home().Label) > 0 && !slices.Contains(names, v.Home().Label[0]) {
			names = append(names, v.Home().Label[0])
		}
		vn := vendorNames{kind: v.Kind, hosts: v.Hosts}
		for _, n := range names {
			vn.names = append(vn.names, regexp.MustCompile(`\b`+regexp.QuoteMeta(n)+`\b`))
		}
		m.vendors = append(m.vendors, vn)
	}
	return m
})

// Mentions are the integrations whose vendor answer sends a person to in
// words, in [Vendors]' order, each once: a sentence naming the vendor (its
// console's name or a host) that also carries one of its hosts or a route
// told in words (a `›` path, "click", "tab", "go to", "open ... then").
// A fixed matcher with no model, so the engine and the evals agree on a miss.
func Mentions(answer string) []string {
	m := mentions()
	var out []string
	for _, s := range m.sentences.Split(answer, -1) {
		lower := strings.ToLower(s)
		routed := m.route.MatchString(s)
		for _, v := range m.vendors {
			if slices.Contains(out, v.kind) {
				continue
			}
			hosted := slices.ContainsFunc(v.hosts, func(h string) bool { return strings.Contains(lower, h) })
			named := hosted || slices.ContainsFunc(v.names, func(n *regexp.Regexp) bool { return n.MatchString(s) })
			if named && (hosted || routed) {
				out = append(out, v.kind)
			}
		}
	}
	order := Kinds()
	slices.SortFunc(out, func(a, b string) int { return slices.Index(order, a) - slices.Index(order, b) })
	return out
}
