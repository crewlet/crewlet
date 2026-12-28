package harnessprofile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"gopkg.in/yaml.v3"
)

// decodeYAML is the mapping content holds, one document and no more, each key as text:
// a key that is no text beside them takes none of them out of sight.
func decodeYAML(content []byte) (map[string]any, error) {
	doc, _, err := parseYAML(content)
	return doc, err
}

// parseYAML is [decodeYAML] with the nodes it was read from, nil for a file that holds
// nothing. PARSED ONCE, and written out only within the bounds of such a file ([fits]).
func parseYAML(content []byte) (map[string]any, *yaml.Node, error) {
	if err := Fits(content); err != nil {
		return nil, nil, err
	}
	var root yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(content))
	switch err := dec.Decode(&root); {
	case errors.Is(err, io.EOF):
		return map[string]any{}, nil, nil
	case err != nil:
		return nil, nil, unworded(err)
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, nil, errors.Join(errors.New("it holds more than one document"), unworded(err))
	}
	if err := fits(&root); err != nil {
		return nil, nil, err
	}
	var value any
	if err := root.Decode(&value); err != nil {
		return nil, nil, unworded(err)
	}
	if value == nil {
		return map[string]any{}, &root, nil
	}
	if err := readAlike(content, &root); err != nil {
		return nil, nil, err
	}
	doc, ok := textKeyed(value).(map[string]any)
	if !ok {
		return nil, nil, errors.New("it holds no mapping")
	}
	return doc, &root, nil
}

// unworded is err, of the parser's, with no word of the file's: one it repeats may be a key,
// and the lines it names say where it stands.
func unworded(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(repeated().ReplaceAllString(err.Error(), "…"))
}

// repeated is what the parser repeats of a file: each in quotes of its own.
var repeated = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile("\"(?:[^\"\\\\]|\\\\.)*\"|'.*'|(?s:`.*`)")
})

// errNotRight says that a setting stands where no line can be put for it. WHICH ONE is its
// caller's to say, by its place.
var errNotRight = errors.New("it is set in a way that cannot be put right")

// readAlike refuses what a harness's parser reads and this one reads as something else: a
// byte order mark past the start, part of the name after it here and passed over there, and
// a tag that makes a mapping there of what is a list here.
func readAlike(content []byte, root *yaml.Node) error {
	mark := []byte("\ufeff")
	if bytes.Contains(bytes.TrimPrefix(content, mark), mark) {
		return errors.New("it holds a byte order mark past its start")
	}
	return tagsAlike(root)
}

func tagsAlike(node *yaml.Node) error {
	switch tag := node.ShortTag(); tag {
	case "!!omap", "!!pairs", "!!set":
		return fmt.Errorf("line %d holds the tag %s, which YAML's readers take for different things", node.Line, tag)
	}
	for _, child := range node.Content {
		if err := tagsAlike(child); err != nil {
			return err
		}
	}
	return nil
}

func textKeyed(value any) any {
	switch value := value.(type) {
	case map[string]any:
		for key, v := range value {
			value[key] = textKeyed(v)
		}
	case map[any]any:
		out := make(map[string]any, len(value))
		for key, v := range value {
			out[keyText(key)] = textKeyed(v)
		}
		return out
	case []any:
		for i, v := range value {
			value[i] = textKeyed(v)
		}
	case float64:
		if math.IsNaN(value) {
			return "NaN" // equal to itself, as the two sides of an edit are compared
		}
	}
	return value
}

// keyText is key as text, one that is none with its kind before it.
func keyText(key any) string {
	if name, isText := key.(string); isText {
		return name
	}
	return fmt.Sprintf("%T %v", key, key)
}

// textOf is value as text, trimmed, "" for none and for one that holds others.
func textOf(value any) string {
	switch value.(type) {
	case nil, map[string]any, []any:
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(value))
}

// goneSetting is a setting to comment out: its path, and why, or, with no why, to take out
// ([linesCommented]).
type goneSetting struct {
	path []any
	why  string
}

