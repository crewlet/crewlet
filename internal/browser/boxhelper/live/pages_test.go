package live_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
	"github.com/crewlet/crewlet/internal/procgroup"
)

// frontOf is the url of state's tab in front, "" where none is.
func frontOf(s browser.State) string {
	for _, tab := range s.Tabs {
		if tab.Front {
			return tab.URL
		}
	}
	return ""
}

// onePage opens a popup window on a click, as a page does.
const onePage = `<!doctype html><html><head><title>One</title></head><body>
<button id=pop onclick="window.open('/pop', 'pop', 'width=400,height=300')">Pop</button></body></html>`

// THE SCREEN FOLLOWS THE TAB THE MODEL LAST CHOSE: no page's own state says
// which is shown, so the page in front is the model's: its first tab as its
// connection begins; the tab browser_tabs new opens, in the default context
// or an isolated one; the tab its select chooses; a popup a click opens, as
// it opens; and, as that popup closes, the tab the server makes current
// then; and a second connection begins on the first tab again. Through the
// shim and the pinned server, on each pin, each with its Node, so a bump
// that changes the server's tab order or its answer fails here.
//
// Mutations, each red: take the newest page as in front; ignore select.
func TestTheScreenFollowsTheTabTheModelLastChose(t *testing.T) {
	boxhelpertest.Each(t, func(t *testing.T, env boxhelpertest.Env) {
		s := newSite(t, map[string]string{"/one": onePage, "/two": "<title>Two</title>",
			"/pop": "<title>Pop</title>", "/iso": "<title>Iso</title>"})
		w := watch(t, env, boxhelpertest.Options{}, s.URL("/one"))
		front := func(what, path string) {
			t.Helper()
			w.nextState(t, what, func(st browser.State) bool { return frontOf(st) == s.URL(path) })
		}
		tabs := func(args map[string]any, what string) { acted(t, w.model.Call("browser_tabs", args), what) }
		front("the first tab in front as the connection begins", "/one")
		tabs(map[string]any{"action": "new", "url": s.URL("/two")}, "a new tab")
		front("the new tab in front", "/two")
		tabs(map[string]any{"action": "select", "index": 0}, "selecting the first tab")
		front("the first tab in front once selected", "/one")
		acted(t, w.model.Call("browser_click", map[string]any{"target": "#pop"}), "the click that opens a popup")
		front("the popup in front as it opens", "/pop")
		tabs(map[string]any{"action": "close", "index": 2}, "closing the popup")
		front("the first tab in front once the popup closed", "/one")
		tabs(map[string]any{"action": "new", "url": s.URL("/iso"), "isolatedContext": "iso"}, "an isolated tab")
		front("the isolated tab in front", "/iso")
		w.model.Close()
		w.model.AwaitClosed()
		next := w.box.MCP(t, jobB)
		next.Initialize("2025-11-25", map[string]any{})
		front("the first tab in front as the second connection begins", "/one")
	})
}

