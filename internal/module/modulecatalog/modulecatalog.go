// Package modulecatalog reads the list of modules a company can browse: a signed
// file in a container registry and the files it names beside it, each read when
// somebody opens a page that shows some of it.
//
// # The list is small, and the rest is read when it is looked at
//
// A [List] has what a page of every module needs. What the page of one module
// shows beside that, its [Details], and its logo are files of their own, which the
// list names by digest and a node reads when somebody comes to see them. An
// [Index] is all of it together: what [Build] makes and [Seal] takes apart.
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
// and the compiler of its program. The catalog's own check runs it, and so does the
// engine's CI (`make listed-modules`), where a [Refusal] is a change that would
// stop a module companies have, seen before it is merged.
//
// # Who opens packages has no key
//
// Most packages are strangers'. So a catalog makes its list in two halves: [Build], which
// reads packages and can take over what the last list says of them, and [Unsigned] with
// [Seal], which open none and hold the list to the catalog's own folder.
//
// # The signature is over the list, and the list names every digest
//
// Whoever serves the files, or a copy of them, can keep them back and can hand out
// an older list, and can change nothing in any. The engine ships the public
// keys, a list, so a new key is known before the old one stops signing.
//
// A copy older than the list this node already holds is not taken. A node that
// just started holds none, so it can be shown an old list: it then offers old
// versions, each still held to its digest.
package modulecatalog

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
const Format = 2

// Index is everything a catalog publishes, in one: each module with all that the list
// and the files it names say of it.
type Index struct {
	Format   int       `json:"format"`
	IssuedAt time.Time `json:"issued_at"`
	Modules  []Entry   `json:"modules"`
}

// Entry is one module, in the words of the version that is offered.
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

// Release is one published package.
type Release struct {
	Version string `json:"version"`
	Source  string `json:"source"`
	Digest  string `json:"digest"`

	// Published is the day it was, as the catalog's folder says.
	Published time.Time `json:"published"`

	// Format is the module format it is written in.
	Format int `json:"format"`
}

// Version is one published package, and what it asks for where some engine is offered it
// ([offered]). Of the others nobody is shown that, and it would be most of a catalog.
type Version struct {
	Release

	Asks *asks.Asks `json:"asks,omitempty"`
}

// List is the signed file.
type List struct {
	Format   int       `json:"format"`
	IssuedAt time.Time `json:"issued_at"`
	Modules  []Item    `json:"modules"`
}

// Item is what the list has of one module: what it is found and told apart by.
type Item struct {
	Name      string          `json:"name"`
	Title     string          `json:"title"`
	Summary   string          `json:"summary"`
	Category  module.Category `json:"category"`
	Publisher string          `json:"publisher"`

	// Logo and Details are its two files: an SVG file, and [Details] as JSON.
	Logo    File `json:"logo"`
	Details File `json:"details"`

	// Releases are those that some engine is offered, the newest first.
	Releases []Offer `json:"releases"`
}

