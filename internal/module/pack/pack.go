// Package pack is a module as one file: the archive an author publishes, a
// registry keeps, a company document pins and the fleet's object store holds.
//
// # What it holds
//
// A gzipped tar of [Definition], [Logo], [Readme] and [Licence], a [Program]
// where the module has one, and the file of each of its products
// ([module.ProductFile]). Nothing else, and no other folder: a file this build
// doesn't know is refused, never passed over, because whoever agrees to a module
// agrees to what the page shows of it.
//
// It carries bytes and gives them no meaning beyond that: what `module.yaml`
// says is internal/module's to read, which [Open] has it do, and what a logo may do
// in a page belongs to whoever serves it.
//
// # The digest is the archive's
//
// [Digest] is the SHA-256 of the archive's own bytes, compressed as they are,
// so it can be checked before anything is opened, and a registry's name for
// the layer that carries it is the same digest. [Write] gives the same bytes
// for the same files under one Go release: the compressor's output may change
// with the next, so a digest is computed once, from the archive, and never by
// packing again.
//
// # Read refuses before it unpacks
//
// The archive is a stranger's. A name is judged before its body is read, so
// is the size its header states, and what follows the last file is held to
// zeros. So the most [Read] ever holds is the sum of the bounds here.
package pack

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/words"
)

// The names of the files a package holds.
const (
	Definition = "module.yaml"
	Program    = "module.wasm"
	Logo       = "logo.svg"
	Readme     = "README.md"
	Licence    = "LICENSE"
)

// MaxArchive bounds the archive as it travels. A program that links a whole
// vendor SDK is 15 MB, under 4 MB compressed.
const MaxArchive = 32 << 20

// maxDefinition bounds the module's definition and each of its products', and
// maxProducts how many of those there are.
const (
	maxDefinition = 256 << 10
	maxProducts   = module.MaxProducts
)

// maxPadding is how many zeros may follow the last file: tar rounds an
// archive up to a record, 10 KB unless its writer was told otherwise.
const maxPadding = 64 << 10

// Files is what a package holds, each file whole. Program is nil where the
// module is a definition alone, and Products are the files of its products, by name.
type Files struct {
	Definition []byte
	Products   map[string][]byte
	Program    []byte
	Logo       []byte
	Readme     []byte
	Licence    []byte
}