// THE STATE NAMES EACH TAB ONCE AND FITS ITS BOUND: a box's state carries
// the title a script sets, a page loading and then loaded, an address
// without the user name and password it was opened with, a tab whose page
// crashed, and once the model has closed every tab no tab and none in
// front; each tab named once. Fitted by the box, 32 tabs of 2,048-byte
// addresses and 200-character titles fit the 64 KiB bound with their
// addresses cut to origins from the last tab, and the rev rises with each
// document. Newest alone: the state is the live view's, which no pin moves.
//
// Mutations, each red: keep an address's user name; cut addresses from the
// first tab; count rev by the tab's.
func TestTheStateNamesEachTabOnceAndFitsItsBound(t *testing.T) {
	s := newSite(t, map[string]string{"/a": "<title>A</title><p>a", "/slow": "<title>Slow</title><p>" +
		strings.Repeat("slow ", 400), "/user": "<title>User</title>"})
	release := s.Hold("/slow")
	defer release()
	w := watch(t, boxhelpertest.Newest(t), boxhelpertest.Options{}, s.URL("/a"))
	evaluate := func(fn, what string) {
		acted(t, w.model.Call("browser_evaluate", map[string]any{"function": fn}), what)
	}
	evaluate("() => { document.title = 'Set by a script'; return 1 }", "setting the title")
	w.nextState(t, "the title a script set", func(st browser.State) bool {
		return len(st.Tabs) == 1 && st.Tabs[0].Title == "Set by a script"
	})
	evaluate("() => { location.href = '/slow'; return 1 }", "opening the slow page")
	w.nextState(t, "the slow page loading", func(st browser.State) bool {
		return len(st.Tabs) == 1 && st.Tabs[0].Loading
	})
	release()
	w.nextState(t, "the slow page loaded", func(st browser.State) bool {
		return len(st.Tabs) == 1 && !st.Tabs[0].Loading && st.Tabs[0].URL == s.URL("/slow")
	})
	host := strings.TrimPrefix(s.URL(""), "http://")
	acted(t, w.model.Call("browser_navigate", map[string]any{"url": "http://u:p@" + host + "/user"}), "the page with a user")
	w.nextState(t, "the page opened with a user, without it", func(st browser.State) bool {
		return len(st.Tabs) == 1 && strings.HasSuffix(st.Tabs[0].URL, host+"/user")
	})
	w.model.Call("browser_tabs", map[string]any{"action": "new", "url": "chrome://crash"})
	crashed := w.nextState(t, "a tab crashed", func(st browser.State) bool {
		return slices.ContainsFunc(st.Tabs, func(tab browser.Tab) bool { return tab.Crashed })
	})
	ids := map[string]bool{}
	for _, tab := range crashed.Tabs {
		if ids[tab.ID] {
			t.Errorf("the state names %s twice: %+v", tab.ID, crashed.Tabs)
		}
		ids[tab.ID] = true
	}
	for range crashed.Tabs {
		w.model.Call("browser_tabs", map[string]any{"action": "close", "index": 0})
	}
	w.nextState(t, "no tab and none in front", func(st browser.State) bool {
		return len(st.Tabs) == 0 && frontOf(st) == ""
	})
	for _, rec := range w.relay.Records() {
		if rec.T == "state" && strings.Contains(string(rec.Header), "u:p@") {
			t.Errorf("a state carried the address's user name and password: %s", rec.Header)
		}
	}

	var tabs []map[string]any
	for i := range browser.MaxTabs {
		tabs = append(tabs, map[string]any{"id": fmt.Sprintf("t%d", i+1), "front": i == 0, "loading": false,
			"crashed": false, "title": strings.Repeat("é", browser.MaxTitleChars),
			"url": "https://example.com/" + strings.Repeat("a", browser.MaxURLBytes-len("https://example.com/"))})
	}
	var made struct {
		Doc   browser.State `json:"doc"`
		Bytes int           `json:"bytes"`
	}
	w.box.Probe(t).Do(map[string]any{"op": "state_make", "boot": w.boot, "running": "running", "tabs": tabs,
		"times": 3}, &made)
	if made.Bytes > browser.MaxStateBytes || made.Doc.Rev != 3 || len(made.Doc.Tabs) != browser.MaxTabs {
		t.Fatalf("the fitted state is %d bytes, rev %d, %d tabs: want at most %d, rev 3, every tab", made.Bytes,
			made.Doc.Rev, len(made.Doc.Tabs), browser.MaxStateBytes)
	}
	for address, want := range map[string]string{
		"https://u:p@example.com/x?y#z":             "https://example.com/x?y#z",
		"view-source:https://u:p@example.com/x?y#z": "view-source:https://example.com/x?y#z",
	} {
		var user struct {
			Doc browser.State `json:"doc"`
		}
		w.box.Probe(t).Do(map[string]any{"op": "state_make", "boot": w.boot, "running": "running", "tabs": []any{
			map[string]any{"id": "t1", "front": true, "title": "", "url": address}}}, &user)
		if len(user.Doc.Tabs) != 1 || user.Doc.Tabs[0].URL != want || user.Doc.Tabs[0].URLCut {
			t.Errorf("an address with a user name and password, %s, reads %+v, want %s", address, user.Doc.Tabs,
				want)
		}
	}
	cut := 0
	for i, tab := range made.Doc.Tabs {
		if tab.URLCut != (tab.URL == "https://example.com") || tab.TitleCut {
			t.Errorf("tab %d is %+v: an address cut is its origin, and no title needs cutting", i, tab)
		}
		if tab.URLCut {
			cut++
		} else if cut > 0 {
			t.Errorf("tab %d kept its address after a later tab's was cut: cuts run from the last tab", i)
		}
	}
	if cut == 0 || cut == browser.MaxTabs {
		t.Errorf("%d addresses were cut, want those from the last tab that fitting needs", cut)
	}
}