// withPlaces is settings of content, each why with THE PLACE ITS SETTING STOOD AT before it, since what a
// harness saves may come between a mark and that. Read before anything goes, what an entry is called by among it.
func withPlaces(content []byte, settings []goneSetting) ([]goneSetting, *filePlaces, error) {
	_, root, err := parseYAML(content)
	if err != nil {
		return nil, nil, err
	}
	places := &filePlaces{root: writtenOut(root), nodes: nodesOf{}, entries: map[*yaml.Node][]string{}}
	out := slices.Clone(settings)
	for i, one := range out {
		if len(one.path) > 1 {
			out[i].why = places.of(one.path) + ": " + one.why
		}
	}
	return out, places, nil
}

// filePlaces says a setting's place BY WHAT THE FILE CALLS IT, since a number is another's once an entry before it
// goes. FOR THE FILE ITSELF ALONE: a log has [AddressRule.placing].
type filePlaces struct {
	root    *yaml.Node // With no reference in it.
	nodes   nodesOf
	entries map[*yaml.Node][]string // What each entry of a list is called, each list's looked through once.
}

// of is path as the file writes it, a name that is no plain word in quotes.
func (p *filePlaces) of(path []any) string {
	var b strings.Builder
	in := p.root
	for _, step := range path {
		in = bodyOf(in)
		switch step := step.(type) {
		case string:
			name := step
			if at := p.nodes.keyIndex(in, step); at >= 0 {
				name = in.Content[at].Value
			}
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			if name == "" || strings.ContainsFunc(name, func(r rune) bool { return r != '-' && r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
				name = strconv.Quote(name)
			}
			b.WriteString(name)
		case int:
			called, known := p.entries[in]
			if !known {
				called = p.called(in)
				p.entries[in] = called
			}
			b.WriteString("[" + called[step] + "]")
		}
		in = p.nodes.under(in, step)
	}
	return b.String()
}

// called is what each entry of list is called: by its own name, else by its model and provider, whichever no
// other entry has, and by its number as a person counts, from 1, where neither tells it apart. NEVER BY A MODEL
// WITHOUT THE PROVIDER BESIDE IT: that model may be another provider's entry later, which the place would lead to.
func (p *filePlaces) called(list *yaml.Node) []string {
	type way struct{ as, says string }
	ways, having := make([][]way, len(list.Content)), map[string]int{}
	for i, entry := range list.Content {
		text := func(setting string) string {
			if value := p.nodes.under(entry, setting); value != nil && value.Kind == yaml.ScalarNode && value.ShortTag() != "!!null" {
				return strings.TrimSpace(value.Value)
			}
			return ""
		}
		if name := text("name"); name != "" {
			ways[i] = append(ways[i], way{strconv.Quote(endpointName(name)), strconv.Quote(name)})
		}
		if model := text("model"); model != "" {
			model = "model " + strconv.Quote(model)
			if provider := text("provider"); provider != "" {
				model += " of " + strconv.Quote(provider)
			}
			ways[i] = append(ways[i], way{model, model})
		}
		for _, one := range ways[i] {
			having[one.as]++
		}
	}
	called := make([]string, len(ways))
	for i := range ways {
		called[i] = fmt.Sprintf("entry %d", i+1)
		if at := slices.IndexFunc(ways[i], func(one way) bool { return having[one.as] == 1 }); at >= 0 {
			called[i] = ways[i][at].says
		}
	}
	return called
}

// settingsOut is content with each of settings taken out of it, held to mean
// what it did without them: every line of its own commented out, one within another's line once the
// file is written in lines, and the file written anew with an empty one for what still is none.
func settingsOut(content []byte, settings []goneSetting) ([]byte, error) {
	placed, _, err := withPlaces(content, settings)
	if err != nil {
		return nil, err
	}
	return placedOut(content, placed)
}

// placedOut is [settingsOut] of settings that say their place.
func placedOut(content []byte, settings []goneSetting) ([]byte, error) {
	if rest, err := linesCommented(content, settings); err == nil {
		return rest, nil
	}
	if lines, err := blockwise(content, settings); err == nil {
		content = lines
		if rest, err := linesCommented(content, settings); err == nil {
			return rest, nil
		}
	}
	_, root, err := parseYAML(content)
	if err != nil {
		return nil, err
	}
	// THOSE THAT ARE LINES AMONG THEM FIRST, all at once: one by one is a reading for each.
	lines := bytes.SplitAfter(content, []byte("\n"))
	nodes, line := nodesOf{}, map[bool][]goneSetting{}
	left := map[*yaml.Node]int{} // How many settings stay in each mapping.
	for _, one := range settings {
		in, shared := root, false // A line of a part others refer to is theirs too.
		for _, step := range one.path[:len(one.path)-1] {
			in = nodes.under(in, step)
			shared = shared || in != nil && in.Anchor != ""
		}
		at := nodes.keyIndex(in, one.path[len(one.path)-1].(string))
		alone := at >= 0 && !shared
		if alone {
			in = bodyOf(in)
			if _, met := left[in]; !met {
				left[in] = len(in.Content) / 2
				for i := 0; i < len(in.Content); i += 2 {
					if in.Content[i].ShortTag() == "!!merge" {
						left[in] = 0 // A setting that goes may bring out the shared one it hid.
					}
				}
			}
			key, value := in.Content[at], in.Content[at+1]
			alone = in.Style&yaml.FlowStyle == 0 && value.Kind == yaml.ScalarNode && value.Line == key.Line && left[in] > 1 &&
				key.Line <= len(lines) && len(bytes.TrimLeft(lines[key.Line-1], " ")) == len(lines[key.Line-1])-key.Column+1
		}
		if line[alone] = append(line[alone], one); alone {
			left[in]--
		}
	}
	if len(line[true]) > 0 && len(line[false]) > 0 {
		if rest, err := linesCommented(content, line[true]); err == nil {
			return settingsEmptied(rest, line[false])
		}
	}
	return settingsEmptied(content, settings)
}

// errNoLine is a setting that is no line of its own.
var errNoLine = errors.New("the setting is not a line of its own")

// linesCommented is content with each line that sets one of settings commented out, and each line
// of the mapping or list it holds below that one. ONE WITH NO WHY LEAVES NO LINE, but the comments
// among its own. ONE WITHIN BRACES IS NO LINE OF ITS OWN, however they are broken: a harness's own save
// drops every comment there.
func linesCommented(content []byte, settings []goneSetting) ([]byte, error) {
	doc, root, err := parseYAML(content)
	if err != nil {
		return nil, err
	}
	lines := bytes.SplitAfter(content, []byte("\n"))
	said := map[string]bool{} // by the launch before
	for _, line := range lines {
		if text := bytes.TrimSpace(line); bytes.HasPrefix(text, []byte(commentMark)) {
			said[string(text)] = true
		}
	}
	out := map[int]string{} // the note each line leaves
	within := map[int]int{} // where the mark goes in each line below one of those
	no := map[int]bool{}    // the lines that go
	nodes := nodesOf{}
	for _, one := range settings {
		dropValue(doc, one.path)
		key := nodes.keyAt(root, one.path)
		if key == nil || key.Line > len(lines) {
			return nil, errNoLine
		}
		first, last := key.Line-1, lastLineOf(lines, key, nodes.at(root, one.path))
		if one.why == "" {
			for i := first; i <= last; i++ {
				text := bytes.TrimSpace(lines[i])
				no[i] = len(text) > 0 && text[0] != '#'
			}
			continue
		}
		if in := bodyOf(nodes.at(root, one.path[:len(one.path)-1])); in.Style&yaml.FlowStyle != 0 {
			return nil, errNoLine
		}
		out[first] = markOf(one.why) + string(bytes.TrimSpace(lines[first]))
		for i := first + 1; i <= last; i++ {
			// AT THE SETTING'S OWN DEPTH, so taking the marks away gives back what stood there; and
			// before a comment that stands further left, which loses nothing then.
			within[i] = min(key.Column-1, len(lines[i])-len(bytes.TrimLeft(lines[i], " ")))
		}
	}
	var rest []byte
	for i, line := range lines {
		if no[i] {
			continue
		}
		if at, below := within[i]; below {
			rest = append(append(append(rest, line[:at]...), '#'), line[at:]...)
			continue
		}
		note, taken := out[i]
		if !taken {
			rest = append(rest, line...)
			continue
		}
		if _, more := within[i+1]; said[note] && !more {
			continue
		}
		text := bytes.TrimRight(line, "\r\n")
		rest = append(rest, text[:len(text)-len(bytes.TrimLeft(text, " "))]...)
		rest = append(append(rest, note...), line[len(text):]...)
	}
	now, err := decodeYAML(rest)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(now, doc) {
		return nil, errNoLine
	}
	return rest, nil
}

// lastLineOf is the last of lines that the setting key with value takes: its own, and for a
// mapping or a list in lines of its own each below that stands deeper, or as deep for a list's.
func lastLineOf(lines [][]byte, key, value *yaml.Node) int {
	last := key.Line - 1
	if value == nil || value.Line == key.Line || value.Kind != yaml.MappingNode && value.Kind != yaml.SequenceNode {
		return last
	}
	for i := last + 1; i < len(lines); i++ {
		text := bytes.TrimLeft(lines[i], " ")
		depth := len(lines[i]) - len(text)
		switch text = bytes.TrimSpace(text); {
		case len(text) == 0 || text[0] == '#':
			continue // Its own where a deeper line follows.
		case depth < key.Column-1 || depth == key.Column-1 && (value.Kind != yaml.SequenceNode || text[0] != '-'):
			return last
		}
		last = i
	}
	return last
}

// settingsEmptied is content written anew with each of settings empty and what it was in a comment
// above it: for one that is all its section holds, or is shared. WHAT IS SHARED IS WRITTEN OUT at each
// place that refers to it, since a setting of one may stay where another's goes.
func settingsEmptied(content []byte, settings []goneSetting) ([]byte, error) {
	doc, root, err := parseYAML(content) // Which refuses a file whose shared parts grow past its bounds.
	if err != nil {
		return nil, err
	}
	whole, nodes := writtenOut(root), nodesOf{}
	for _, one := range settings {
		path := one.path
		in, name := nodes.at(whole, path[:len(path)-1]), path[len(path)-1].(string)
		at := nodes.keyIndex(in, name)
		if at < 0 {
			return nil, errNotRight
		}
		in = bodyOf(in)
		nodes.opened(whole, path)
		note, noteErr := noteOf(one.why, name, in.Content[at+1])
		if noteErr != nil {
			return nil, noteErr
		}
		in.Content[at].HeadComment = commentsOf(in.Content[at].HeadComment, note) // A PERSON'S OWN WORDS STAY.
		in.Content[at+1] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, LineComment: in.Content[at+1].LineComment}
		dropValue(doc, path)
	}
	out, err := encoded(whole)
	if err != nil {
		return nil, err
	}
	now, err := decodeYAML(out)
	if err == nil {
		for _, one := range settings {
			dropValue(now, one.path)
		}
		if reflect.DeepEqual(now, doc) {
			return out, nil
		}
	}
	return nil, errors.Join(errors.New("it could not be taken out of the file and all else left as it is"), err)
}

