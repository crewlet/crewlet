package wire

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

// THE PERSON'S DESKTOP BROWSER AS A QUESTION SEES IT, AND ITS TABS (ADR-0187).
// The desktop app gives this engine's dashboard the address and title of a
// tab only while that tab is on a site the engine may read; every other tab
// is only counted, and nothing here names one. By default a question carries
// the site of the tab in front and nothing of its page; the page's address,
// title and selection ride only while the person keeps the composer's browser
// chip on the question.

// BrowserMaxTabs is the most tabs the desktop browser holds, its own cap, and
// so the most tabs a report lists and one turn works in.
const BrowserMaxTabs = 8

// BrowserSiteMaxBytes is the longest site a context names: a DNS name's bound.
const BrowserSiteMaxBytes = 253

// BrowserPageURLMaxBytes is the longest page address a question's context
// carries: the bound browser_open holds an address it opens to.
const BrowserPageURLMaxBytes = 2048

// BrowserSelectionMaxBytes is the longest selection a question carries: a
// passage the person marked, which rides in every prompt the turn sends, so a
// quarter of what one read of a page carries ([BrowserOutlineMaxBytes]).
const BrowserSelectionMaxBytes = 4 << 10

// BrowserContext is the person's desktop browser as their question found it
// ([TurnRequest]'s `browser_context`), sent only from the desktop app.
type BrowserContext struct {
	// Open says the app's browser is open.
	Open bool `json:"open"`
	// Site is the host of the page in the tab in front, only while the app
	// lets this engine read that site; "" otherwise, the app naming such a
	// tab to nobody.
	Site string `json:"site,omitempty"`
	// Working says Ask Crewlet works in the browser now: a plan step's or an
	// allowed site's scope is live.
	Working bool `json:"working,omitempty"`
	// Page is the page in front, sent only while the person keeps the
	// browser chip on the question; nil otherwise.
	Page *BrowserPage `json:"page,omitempty"`
}

// BrowserPage is the page in the tab in front, which the person added to
// their question: words the site wrote, each bounded.
type BrowserPage struct {
	// URL is the page's address with no query or fragment, at most
	// [BrowserPageURLMaxBytes].
	URL string `json:"url" untrusted:"name"`
	// Title is the page's title, at most [PageValueMaxBytes], folded to one
	// line where it is told.
	Title string `json:"title,omitempty" untrusted:"name"`
	// Selection is the text the person selected on the page, at most
	// [BrowserSelectionMaxBytes].
	Selection string `json:"selection,omitempty" untrusted:"fence"`
}

// Validate holds a context to its bounds: a site as one host name, and a
// page only beside the site it is on.
func (c *BrowserContext) Validate() error {
	if err := validSite(c.Site); err != nil {
		return err
	}
	p := c.Page
	if p == nil {
		return nil
	}
	switch {
	case c.Site == "" || !c.Open:
		return fmt.Errorf("%w: a browser page is sent only beside the readable site it is on",
			ErrInvalid)
	case p.URL == "" || len(p.URL) > BrowserPageURLMaxBytes || !oneLineText(p.URL):
		return fmt.Errorf("%w: a browser page's address is one line of at most %d bytes",
			ErrInvalid, BrowserPageURLMaxBytes)
	case len(p.Title) > PageValueMaxBytes || !utf8.ValidString(p.Title):
		// A LINE BREAK A PAGE PUT IN ITS TITLE is folded where it is told,
		// never a refusal of the person's question.
		return fmt.Errorf("%w: a browser page's title is UTF-8 of at most %d bytes",
			ErrInvalid, PageValueMaxBytes)
	case len(p.Selection) > BrowserSelectionMaxBytes || !utf8.ValidString(p.Selection):
		return fmt.Errorf("%w: a browser page's selection is UTF-8 of at most %d bytes",
			ErrInvalid, BrowserSelectionMaxBytes)
	}
	return nil
}

// validSite holds site to one host as a page's address names it: "" or at
// most [BrowserSiteMaxBytes] with no path, credentials or white space.
func validSite(site string) error {
	if len(site) > BrowserSiteMaxBytes || !utf8.ValidString(site) ||
		strings.ContainsFunc(site, func(r rune) bool {
			return r <= ' ' || strings.ContainsRune("/\\@?#", r) || r == 0x7f
		}) {
		return fmt.Errorf("%w: a browser site is one host name of at most %d bytes", ErrInvalid,
			BrowserSiteMaxBytes)
	}
	return nil
}

// oneLineText reports s as valid UTF-8 with no line break.
func oneLineText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsAny(s, "\n\r")
}

// BrowserTab is one tab of the person's desktop browser on a site this
// engine may read, as the app listed it (`browser.tabs`).
type BrowserTab struct {
	ID    uuid.UUID `json:"tab_id"`
	URL   string    `json:"url" untrusted:"name"`
	Title string    `json:"title,omitempty" untrusted:"name"`
	// Active is the tab in front; Person a tab the person opened, a label
	// only: what may be done in a tab follows its site, never its opener.
	Active bool `json:"active,omitempty"`
	Person bool `json:"person,omitempty"`
}

// validateTabs holds a report's tabs to the browser's cap, each named by its
// id, with an address and title as a page's.
func validateTabs(tabs []BrowserTab, others int) error {
	if len(tabs) > BrowserMaxTabs || others < 0 || len(tabs)+others > BrowserMaxTabs {
		return fmt.Errorf("%w: a browser holds at most %d tabs", ErrInvalid, BrowserMaxTabs)
	}
	for _, tab := range tabs {
		if tab.ID == uuid.Nil || tab.URL == "" || len(tab.URL) > PageValueMaxBytes*8 ||
			!oneLineText(tab.URL) || len(tab.Title) > PageValueMaxBytes || !utf8.ValidString(tab.Title) {
			return fmt.Errorf("%w: a browser tab is named by its id, with a page's address and "+
				"title", ErrInvalid)
		}
	}
	return nil
}