// THE BOX READS A USER IN AN ADDRESS AS THE HUB DOES: over addresses the two
// readers could part on (an escape net/url refuses, %zz, a%2 or one in the
// host; an empty user; an upper-case scheme; an @ in a path, a query or a
// fragment; an opaque address; one no URL parser reads; one a scheme wraps,
// view-source: or blob:), the box keeps an address as it is exactly where
// internal/browser's ParseState takes it, and the hub takes every state the
// box makes, the addresses it changed among them. So no state is refused for
// a user the box's reader missed. On the probe, on each Node.
//
// Mutations, each red: the hub reads a user through net/url; the box reads
// one through the URL parser's username and password; either reads only the
// scheme in front.
func TestTheBoxReadsAUserInAnAddressAsTheHubDoes(t *testing.T) {
	const boot = "00000000000000b1"
	addresses := []string{
		"https://u:p@example.com/", "https://u@example.com/", "https://@example.com/", "https://:@example.com/",
		"HTTPS://U:P@EXAMPLE.COM/", "https://user:secret@example.com/%zz", "https://user:secret@example.com/a%2",
		"https://user:secret@exa%41mple.com/", "https://u:p@[::1/", "ftp://u:p@example.com/f",
		"https://example.com/", "https://example.com/%zz", "https://example.com/?to=a@example.com",
		"https://example.com/a@b#c@d", "mailto:a@example.com", "data:,a@b", "about:blank",
		"view-source:https://u:p@example.com/", "VIEW-SOURCE:HTTPS://U@EXAMPLE.COM/",
		"view-source:view-source:https://u:p@example.com/", "blob:https://u:p@example.com/1b4c",
		"view-source:https://u:p@[::1/", "view-source:https://example.com/a@b", "view-source:mailto:a@example.com",
	}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		for _, address := range addresses {
			var made struct {
				Doc browser.State `json:"doc"`
			}
			probe.Do(map[string]any{"op": "state_make", "boot": boot, "running": "running", "tabs": []any{
				map[string]any{"id": "t1", "front": true, "title": "", "url": address}}}, &made)
			if len(made.Doc.Tabs) != 1 {
				t.Fatalf("%s: the box made %+v, want its one tab", address, made.Doc)
			}
			kept := made.Doc.Tabs[0].URL
			as, err := json.Marshal(browser.State{V: 1, Boot: boot, Rev: 1,
				Running: browser.RunStateRunning, Tabs: []browser.Tab{{ID: "t1", URL: address, Front: true}}})
			if err != nil {
				t.Fatal(err)
			}
			if _, refused := browser.ParseState(as); (kept == address) != (refused == nil) {
				t.Errorf("%s: the box made it %q, and the hub answers %v for it as it is", address, kept, refused)
			}
			body, err := json.Marshal(made.Doc)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := browser.ParseState(body); err != nil {
				t.Errorf("%s: the hub refuses the state the box made of it, its address %q: %v", address, kept, err)
			}
		}
	})
}

// tabsOf is n tabs as the registry hands them to a state, t1 in front, each
// titled title at address url.
func tabsOf(n int, title, url string) []map[string]any {
	tabs := make([]map[string]any, n)
	for i := range tabs {
		tabs[i] = map[string]any{"id": fmt.Sprintf("t%d", i+1), "front": i == 0, "loading": false, "crashed": false,
			"title": title, "url": url}
	}
	return tabs
}

// stateSelect is the select a box's state offers as the box writes it, which
// browser.State does not declare.
type stateSelect struct {
	ID      string        `json:"id"`
	Tab     string        `json:"tab"`
	Cut     bool          `json:"cut"`
	Options []stateOption `json:"options"`
}

// stateOption is one option of a stateSelect.
type stateOption struct {
	Value    string `json:"value"`
	Label    string `json:"label"`
	Selected bool   `json:"selected"`
	Disabled bool   `json:"disabled"`
}

