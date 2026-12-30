package homesettings

import (
	"bytes"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// blanked is the shortest piece of the run's own that [Kept] takes for it, and that a
// text of a server's counts as the run's from ([leads]): below it lie a transport's
// name, a flag, a word, which anybody writes.
const blanked = 12

// Kept is now, a file that no longer reads, without what is the run's in it, for
// somebody to look at: every text of a launch's ([Texts.Launches], and Launched) that home doesn't
// have is blanked, any twelve bytes in a row of it, so that a token a save cut short goes too; one
// the home had as an earlier launch wrote is nobody's but the person's. What has the form of a run's goes
// recorded or not. What the home has word for word stays ([nobodys]). False where that
// can't be done for sure: what a launch wrote doesn't read ([Run.added]), or a secret of the run's servers is
// written with an escape, or is shorter than that and in a list ([blankShort]).
func Kept(t Texts, run Run) ([]byte, bool) {
	h, err := run.Form.values(t.Home.Bytes)
	if err != nil {
		return nil, false
	}
	had := map[string]bool{}
	for _, text := range texts(h) {
		had[text] = true
	}
	out := bytes.Clone(t.Now.Bytes)
	blankFormed(out)
	l, err := run.Form.values(t.Launched.Bytes)
	if err != nil {
		return nil, false
	}
	all, err := run.launches(Texts{Home: t.Home, From: t.Home, Launched: t.Home, Launches: run.added(t.Launches)})
	if err != nil || !blankOwn(out, t.Now.Bytes, texts(l), had, nobodys(had), run) {
		return nil, false
	}
	for _, one := range all {
		theirs := maps.Clone(had)
		for _, text := range texts(one.f) {
			theirs[text] = true
		}
		if !blankOwn(out, t.Now.Bytes, texts(one.l), theirs, nobodys(theirs), run) {
			return nil, false
		}
	}
	return out, true
}

// added is launches with each that was made over a text that doesn't read as WHAT IT ADDED THERE ALONE, the lines that text lacks: they are
// all that is the run's, and read by themselves. One that did more than add lines stays as it is, for nobody to tell what is whose.
func (r Run) added(launches []Launch) []Launch {
	out := slices.Clone(launches)
	for i, one := range out {
		if _, err := r.once(one.From.Bytes); err == nil {
			continue
		}
		var own []string
		before := strings.Split(string(one.From.Bytes), "\n")
		for _, line := range strings.Split(string(one.Launched.Bytes), "\n") {
			if len(before) > 0 && line == before[0] {
				before = before[1:]
				continue
			}
			own = append(own, line)
		}
		if len(before) == 0 {
			out[i].From, out[i].Launched.Bytes = Text{}, []byte(strings.Join(own, "\n"))
		}
	}
	return out
}

// formedText is what has the form of a run's in a file however it reads: a bridge's address from its route
// on, and instructions between their two lines, a line's end written as it is or escaped.
var formedText = regexp.MustCompile(`/mcp/crewlet_rt[0-9]+\.[^\s"'\\]*|(?s:crewlet-seat-instructions.*?/crewlet-seat-instructions)`)

// blankFormed overwrites each such piece of out.
func blankFormed(out []byte) {
	for _, at := range formedText.FindAllIndex(out, -1) {
		for i := at[0]; i < at[1]; i++ {
			if out[i] != '\n' {
				out[i] = '*'
			}
		}
	}
}

// nobodys is every piece, [blanked] long, that a launch's text holds and that is not the run's own for it:
// what had, the texts the home had, holds as well, as where a launch wrote behind the person's words, and
// what the two lines around instructions are made of, one of them a setting's name.
func nobodys(had map[string]bool) map[string]bool {
	pieces := map[string]bool{}
	add := func(text string) {
		for i := 0; i+blanked <= len(text); i++ {
			pieces[text[i:i+blanked]] = true
		}
	}
	add(opening)
	add(closing)
	for text := range had {
		add(text)
	}
	return pieces
}

// blankOwn overwrites in out each of wrote, a launch's texts by their paths, that stands in now and
// is not among had, but for the pieces that are known, and of a bridge's address what comes before
// its route, which a server of the person's on the same host has too. False where one is a secret too oddly written to be found.
func blankOwn(out, now []byte, wrote map[string]string, had, known map[string]bool, run Run) bool {
	for key, text := range wrote {
		if had[text] || text == "" {
			continue
		}
		// WHAT LIES DEEPER IN A SERVER is a header of it or its environment, but for its
		// arguments and the tools it leaves out.
		path := strings.Split(key, "\x00")
		if secret := run.Servers != "" && path[0] == run.Servers && len(path) > 3 && path[2] != "args" && path[2] != "omit_tools_from"; secret && escaped(text, now) {
			return false
		} else if secret && len(text) < blanked {
			if !blankShort(out, now, path[len(path)-1], text, had) {
				return false
			}
			continue
		}
		if route := bridged.FindStringIndex(text); route != nil {
			text = text[route[0]:]
		}
		blank(out, now, text, known)
	}
	return true
}

// blank overwrites in out every piece of text that stands in now and is not among known.
func blank(out, now []byte, text string, known map[string]bool) {
	for i := 0; i+blanked <= len(text); i++ {
		if known[text[i:i+blanked]] {
			continue
		}
		piece := []byte(text[i : i+blanked])
		for from := 0; ; {
			at := bytes.Index(now[from:], piece)
			if at < 0 {
				break
			}
			for k := range blanked {
				out[from+at+k] = '*'
			}
			from += at + 1
		}
	}
}

// alone is the shortest text [blankShort] takes for the run's where a quote stands at one end of it only.
const alone = 4

// plainKey is a key both forms write as it reads.
var plainKey = regexp.MustCompile(`^[A-Za-z0-9_-]*[A-Za-z_-][A-Za-z0-9_-]*$`)

// blankShort overwrites in out text, a secret shorter than [blanked] that a launch wrote as key's value, wherever a quote stands at an
// end of it in now, and whatever now has as key's value: ONE TYPO SPOILS THE VALUE OR THE KEY, not both, though one deletion from
// within the key into the value leaves the value's end, less than [blanked] as of a long one. A quote or a line's end typed into the value
// doesn't end it. A quoted value had holds stays, and so does a table or a list by the key's name. BEHIND THE KEY WITH NO QUOTES, or with
// the closing one gone, everything up to the next quote or the line's end goes, a comment too, whoever wrote it: where the value ends can't
// be told. False for one in a list, which has no key of its own.
func blankShort(out, now []byte, key, text string, had map[string]bool) bool {
	if !plainKey.MatchString(key) {
		return false
	}
	const quotes = `"'`
	stars := func(from, to int) {
		for i := from; i < to; i++ {
			if out[i] != '\n' && out[i] != '\r' {
				out[i] = '*'
			}
		}
	}
	quoted := func(i int) bool { return i >= 0 && i < len(now) && strings.IndexByte(quotes, now[i]) >= 0 }
	for from := 0; ; {
		at := bytes.Index(now[from:], []byte(text))
		if at < 0 {
			break
		}
		at += from
		end := at + len(text)
		from = at + 1
		if before, after := quoted(at-1), quoted(end); !before && !after || before != after && len(text) < alone {
			continue
		}
		start, stop := bytes.LastIndexAny(now[:at], quotes)+1, bytes.IndexAny(now[end:], quotes)
		if stop < 0 || !had[string(now[start:end+stop])] {
			stars(at, end)
		}
	}
	for _, m := range regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])`+key+`["']?[ \t]*[=:][ \t]*["']*`).FindAllIndex(now, -1) {
		at, end := m[1], len(now)
		if at < end && (now[at] == '{' || now[at] == '[') && !quoted(at-1) && !bytes.HasPrefix(now[at:], []byte(text)) && !bytes.HasPrefix(now[at+1:], []byte(text)) {
			continue
		}
		if stop := bytes.IndexAny(now[at:], quotes+"\n"); stop >= 0 {
			end = at + stop
		}
		if quoted(end) && had[string(now[at:end])] {
			continue
		}
		stars(at, end)
		rest, begun := strings.CutPrefix(text, strings.TrimSuffix(string(now[at:end]), "\r"))
		if !begun || rest == "" || end == len(now) {
			continue
		}
		next := end + 1
		for next < len(now) && (now[next] == ' ' || now[next] == '\t') {
			next++
		}
		for _, rest := range []string{rest, rest[1:]} { // typed in between, or in place of a letter
			if rest = strings.TrimLeft(rest, " \t"); rest != "" && bytes.HasPrefix(now[next:], []byte(rest)) {
				stars(next, next+len(rest))
				break
			}
		}
	}
	return true
}

