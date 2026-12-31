package module

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/words"
)

// Problem is one thing wrong with a definition, and where it stands.
type Problem struct {
	// File is the product's it is in ([ProductFile]), and empty for the module's own.
	File string

	// Path names the value: webhook.events[0].when. Empty for the file.
	Path string

	// Line is where it stands in the file, from 1. Zero for the file.
	Line int

	Message string
}

// String is the problem as a person reads it.
func (p Problem) String() string {
	var b strings.Builder
	if p.File != "" {
		b.WriteString(p.File + ": ")
	}
	if p.Line > 0 {
		fmt.Fprintf(&b, "line %d: ", p.Line)
	}
	if p.Path != "" {
		b.WriteString(p.Path + " ")
	}
	return b.String() + p.Message
}

// Invalid is a definition that was refused, with everything wrong with it in
// the file's order: an author fixes a file in one go, not one mistake a run.
type Invalid struct{ Problems []Problem }

// Error is every problem, a line each.
func (e *Invalid) Error() string {
	lines := make([]string, len(e.Problems))
	for i, p := range e.Problems {
		lines[i] = p.String()
	}
	return strings.Join(lines, "\n")
}

// reader walks one file. It collects problems rather than stopping at one,
// and the uses of a value until every value is known ([reader.settle]).
type reader struct {
	problems []Problem

	// file is the product's it reads, whose module's own reader is base. products are
	// the names of its products that a module's own file has, askedToo is that one of them
	// has the program asked something, and peopleToo that one's events name the people whom
	// the module knows.
	file      string
	base      *reader
	products  []named
	askedToo  bool
	peopleToo bool

	// values is every value a place can name, by whose it is ([reader.declareAll]).
	values map[half]map[string]*held

	// named is where each setting and kept value stands, by half and name.
	named map[string]at

	uses     []use
	outgoing []outgoing
	served   []served
	fills    []fill
	answers  []answered
	probes   []probing
	pages    []paging

	// root is the whole file, and account the atlas's name for the connection's.
	root    at
	account at

	// given is what an agent may do there, nil where the file does not say.
	given *Access

	// levelPlaces are what an agent's words may name of its level.
	levelPlaces []string

	// accountKeys is what the file says of an agent's account, by key, and the whole of it.
	accountKeys map[string]at

	// hosts, auths and tools stand beside the definition's own, in its order.
	hosts []at
	auths []at
	tools []at

	// hostsSaid is that the file has a list of hosts, and hostRefused that an entry of it
	// was refused, so that a request's host may be the one.
	hostsSaid, hostRefused bool

	// accounts are the places that name an account, addressed those that
	// name the agent a delivery's address is of, and proof the webhook's.
	accounts  []at
	addressed []at
	proof     at

	// following are the events that say for how long whoever acted follows.
	following []at

	// headers are those of a message that the file reads, and fetched the places that read
	// what the program looked up for one.
	headers []string
	fetched []at

	// people is where the file says how the vendor knows a person, and spend which
	// account the company limits.
	people at
	spend  at

	// jobs are the engine's that the app does, and the three below are each one's. messages
	// are where the events say where in the chat they stand, and threads what the chat does
	// in a thread. told are the events that say something to the code host, and timeless
	// those of them that don't say when.
	jobs     []at
	chat     at
	codeHost at
	tracker  at
	messages []at
	threads  []at
	told     []at
	timeless []at
	written  []at

	// access and level are the agent's levels, and where its check reads one.
	access, level at

	// levelWords are where the levels say what the vendor calls them, leaves what an
	// agent turned off leaves behind, and revoke how what it signs in with is ended.
	levelWords []at
	leaves     at
	revoke     at

	// password is what an agent's git signs in with.
	password at

	// labels are the parts of a host's name that a program chooses ([Host]).
	labels map[string]bool

	// words are what a program chooses for each request that goes out as an auth
	// ([Auth.Where]).
	words []requestPlace

	// services are the labels that name the service a request is signed for.
	services []service

	// signings are where a person signs in, and levelScopes where a level needs more of it.
	signings    []signing
	levelScopes []at

	// program is where the file has one, looksAs where it says whose accounts that sees
	// with, asked each place that asks it something, and brought each value it brings.
	program, looksAs at
	asked            []asked
	brought          []brought

	// successors are where a request says what it uses up.
	successors []successor
}

// at is one value of the file: its node, and the path a problem names it by.
type at struct {
	r    *reader
	node *yaml.Node
	path string
}

