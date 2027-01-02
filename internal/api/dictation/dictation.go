// Package dictation hands the recognizer's files to the browser that runs it (internal/speech): the list of
// languages with what each needs, and the files. Both stand behind the sign-in guard, since a file this node
// doesn't have yet is one the request makes it fetch. Nothing a person says comes here: no route of the engine
// takes sound.
package dictation

import (
	"errors"
	"net/http"
	"path"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/speech"
)

// The routes.
const (
	PathLanguages = "/dictation/languages"
	PathFiles     = "/dictation/files/"
)

// cacheForever is for a name that carries its file's digest. `private`, because the route is behind a sign-in.
const cacheForever = "private, max-age=31536000, immutable"

// fileView is one file as the page fetches it.
type fileView struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// packView is one language pack.
type packView struct {
	fileView
	// Languages are the codes the recognizer takes, such as `de` or `zh-Hant`.
	Languages []string `json:"languages"`
}

// languagesView is what a page needs to run the recognizer.
type languagesView struct {
	Module        fileView   `json:"module"`
	RelaxedModule fileView   `json:"relaxed_module"`
	VoiceDetector fileView   `json:"voice_detector"`
	Packs         []packView `json:"packs"`
}

func view(f speech.File) fileView { return fileView{Path: PathFiles + f.Served(), Size: f.Size} }

// Mount mounts both routes. A nil files is dictation switched off on this node, which they say.
func Mount(mux httpjson.Router, files *speech.Files) {
	h := handler{files: files}
	mux.Handle("GET "+PathLanguages, http.HandlerFunc(h.languages))
	mux.Handle("GET "+PathFiles+"{name}", http.HandlerFunc(h.file))
}

type handler struct{ files *speech.Files }

func (h handler) languages(w http.ResponseWriter, _ *http.Request) {
	if h.files == nil {
		unavailable(w, speech.ReasonDisabled)
		return
	}
	offers := h.files.Offers()
	out := languagesView{Module: view(offers.Module), RelaxedModule: view(offers.RelaxedModule),
		VoiceDetector: view(offers.VoiceDetector), Packs: []packView{}}
	for _, p := range offers.Packs {
		out.Packs = append(out.Packs, packView{fileView: view(p.File), Languages: p.Languages})
	}
	w.Header().Set("Cache-Control", "no-cache")
	httpjson.Write(w, http.StatusOK, out)
}

func (h handler) file(w http.ResponseWriter, r *http.Request) {
	if h.files == nil {
		unavailable(w, speech.ReasonDisabled)
		return
	}
	opened, file, err := h.files.Open(r.Context(), r.PathValue("name"))
	switch {
	case r.Context().Err() != nil:
		return
	case errors.Is(err, speech.ErrUnknownFile):
		httpjson.Fail(w, http.StatusNotFound, httpjson.CodeNotFound)
		return
	case err != nil:
		unavailable(w, speech.ReasonFilesUnavailable)
		return
	}
	defer func() { _ = opened.Close() }()
	kind := "application/octet-stream"
	if path.Ext(file.Name) == ".wasm" {
		kind = "application/wasm"
	}
	w.Header().Set("Content-Type", kind)
	w.Header().Set("Cache-Control", cacheForever)
	http.ServeContent(w, r, file.Name, time.Time{}, opened)
}

// unavailable says why this node hands out nothing. The cause is in its log alone: it names directories.
func unavailable(w http.ResponseWriter, reason speech.Reason) {
	httpjson.FailWith(w, http.StatusServiceUnavailable, httpjson.CodeDictationUnavailable,
		map[string]string{"reason": string(reason)})
}
