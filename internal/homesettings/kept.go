package homesettings

import (
	"bytes"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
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
// can't be done for sure, where what a launch wrote doesn't read ([Run.added]).
//
// A SERVER'S VALUES ARE NO CASE OF THIS: the file names a program or an address for each, and what those are handed is in the run's own
// directory.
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
	blankFormed(out, run.Form)
	l, err := run.Form.values(t.Launched.Bytes)
	if err != nil {
		return nil, false
	}
	all, err := run.launches(Texts{Home: t.Home, From: t.Home, Launched: t.Home, Launches: run.added(t.Launches)})
	if err != nil {
		return nil, false
	}
	blankOwn(out, t.Now.Bytes, texts(l), had, nobodys(had))
	for _, one := range all {
		theirs := maps.Clone(had)
		for _, text := range texts(one.f) {
			theirs[text] = true
		}
		blankOwn(out, t.Now.Bytes, texts(one.l), theirs, nobodys(theirs))
	}
	return out, true
}

// WithoutFormed is text, a file of that form, without what has the form of a run's in it ([Kept]).
func (f Form) WithoutFormed(text Text) Text {
	text.Bytes = bytes.Clone(text.Bytes)
	blankFormed(text.Bytes, f)
	return text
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
var formedText = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`/mcp/crewlet_rt[0-9]+\.[^\s"'\\]*|(?s:crewlet-seat-instructions.*?/crewlet-seat-instructions)`)
})

// opened is where instructions begin.
var opened = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`(?:<|\\u003[cC])crewlet-seat-instructions`)
})

// spelt is each comment and each text of a file as it stands there, by its form: one whose end is missing goes to the end of its line, or of
// the file where that spelling takes several. READ FROM THE FILE'S START, since a quote says nothing by itself: a text has another's in it.
var spelt = sync.OnceValue(func() map[Form]*regexp.Regexp {
	json := regexp.MustCompile(`//[^\n]*|/\*(?s:.*?(?:\*/|\z))|"(?:[^"\\\n]|\\.)*"?`)
	return map[Form]*regexp.Regexp{
		TOML:  regexp.MustCompile(`#[^\n]*|"""(?s:(?:[^\\]|\\.)*?(?:"{3,5}|\\?\z))|'''(?s:.*?(?:'{3,5}|\z))|"(?:[^"\\\n]|\\.)*"?|'[^'\n]*'?`),
		JSON:  json,
		JSONC: json,
	}
})

// blankFormed overwrites each such piece of out, a file of that form. INSTRUCTIONS WHOSE CLOSING LINE IS GONE, as from a file cut short, go to
// the end of the text they stand in, and to the file's where they stand in none.
func blankFormed(out []byte, form Form) {
	was := bytes.Clone(out)
	stars := func(from, to int) {
		for i := from; i < to; i++ {
			if out[i] != '\n' {
				out[i] = '*'
			}
		}
	}
	for _, at := range formedText().FindAllIndex(out, -1) {
		stars(at[0], at[1])
	}
	for _, at := range opened().FindAllIndex(out, -1) {
		end := len(out)
		for _, in := range spelt()[form].FindAllIndex(was, -1) {
			if in[0] <= at[0] && at[0] < in[1] {
				end = in[0] + len(bytes.TrimRight(was[in[0]:in[1]], `"'`))
			}
		}
		stars(at[0], end)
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
// its route, which a server of the person's on the same host has too.
func blankOwn(out, now []byte, wrote map[string]string, had, known map[string]bool) {
	for _, text := range wrote {
		if had[text] || text == "" {
			continue
		}
		if route := bridged().FindStringIndex(text); route != nil {
			text = text[route[0]:]
		}
		blank(out, now, text, known)
	}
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
