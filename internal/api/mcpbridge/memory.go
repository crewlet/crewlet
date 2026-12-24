package mcpbridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/httprelay"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// THE NOTES A HARNESS KEEPS OF ITS OWN, SAVED WHILE ITS RUN WORKS (ADR-0211): a hook of
// the run's posts the files it changed here, behind the run's own token, and is
// answered with each text that stands in their place, for the agent to merge. The
// bridge reads the request; [sandbox.Coordinator.SaveMemory] decides.

// MemoryPattern is the memory route's mux pattern, under the bridge's own prefix as
// [HoldPattern] is.
const MemoryPattern = PathPrefix + "{token}/memory"

// memorySuffix joins a job's endpoint to its memory route.
const memorySuffix = "/memory"

// MemoryURL is the memory route of the job whose endpoint is given: what the engine
// hands the job's box. "" for none.
func MemoryURL(endpoint string) string {
	if endpoint == "" {
		return ""
	}
	return endpoint + memorySuffix
}

// memorySaveBody bounds a save. WITHIN WHAT ONE RELAYED REQUEST CARRIES
// ([httprelay.MaxBody]), since the box's call may reach another node than the seat's;
// the box sends what is left with its next save.
const memorySaveBody = httprelay.MaxBody

// MemorySave is one save as the box posts it, every path from the memory's directory.
type MemorySave struct {
	Files []MemoryFile `json:"files"`

	// Handed is each stored text the agent was handed to merge, by its file, and
	// Past each text kept beside the notes that Files hold now.
	Handed map[string]MemoryHanded `json:"handed,omitempty"`
	Past   []MemoryText            `json:"past,omitempty"`

	// Deleted is each person's delete the agent was told of and has written the note
	// again since, by its file, as [MemoryStanding]'s Deleted named it.
	Deleted map[string]int64 `json:"deleted,omitempty"`

	// There is each note the directory holds, changed or not, each link in it, and each
	// note removed whose removal waits, sent beside an index: a line it lacks of one of
	// these is not taken for removed while the run works.
	There []string `json:"there,omitempty"`

	// Waits is that a note's change is not in Files, or was kept nowhere before: an
	// earlier text of the run's stays where another of its own replaces it.
	Waits bool `json:"waits,omitempty"`
}

// MemoryFile is one file its harness wrote, or removed, since the last save.
type MemoryFile struct {
	Path       string `json:"path"`
	Content    string `json:"content,omitempty"`
	Executable bool   `json:"executable,omitempty"`
	Removed    bool   `json:"removed,omitempty"`
}

// MemoryHanded is a text the agent was handed, and whether it merged it.
type MemoryHanded struct {
	Digest string `json:"digest"`
	Merged bool   `json:"merged,omitempty"`
}

// MemoryText names one text of a file.
type MemoryText struct {
	Path   string `json:"path"`
	Digest string `json:"digest"`
}

// MemorySaved is what the box is answered.
type MemorySaved struct {
	Standing []MemoryStanding `json:"standing,omitempty"`

	// Later is each file one save had no room for, and each removal it held back: the
	// box sends it with its next, and says of no text it was not handed in a note's
	// place that it is over.
	Later []string `json:"later,omitempty"`

	// Declined says nothing was saved, nor will be by asking again at once: the run's
	// end keeps it.
	Declined bool `json:"declined"`

	// Soon says nothing was saved, the last save being too new: the box sends it all
	// after its usual pause.
	Soon bool `json:"soon"`
}

// MemoryStanding is a file the save changed that stands as stored: Stored is that
// text's digest, empty for a file removed meanwhile, and Content the text, empty
// where the answer has no room for it. Deleted is where in the log a person removed it,
// 0 for none, Stored then being what another run has written there since; of an index,
// where one last removed an entry of it. Unkept is that the run's text is kept nowhere, so
// the box removes nothing, and says of no text that it is over, while it holds it. NoRoom is that the run's text was to replace
// that one unmerged and there is no room to keep both. Lines is that Content is the
// lines of an index the run's own lacks, empty for none.
type MemoryStanding struct {
	Path    string `json:"path" untrusted:"name"`
	Wrote   string `json:"wrote"`
	Stored  string `json:"stored,omitempty"`
	Content string `json:"content,omitempty" untrusted:"fence"`

	Deleted int64 `json:"deleted"`
	Unkept  bool  `json:"unkept"`
	NoRoom  bool  `json:"no_room"`
	Lines   bool  `json:"lines"`
}

// MemoryHandler serves the memory route ([MemoryPattern]).
func (b *Bridge) MemoryHandler() http.Handler { return b.routed(b.serveMemory, nil) }

// serveMemory answers one save on the opening that holds the job. A SAVE THAT FAILS IS
// A 503, whatever failed: the box still holds every file, and sends them with its next.
func (b *Bridge) serveMemory(w http.ResponseWriter, r *http.Request, opened *binding) {
	save := opened.session.Memory
	if save == nil {
		httpjson.Fail(w, http.StatusNotFound, httpjson.CodeNotFound)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		httpjson.Fail(w, http.StatusMethodNotAllowed, httpjson.CodeMethodNotAllowed)
		return
	}
	body, err := httpjson.ReadBody(w, r, memorySaveBody)
	if err != nil {
		httpjson.Refuse(w, err)
		return
	}
	var in MemorySave
	if err = json.Unmarshal(body, &in); err != nil {
		httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeInvalidBody, httpjson.Detail{
			"detail": fmt.Sprintf("a save is a JSON object of files, handed and past: %v", err)})
		return
	}
	if fence := opened.session.Fence; fence != nil && fence() != nil {
		httpjson.Unavailable(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(askAgainRetry))
		return
	}
	saved, err := save(r.Context(), in)
	switch {
	case errors.Is(err, sandbox.ErrMemorySaveTooSoon):
		httpjson.Write(w, http.StatusOK, MemorySaved{Soon: true})
	case errors.Is(err, sandbox.ErrMemoryNotSaved):
		log.DebugContext(r.Context(), "run_memory_save_declined", "run_id", opened.session.RunID, "detail", err.Error())
		httpjson.Write(w, http.StatusOK, MemorySaved{Declined: true})
	case err != nil:
		log.WarnContext(r.Context(), "run_memory_unsaved", "run_id", opened.session.RunID, "error", err.Error(),
			"detail", "the box still holds its notes and sends them with its next save, or its run's end keeps them")
		httpjson.Unavailable(w, httpjson.CodeUnavailable, httpjson.RetrySeconds(askAgainRetry))
	default:
		httpjson.Write(w, http.StatusOK, saved)
	}
}