// File is a file beside the list: what is in it, and how much of it there is, so that a
// node reads no more than that from a registry that sends something else.
type File struct {
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

func fileOf(content []byte) File {
	return File{Digest: pack.Digest(content), Size: int64(len(content))}
}

// Offer is one release that some engine is offered, and the products that come with it,
// which people look for by their own names.
type Offer struct {
	Release

	Products []Product `json:"products"`
}

// Product is one product of a module.
type Product struct {
	Name     string          `json:"name"`
	Title    string          `json:"title"`
	Summary  string          `json:"summary"`
	Category module.Category `json:"category"`
}

// Details are what the page of one module shows beside its [Item].
type Details struct {
	Readme  string `json:"readme"`
	Licence string `json:"licence"`

	// Versions are all there are, the newest first.
	Versions []Version `json:"versions"`
}

// Asks is what the release with that digest asks for, and nil where nobody is offered it.
func (d *Details) Asks(digest string) *asks.Asks {
	for _, v := range d.Versions {
		if v.Digest == digest {
			return v.Asks
		}
	}
	return nil
}

// Newest is the newest release this build can run, and false where every one
// needs a newer engine.
func (i Item) Newest() (Offer, bool) {
	if at := newest(i.Releases, module.Format); at >= 0 {
		return i.Releases[at], true
	}
	return Offer{}, false
}

// Module is the module of that name, and false where the list has none.
func (l *List) Module(name string) (Item, bool) {
	if i := slices.IndexFunc(l.Modules, func(m Item) bool { return m.Name == name }); i >= 0 {
		return l.Modules[i], true
	}
	return Item{}, false
}

// released is a [Release], or what has one in it.
type released interface{ release() Release }

func (r Release) release() Release { return r }

// newest is where the newest of all is that an engine of that module format can run, and
// -1 where it can run none. One with a suffix is unfinished, so it is offered only by a
// module that has published no other.
func newest[T released](all []T, format int) int {
	for _, unfinished := range []bool{false, true} {
		for i, of := range all {
			if r := of.release(); r.Format <= format && strings.Contains(r.Version, "-") == unfinished {
				return i
			}
		}
	}
	return -1
}

// offered is where those of all are that some engine is offered, an older one among them:
// whichever format it stops at, [newest] finds the same one among these as among all.
func offered[T released](all []T) (at []int) {
	for i, of := range all {
		if newest(all, of.release().Format) == i {
			at = append(at, i)
		}
	}
	return at
}

// heading begins the file, and what is signed: a signature the same key made
// over something else is none over a list.
const heading = "crewlet-module-index-v1"

var (
	// ErrSignature is a file none of the keys signed.
	ErrSignature = errors.New("the list of modules isn't signed by a key this engine knows, so it isn't used")

	errShape = errors.New("the file is no list of modules")
)

// Open reads the list, and nothing of it before a key's signature holds.
func Open(file []byte, keys []ed25519.PublicKey) (*List, error) {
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
	if version.Format != Format {
		which := "a newer engine reads it"
		if version.Format < Format {
			which = "its publisher has to write it again"
		}
		return nil, fmt.Errorf("the list of modules is in format %d, and this engine reads %d: %s", version.Format, Format, which)
	}
	var out List
	if err := json.Unmarshal(list, &out); err != nil {
		return nil, fmt.Errorf("%w: %w", errShape, err)
	}
	return &out, nil
}

// openDetails reads the file that a list names as a module's details.
func openDetails(file []byte) (*Details, error) {
	var d Details
	if err := json.Unmarshal(file, &d); err != nil {
		return nil, fmt.Errorf("%w: %w", errShape, err)
	}
	for i, v := range d.Versions {
		if v.Asks != nil {
			// WHAT THE BUILD THAT MADE THE LIST DIDN'T KNOW A MODULE MAY ASK FOR, no module
			// it could read asks for: an empty list, as a page draws one, and never null.
			known := v.Asks.Beyond(asks.Asks{})
			d.Versions[i].Asks = &known
		}
	}
	return &d, nil
}

func signed(list []byte) []byte { return append([]byte(heading+"\n"), list...) }

// Sealed is a catalog as it is published: the signed list, and the files that it names,
// which have to be there before it is.
type Sealed struct {
	List  []byte
	Files []ModuleFiles
}

// ModuleFiles are the files of one module.
type ModuleFiles struct {
	Name          string
	Details, Logo []byte
}

// Seal takes index apart into the list, signed with key, and the files it names. It
// refuses one that would read wrong: nobody can mend an entry once it is signed.
func Seal(index *Index, key ed25519.PrivateKey) (*Sealed, error) {
	if err := index.check(); err != nil {
		return nil, err
	}
	list, sealed := List{Format: index.Format, IssuedAt: index.IssuedAt, Modules: []Item{}}, &Sealed{}
	for _, e := range index.Modules {
		item, files, err := e.apart()
		if err != nil {
			return nil, err
		}
		list.Modules, sealed.Files = append(list.Modules, item), append(sealed.Files, files)
	}
	written, err := json.Marshal(list)
	if err != nil {
		return nil, err
	}
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(key, signed(written)))
	sealed.List = append([]byte(heading+" "+signature+"\n"), written...)
	return sealed, fetched("the list", sealed.List)
}

// apart is e as the list has it, and the files it is named with.
func (e Entry) apart() (Item, ModuleFiles, error) {
	item := Item{Name: e.Name, Title: e.Title, Summary: e.Summary, Category: e.Category, Publisher: e.Publisher}
	for _, i := range offered(e.Versions) {
		offer := Offer{Release: e.Versions[i].Release, Products: []Product{}}
		for _, p := range e.Versions[i].Asks.Products {
			offer.Products = append(offer.Products, Product{Name: p.Name, Title: p.Title, Summary: p.Summary, Category: p.Category})
		}
		item.Releases = append(item.Releases, offer)
	}
	details, err := json.Marshal(Details{Readme: e.Readme, Licence: e.Licence, Versions: e.Versions})
	if err != nil {
		return Item{}, ModuleFiles{}, err
	}
	files := ModuleFiles{Name: e.Name, Details: details, Logo: []byte(e.Logo)}
	item.Details, item.Logo = fileOf(files.Details), fileOf(files.Logo)
	return item, files, errors.Join(fetched("the details of "+e.Name, files.Details), fetched("the logo of "+e.Name, files.Logo))
}

// fetched refuses a file that no engine would fetch: published, it would stand in place of
// one that engines can read.
func fetched(what string, file []byte) error {
	if len(file) > pack.MaxArchive {
		return fmt.Errorf("%s is %d KB, and %d KB is the most an engine fetches", what, len(file)>>10, pack.MaxArchive>>10)
	}
	return nil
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
		shown := offered(e.Versions)
		for i, v := range e.Versions {
			if (v.Asks != nil) != slices.Contains(shown, i) {
				return fmt.Errorf("%q needs what each version that is offered asks for, and no other's: %q", e.Name, v.Version)
			}
		}
	}
	return nil
}