// blockwise is content written anew with each mapping and list that settings are in one of lines, and none of
// them first in an entry of a list where another stays, so that each may be a line of its own ([linesCommented]).
func blockwise(content []byte, settings []goneSetting) ([]byte, error) {
	doc, root, err := parseYAML(content)
	if err != nil {
		return nil, err
	}
	nodes := nodesOf{}
	for _, one := range settings {
		nodes.opened(root, one.path)
	}
	nodes.stayingFirst(root, settings)
	out, err := encoded(root)
	if err != nil {
		return nil, err
	}
	if now, err := decodeYAML(out); err != nil || !reflect.DeepEqual(now, doc) {
		return nil, errNoLine
	}
	return out, nil
}

// encoded is the text of root, two spaces a step.
func encoded(root *yaml.Node) ([]byte, error) {
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	err := enc.Encode(root)
	return out.Bytes(), err
}

// opened makes each mapping and list of root on the way to the setting at path one of lines
// ([unflowed]): a harness's own save drops a comment that stands anywhere within one line's.
func (n nodesOf) opened(root *yaml.Node, path []any) {
	for i := range path {
		if in := n.at(root, path[:i]); in != nil {
			unflowed(bodyOf(in))
		}
	}
}

// stayingFirst puts the first setting that stays of each entry of a list before those of settings that are ahead of
// it: the first shares its line with the entry's dash. What was said above it is said above the entry.
func (n nodesOf) stayingFirst(root *yaml.Node, settings []goneSetting) {
	goes := map[*yaml.Node]bool{}
	for _, one := range settings {
		goes[n.keyAt(root, one.path)] = true
	}
	for _, one := range settings {
		if len(one.path) < 2 {
			continue
		}
		if _, listed := one.path[len(one.path)-2].(int); !listed {
			continue
		}
		in := n.at(root, one.path[:len(one.path)-1])
		if in == nil || len(in.Content) == 0 || !goes[in.Content[0]] {
			continue
		}
		for i := 2; i < len(in.Content); i += 2 {
			if stays := in.Content[i]; !goes[stays] {
				in.HeadComment, stays.HeadComment = commentsOf(in.HeadComment, stays.HeadComment), ""
				in.Content = slices.Concat(in.Content[i:i+2], in.Content[:i], in.Content[i+2:])
				delete(n, in)
				break
			}
		}
	}
}

