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
}

// matcher is the shapes of a route told in words, compiled at first use, and
// vendorNames what one vendor is recognised by.
type matcher struct {
	sentences *regexp.Regexp
	route     *regexp.Regexp
}

type vendorNames struct {
	names []*regexp.Regexp
	hosts []string
}

var mentions = sync.OnceValue(func() matcher {
	return matcher{
		// A sentence ends at . ! or ? before a space or the end, or at a line
		// break, so a host's own dots never split one.
		sentences: regexp.MustCompile(`[.!?](?:\s+|$)|\n+`),
		route: regexp.MustCompile(`›|→|[A-Za-z)]\s*>\s*[A-Z]|(?i:\b(?:click|tab|go to|navigate|head to)\b)` +
			`|(?i:\bopen\b.*\bthen\b)|(?i:\bunder\b) [A-Z][^,]*, [A-Z]`),
	}
})

// builtInNames are what [BuiltIn]'s vendors are recognised by, in its order.
var builtInNames = sync.OnceValue(func() []vendorNames {
	var out []vendorNames
	for _, v := range BuiltIn() {
		out = append(out, v.recognised())
	}
	return out
})

func (v Vendor) recognised() vendorNames {
	out := vendorNames{hosts: v.Hosts}
	for _, n := range v.called() {
		out.names = append(out.names, regexp.MustCompile(`(?:^|\W)`+regexp.QuoteMeta(n)+`(?:\W|$)`))
	}
	return out
}

// called are the names v goes by in prose.
func (v Vendor) called() []string {
	out := slices.Concat(v.Names, consoleNames[v.Kind])
	// A CONNECTION'S OWN NAME IS LEFT OUT of its label: nobody writes
	// "Cloudflare (second)" for its console.
	if len(v.Names) == 0 && len(v.Roots) > 0 && len(v.Home().Label) > 0 && !slices.Contains(out, v.Home().Label[0]) {
		out = append(out, v.Home().Label[0])
	}
	return out
}

// Same reports whether v and o are one app: two connections to a module have its
// name both, and a link to either answers for a route told in words. Two built-in
// ones never are, though Jira and Confluence begin at one account page.
func (v Vendor) Same(o Vendor) bool {
	return v.Kind == o.Kind || v.named(o) || o.named(v)
}

// named reports whether o goes by the name v's module gives its app.
func (v Vendor) named(o Vendor) bool {
	return slices.ContainsFunc(v.Names, func(n string) bool { return slices.Contains(o.called(), n) })
}

// Mentions are the integrations of s whose vendor answer sends a person to in
// words, in s's order, each app once: a sentence naming the vendor (its
// console's name or a host) that also carries one of its hosts or a route
// told in words (a `›` path, "click", "tab", "go to", "open ... then").
// A fixed matcher with no model, so the engine and the evals agree on a miss.
func (s Set) Mentions(answer string) []string {
	m := mentions()
	var out []Vendor
	sentences := m.sentences.Split(answer, -1)
	for i, v := range s {
		if slices.ContainsFunc(out, v.Same) {
			continue
		}
		var by vendorNames
		if built := BuiltIn(); i < len(built) && built[i].Kind == v.Kind {
			by = builtInNames()[i]
		} else {
			by = v.recognised()
		}
		if slices.ContainsFunc(sentences, func(sentence string) bool {
			lower := strings.ToLower(sentence)
			if slices.ContainsFunc(by.hosts, func(h string) bool { return strings.Contains(lower, h) }) {
				return true
			}
			return m.route.MatchString(sentence) &&
				slices.ContainsFunc(by.names, func(n *regexp.Regexp) bool { return n.MatchString(sentence) })
		}) {
			out = append(out, v)
		}
	}
	return Set(out).Kinds()
}