// LicenceName is the first line of the licence, which names it, with one space wherever the
// file has a tab, or another character that is no part of a line.
func (f Files) LicenceName() string {
	named := strings.TrimSpace(string(f.Licence))
	if end := strings.IndexAny(named, "\r\n"); end >= 0 {
		named = named[:end]
	}
	return strings.Join(strings.FieldsFunc(named, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
}

// part is one file a package may hold.
type part struct {
	name     string
	max      int64
	optional bool
	// held is where Files keeps it.
	held func(*Files) *[]byte
	// check judges the bytes, and answers what is wrong with them.
	check func([]byte) string
}

// parts are all of them but the products' files, in the order [Write] writes them: the
// definition first, so a reader of the stream meets what the rest is about.
var parts = []part{
	{name: Definition, max: maxDefinition, check: text, held: func(f *Files) *[]byte { return &f.Definition }},
	{name: Program, max: 64 << 20, optional: true, check: program, held: func(f *Files) *[]byte { return &f.Program }},
	{name: Logo, max: 256 << 10, check: drawing, held: func(f *Files) *[]byte { return &f.Logo }},
	{name: Readme, max: 512 << 10, check: text, held: func(f *Files) *[]byte { return &f.Readme }},
	{name: Licence, max: 256 << 10, check: licence, held: func(f *Files) *[]byte { return &f.Licence }},
}

// Digest is the archive's name: `sha256:` and the hash of its bytes, as a
// company document and a registry both write it.
func Digest(archive []byte) string {
	sum := sha256.Sum256(archive)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Write packs f. What it refuses, [Read] would refuse.
func Write(f Files) ([]byte, error) {
	if err := f.check(); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	// The header names no file and no time, or two packs of one module would
	// differ. The level is stated so that a new default can't change it.
	zip, err := gzip.NewWriterLevel(&out, gzip.BestCompression)
	if err != nil {
		return nil, fmt.Errorf("pack: %w", err)
	}
	archive := tar.NewWriter(zip)
	add := func(name string, body []byte) error {
		err := archive.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg, Name: name, Size: int64(len(body)), Mode: 0o644,
			ModTime: time.Unix(0, 0), Format: tar.FormatUSTAR,
		})
		if err == nil {
			_, err = archive.Write(body)
		}
		if err != nil {
			return fmt.Errorf("pack: %s: %w", name, err)
		}
		return nil
	}
	for _, p := range parts {
		if body := *p.held(&f); body != nil {
			if err := add(p.name, body); err != nil {
				return nil, err
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(f.Products)) {
		if err := add(module.ProductFile(name), f.Products[name]); err != nil {
			return nil, err
		}
	}
	if err := errors.Join(archive.Close(), zip.Close()); err != nil {
		return nil, fmt.Errorf("pack: %w", err)
	}
	if out.Len() > MaxArchive {
		return nil, tooLarge("the package", int64(out.Len()), MaxArchive)
	}
	return out.Bytes(), nil
}

// Read opens an archive whose digest the caller has already checked.
func Read(archive []byte) (Files, error) {
	if len(archive) > MaxArchive {
		return Files{}, tooLarge("the package", int64(len(archive)), MaxArchive)
	}
	packed := bytes.NewReader(archive)
	zip, err := gzip.NewReader(packed)
	if err != nil {
		return Files{}, fmt.Errorf("the package is not a gzipped tar: %w", err)
	}
	// One stream: a second one after it would be bytes nobody was shown.
	zip.Multistream(false)
	var f Files
	files := tar.NewReader(zip)
	for {
		header, err := files.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Files{}, fmt.Errorf("the package is not a gzipped tar: %w", err)
		}
		if err := f.take(header, files); err != nil {
			return Files{}, err
		}
	}
	if err := nothingAfter(zip, packed); err != nil {
		return Files{}, err
	}
	if err := f.check(); err != nil {
		return Files{}, err
	}
	return f, nil
}

// Open reads a package whole: its files, and the definition in them, which names its
// program's file from here on.
//
// THE TWO AGREE ON WHETHER THERE IS A PROGRAM. One the definition is silent about
// would be installed without a word to whoever agrees to the module.
func Open(archive []byte) (*module.Definition, Files, error) {
	files, err := Read(archive)
	if err != nil {
		return nil, Files{}, err
	}
	d, err := module.ParseAll(files.Definition, files.Products)
	switch {
	case err != nil && len(files.Products) > 0:
		return nil, Files{}, fmt.Errorf("its %s, or the file of a product where one is named:\n%w", Definition, err)
	case err != nil:
		return nil, Files{}, fmt.Errorf("its %s:\n%w", Definition, err)
	case d.Program != nil && files.Program == nil:
		return nil, Files{}, fmt.Errorf("its %s has a program, and the package holds no %s", Definition, Program)
	case d.Program == nil && files.Program != nil:
		return nil, Files{}, fmt.Errorf("the package holds %s, and its %s says nothing of a program: add program, with its protocol",
			Program, Definition)
	}
	if d.Program != nil {
		sum := sha256.Sum256(files.Program)
		for _, of := range slices.Concat([]*module.Definition{d}, d.Products) {
			if of.Program != nil {
				of.Program.SHA256 = hex.EncodeToString(sum[:])
			}
		}
	}
	return d, files, nil
}

// take reads one file of the archive into f, once its header is one a
// package may hold.
func (f *Files) take(header *tar.Header, body io.Reader) error {
	p, known := partNamed(header.Name)
	product, ofProduct := productNamed(header.Name)
	twice := f.Products[product] != nil
	switch {
	case ofProduct:
		p = part{name: header.Name, max: maxDefinition}
	case known:
		twice = *p.held(f) != nil
	default:
		return fmt.Errorf("the package holds %q, and a package holds only %s and its products' files (%s), with no folder around them",
			header.Name, words.And(names()), module.ProductFile("<name>"))
	}
	switch {
	case header.Typeflag != tar.TypeReg:
		return fmt.Errorf("%s in the package is a link or a special file; it must be the file itself", p.name)
	case twice:
		return fmt.Errorf("the package holds %s twice", p.name)
	case header.Size > p.max:
		return tooLarge(p.name, header.Size, p.max)
	case ofProduct && len(f.Products) == maxProducts:
		return tooMany()
	}
	data := make([]byte, header.Size)
	if _, err := io.ReadFull(body, data); err != nil {
		return fmt.Errorf("the package ends inside %s: %w", p.name, err)
	}
	if !ofProduct {
		*p.held(f) = data
		return nil
	}
	if f.Products == nil {
		f.Products = map[string][]byte{}
	}
	f.Products[product] = data
	return nil
}

func tooMany() error {
	return fmt.Errorf("the package holds more than %d products' files", maxProducts)
}

// productNamed is the product whose file a package has under this name, and false for
// any other file.
func productNamed(file string) (string, bool) {
	name := productIn(file)
	return name, module.IsName(name) && module.ProductFile(name) == file
}

func productIn(file string) string { return strings.TrimSuffix(path.Base(file), path.Ext(file)) }

// check is every rule about the files themselves, for both directions.
func (f *Files) check() error {
	for _, p := range parts {
		body := *p.held(f)
		switch {
		case body == nil && p.optional:
			continue
		case len(body) == 0:
			return fmt.Errorf("the package has no %s, or an empty one; add it beside %s", p.name, Definition)
		case int64(len(body)) > p.max:
			return tooLarge(p.name, int64(len(body)), p.max)
		}
		if wrong := p.check(body); wrong != "" {
			return fmt.Errorf("%s in the package %s", p.name, wrong)
		}
	}
	if len(f.Products) > maxProducts {
		return tooMany()
	}
	for _, name := range slices.Sorted(maps.Keys(f.Products)) {
		file, body := module.ProductFile(name), f.Products[name]
		switch wrong := text(body); {
		case !module.IsName(name):
			return fmt.Errorf("%s in the package has a name that is none: small letters, digits and single underscores", file)
		case len(body) == 0:
			return fmt.Errorf("%s in the package is empty", file)
		case len(body) > maxDefinition:
			return tooLarge(file, int64(len(body)), maxDefinition)
		case wrong != "":
			return fmt.Errorf("%s in the package %s", file, wrong)
		}
	}
	return nil
}

// nothingAfter refuses bytes behind the last file: in the tar, past the zeros
// that pad it, and behind the compressed stream. Padding past maxPadding is
// left unread, so it is refused as bytes that stand there still.
func nothingAfter(zip *gzip.Reader, packed *bytes.Reader) error {
	padding, err := io.ReadAll(io.LimitReader(zip, maxPadding))
	if err != nil {
		return fmt.Errorf("the package is damaged: %w", err)
	}
	if len(bytes.Trim(padding, "\x00")) > 0 || packed.Len() > 0 {
		return errors.New("the package holds more behind its last file; pack it again from its files alone")
	}
	return nil
}

func partNamed(name string) (part, bool) {
	for _, p := range parts {
		if p.name == name {
			return p, true
		}
	}
	return part{}, false
}

func names() []words.Said {
	out := make([]words.Said, 0, len(parts))
	for _, p := range parts {
		out = append(out, words.Said(p.name))
	}
	return out
}

func tooLarge(what string, size, most int64) error {
	return fmt.Errorf("%s is %d KB, and %d KB is the most", what, (size+1023)>>10, most>>10)
}

func text(body []byte) string {
	if !utf8.Valid(body) || strings.ContainsRune(string(body), 0) {
		return "is not UTF-8 text"
	}
	return ""
}

// licence accepts text that names itself, which a store's list shows of every module.
func licence(body []byte) string {
	if wrong := text(body); wrong != "" {
		return wrong
	}
	if (Files{Licence: body}).LicenceName() == "" {
		return "has no words in its first line"
	}
	return ""
}

// drawing accepts text whose one outer element is SVG's. What is in it is for whoever
// serves it to judge.
func drawing(body []byte) string {
	if wrong := text(body); wrong != "" {
		return wrong
	}
	read := xml.NewDecoder(bytes.NewReader(body))
	for {
		switch token, err := read.RawToken(); t := token.(type) {
		case xml.StartElement:
			if t.Name.Local == "svg" {
				return ""
			}
			return fmt.Sprintf("is no SVG: it begins with <%s>", t.Name.Local)
		case nil:
			if err != nil {
				return "is no SVG: it has no <svg>"
			}
		}
	}
}

// program accepts a core WebAssembly module, version 1. A component carries
// the same first four bytes and another version, and the engine runs none.
func program(body []byte) string {
	const magic = "\x00asm"
	switch {
	case !bytes.HasPrefix(body, []byte(magic)):
		return "is not a WebAssembly module"
	case !bytes.HasPrefix(body[len(magic):], []byte{1, 0, 0, 0}):
		return "is a WebAssembly component or a newer version, and the engine runs core modules: build it for WASI preview 1"
	}
	return ""
}