// noteOf is the comment that says why the setting name went and what it was, as what sets it again once
// the mark is away: in its own notation, and one of several lines line by line.
func noteOf(why, name string, value *yaml.Node) (string, error) {
	was := *value
	if was.Kind == yaml.ScalarNode {
		was.HeadComment, was.LineComment, was.FootComment = "", "", ""
	}
	text, err := encoded(&yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}, &was}})
	if err != nil {
		return "", err
	}
	return markOfEmptied(why) + strings.ReplaceAll(strings.TrimSpace(string(text)), "\n", "\n#"), nil
}

// unflowed makes node, a mapping or a list in one line, one of lines, since such a line
// holds no comment within it. The one beside it goes above what is now its first.
func unflowed(node *yaml.Node) {
	if node.Style&yaml.FlowStyle == 0 {
		return
	}
	node.Style &^= yaml.FlowStyle
	if len(node.Content) > 0 {
		node.Content[0].HeadComment = commentsOf(node.LineComment, node.Content[0].HeadComment)
		node.LineComment = ""
	}
}

// writtenOut is a copy of node with no reference in it: each alias and each merge is what
// it refers to, with the comments beside the reference.
func writtenOut(node *yaml.Node) *yaml.Node {
	ref := node
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	out := *node
	out.Anchor, out.Content = "", nil
	out.HeadComment, out.LineComment, out.FootComment = ref.HeadComment, ref.LineComment, ref.FootComment
	if node.Kind != yaml.MappingNode {
		for _, child := range node.Content {
			out.Content = append(out.Content, writtenOut(child))
		}
		return &out
	}
	var merged []*yaml.Node
	var beside []string
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], writtenOut(node.Content[i+1])
		if key.ShortTag() == "!!merge" {
			beside = append(beside, key.HeadComment, key.LineComment, value.HeadComment, value.LineComment, key.FootComment)
		}
		switch {
		case key.ShortTag() != "!!merge":
			out.Content = append(out.Content, writtenOut(key), value)
		case value.Kind == yaml.SequenceNode:
			merged = append(merged, value.Content...)
		default:
			merged = append(merged, value)
		}
	}
	held := map[string]bool{}
	for i := 0; len(merged) > 0 && i+1 < len(out.Content); i += 2 {
		held[keyName(out.Content[i])] = true
	}
	for _, from := range merged {
		for i := 0; i+1 < len(from.Content); i += 2 {
			if key := from.Content[i]; !held[keyName(key)] {
				held[keyName(key)] = true
				key.HeadComment = commentsOf(append(beside, key.HeadComment)...)
				out.Content, beside = append(out.Content, key, from.Content[i+1]), nil
			}
		}
	}
	out.FootComment = commentsOf(append(beside, out.FootComment)...)
	return &out
}

