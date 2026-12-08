package assistant

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/redact"
)

// TABS (ADR-0187): where the desktop app lists its tabs, a turn working in the
// browser names a tab by a handle the engine gave it (t1 to t8), never the
// app's id, which the engine maps from the tabs the app showed it; a handle it
// never gave is refused before anything is sent. A value typed in one tab
// that was read in another carries the source the engine recorded, which the
// app shows the person when it asks before typing a value from another site.
// The tabs live on the turn, not on a scope: a run that moves from one site
// to the next keeps the tabs and the reads it had.

// runTabs are the tabs a turn's browser calls were shown, at most
// [wire.BrowserMaxTabs], oldest first: tN is Seen[N-1]. Reads maps each
// browser_read's call to the handle of the tab it read, "" for a tab the app
// did not name, and Asked is the handle the call in flight named.
type runTabs struct {
	Seen  []seenTab         `json:"seen,omitempty"`
	Reads map[string]string `json:"reads,omitempty"`
	Asked string            `json:"asked,omitempty"`
}

// seenTab is one tab a run was shown, by the app's id, and the address of
// its last read in the run, as the app answered it, bare ([bareAddress]; ""
// before one).
type seenTab struct {
	ID  uuid.UUID `json:"id"`
	URL string    `json:"url,omitempty"`
}

// handleOf is tab N's handle.
func handleOf(n int) string { return "t" + strconv.Itoa(n+1) }

// saw is id's handle, given now where the run has room for another tab, and
// "" for none: a nil id, or a tab past [wire.BrowserMaxTabs].
func (r *runTabs) saw(id *uuid.UUID) string {
	if id == nil || *id == uuid.Nil {
		return ""
	}
	if i := slices.IndexFunc(r.Seen, func(s seenTab) bool { return s.ID == *id }); i >= 0 {
		return handleOf(i)
	}
	if len(r.Seen) >= wire.BrowserMaxTabs {
		return ""
	}
	r.Seen = append(r.Seen, seenTab{ID: *id})
	return handleOf(len(r.Seen) - 1)
}

// answered is the handle of the tab the call in flight answered from: the
// tab the app named, else the one the call named, "" for neither. A read
// records its address there, and which tab call read.
func (r *runTabs) answered(call string, read bool, id *uuid.UUID, address string) string {
	h := cmp.Or(r.saw(id), r.Asked)
	r.Asked = ""
	if !read {
		return h
	}
	if i := r.index(h); i >= 0 {
		r.Seen[i].URL, _ = bareAddress(address)
	}
	if r.Reads == nil {
		r.Reads = map[string]string{}
	}
	r.Reads[call] = h
	return h
}

// gone says whether handle's tab is missing from listed, the app's list of
// the tabs the run may use: closed, or on a site it may no longer read, so a
// read of it is refused. A handle the run never gave is not gone.
func (r *runTabs) gone(handle string, listed []wire.BrowserTab) bool {
	i := r.index(handle)
	return i >= 0 && !slices.ContainsFunc(listed, func(t wire.BrowserTab) bool { return t.ID == r.Seen[i].ID })
}

// index is handle's place in Seen, -1 for a handle the run never gave.
func (r *runTabs) index(handle string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(handle, "t"))
	if !strings.HasPrefix(handle, "t") || err != nil || n < 1 || n > len(r.Seen) {
		return -1
	}
	return n - 1
}

// target is the tab a call names by handle and the source of the value it
// types by fromHandle, each "" for none, as the app's ids; or why the call is
// refused before anything is sent.
func (r *runTabs) target(handle, fromHandle string) (*uuid.UUID, *catalog.ValueSource, error) {
	var tab *uuid.UUID
	if handle != "" {
		i := r.index(handle)
		if i < 0 {
			return nil, nil, fmt.Errorf("no tab %s in this run: call %s for the tabs and their "+
				"handles", handle, catalog.BrowserTabsTool)
		}
		tab = &r.Seen[i].ID
	}
	if fromHandle == "" || fromHandle == handle {
		return tab, nil, nil
	}
	i := r.index(fromHandle)
	switch {
	case i < 0:
		return nil, nil, fmt.Errorf("no tab %s in this run: call %s for the tabs and their "+
			"handles", fromHandle, catalog.BrowserTabsTool)
	case r.Seen[i].URL == "":
		return nil, nil, fmt.Errorf("read %s first: a value's source is the read Crewlet "+
			"recorded there", fromHandle)
	}
	return tab, &catalog.ValueSource{TabID: r.Seen[i].ID, URL: r.Seen[i].URL}, nil
}

// tabsResult is the tabs the app listed, as the model reads them: each by its
// handle, with its address and title fenced as the site's at external trust,
// which read records as the turn's taint, and only a count of the others.
func tabsResult(report *wire.BrowserReport, tabs *runTabs, b provenance.Boundary,
	read func(provenance.Source, provenance.Trust)) string {

	var list strings.Builder
	for _, tab := range report.Tabs {
		h := tabs.saw(&tab.ID)
		if h == "" {
			h = "no handle (this run has used " + strconv.Itoa(wire.BrowserMaxTabs) + " tabs)"
		}
		var marks []string
		if tab.Active {
			marks = append(marks, "in front")
		}
		if tab.Person {
			marks = append(marks, "opened by the person")
		}
		if len(marks) > 0 {
			h += " (" + strings.Join(marks, ", ") + ")"
		}
		// THE ADDRESS ALONE, as every address the engine keeps ([bareAddress]).
		address, _ := bareAddress(tab.URL)
		fmt.Fprintf(&list, "%s: %s | %s\n", h, address, oneLine(tab.Title))
	}
	var out strings.Builder
	if len(report.Tabs) == 0 {
		out.WriteString("No tab in the person's browser is on a site you may use.")
	} else {
		read(provenance.SourceBrowserPage, provenance.TrustExternal)
		out.WriteString("The tabs in the person's browser on sites you may use, by the handle " +
			"you name each by, with its address and title as the site wrote them:\n" +
			provenance.Fence(b, provenance.SourceBrowserPage, provenance.TrustExternal, nil,
				redact.Secrets(strings.TrimSuffix(list.String(), "\n"))) + "\n")
	}
	if report.OtherTabs > 0 {
		fmt.Fprintf(&out, " %d other tabs are on sites you may not use; nothing of them is "+
			"shared, and to use one the person allows its site.", report.OtherTabs)
	}
	return out.String()
}
