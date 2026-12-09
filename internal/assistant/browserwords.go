package assistant

import (
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/proposal/approval"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/redact"
)

// WHAT EACH BROWSER CALL DID, IN THE PERSON'S WORDS: the drawer lists a run's
// calls one row each ("Clicked “Generate”", "Typed into “Name”", "Read the
// page", "Downloaded AuthKey_X.p8", "Failed: …"), worded here from the call's
// own arguments, the names the newest page's outline gives its controls, and
// the tab's report. The names are the page's: they are drawn for the person,
// whose page it is, and never handed to the model through a step's words.

// browserNamesMax is how many controls of one page a run remembers by ref: a
// page's outline is bounded (wire.BrowserOutlineMaxBytes), and a control past
// this many is named by its role alone.
const browserNamesMax = 400

// browserNameMaxRunes is the longest control name a row says, so one long
// label never takes over the row.
const browserNameMaxRunes = 60

// outlineRef matches one outline line of a control: its role, its quoted
// name where it has one, and its ref (the desktop app's outline format).
// Built at first use, not at init: Gitlet's push hook is this binary, and
// pays every package's init (cmd/crewlet's hookinit_test.go).
var outlineRef = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^\s*-\s+(\S+)(?:\s+"((?:[^"\\]|\\.)*)")?.*\[ref=(\d+)\]`)
})

// outlineNames are the controls of outline by ref: each one's name, or its
// role where it has none.
func outlineNames(outline string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(outline, "\n") {
		m := outlineRef().FindStringSubmatch(line)
		if m == nil || len(out) >= browserNamesMax {
			continue
		}
		name := strings.ReplaceAll(m[2], `\"`, `"`)
		if name == "" {
			name = m[1]
		}
		out[m[3]] = clipName(name)
	}
	return out
}

// clipName is a page's name for a control as a row says it: one line, no
// credential, at most browserNameMaxRunes.
func clipName(name string) string {
	name = oneLine(redact.Secrets(name))
	if utf8.RuneCountInString(name) > browserNameMaxRunes {
		name = string([]rune(name)[:browserNameMaxRunes-1]) + "…"
	}
	return name
}

// browserWords are what a browser call is doing while it runs and what it did
// once its page answered, from its arguments and the newest page's names; ""
// where the tool's own label says it.
func browserWords(tool string, a catalog.Args, names map[string]string) (doing, did string) {
	quote := func(s string) string { return "“" + s + "”" }
	target := func() string {
		if ref, ok := a.Int("ref"); ok {
			if n := names[strconv.Itoa(ref)]; n != "" {
				return quote(n)
			}
		}
		return "a control"
	}
	switch tool {
	case catalog.BrowserReadTool:
		return "Reading the page", "Read the page"
	case catalog.BrowserEndTool:
		return "Ending the step", "Ended the step"
	case catalog.BrowserHandoffTool:
		return "", "You finished in your browser"
	case catalog.BrowserTabsTool:
		return "Listing the tabs", "Listed the tabs"
	case catalog.BrowserActTool:
	default:
		return "", ""
	}
	switch a.String("action") {
	case "click":
		t := target()
		return "Clicking " + t, "Clicked " + t
	case "type":
		t := target()
		return "Typing into " + t, "Typed into " + t
	case "select":
		t := target()
		option := quote(clipName(a.String("option")))
		return "Choosing " + option + " in " + t, "Chose " + option + " in " + t
	case "press":
		key := clipName(a.String("key"))
		return "Pressing " + key, "Pressed " + key
	case "scroll":
		return "Scrolling " + a.String("direction"), "Scrolled " + a.String("direction")
	case "back":
		return "Going back", "Went back"
	case "forward":
		return "Going forward", "Went forward"
	}
	return "", ""
}

// browserSaid is what a browser call's row says once its report resumed the
// turn: the files it downloaded, what it did, or why it failed; "" where the
// call's state alone says it ([browserSummary]).
func browserSaid(did string, r approval.Resumption) string {
	report := r.Browser
	switch {
	case r.Failure != nil && r.Failure.Refusal.Code == approval.CodeUnanswered:
		return "Failed: no browser answered"
	case report != nil && report.Code != "":
		return "Failed: " + browserCodeWords(report.Code)
	case r.State != wire.ProposalApplied:
		return ""
	}
	if report != nil {
		files := make([]string, 0, report.Files())
		for _, list := range [][]string{report.Attached, report.Ready, report.Downloads} {
			for _, name := range list {
				files = append(files, clipName(name))
			}
		}
		if len(files) > 0 {
			return "Downloaded " + strings.Join(files, ", ")
		}
	}
	return did
}

// browserCodeWords is a bridge refusal as a row says it.
func browserCodeWords(code wire.BrowserCode) string {
	switch code {
	case wire.BrowserDenied:
		return "you said no in the browser"
	case wire.BrowserCancelled:
		return "the step was stopped"
	case wire.BrowserUnavailable:
		return "the browser was closed"
	case wire.BrowserStale:
		return "the page had moved"
	case wire.BrowserActivation:
		return "the browser needed a press first"
	}
	return "the browser could not do it"
}