// commentsOf is comments as one, each on lines of its own.
func commentsOf(comments ...string) string {
	return strings.Join(slices.DeleteFunc(comments, func(comment string) bool { return comment == "" }), "\n")
}

// nodesOf finds settings among nodes by their names, each mapping's looked through once: IT
// HOLDS ONLY WHILE NO SETTING OF THEM CHANGES ITS PLACE.
type nodesOf map[*yaml.Node]map[string]int

// at is what path leads to in root, nil for nothing.
func (n nodesOf) at(root *yaml.Node, path []any) *yaml.Node {
	for _, step := range path {
		root = n.under(root, step)
	}
	return root
}

// keyAt is the key node that sets path in root, nil where a reference is on the way or
// none sets it.
func (n nodesOf) keyAt(root *yaml.Node, path []any) *yaml.Node {
	in := n.at(root, path[:len(path)-1])
	if at := n.keyIndex(in, path[len(path)-1].(string)); at >= 0 {
		return bodyOf(in).Content[at]
	}
	return nil
}

// under is what step leads to in node, nil for nothing.
func (n nodesOf) under(node *yaml.Node, step any) *yaml.Node {
	in := bodyOf(node)
	switch step := step.(type) {
	case string:
		if at := n.keyIndex(in, step); at >= 0 {
			return in.Content[at+1]
		}
	case int:
		if in != nil && in.Kind == yaml.SequenceNode && step < len(in.Content) {
			return in.Content[step]
		}
	}
	return nil
}