func (a at) fail(format string, args ...any) {
	a.r.problems = append(a.r.problems, Problem{File: a.r.file, Path: a.path, Line: a.node.Line, Message: fmt.Sprintf(format, args...)})
}

// pair is one entry of a mapping. name stands for the key itself.
type pair struct {
	key   string
	name  at
	value at
}

// pairs is a mapping's entries in the file's order, which is the order a form
// asks and a list shows. A key written twice is refused: YAML's own readers
// differ on which one counts.
func (a at) pairs() []pair {
	if a.node.Kind != yaml.MappingNode {
		a.fail("must be a mapping of keys to values")
		return nil
	}
	out := make([]pair, 0, len(a.node.Content)/2)
	first := map[string]int{}
	for i := 0; i+1 < len(a.node.Content); i += 2 {
		k, v := a.node.Content[i], a.node.Content[i+1]
		if k.Kind != yaml.ScalarNode {
			a.fail("has a key that is not one word")
			continue
		}
		path := k.Value
		if a.path != "" {
			path = a.path + "." + k.Value
		}
		name := at{r: a.r, node: k, path: path}
		if line, twice := first[k.Value]; twice {
			name.fail("is here twice, first on line %d", line)
			continue
		}
		first[k.Value] = k.Line
		out = append(out, pair{key: k.Value, name: name, value: at{r: a.r, node: v, path: path}})
	}
	return out
}

// keys are the keys the format knows at one place, and what reads each.
type keys map[string]func(at)

// object reads a mapping whose keys are the format's. An unknown key is
// refused, never passed over: a misspelt `tell_author` that did nothing would
// be found by an agent that never woke. It answers the keys that are there.
func (a at) object(known keys, required ...string) (seen map[string]bool) {
	seen = map[string]bool{}
	for _, p := range a.pairs() {
		read, ok := known[p.key]
		if !ok {
			names := make([]string, 0, len(known))
			for name := range known {
				names = append(names, name)
			}
			slices.Sort(names)
			p.name.fail("is not a key of the format here: %s", words.Or(names))
			continue
		}
		seen[p.key] = true
		read(p.value)
	}
	if a.node.Kind == yaml.MappingNode {
		a.needs(seen, required...)
	}
	return seen
}

// needs holds a mapping with the keys has to having each of these.
func (a at) needs(has map[string]bool, each ...string) {
	for _, key := range each {
		if !has[key] {
			a.fail("needs %q", key)
		}
	}
}

// named reads a mapping whose keys the author chose.
func (a at) named(limit int, each func(name string, v at)) {
	pairs := a.pairs()
	if len(pairs) > limit {
		a.fail("has %d entries, and %d is the most", len(pairs), limit)
		return
	}
	for _, p := range pairs {
		if !IsName(p.key) {
			p.name.fail("must be named in small letters, digits and single underscores, at most %d characters", MaxName)
			continue
		}
		each(p.key, p.value)
	}
}

// list reads a list's items.
func (a at) list(limit int, each func(at)) {
	switch {
	case a.node.Kind != yaml.SequenceNode:
		a.fail("must be a list")
	case len(a.node.Content) == 0:
		a.fail("is an empty list")
	case len(a.node.Content) > limit:
		a.fail("has %d items, and %d is the most", len(a.node.Content), limit)
	default:
		for i, n := range a.node.Content {
			each(at{r: a.r, node: n, path: fmt.Sprintf("%s[%d]", a.path, i)})
		}
	}
}

// oneOrMore reads a list, or the one value written in its place.
func (a at) oneOrMore(limit int, each func(at)) {
	if a.node.Kind == yaml.SequenceNode {
		a.list(limit, each)
		return
	}
	each(a)
}

// scalar is the value's text as the file has it, and false where it is not
// one value, which it has then said.
func (a at) scalar() (string, bool) {
	n := a.node
	switch {
	case a.unquoted():
		a.fail("begins with a brace, which YAML reads as a mapping: write it in quotes, \"{%s}\"", n.Content[0].Value)
		return "", false
	case n.Kind != yaml.ScalarNode:
		a.fail("must be one value, not a list or a mapping")
		return "", false
	case n.Tag == "!!null":
		a.fail("is empty")
		return "", false
	}
	return n.Value, true
}

// phrase is one line of words, at most limit characters.
func (a at) phrase(limit int) string {
	s := a.paragraph(limit)
	if strings.ContainsRune(s, '\n') {
		a.fail("must be one line")
		return ""
	}
	return s
}