// dialogOf is a dialog as the control hands it to a state.
func dialogOf(id, tab string, kind browser.DialogType, message, def string) map[string]any {
	return map[string]any{"id": id, "tab": tab, "type": kind, "message": message, "default": def}
}

// THE STATE FITS OPTIONS THEN DIALOGS THEN TABS: the box lists at most
// control.dialogs dialogs, of the tabs it lists in the control's order, each
// message its first control.dialog_chars characters, lines kept and other
// controls stripped, cut where more followed, and each default its first
// control.default_chars; the select offered, each label its first
// control.label_chars less its controls, each value as written; a chooser only
// on a tab it lists. Past its bound a state leaves options out from the last,
// marked cut, then cuts messages from the last dialog, every one emptied
// before an address goes. The hub takes every state. On the probe, each Node.
//
// Mutations, each red: fit tabs before dialogs, or dialogs before options;
// count a message's bytes; list a dialog of a tab left out; strip controls first.
func TestTheStateFitsOptionsThenDialogsThenTabs(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		var offered *stateSelect
		made := func(what string, tabs []map[string]any, fields map[string]any) browser.State {
			t.Helper()
			var got struct {
				Doc   json.RawMessage `json:"doc"`
				Bytes int             `json:"bytes"`
			}
			probe.Do(map[string]any{"op": "state_make", "boot": "00000000000000c1", "running": "running",
				"tabs": tabs, "fields": fields}, &got)
			s, err := browser.ParseState(got.Doc)
			if err != nil || got.Bytes > browser.MaxStateBytes {
				t.Fatalf("%s: the hub answers %v for the box's state of %d bytes", what, err, got.Bytes)
			}
			var raw struct {
				Select *stateSelect `json:"select"`
			}
			if err := json.Unmarshal(got.Doc, &raw); err != nil {
				t.Fatal(err)
			}
			offered = raw.Select
			return s
		}
		long := func() []any {
			var dialogs []any
			for i := range browser.MaxDialogs {
				dialogs = append(dialogs, dialogOf(fmt.Sprintf("d%d", i+1), fmt.Sprintf("t%d", i+1),
					browser.DialogAlert, strings.Repeat("😀", browser.MaxDialogMessageChars), ""))
			}
			return dialogs
		}
		longOptions := func() map[string]any {
			var options []any
			for i := range browser.MaxSelectOptions {
				options = append(options, map[string]any{"value": fmt.Sprintf("%03d", i) + strings.Repeat("v",
					browser.MaxOptionValueBytes-3), "label": "\u0007" + strings.Repeat("é", browser.MaxTitleChars+5),
					"selected": i == 0, "disabled": false})
			}
			return map[string]any{"id": "s1", "tab": "t1", "cut": false, "options": options}
		}

		first := made("past the bound by the options alone", tabsOf(browser.MaxTabs, "", "https://example.com/"),
			map[string]any{"dialogs": long(), "select": longOptions()})
		if offered == nil || !offered.Cut || len(offered.Options) == 0 || len(offered.Options) == browser.MaxSelectOptions {
			t.Fatalf("a state past its bound by its options offers %+v, want the first options and cut", offered)
		}
		for i, o := range offered.Options {
			want := stateOption{Value: fmt.Sprintf("%03d", i) + strings.Repeat("v", browser.MaxOptionValueBytes-3),
				Label: strings.Repeat("é", browser.MaxTitleChars), Selected: i == 0}
			if o != want {
				t.Fatalf("option %d of a state past its bound is %+v, want %+v", i, o, want)
			}
		}
		for i, d := range first.Dialogs {
			if d.Cut {
				t.Errorf("dialog %d of a state past its bound by its options is cut: options go first", i)
			}
		}

		lines := "a\nb\u0007\u009b" + strings.Repeat("é", browser.MaxDialogMessageChars-5) + "past"
		bounded := made("past each bound", tabsOf(browser.MaxTabs+1, "", "https://example.com/"), map[string]any{
			"dialogs": []any{
				dialogOf("d1", fmt.Sprintf("t%d", browser.MaxTabs+1), browser.DialogAlert, "on a tab left out", ""),
				dialogOf("d2", "t1", browser.DialogAlert, lines, ""),
				dialogOf("d3", "t2", browser.DialogPrompt, strings.Repeat("嗨", browser.MaxDialogMessageChars+1),
					"\u0007"+strings.Repeat("é", browser.MaxTitleChars)),
				dialogOf("d4", "t3", browser.DialogConfirm, "<b>&</b>", ""),
				dialogOf("d5", "t4", browser.DialogBeforeUnload, "", ""),
				dialogOf("d6", "t5", browser.DialogAlert, "a fifth on a listed tab", ""),
			},
			"file_chooser": map[string]any{"tab": "t6", "multiple": true},
		})
		want := []browser.Dialog{
			{ID: "d2", Tab: "t1", Type: browser.DialogAlert, Message: "a\nb" + strings.Repeat("é",
				browser.MaxDialogMessageChars-5), Cut: true},
			{ID: "d3", Tab: "t2", Type: browser.DialogPrompt, Message: strings.Repeat("嗨",
				browser.MaxDialogMessageChars), Cut: true, Default: strings.Repeat("é", browser.MaxTitleChars-1)},
			{ID: "d4", Tab: "t3", Type: browser.DialogConfirm, Message: "<b>&</b>"},
			{ID: "d5", Tab: "t4", Type: browser.DialogBeforeUnload},
		}
		if !slices.Equal(bounded.Dialogs, want) {
			t.Errorf("past each bound the state lists %+v, want %+v", bounded.Dialogs, want)
		}
		if c := bounded.FileChooser; c == nil || *c != (browser.FileChooser{Tab: "t6", Multiple: true}) {
			t.Errorf("the file chooser on a listed tab is listed as %+v", c)
		}
		unlisted := made("a file chooser on a tab left out", tabsOf(browser.MaxTabs+1, "", "https://example.com/"),
			map[string]any{"dialogs": []any{}, "file_chooser": map[string]any{"tab": fmt.Sprintf("t%d",
				browser.MaxTabs+1), "multiple": false}})
		if unlisted.FileChooser != nil || unlisted.Dialogs == nil {
			t.Errorf("with its tab left out, the state lists the file chooser %+v and dialogs %v, want none and []",
				unlisted.FileChooser, unlisted.Dialogs)
		}

		near := made("past the bound by less than the messages", tabsOf(browser.MaxTabs, "",
			"https://example.com/"+strings.Repeat("a", 1593)), map[string]any{"dialogs": long()})
		cut := -1
		for i, d := range near.Dialogs {
			whole := d.Message == strings.Repeat("😀", browser.MaxDialogMessageChars)
			switch {
			case cut < 0 && whole && !d.Cut:
			case cut < 0 && d.Cut:
				cut = i
			case cut >= 0 && d.Cut && d.Message == "":
			default:
				t.Errorf("dialog %d of a state past its bound is %d characters, cut %v: messages are cut from the "+
					"last dialog", i, len([]rune(d.Message)), d.Cut)
			}
		}
		if cut < 0 || len(near.Dialogs) != browser.MaxDialogs {
			t.Errorf("a state past its bound lists %d dialogs, the first cut %d: want every dialog, the last cut",
				len(near.Dialogs), cut)
		}
		for i, tab := range near.Tabs {
			if tab.URLCut || tab.TitleCut {
				t.Errorf("tab %d of a state past its bound by less than its messages is %+v: messages go first", i, tab)
			}
		}
		full := made("past the bound by more than the messages", tabsOf(browser.MaxTabs,
			strings.Repeat("é", browser.MaxTitleChars),
			"https://example.com/"+strings.Repeat("a", browser.MaxURLBytes-len("https://example.com/"))),
			map[string]any{"dialogs": long(), "select": longOptions()})
		if offered == nil || !offered.Cut || len(offered.Options) != 0 {
			t.Errorf("a state past its bound by more than its messages offers %+v, want no option, cut", offered)
		}
		for i, d := range full.Dialogs {
			if d.Message != "" || !d.Cut {
				t.Errorf("dialog %d of a state past its bound by more than its messages keeps %d characters", i,
					len([]rune(d.Message)))
			}
		}
		if last := full.Tabs[len(full.Tabs)-1]; !last.URLCut || last.TitleCut {
			t.Errorf("the last tab of a state past its bound by more than its messages is %+v: its address goes "+
				"next, and no title", last)
		}
	})
}

