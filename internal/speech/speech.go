// Package speech is dictation's recognizer as files: which ones there are, each pinned, and the node's copy
// of them. The recognizer itself runs in the browser (dashboard/src/lib/dictation), so the engine hears
// nothing, decodes nothing and only hands out files (internal/api/dictation).
//
// # What there is
//
// TinyASR (https://github.com/dkaraush/tinyasr, Apache-2.0): a WebAssembly module, in a build for browsers
// with relaxed SIMD and one for the others, a voice detector that every language needs, and a pack of 30 to 40 MB
// for each group of languages ([Pinned]).
//
// # Every file is pinned
//
// By commit, size and SHA-256 ([File]). Upstream's own list names a moving branch and gives neither digest nor
// size, so it is never read. The module comes from the repository on GitHub and the packs from the one on
// Hugging Face: some packs differ between the two in their gzip header, and a pin has one source. A new pin
// takes the module and the packs together, since a pack names the oldest module that can read it.
//
// # Where a node has them from
//
// `dictation.recognizer_dir` where it is set, and then nowhere else: a host without internet serves what
// `crewlet speech prepare` wrote, and only the languages that are there ([Files.Offers]). Otherwise beside
// the binary ([BesideBinary]), where the container image brings what every language needs and English, and
// then the data directory, into which a file is fetched when somebody first asks for it. Nothing is served
// before its digest matched, and a file that doesn't match is not kept.
package speech

import (
	"errors"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/logging"
)

var log = logging.Get("speech")

// Reason is why this node offers no recognizer.
type Reason string

const (
	// ReasonDisabled is `dictation.enabled: false` on this node.
	ReasonDisabled Reason = "disabled"

	// ReasonFilesUnavailable is a file that every language needs which this node can't read, verify or
	// fetch. It is tried again after [RetryAfter].
	ReasonFilesUnavailable Reason = "files_unavailable"
)

// Valid reports whether r is one of the declared reasons.
func (r Reason) Valid() bool { return r == ReasonDisabled || r == ReasonFilesUnavailable }

// Availability is whether this node hands out the recognizer.
type Availability struct {
	Available bool   `json:"available"`
	Reason    Reason `json:"reason,omitempty"`
}

// ErrUnknownFile is a name no pinned file has.
var ErrUnknownFile = errors.New("speech: no pinned file has this name")

// ErrUnavailable is a pinned file this node can't hand out now.
var ErrUnavailable = errors.New("speech: this node can't hand out the file")

// File is one pinned file, as upstream publishes it.
type File struct {
	// Name is the file's name in every directory that holds it.
	Name string

	URL    string
	SHA256 string
	Size   int64
}

// Served is the name a browser asks for the file by. It carries the digest, so what is behind a name never
// changes and a browser may keep it for good.
func (f File) Served() string { return f.SHA256[:16] + "-" + f.Name }

// Pack is one language pack.
type Pack struct {
	File

	// Languages are the codes the pack recognises, as the module takes them.
	Languages []string
}

// UpstreamCommit is the commit of https://github.com/dkaraush/tinyasr the module is from: one after its change
// to Apache-2.0 (ded454f), since an earlier one carries another licence.
const UpstreamCommit = "e1f032d95974715ac43ca68d1a4bfd4855d7b260"

const (
	moduleURL = "https://raw.githubusercontent.com/dkaraush/tinyasr/" + UpstreamCommit + "/web/"
	packURL   = "https://huggingface.co/TelegramMessenger/TinyASR/resolve/cff162d1ec1a8cd3bd18ad1ac893c5718f9a4f98/models/"
)

// Pins are the files of one recognizer: what every language needs, and the packs.
type Pins struct {
	Module, RelaxedModule, VoiceDetector File

	Packs []Pack
}

// Pinned is the recognizer this build hands out.
var Pinned = Pins{
	Module: File{Name: "tinyasr.wasm", URL: moduleURL + "tinyasr.wasm", Size: 1087561,
		SHA256: "5affc51b68e54fbfe0038413557565fa387c620930b450ea6370bdfc7f7953a7"},
	RelaxedModule: File{Name: "tinyasr-relaxed.wasm", URL: moduleURL + "tinyasr-relaxed.wasm", Size: 1082719,
		SHA256: "6e5703984f7df7751ee7a5e937fe02cfc422d8df75a2dde40fbc4f4ad2548e15"},
	VoiceDetector: pack("silero_vad.onnx.gz", 1936861,
		"4f4fd094f7d05a852d037c5c190c91fd2c0b87047f4f788da63ad7322e7fbc13"),
	Packs: packs,
}

// pack is a file of the models' repository.
func pack(name string, size int64, sha256 string) File {
	return File{Name: name, URL: packURL + name, Size: size, SHA256: sha256}
}

// Common are the files every language needs.
func (p Pins) Common() []File { return []File{p.Module, p.RelaxedModule, p.VoiceDetector} }

// PackOf is the pack that recognises code.
func (p Pins) PackOf(code string) (Pack, bool) {
	i := slices.IndexFunc(p.Packs, func(pack Pack) bool { return slices.Contains(pack.Languages, code) })
	if i < 0 {
		return Pack{}, false
	}
	return p.Packs[i], true
}

// Codes are every code a pack recognises, in the packs' order.
func (p Pins) Codes() []string {
	var out []string
	for _, pack := range p.Packs {
		out = append(out, pack.Languages...)
	}
	return out
}

// served is the file a browser names by [File.Served].
func (p Pins) served(name string) (File, error) {
	for _, f := range p.Common() {
		if f.Served() == name {
			return f, nil
		}
	}
	for _, pack := range p.Packs {
		if pack.Served() == name {
			return pack.File, nil
		}
	}
	return File{}, fmt.Errorf("%w: %q", ErrUnknownFile, name)
}
