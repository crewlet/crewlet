package assistant

import "strings"

// THE HISTORY WINDOW, decided once for the prompt, the apps a turn starts
// knowing and the summary, so the three agree on what a turn is handed: the
// last [HistoryMessages] of the person's and Ask Crewlet's exchanges. A plan
// step's run in the browser counts against nothing: the newest
// [HistoryRunMessages] of its messages inside that span ride along, so a
// follow-up reads what a run just said and many browser steps never crowd the
// person out. A run's words, written after a page's text, are never folded
// into the summary; the ledger ([ledgerBlock]) records how each run ended.
// Entries stay aligned with the transcript, so a summary's count holds.

// window is what a turn's prompt carries of its conversation's history.
type window struct {
	// Shown are the entries it carries, oldest first.
	Shown []historyEntry
	// Omitted counts the exchanges before the window that no summary covers.
	Omitted int
}

// historyWindow is the window over entries past from, the first message no
// summary covers.
func historyWindow(entries []historyEntry, from int) window {
	from = min(max(from, 0), len(entries))
	start := windowStart(entries, from)
	var w window
	for _, e := range entries[from:start] {
		if !e.Run {
			w.Omitted++
		}
	}
	runs := 0
	for i := len(entries) - 1; i >= start; i-- {
		e := entries[i]
		if e.Run && said(e) {
			if runs == HistoryRunMessages {
				continue
			}
			runs++
		}
		w.Shown = append(w.Shown, e)
	}
	for i, j := 0, len(w.Shown)-1; i < j; i, j = i+1, j-1 {
		w.Shown[i], w.Shown[j] = w.Shown[j], w.Shown[i]
	}
	return w
}

// windowStart is the first entry of the window over entries past from: the
// [HistoryMessages]-th exchange from the end, or from where fewer follow it.
func windowStart(entries []historyEntry, from int) int {
	start, kept := len(entries), 0
	for start > from && kept < HistoryMessages {
		start--
		if !entries[start].Run {
			kept++
		}
	}
	return start
}

// summarizable are the exchanges between from and the window's start, which
// the summary folds in, and the window's start, the count the summary then
// covers.
func summarizable(entries []historyEntry, from int) ([]historyEntry, int) {
	through := windowStart(entries, 0)
	var out []historyEntry
	for i := min(max(from, 0), len(entries)); i < through; i++ {
		if !entries[i].Run {
			out = append(out, entries[i])
		}
	}
	return out, through
}

// said reports whether e says anything: a message left blank says nothing.
func said(e historyEntry) bool {
	return strings.TrimSpace(e.Text) != "" || len(e.Cards) > 0
}
