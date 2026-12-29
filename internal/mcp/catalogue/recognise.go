package catalogue

import (
	"net/url"
	"strings"
)

// Launch is what recognition reads of a configured server: its transport and
// its address or its command. Never a credential.
type Launch struct {
	Transport Transport
	URL       string
	Command   string
	Args      []string
}

// Recognise is the curated entry a configured server is, by its address or
// its command, or false where it is none this build knows. The first entry
// whose recognition matches, in table order, answers.
func Recognise(l Launch) (Entry, bool) {
	for _, e := range curated() {
		if e.recognise != nil && e.recognise(l) {
			return e.clone(), true
		}
	}
	return Entry{}, false
}

// launches recognises a local server whose command or one of its arguments
// names one of the packages (`uvx postgres-mcp==0.3.0`, a container image).
func launches(packages ...string) func(Launch) bool {
	return func(l Launch) bool {
		if l.Transport != TransportStdio {
			return false
		}
		for _, word := range append([]string{l.Command}, l.Args...) {
			for _, pkg := range packages {
				if strings.Contains(word, pkg) {
					return true
				}
			}
		}
		return false
	}
}

// hostIs recognises a remote server at exactly host.
func hostIs(host string) func(Launch) bool {
	return func(l Launch) bool { return l.Transport == TransportHTTP && HostOf(l.URL) == host }
}

// HostOf is the lowercased host of an address, "" for one that does not
// parse: a url that does not parse names no host this build recognises.
func HostOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}