// THE BOX READS A DIALOG'S WORDS NO FURTHER THAN THEIR BOUNDS: a page writes
// a prompt's default as long as it likes, which no Chromium bounds, so of a
// message and a default a million characters each a state reads at most one
// past control.dialog_chars and control.default_chars, which tells it more
// followed, and lists their first characters, the message marked cut: a
// dialog costs each state the box posts its bounds, never the page's length.
// On the probe, over words that count what is read of them, on each Node.
//
// Mutation: read a dialog's words whole before taking their first characters.
func TestTheBoxReadsADialogsWordsNoFurtherThanTheirBounds(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		const length = 1_000_000
		var got struct {
			Listed browser.Dialog `json:"listed"`
			Read   struct {
				Message int `json:"message"`
				Default int `json:"default"`
			} `json:"read"`
		}
		boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t).Do(
			map[string]any{"op": "state_reads", "length": length}, &got)
		want := browser.Dialog{ID: "d1", Tab: "t1", Type: browser.DialogPrompt,
			Message: strings.Repeat("x", browser.MaxDialogMessageChars), Cut: true,
			Default: strings.Repeat("x", browser.MaxTitleChars)}
		if got.Listed != want {
			t.Errorf("the state lists the prompt with %d characters of its message, cut %v, and %d of its default, "+
				"want %d, cut, and %d", len(got.Listed.Message), got.Listed.Cut, len(got.Listed.Default),
				browser.MaxDialogMessageChars, browser.MaxTitleChars)
		}
		if got.Read.Message > browser.MaxDialogMessageChars+1 || got.Read.Default > browser.MaxTitleChars+1 {
			t.Errorf("of a message and a default of %d characters each the state read %d and %d, past %d and %d",
				length, got.Read.Message, got.Read.Default, browser.MaxDialogMessageChars+1, browser.MaxTitleChars+1)
		}
	})
}

