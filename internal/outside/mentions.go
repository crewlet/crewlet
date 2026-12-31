package outside

import (
	"regexp"
	"slices"
	"strings"
	"sync"
)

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

func (v Vendor) recognised() vendorNames {
	out := vendorNames{hosts: v.Hosts}
	for _, n := range v.Names {
		out.names = append(out.names, regexp.MustCompile(`(?:^|\W)`+regexp.QuoteMeta(n)+`(?:\W|$)`))
	}
	return out
}

// Same reports whether v and o are one app: two connections to a module have its
// name both, and a link to either answers for a route told in words.
func (v Vendor) Same(o Vendor) bool {
	return v.Kind == o.Kind || slices.ContainsFunc(v.Names, func(n string) bool { return slices.Contains(o.Names, n) })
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
	for _, v := range s {
		if slices.ContainsFunc(out, v.Same) {
			continue
		}
		by := v.recognised()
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
