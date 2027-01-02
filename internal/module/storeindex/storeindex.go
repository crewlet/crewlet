// Package storeindex reads the list of modules a company can browse: one
// signed file in a container registry, read when somebody opens a page that
// shows some of it.
//
// # It lists, and installs nothing
//
// A module is installed by its package's address and digest, which the
// company's settings hold. So an installed module works with the index gone,
// and going back to an older revision never reads it.
//
// # A list holds what this engine can run
//
// [Build] holds every listed version to what a node does: an install's reader,
// and the compiler of its program. The store's own check runs it, and so does the
// engine's CI (`make listed-modules`), where a [Refusal] is a change that would
// stop a module companies have, seen before it is merged.
//
// # Who opens packages has no key
//
// Most packages are strangers'. So a store makes its list in two halves: [Build], which
// reads packages and can take over what the last list says of them, and [Unsigned] with
// [Seal], which open none and hold the list to the store's own folder.
//
// # The signature is over the list, and the list names every digest
//
// Whoever serves the file, or a copy of it, can keep it back and can hand out
// an older one, and can change nothing in it. The engine ships the public
// keys, a list, so a new key is known before the old one stops signing.
//
// A copy older than the list this node already holds is not taken. A node that
// just started holds none, so it can be shown an old list: it then offers old
// versions, each still held to its digest.
package storeindex

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/asks"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/module/registry"
)

// Format is the version of the list this build reads. It is a number only a
// change an older engine can't pass over moves: a key it doesn't know, it
// ignores.
const Format = 1

// Index is the list.
type Index struct {
	Format   int       `json:"format"`
	IssuedAt time.Time `json:"issued_at"`
	Modules  []Entry   `json:"modules"`
}

// Entry is one module, in its publisher's words.
type Entry struct {
	Name      string          `json:"name"`
	Title     string          `json:"title"`
	Summary   string          `json:"summary"`
	Category  module.Category `json:"category"`
	Publisher string          `json:"publisher"`

	// Logo is the module's own, an SVG file.
	Logo string `json:"logo"`

	// Readme is its README, in Markdown, and Licence the first line of its
	// licence, which names it.
	Readme  string `json:"readme"`
	Licence string `json:"licence"`

	// Versions are the published ones, the newest first.
	Versions []Version `json:"versions"`
}

// Version is one published package.
type Version struct {
	Version string `json:"version"`
	Source  string `json:"source"`
	Digest  string `json:"digest"`

	// Published is the day it was, as the store's folder says.
	Published time.Time `json:"published"`

	// Format is the module format it is written in.
	Format int `json:"format"`

	Asks asks.Asks `json:"asks"`
}

// Newest is the newest version this build can run, and false where every one
// needs a newer engine. One with a suffix is unfinished, so it is offered only
// by a module that has published no other.
func (e Entry) Newest() (Version, bool) {
	for _, unfinished := range []bool{false, true} {
		for _, v := range e.Versions {
			if v.Format <= module.Format && strings.Contains(v.Version, "-") == unfinished {
				return v, true
			}
		}
	}
	return Version{}, false
}

// heading begins the file, and what is signed: a signature the same key made
// over something else is none over a list.
const heading = "crewlet-module-index-v1"

var (
	// ErrSignature is a file none of the keys signed.
	ErrSignature = errors.New("the list of modules isn't signed by a key this engine knows, so it isn't used")

	errShape = errors.New("the file is no list of modules")
)

// Open reads the file, and nothing of it before a key's signature holds.
func Open(file []byte, keys []ed25519.PublicKey) (*Index, error) {
	first, list, ok := bytes.Cut(file, []byte("\n"))
	encoded, headed := strings.CutPrefix(string(first), heading+" ")
	if !ok || !headed {
		return nil, errShape
	}
	signature, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, errShape
	}
	if !slices.ContainsFunc(keys, func(k ed25519.PublicKey) bool { return ed25519.Verify(k, signed(list), signature) }) {
		return nil, ErrSignature
	}
	var version struct {
		Format int `json:"format"`
	}
	if err := json.Unmarshal(list, &version); err != nil {
		return nil, fmt.Errorf("%w: %w", errShape, err)
	}
	if version.Format > Format {
		return nil, fmt.Errorf("the list of modules is in format %d, and this engine reads %d: a newer engine reads it",
			version.Format, Format)
	}
	var index Index
	if err := json.Unmarshal(list, &index); err != nil {
		return nil, fmt.Errorf("%w: %w", errShape, err)
	}
	for _, e := range index.Modules {
		for i := range e.Versions {
			// WHAT THE BUILD THAT MADE THE LIST DIDN'T KNOW A MODULE MAY ASK FOR, no module
			// it could read asks for: an empty list, as a page draws one, and never null.
			e.Versions[i].Asks = e.Versions[i].Asks.Beyond(asks.Asks{})
		}
	}
	return &index, nil
}

func signed(list []byte) []byte { return append([]byte(heading+"\n"), list...) }

// Seal writes index as the file, signed with key, and refuses a list that
// would read wrong: nobody can mend an entry once it is signed.
func Seal(index *Index, key ed25519.PrivateKey) ([]byte, error) {
	if err := index.check(); err != nil {
		return nil, err
	}
	list, err := json.Marshal(index)
	if err != nil {
		return nil, err
	}
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(key, signed(list)))
	file := append([]byte(heading+" "+signature+"\n"), list...)
	// Published, it would stand in place of a list that engines can read.
	if len(file) > pack.MaxArchive {
		return nil, tooLong(len(file))
	}
	return file, nil
}

func tooLong(size int) error {
	return fmt.Errorf("the list is %d KB, and %d KB is the most an engine fetches", size>>10, pack.MaxArchive>>10)
}

// digestShape is compiled at its first use, never in every start of the binary.
var digestShape = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
})

func (x *Index) check() error {
	if x.Format != Format || x.IssuedAt.IsZero() {
		return errors.New("the list needs its format and when it was made")
	}
	seen := map[string]bool{}
	for _, e := range x.Modules {
		switch {
		case e.Name == "" || e.Title == "" || e.Summary == "" || e.Publisher == "" || e.Logo == "" || e.Readme == "" || e.Licence == "" || len(e.Versions) == 0:
			return fmt.Errorf("%q needs a name, a title, a summary, a publisher, a logo, a README, a licence and a version", e.Name)
		case seen[e.Name]:
			return fmt.Errorf("%q is listed twice", e.Name)
		case !slices.Contains(module.Categories, e.Category):
			return fmt.Errorf("%q is in no category there is: %q", e.Name, e.Category)
		}
		seen[e.Name] = true
		versions := map[string]bool{}
		for _, v := range e.Versions {
			if r, err := registry.ParseReference(v.Source); err != nil || r.Version != "" || !digestShape().MatchString(v.Digest) ||
				v.Version == "" || v.Published.IsZero() || v.Format < 1 || versions[v.Version] {
				return fmt.Errorf("%q has a version %q that can't be fetched: it needs an address without a version, "+
					"a digest, a day and a format, and to be listed once", e.Name, v.Version)
			}
			versions[v.Version] = true
		}
	}
	return nil
}