// TAB IDS RUN OUT INTO A NEW BOOT: a registry whose next number would take
// a tenth digit draws a new boot and numbers its live pages again from t1,
// the next page after them, and restarts no browser for it; one with no
// page left numbers the next t1. On the probe, on each Node.
//
// Mutation: a tenth digit (t1000000000).
func TestTabIdsRunOutIntoANewBoot(t *testing.T) {
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		for _, tc := range []struct {
			next, live int
			numbered   []string
			ids        []string
			added      string
		}{
			{next: 999_999_998, live: 2, numbered: []string{"t999999998", "t999999999"}, ids: []string{"t1", "t2"},
				added: "t3"},
			{next: 1_000_000_000, live: 0, added: "t1"},
		} {
			var got struct {
				Numbered   []string `json:"numbered"`
				IDs        []string `json:"ids"`
				Added      string   `json:"added"`
				BootBefore string   `json:"boot_before"`
				Boot       string   `json:"boot"`
			}
			probe.Do(map[string]any{"op": "tabs_overflow", "next": tc.next, "live": tc.live}, &got)
			if !slices.Equal(got.Numbered, tc.numbered) || !slices.Equal(got.IDs, tc.ids) || got.Added != tc.added ||
				got.Boot == got.BootBefore {
				t.Errorf("from %d with %d live pages: numbered %q, then %q and %s under boot %s (was %s), want %q, then "+
					"%q and %s under a new boot", tc.next, tc.live, got.Numbered, got.IDs, got.Added, got.Boot,
					got.BootBefore, tc.numbered, tc.ids, tc.added)
			}
		}
	})
}

