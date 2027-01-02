package api_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/api/dictation"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/internal/speech"
)

// prepared is a node whose prepared directory holds the module and a German
// pack, and lacks the voice detector and the French pack.
func prepared(t *testing.T) (*speech.Files, speech.Pins) {
	t.Helper()
	dir := t.TempDir()
	file := func(name, body string, there bool) speech.File {
		sum := sha256.Sum256([]byte(body))
		if there {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return speech.File{Name: name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))}
	}
	pins := speech.Pins{
		Module:        file("module.wasm", "the module", true),
		RelaxedModule: file("relaxed.wasm", "the relaxed module", true),
		VoiceDetector: file("detector.gz", "the detector", false),
		Packs: []speech.Pack{
			{File: file("de.gz", "the German pack", true), Languages: []string{"de"}},
			{File: file("fr.gz", "the French pack", false), Languages: []string{"fr"}},
		},
	}
	files := speech.New(speech.Config{Dir: dir, Pins: pins})
	t.Cleanup(files.Close)
	return files, pins
}

// A SIGNED-IN BROWSER IS HANDED WHAT THIS NODE HAS: the languages that are
// there, each file by a name that carries its digest, to keep for good, and a
// plain refusal for what isn't there and for a name nobody pinned.
func TestDictationsFilesAreHandedOut(t *testing.T) {
	t.Parallel()
	files, pins := prepared(t)
	a := newApp(t, api.Options{Dictation: files})

	res := fetch(t, a, dictation.PathLanguages, nil)
	var offer struct {
		Module struct {
			Path string
			Size int64
		}
		Packs []struct {
			Path      string
			Languages []string
		}
	}
	if err := json.NewDecoder(res.Body).Decode(&offer); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("%d, %v", res.StatusCode, err)
	}
	if len(offer.Packs) != 1 || strings.Join(offer.Packs[0].Languages, ",") != "de" {
		t.Errorf("offers %+v, want the German pack alone", offer.Packs)
	}
	if offer.Module.Path != dictation.PathFiles+pins.Module.Served() || offer.Module.Size != pins.Module.Size {
		t.Errorf("the module is offered as %+v", offer.Module)
	}

	for _, c := range []struct {
		path, kind, body string
	}{
		{offer.Module.Path, "application/wasm", "the module"},
		{offer.Packs[0].Path, "application/octet-stream", "the German pack"},
	} {
		res := fetch(t, a, c.path, nil)
		body, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusOK || string(body) != c.body || res.Header.Get("Content-Type") != c.kind {
			t.Errorf("%s: %d %q %q", c.path, res.StatusCode, res.Header.Get("Content-Type"), body)
		}
		if got := res.Header.Get("Cache-Control"); !strings.Contains(got, "immutable") || !strings.Contains(got, "private") {
			t.Errorf("%s: Cache-Control %q", c.path, got)
		}
	}
	for path, want := range map[string]int{
		dictation.PathFiles + pins.VoiceDetector.Served(): http.StatusServiceUnavailable,
		dictation.PathFiles + "module.wasm":               http.StatusNotFound,
		dictation.PathFiles + "..%2Fmodule.wasm":          http.StatusBadRequest,
	} {
		res := fetch(t, a, path, nil)
		if res.StatusCode != want || strings.Contains(res.Header.Get("Cache-Control"), "immutable") {
			t.Errorf("%s: %d, kept %q; want %d", path, res.StatusCode, res.Header.Get("Cache-Control"), want)
		}
	}
}

// SOMEBODY WHO ISN'T SIGNED IN CAN'T MAKE A NODE FETCH A FILE, nor learn what it
// has. Mutation: mount the routes outside the guard.
func TestDictationsFilesAreForTheSignedIn(t *testing.T) {
	t.Parallel()
	files, pins := prepared(t)
	a := newApp(t, api.Options{Dictation: files})
	for _, path := range []string{dictation.PathLanguages, dictation.PathFiles + pins.Module.Served(),
		dictation.PathFiles + pins.VoiceDetector.Served()} {
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d to somebody who isn't signed in, want 401", path, rec.Code)
		}
	}
	if !files.Availability().Available {
		t.Error("a request that was refused had the node look for a file")
	}
}

// A NODE WITH DICTATION SWITCHED OFF HANDS OUT NOTHING, and says that it is off.
func TestDictationSwitchedOffSaysSo(t *testing.T) {
	t.Parallel()
	a := newApp(t, api.Options{})
	for _, path := range []string{dictation.PathLanguages, dictation.PathFiles + speech.Pinned.Module.Served()} {
		res := fetch(t, a, path, nil)
		body, _ := io.ReadAll(res.Body)
		if res.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), `"disabled"`) {
			t.Errorf("%s: %d %s", path, res.StatusCode, body)
		}
	}
}

// ONLY THE RECOGNIZER'S WORKER MAY COMPILE WEBASSEMBLY: no page and no other
// script of the dashboard is served with that right, and the worker asks nobody
// but this origin. Mutation: put 'wasm-unsafe-eval' in pagepolicy.Dashboard.
func TestOnlyTheRecognizersWorkerMayCompileWebAssembly(t *testing.T) {
	t.Parallel()
	a := newApp(t, api.Options{Assets: tree()})
	address, err := clientsource.Scalar(clientsource.Tree(t), "RECOGNIZER_URL")
	if err != nil {
		t.Fatal(err)
	}
	const right = "'wasm-unsafe-eval'"
	worker := fetch(t, a, address, nil)
	policy := worker.Header.Get("Content-Security-Policy")
	if worker.StatusCode != http.StatusOK || !strings.Contains(policy, "script-src "+right+";") ||
		!strings.Contains(policy, "connect-src 'self';") || !strings.Contains(policy, "default-src 'none'") {
		t.Errorf("the worker at %s: %d under %q", address, worker.StatusCode, policy)
	}
	for _, path := range []string{"/dashboard", "/static/dashboard/sw.js",
		"/static/dashboard/assets/index-Cndv8LWe.js", "/health"} {
		if got := fetch(t, a, path, nil).Header.Get("Content-Security-Policy"); got == "" || strings.Contains(got, "eval") {
			t.Errorf("%s is served under %q", path, got)
		}
	}
}