// paragraph is words that may run over lines, at most limit characters.
func (a at) paragraph(limit int) string {
	s, ok := a.scalar()
	if !ok {
		return ""
	}
	s = strings.TrimSuffix(s, "\n")
	hidden := func(r rune) bool { return r != '\n' && Unseen(r) }
	switch n := utf8.RuneCountInString(s); {
	case s == "" || strings.TrimSpace(s) != s:
		a.fail("must not be empty, or begin or end with a space")
	case strings.ContainsFunc(s, hidden):
		a.fail("holds a character nobody can see")
	case n > limit:
		a.fail("is %d characters, and %d is the most", n, limit)
	default:
		return s
	}
	return ""
}

// Unseen reports a character that ends a line, moves what is beside it, or takes no
// room: words that hold one do not read as they are.
func Unseen(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }

// template reads text whose places s allows. Which of them exist is held once
// the whole file is read ([reader.settle]).
func (a at) template(limit int, s spot) Template {
	text, ok := a.scalar()
	if !ok {
		return Template{}
	}
	switch n := utf8.RuneCountInString(text); {
	case text == "":
		a.fail("is empty")
		return Template{}
	case n > limit:
		a.fail("is %d characters, and %d is the most", n, limit)
		return Template{}
	case strings.ContainsFunc(text, func(r rune) bool { return r != '\n' && r != '\t' && unicode.IsControl(r) }):
		a.fail("holds a character nobody can see")
		return Template{}
	}
	t, err := parseTemplate(text)
	if err != nil {
		a.fail("%s", err)
		return Template{}
	}
	_, only := t.Only()
	for _, place := range t.Places() {
		a.r.uses = append(a.r.uses, use{at: a, place: place, only: only, spot: s})
	}
	return t
}

func (a at) flag() bool {
	s, ok := a.scalar()
	if !ok {
		return false
	}
	if a.node.Tag != "!!bool" {
		a.fail("must be true or false")
		return false
	}
	return strings.EqualFold(s, "true")
}

// span is a length of time between least and most.
func (a at) span(least, most time.Duration) time.Duration {
	s, ok := a.scalar()
	if !ok {
		return 0
	}
	d, err := time.ParseDuration(s)
	switch {
	case err != nil:
		a.fail("must be a length of time such as 90s, 5m or 24h")
	case d < least || d > most:
		a.fail("must be between %s and %s", least, most)
	default:
		return d
	}
	return 0
}

// oneOf is a word of a closed set.
func oneOf[E ~string](a at, set []E) E {
	s, ok := a.scalar()
	if !ok {
		return ""
	}
	if !slices.Contains(set, E(s)) {
		a.fail("is %q: choose %s", s, words.Or(set))
		return ""
	}
	return E(s)
}

// MaxName bounds a name an author chooses. A module's own is a key of the
// company document, a part of an address and of each of its tools' names,
// and the vendors hold a tool's name to 64. A connection's is too.
const MaxName = 40

// IsName reports a name an author may choose, or a company for a connection:
// small letters, digits and single underscores, beginning with a letter. One
// spelling, so a key of the company document, an address and a tool's name
// never differ by a dash.
func IsName(s string) bool {
	if s == "" || len(s) > MaxName || s[0] < 'a' || s[0] > 'z' || strings.HasSuffix(s, "_") || strings.Contains(s, "__") {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_'
	})
}

// isMapping reports a value written as keys, which some keys take beside a
// plain word. A place that lost its quotes stays with [at.scalar], which says
// so: no key of the format has a dot.
func (a at) isMapping() bool {
	return a.node.Kind == yaml.MappingNode && (!a.unquoted() || !strings.Contains(a.node.Content[0].Value, "."))
}

// unquoted reports what a place without its quotes is to YAML, `{body.id}`: a
// mapping of one key to nothing.
func (a at) unquoted() bool {
	n := a.node
	return n.Kind == yaml.MappingNode && n.Style&yaml.FlowStyle != 0 && len(n.Content) == 2 && n.Content[1].Tag == "!!null"
}

// lostQuotes is a place that stands without its quotes where a mapping may, as
// `text: {args.words}` does in a JSON body: a mapping of `args.words` to nothing, which would
// go out as an object. A key that is meant so is written with its null.
func (a at) lostQuotes() (string, bool) {
	if !a.unquoted() || a.node.Content[1].Value != "" {
		return "", false
	}
	place := a.node.Content[0].Value
	return place, strings.Contains(place, ".")
}

// onLine is a, said to stand on another line of the file. Zero leaves it where it is.
func (a at) onLine(line int) at {
	if line > 0 {
		a.node = &yaml.Node{Line: line}
	}
	return a
}