// escapes is how a file writes one of the signs it need not escape otherwise than it reads.
var escapes = regexp.MustCompile(`\\[/uUx]`)

// escaped reports whether now, a settings file, may hold text otherwise than it reads: written with an escape it can't do without, or,
// where now has such a one at all, with one for a sign that some write that way.
func escaped(text string, now []byte) bool {
	signs := `"'\`
	if escapes.Match(now) {
		signs += "<>&/"
	}
	return strings.ContainsFunc(text, func(c rune) bool {
		return c < ' ' || c > '~' || strings.ContainsRune(signs, c)
	})
}

// starred is what stands for a value [Run.Starred] takes out.
const starred = "************"

// Unplaced is what tells whose the values of a text's servers are where NO LAUNCH IT WAS MADE FROM IS ON RECORD: Home, the
// person's own, Left, each text of the file in which a run that is over had left something, and Launches, those recorded.
type Unplaced struct {
	Home     Text
	Left     []Text
	Launches []Launch
}

// Starred is text, to be kept of was, without the values of servers nobody can place, a launch writing its servers' tokens there, and
// whether there were any: each a server had in one of u.Left, and, where was has the form of a run's that no launch of u wrote,
// each that u.Home lacks. So goes a comment that holds one. A server's name and every other setting stay, and how it is started where that
// is shorter than [blanked]. A text that doesn't read has no servers to find: of it the names alone stay ([namesAlone]). A text of u.Left
// that doesn't read tells nothing apart, so nothing counts as the home's then.
func (r Run) Starred(was, text Text, u Unplaced) (Text, bool, error) {
	left, known, foreign := map[string]bool{}, map[string]bool{}, false
	for _, one := range u.Left {
		n, err := r.Form.values(one.Bytes)
		if err != nil {
			foreign, u.Home = true, Text{}
			continue
		}
		r.placed(nil, n, 0, func(v string) string { left[v] = true; return v })
	}
	for _, piece := range formedText.FindAll(was.Bytes, -1) { // its address alone: a harness that saves the file writes instructions its own way
		foreign = foreign || bytes.HasPrefix(piece, []byte("/mcp/")) && !slices.ContainsFunc(u.Launches, func(l Launch) bool { return bytes.Contains(l.Launched.Bytes, piece) })
	}
	if r.Servers == "" || !foreign && len(left) == 0 {
		return text, false, nil
	}
	if !r.Reads(text) {
		return Text{Bytes: namesAlone(text.Bytes), Exists: text.Exists}, true, nil
	}
	n, err := r.Form.values(text.Bytes)
	if err != nil {
		return text, false, err
	}
	if h, homeErr := r.Form.values(u.Home.Bytes); homeErr == nil {
		for _, v := range texts(h) {
			known[v] = true
		}
	}
	some, out := false, text
	want, _ := r.placed(nil, n, 0, func(v string) string {
		if left[v] || foreign && !known[v] {
			some = true
			return starred
		}
		return v
	}).(map[string]any)
	if some {
		edit := editJSON
		if r.Form == TOML {
			edit = editTOML
		}
		written, writeErr := r.Form.written(text.Bytes, want, edit)
		if writeErr != nil {
			return text, true, writeErr
		}
		out = written.Text
	}
	stars := "# " + starred
	if r.Form != TOML {
		stars = "/* " + starred + " */"
	}
	theirs := r.Form.comments(u.Home.Bytes)
	var cuts []cut
	for _, c := range r.Form.comments(out.Bytes) {
		if holds(c.text, left) || foreign && !slices.ContainsFunc(theirs, func(t comment) bool { return t.text == c.text }) {
			cuts = append(cuts, cut{c.at, c.at + len(c.text), stars})
		}
	}
	if len(cuts) > 0 {
		some, out.Bytes = true, spliced(string(out.Bytes), cuts)
	}
	return out, some, nil
}

// placed is v, what stands at path, with every text of its servers as by has it, but for those shorter than least; 0 where no server is above.
// WHAT TELLS HOW ONE IS STARTED, or which tools it leaves out, holds words anybody writes too: it goes from [blanked] bytes on, as in [Kept].
func (r Run) placed(path []string, v any, least int, by func(string) string) any {
	switch t := plain(v).(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for key, inner := range t {
			at, from := append(slices.Clone(path), key), least
			switch {
			case r.server(path) && slices.Contains([]string{"command", "args", "omit_tools_from", "type", "transport"}, key):
				from = blanked
			case r.server(at):
				from = 1
			}
			out[key] = r.placed(at, inner, from, by)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, inner := range t {
			out[i] = r.placed(path, inner, least, by)
		}
		return out
	case string:
		if least > 0 && len(t) >= least {
			return by(t)
		}
	}
	return v
}

var (
	// plainLine is a line with no value: a table's name or brackets.
	plainLine = regexp.MustCompile(`^(\[+[\w-]+(\.([\w-]+|"[\w. -]+"|'[\w. -]+'))*\]+|[\s{}\[\],]*)$`)
	// namedLine is the name a line begins with, up to its value: a text or a table, or a number or a switch and no more.
	namedLine = regexp.MustCompile(`^(\s*["']?[\w.-]+["']?\s*[=:])\s*(["'\[{]|(?:true|false|[-+]?[0-9][0-9.]*)\s*,?\s*$)`)
	// escape is a character a settings file writes with an escape.
	escape = regexp.MustCompile(`\\.`)
	// closed is a text that ends on the line it begins on.
	closed = regexp.MustCompile(`"[^"]*"|'[^']*'`)
)

// holds reports whether comment has one of left in it, as it reads or as a file writes it: whole, or a line of it, or, shorter than [blanked],
// between quotes.
func holds(comment string, left map[string]bool) bool {
	if len(left) > 0 && strings.Contains(strings.ToLower(comment), `\u`) {
		return true // a character by its number: nothing here reads those
	}
	read := escape.ReplaceAllStringFunc(comment, func(e string) string {
		switch e[1] {
		case 'b', 'f', 'n', 'r', 't':
			return ""
		}
		return e[1:]
	})
	for v := range left {
		bare := strings.Map(func(c rune) rune {
			if c < ' ' {
				return -1
			}
			return c
		}, v)
		for line := range strings.Lines(v) {
			if line = strings.TrimSpace(line); len(line) >= blanked && strings.Contains(comment, line) {
				return true
			}
		}
		for _, in := range []string{comment, read} {
			if len(bare) >= blanked && strings.Contains(in, bare) || strings.Contains(in, `"`+bare+`"`) || strings.Contains(in, "'"+bare+"'") {
				return true
			}
		}
	}
	return false
}

// namesAlone is text, which doesn't read, without its values: of each line the name it begins with, or a [plainLine]. A LINE OF A VALUE
// OPEN OVER SEVERAL may look like a name and its value, so nothing of one stays: none between two threefold quotes, and none after a quote
// that its line didn't close but a name whose value is a text or a table, which ends that.
func namesAlone(text []byte) []byte {
	var out strings.Builder
	inside, open := false, false
	for line := range strings.Lines(string(text)) {
		bare := strings.TrimSpace(line)
		at := namedLine.FindStringSubmatch(line)
		begins := plainLine.MatchString(bare) && strings.HasPrefix(bare, "[") || at != nil && strings.ContainsAny(at[2][:1], `"'[{`)
		if begins && !inside {
			open = false
		}
		switch {
		case !inside && !open && plainLine.MatchString(bare):
			out.WriteString(line)
		default:
			if at != nil && !inside && !open {
				out.WriteString(at[1] + " ")
			}
			out.WriteString(starred + line[len(strings.TrimRight(line, "\r\n")):])
		}
		quotes := escape.ReplaceAllString(line, "")
		if (strings.Count(quotes, `"""`)+strings.Count(quotes, "'''"))%2 == 1 {
			inside = !inside
		}
		quotes = closed.ReplaceAllString(quotes, "")
		if i := strings.IndexAny(quotes, `"'#`); i >= 0 && quotes[i] != '#' {
			open = true
		}
	}
	return []byte(out.String())
}