// bodyOf is node, or what a document node holds.
func bodyOf(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.DocumentNode {
		node = node.Content[0]
	}
	return node
}

// keyIndex is where the key name is in node's content, -1 for none and for no mapping.
func (n nodesOf) keyIndex(node *yaml.Node, name string) int {
	if node = bodyOf(node); node == nil || node.Kind != yaml.MappingNode {
		return -1
	}
	names, known := n[node]
	if !known {
		names = make(map[string]int, len(node.Content)/2)
		for i := len(node.Content)/2 - 1; i >= 0; i-- { // The first of one name.
			names[keyName(node.Content[2*i])] = 2 * i
		}
		n[node] = names
	}
	if at, held := names[name]; held {
		return at
	}
	return -1
}

// keyName is a key as [textKeyed] names it.
func keyName(node *yaml.Node) string {
	if node.Kind == yaml.ScalarNode && node.ShortTag() == "!!str" {
		return node.Value
	}
	var key any
	if err := node.Decode(&key); err != nil {
		return node.Value
	}
	return keyText(key)
}

// dropValue takes path out of doc, its parents staying, as a commented line leaves them.
func dropValue(doc map[string]any, path []any) {
	var in any = doc
	for _, step := range path[:len(path)-1] {
		switch step := step.(type) {
		case string:
			held, _ := in.(map[string]any)
			in = held[step]
		case int:
			items, _ := in.([]any)
			if step >= len(items) {
				return
			}
			in = items[step]
		}
	}
	if held, ok := in.(map[string]any); ok {
		delete(held, path[len(path)-1].(string))
	}
}
