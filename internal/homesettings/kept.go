package homesettings

import (
	"bytes"
	"strings"
)

// blanked is the shortest piece of the run's own that [Kept] takes for it, and that a
// text of a server's counts as the run's from ([leads]): below it lie a transport's
// name, a flag, a word, which anybody writes.
const blanked = 12

// Kept is now, a file that no longer reads, without what is the run's in it, for
// somebody to look at: every text of launched that home doesn't have is blanked, any
// twelve bytes in a row of it, so that a token a save cut short goes too. False where that
// can't be done for sure: launched doesn't read, or a secret of the run's servers is
// shorter than that or is written with an escape.
func Kept(home, now Text, launched Text, run Run) ([]byte, bool) {
	h, err := run.Form.values(home.Bytes)
	if err != nil {
		return nil, false
	}
	had := map[string]bool{}
	for _, text := range texts(h) {
		had[text] = true
	}
	out := bytes.Clone(now.Bytes)
	l, err := run.Form.values(launched.Bytes)
	if err != nil {
		return nil, false
	}
	for key, text := range texts(l) {
		if had[text] || text == "" {
			continue
		}
		// WHAT LIES DEEPER IN A SERVER is a header of it or its environment, but for its
		// arguments and the tools it leaves out.
		path := strings.Split(key, "\x00")
		if secret := run.Servers != "" && path[0] == run.Servers && len(path) > 3 && path[2] != "args" && path[2] != "omit_tools_from"; secret && (len(text) < blanked || escaped(text)) {
			return nil, false
		}
		blank(out, now.Bytes, text)
	}
	return out, true
}

// blank overwrites in out every piece of text that stands in now.
func blank(out, now []byte, text string) {
	for i := 0; i+blanked <= len(text); i++ {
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

// escaped reports whether a settings file may write text otherwise than it reads.
func escaped(text string) bool {
	return strings.ContainsFunc(text, func(c rune) bool {
		return c < ' ' || c > '~' || strings.ContainsRune(`"'\<>&/`, c)
	})
}
