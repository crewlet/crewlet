package pack_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/module/pack"
)

func whole() pack.Files {
	return pack.Files{
		Definition: []byte("format: 1\nname: tracker\n"),
		Program:    []byte("\x00asm\x01\x00\x00\x00 and its sections"),
		Logo:       []byte("<svg xmlns='http://www.w3.org/2000/svg'/>"),
		Readme:     []byte("# Tracker\n"),
		Licence:    []byte("MIT\n"),
	}
}

// entry is one file of an archive written by hand, as no honest writer would.
type entry struct {
	name string
	body string
	kind byte
	link string
	// states is a size the header claims in place of the body's own.
	states int64
}

func honest() []entry {
	f := whole()
	return []entry{
		{name: pack.Definition, body: string(f.Definition)},
		{name: pack.Logo, body: string(f.Logo)},
		{name: pack.Readme, body: string(f.Readme)},
		{name: pack.Licence, body: string(f.Licence)},
	}
}

func productFiles(n int) []entry {
	var out []entry
	for i := range n {
		out = append(out, entry{name: module.ProductFile(fmt.Sprintf("p%d", i)), body: "title: P\n"})
	}
	return out
}

func tarOf(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var out bytes.Buffer
	w := tar.NewWriter(&out)
	for _, e := range entries {
		h := &tar.Header{Typeflag: e.kind, Name: e.name, Size: int64(len(e.body)), Linkname: e.link, Mode: 0o644}
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if e.states != 0 {
			h.Size = e.states
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
		if e.states != 0 {
			// The body stops short of what the header claims, so the writer
			// can't close: the archive simply ends here.
			return out.Bytes()
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func zipped(t *testing.T, plain []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	if _, err := w.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestWhatIsPackedIsWhatIsRead(t *testing.T) {
	for name, files := range map[string]pack.Files{
		"with a program": whole(),
		"with products": func() pack.Files {
			f := whole()
			f.Products = map[string][]byte{"tracker_ads": []byte("title: Ads\n"), "tracker_mail": []byte("title: Mail\n")}
			return f
		}(),
		"a definition alone": func() pack.Files { f := whole(); f.Program = nil; return f }(),
	} {
		t.Run(name, func(t *testing.T) {
			archive, err := pack.Write(files)
			if err != nil {
				t.Fatal(err)
			}
			got, err := pack.Read(archive)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, files) {
				t.Errorf("read back %q, packed %q", got, files)
			}
		})
	}
}

// A digest is pinned in a company document, so an author who packs an
// unchanged module twice must not have published two.
func TestTheSameFilesPackToTheSameBytes(t *testing.T) {
	first, err := pack.Write(whole())
	if err != nil {
		t.Fatal(err)
	}
	second, err := pack.Write(whole())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Error("two packs of the same files differ")
	}
	zip, err := gzip.NewReader(bytes.NewReader(first))
	if err != nil {
		t.Fatal(err)
	}
	if zip.Name != "" || !zip.ModTime.IsZero() {
		t.Errorf("the compressed header names %q at %v, which no second pack repeats", zip.Name, zip.ModTime)
	}
	header, err := tar.NewReader(zip).Next()
	if err != nil {
		t.Fatal(err)
	}
	if header.ModTime.Unix() != 0 || header.Uname != "" || header.Uid != 0 {
		t.Errorf("a file carries its packer's time or name: %+v", header)
	}
}

func TestTheDigestIsOfTheArchivesOwnBytes(t *testing.T) {
	archive, err := pack.Write(whole())
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archive)
	if got, want := pack.Digest(archive), "sha256:"+hex.EncodeToString(sum[:]); got != want {
		t.Errorf("digest %s, want %s", got, want)
	}
}

// An archive made with plain tar and gzip is a package too: the padding tar
// adds is no stranger's data.
func TestAnArchiveMadeByHandIsRead(t *testing.T) {
	plain := append(tarOf(t, honest()...), make([]byte, 8<<10)...)
	files, err := pack.Read(zipped(t, plain))
	if err != nil {
		t.Fatal(err)
	}
	if files.Program != nil {
		t.Error("a package without a program reads as one with")
	}
}

func TestAnArchiveThatIsNoPackageIsRefused(t *testing.T) {
	with := func(extra ...entry) []byte { return zipped(t, tarOf(t, append(honest(), extra...)...)) }
	without := func(name string) []byte {
		var kept []entry
		for _, e := range honest() {
			if e.name != name {
				kept = append(kept, e)
			}
		}
		return zipped(t, tarOf(t, kept...))
	}
	good := with()
	for name, c := range map[string]struct {
		archive []byte
		says    string
	}{
		"no archive":               {[]byte("hello"), "not a gzipped tar"},
		"a gzip of something else": {zipped(t, bytes.Repeat([]byte("hello "), 200)), "not a gzipped tar"},
		"cut short":                {good[:len(good)/2], "unexpected EOF"},
		"a path outside":           {with(entry{name: "../../etc/passwd", body: "x"}), `"../../etc/passwd"`},
		"an absolute path":         {with(entry{name: "/module.wasm", body: "x"}), `"/module.wasm"`},
		"a folder":                 {with(entry{name: "docs/", kind: tar.TypeDir}), `"docs/"`},
		"a file it doesn't know":   {with(entry{name: "install.sh", body: "x"}), `"install.sh"`},
		"a link":                   {with(entry{name: pack.Program, kind: tar.TypeSymlink, link: "/etc/passwd"}), "is a link"},
		"a hard link":              {with(entry{name: pack.Program, kind: tar.TypeLink, link: pack.Definition}), "is a link"},
		"one name twice":           {with(entry{name: pack.Readme, body: "another"}), "README.md twice"},
		"a product twice":          {with(entry{name: "products/ads.yaml", body: "a: b"}, entry{name: "products/ads.yaml", body: "c: d"}), "products/ads.yaml twice"},
		"a product that is a link": {with(entry{name: "products/ads.yaml", kind: tar.TypeSymlink, link: "/etc/passwd"}), "products/ads.yaml in the package is a link"},
		"a product in capitals":    {with(entry{name: "products/Ads.yaml", body: "a: b"}), `"products/Ads.yaml"`},
		"a product in a folder":    {with(entry{name: "products/google/ads.yaml", body: "a: b"}), `"products/google/ads.yaml"`},
		"a product outside":        {with(entry{name: "products/../ads.yaml", body: "a: b"}), `"products/../ads.yaml"`},
		"another file of one":      {with(entry{name: "products/ads.md", body: "# Ads"}), `"products/ads.md"`},
		"the products' folder":     {with(entry{name: "products/", kind: tar.TypeDir}), `"products/"`},
		"an empty product":         {with(entry{name: "products/ads.yaml"}), "products/ads.yaml in the package is empty"},
		"too many products":        {with(productFiles(module.MaxProducts + 1)...), "more than 12 products' files"},
		"an empty file twice":      {with(entry{name: pack.Program}, entry{name: pack.Program, body: "x"}), "module.wasm twice"},
		"no definition":            {without(pack.Definition), "no module.yaml"},
		"no logo":                  {without(pack.Logo), "no logo.svg"},
		"no licence":               {without(pack.Licence), "no LICENSE"},
		"a licence without a name": {zipped(t, tarOf(t, append(honest()[:len(honest())-1], entry{name: pack.Licence, body: "\x1b\nMIT"})...)), "no words in its first line"},
		"an empty program":         {with(entry{name: pack.Program}), "no module.wasm, or an empty one"},
		"no program at all":        {with(entry{name: pack.Program, body: "#!/bin/sh"}), "not a WebAssembly module"},
		"a component":              {with(entry{name: pack.Program, body: "\x00asm\x0d\x00\x01\x00"}), "WASI preview 1"},
		"words that are not text":  {zipped(t, tarOf(t, append(honest()[1:], entry{name: pack.Definition, body: "\xff\xfe"})...)), "not UTF-8"},
		"bytes behind the files":   {zipped(t, append(tarOf(t, honest()...), "more"...)), "behind its last file"},
		"a second stream":          {append(bytes.Clone(good), good...), "behind its last file"},
		"bytes behind the stream":  {append(bytes.Clone(good), "more"...), "behind its last file"},
	} {
		t.Run(name, func(t *testing.T) {
			files, err := pack.Read(c.archive)
			if err == nil {
				t.Fatal("read as a package")
			}
			if !strings.Contains(err.Error(), c.says) {
				t.Errorf("says %q, want %q in it", err, c.says)
			}
			if !reflect.DeepEqual(files, pack.Files{}) {
				t.Error("a refused package still handed out files")
			}
		})
	}
}

// TestADefinitionAndItsPackageAgreeOnAProgram holds that nobody installs a program
// the page of its module says nothing about, nor a module whose tools ask a program
// that is not there.
func TestADefinitionAndItsPackageAgreeOnAProgram(t *testing.T) {
	with, err := os.ReadFile("../testdata/meter.yaml")
	if err != nil {
		t.Fatal(err)
	}
	without := []byte(moduletest.Desk)
	program := whole().Program
	for name, c := range map[string]struct {
		definition, program []byte
		says                string
	}{
		"both":                        {with, program, ""},
		"neither":                     {without, nil, ""},
		"a program nobody speaks of":  {without, program, "the package holds module.wasm, and its module.yaml says nothing of a program"},
		"a program that is not there": {with, nil, "its module.yaml has a program, and the package holds no module.wasm"},
		"a definition that is none":   {[]byte("format: 1\nname: tracker\n"), nil, "its module.yaml:\n"},
	} {
		t.Run(name, func(t *testing.T) {
			f := whole()
			f.Definition, f.Program = c.definition, c.program
			archive, err := pack.Write(f)
			if err != nil {
				t.Fatal(err)
			}
			d, files, err := pack.Open(archive)
			if c.says == "" {
				if err != nil || d == nil || !reflect.DeepEqual(files, f) || (d.Program != nil) != (c.program != nil) {
					t.Fatalf("opened as %+v, %v", d, err)
				}
				if sum := sha256.Sum256(program); d.Program != nil && d.Program.SHA256 != hex.EncodeToString(sum[:]) {
					t.Errorf("the definition names its program's file %q", d.Program.SHA256)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("says %v, want %q in it", err, c.says)
			}
			if d != nil || !reflect.DeepEqual(files, pack.Files{}) {
				t.Error("a refused package still handed something out")
			}
		})
	}
	if _, _, err := pack.Open([]byte("hello")); err == nil || !strings.Contains(err.Error(), "not a gzipped tar") {
		t.Errorf("what is no archive says %v", err)
	}
}

// A MODULE'S PRODUCTS ARE IN ITS ONE PACKAGE, each with its own file and all with the one
// program, read out of an archive or an author's folder alike.
func TestAModulesProductsAreOpenedWithIt(t *testing.T) {
	own, products := moduletest.Unbundled(moduletest.Suite())
	f := whole()
	f.Definition, f.Products = own, products
	archive, err := pack.Write(f)
	if err != nil {
		t.Fatal(err)
	}
	d, files, err := pack.Open(archive)
	if err != nil || !reflect.DeepEqual(files, f) {
		t.Fatalf("opened as %+v (%v)", d, err)
	}
	sum := sha256.Sum256(f.Program)
	mail, ads := d.Product("suite_mail"), d.Product("suite_ads")
	if want := hex.EncodeToString(sum[:]); d.Program.SHA256 != want || mail.Program.SHA256 != want || ads.Program != nil {
		t.Errorf("the module's program is %s, and its products' %+v and %+v", d.Program.SHA256, mail.Program, ads.Program)
	}
	dir := fstest.MapFS{"products/README.md": {Data: []byte("# How these are written")}}
	for name, body := range map[string][]byte{pack.Definition: own, pack.Program: f.Program, pack.Logo: f.Logo, pack.Readme: f.Readme, pack.Licence: f.Licence} {
		dir[name] = &fstest.MapFile{Data: body}
	}
	for name, body := range products {
		dir[module.ProductFile(name)] = &fstest.MapFile{Data: body}
	}
	if held, err := pack.Folder(dir); err != nil || !reflect.DeepEqual(held, f) {
		t.Errorf("its author's folder holds %d products (%v)", len(held.Products), err)
	}
	delete(dir, pack.Logo)
	delete(dir, pack.Licence)
	dir[pack.Definition] = &fstest.MapFile{Data: bytes.Replace(own, []byte("category: "), []byte("categorie: "), 1)}
	if _, err := pack.Folder(dir); err == nil || !strings.HasPrefix(err.Error(), "the folder has no logo.svg and LICENSE, which every module needs. In its module.yaml:\n") ||
		!strings.Contains(err.Error(), "categorie is not a key") {
		t.Errorf("a folder that lacks two files, and whose definition is wrong: %v", err)
	}
	delete(f.Products, "suite_ads")
	if archive, err = pack.Write(f); err != nil {
		t.Fatal(err)
	}
	if _, _, err = pack.Open(archive); err == nil || !strings.Contains(err.Error(), "products/suite_ads.yaml") {
		t.Errorf("a product whose file was left out: %v", err)
	}
}

// The bound is judged on the header, so a small archive that claims a huge
// file is refused for its size and not after its bytes were made room for.
func TestAFilePastItsBoundIsRefusedBeforeItIsRead(t *testing.T) {
	_, err := pack.Read(zipped(t, tarOf(t, entry{name: pack.Program, body: "\x00asm", states: 1 << 40})))
	if err == nil || !strings.Contains(err.Error(), "65536 KB is the most") {
		t.Errorf("a program of a terabyte: %v", err)
	}
	if _, err := pack.Read(make([]byte, pack.MaxArchive+1)); err == nil || !strings.Contains(err.Error(), "32768 KB is the most") {
		t.Errorf("an archive past its bound: %v", err)
	}
}

// Zeros compress a thousandfold: what follows the files is read to a bound,
// never to its end.
func TestEndlessPaddingIsRefused(t *testing.T) {
	plain := append(tarOf(t, honest()...), make([]byte, 4<<20)...)
	if _, err := pack.Read(zipped(t, plain)); err == nil || !strings.Contains(err.Error(), "behind its last file") {
		t.Errorf("4 MB of zeros behind the files: %v", err)
	}
}

// An author learns of a bad package when packing it, not from whoever
// installs it.
func TestPackingRefusesWhatReadingWould(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*pack.Files)
		says   string
	}{
		"no definition":         {func(f *pack.Files) { f.Definition = nil }, "no module.yaml"},
		"an empty readme":       {func(f *pack.Files) { f.Readme = []byte{} }, "no README.md"},
		"an empty program":      {func(f *pack.Files) { f.Program = []byte{} }, "no module.wasm"},
		"a logo that is a PNG":  {func(f *pack.Files) { f.Logo = []byte("\x89PNG\r\n\x1a\n\x00") }, "not UTF-8"},
		"a logo of words":       {func(f *pack.Files) { f.Logo = []byte("a logo") }, "logo.svg in the package is no SVG: it has no <svg>"},
		"a logo that is a page": {func(f *pack.Files) { f.Logo = []byte("<!-- drawn --><html><svg/></html>") }, "is no SVG: it begins with <html>"},
		"a long definition":     {func(f *pack.Files) { f.Definition = bytes.Repeat([]byte("a"), 256<<10+1) }, "is 257 KB, and 256 KB is the most"},
		"a long product": {func(f *pack.Files) { f.Products = map[string][]byte{"ads": bytes.Repeat([]byte("a"), 256<<10+1)} },
			"products/ads.yaml is 257 KB, and 256 KB is the most"},
		"a product named otherwise": {func(f *pack.Files) { f.Products = map[string][]byte{"my-ads": []byte("a: b")} },
			"products/my-ads.yaml in the package has a name that is none"},
		"too many products": {func(f *pack.Files) {
			f.Products = map[string][]byte{}
			for i := range module.MaxProducts + 1 {
				f.Products[fmt.Sprintf("p%d", i)] = []byte("a: b")
			}
		}, "more than 12 products' files"},
	} {
		t.Run(name, func(t *testing.T) {
			f := whole()
			c.change(&f)
			if _, err := pack.Write(f); err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("says %v, want %q in it", err, c.says)
			}
		})
	}
}