// THE VIEW READS ONLY A TAB LIST IT CAN TRUST: of a browser_tabs answer the
// view reads the Result section alone, its tabs numbered from 0 in order, at
// most one current; another section's list is no tab call's, and a list out
// of order or with two current is no list at all, so the view stays where
// it was. On the probe, on each Node.
//
// Mutation: read every section's tab lines.
func TestTheViewReadsOnlyATabListItCanTrust(t *testing.T) {
	answer := func(text string) map[string]any {
		return map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}
	}
	type current struct {
		Index int    `json:"index"`
		Line  string `json:"line"`
	}
	type listed struct {
		Count   int      `json:"count"`
		Current *current `json:"current,omitempty"`
	}
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		probe := boxhelpertest.Start(t, env, boxhelpertest.Options{}).Probe(t)
		for _, tc := range []struct {
			name string
			text string
			want *listed
		}{
			{"three tabs, the second current", "### Result\n- 0: [A](http://a/)\n- 1: (current) [B](http://b/)\n" +
				"- 2: [C](http://c/)\n### Page\n- Page URL: http://b/",
				&listed{3, &current{1, "- 1: (current) [B](http://b/)"}}},
			{"no tab", "### Result\nNo open tabs. Navigate to a URL to create one.", &listed{0, nil}},
			{"open tabs listed after the result", "### Result\n- 0: (current) [A](http://a/)\n### Open tabs\n" +
				"- 0: [A](http://a/)\n- 1: (current) [B](http://b/)", &listed{1, &current{0, "- 0: (current) [A](http://a/)"}}},
			{"tabs out of order", "### Result\n- 1: (current) [B](http://b/)\n- 0: [A](http://a/)", nil},
			{"two current", "### Result\n- 0: (current) [A](http://a/)\n- 1: (current) [B](http://b/)", nil},
			{"no result section", "### Open tabs\n- 0: (current) [A](http://a/)", nil},
		} {
			var got struct {
				Listed *listed `json:"listed"`
			}
			probe.Do(map[string]any{"op": "tabs_listed", "answer": answer(tc.text)}, &got)
			if a, b := mustJSON(t, got.Listed), mustJSON(t, tc.want); string(a) != string(b) {
				t.Errorf("%s: read as %s, want %s", tc.name, a, b)
			}
		}
	})
}

// A WATCHED BROWSER THAT CRASHES COMES BACK UNDER ITS BOOT: Chromium killed
// under a watched page, the state says restarting, listing no tab of the
// browser that crashed, then running with the relaunched browser's tab under
// the same boot, its id one never used before; and frames come again, their
// numbers rising on. Newest alone: the relaunch is the supervisor's, which no
// pin moves.
//
// Mutations, each red: draw a new boot at a relaunch; number tabs from t1 at
// a relaunch.
func TestAWatchedBrowserThatCrashesComesBackUnderItsBoot(t *testing.T) {
	s := newSite(t, map[string]string{"/": paintPage})
	w := watch(t, boxhelpertest.Newest(t), boxhelpertest.Options{}, s.URL("/"))
	running := w.nextState(t, "a state of the running browser", func(st browser.State) bool {
		return st.Running == browser.RunStateRunning && len(st.Tabs) == 1
	})
	w.relay.AckEach()
	w.relay.Watch(true, browser.WatchFPS)
	before, _ := w.nextFrame(t, "a frame before the crash", anyFrame)
	crashed := w.box.Supervisor(t).Chromium.PID
	if err := procgroup.Kill(crashed); err != nil {
		t.Fatal(err)
	}
	restarting := w.nextState(t, "the browser restarting", func(st browser.State) bool {
		return st.Running == browser.RunStateRestarting
	})
	for _, tab := range restarting.Tabs {
		if idNumber(t, tab.ID) <= idNumber(t, running.Tabs[0].ID) {
			t.Errorf("the restarting state lists %+v, a tab of the browser that crashed", tab)
		}
	}
	back := w.nextState(t, "the relaunched browser running", func(st browser.State) bool {
		return st.Running == browser.RunStateRunning && len(st.Tabs) == 1
	})
	if back.Boot != running.Boot || back.Boot != w.boot || back.Tabs[0].ID == running.Tabs[0].ID ||
		idNumber(t, back.Tabs[0].ID) <= idNumber(t, running.Tabs[0].ID) {
		t.Errorf("after the crash the state is %+v, and before it %+v: want the same boot and a tab id never used", back,
			running)
	}
	after, _ := w.nextFrame(t, "a frame of the relaunched browser", func(f browser.FrameMeta, _ []byte) bool {
		return f.Tab == back.Tabs[0].ID
	})
	if after.Boot != before.Boot || after.Seq <= before.Seq {
		t.Errorf("the relaunched browser's frame is %+v, and the crashed one's %+v: want the same boot, its number on",
			after, before)
	}
}

// idNumber is a tab id's number.
func idNumber(t *testing.T, id string) int {
	t.Helper()
	var n int
	if _, err := fmt.Sscanf(id, "t%d", &n); err != nil {
		t.Fatalf("tab id %q: %v", id, err)
	}
	return n
}
