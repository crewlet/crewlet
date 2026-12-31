package mailread

import (
	"archive/zip"
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"strings"
)

// How far the archives of one message are looked into. One that goes past a limit is
// [File.Closed].
const (
	// maxMembers is how many files may stand in them: ClamAV's own limit (MaxFiles). As many
	// names are read before the files themselves.
	maxMembers = 10_000
	// maxInside is how deep they may stand in one another. A table in a letter in an
	// archive that was packed once more stands three deep.
	maxInside = 4
	// maxUnpacked is what may be unpacked of them: as much as a message may come to, which
	// is what its other files come to at most. The first 4 KB are enough for most files. Only
	// one that holds others, or that can hide a script or a password further in, is unpacked
	// whole.
	maxUnpacked = MaxMessage
	// maxPath is how much of a file's path is looked at, from its end: what Windows takes
	// of one.
	maxPath = 260
	// zipTail is where the end of a zip's directory stands: behind it there is only a
	// remark of at most 64 KB (APPNOTE.TXT, section 4.3.16).
	zipTail = 22 + 1<<16 - 1
)

// The four bytes that stand in a zip before a file, before its entry in the directory,
// before the end of the directory, and before the first file of one cut in pieces.
const (
	zipLocal     = "PK\x03\x04"
	zipDirectory = "PK\x01\x02"
	zipEnd       = "PK\x05\x06"
	zipSpanned   = "PK\x07\x08"
)

func isZip(data []byte) bool {
	return bytes.HasPrefix(data, []byte(zipLocal)) || bytes.HasPrefix(data, []byte(zipEnd)) ||
		bytes.HasPrefix(data, []byte(zipSpanned))
}

// unzip looks through a zip that stands within depth others. An office file is one too.
func (r *reader) unzip(data []byte, depth int) verdict {
	v := verdict{kind: KindArchive, shown: "application/zip"}
	r.localNames(data, &v)
	// Its directory is read whole before the first file, so it is measured first.
	r.members += bytes.Count(data, []byte(zipDirectory))
	if depth >= maxInside || r.members > maxMembers {
		v.closed = true
		return v
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		v.closed = true
		return v
	}
	shown, macros := office(z)
	for _, f := range z.File {
		names := r.zipNames(f.Name, f.Extra)
		if !slices.ContainsFunc(names, func(name string) bool { return !strings.HasSuffix(name, "/") }) {
			continue // a folder
		}
		name := worstOf(names)
		inner := r.member(f, names, shown != "", depth)
		inner.worse(byEnding(ending(name)), "") // of one that can't be read nothing else is known
		if inner.holds == "" {
			inner.holds = shortName(name)
		}
		v.worse(inner.kind, inner.holds)
		v.closed, v.sealed = v.closed || inner.closed, v.sealed || inner.sealed
	}
	if macros {
		v.worse(KindMacros, "")
	}
	if shown != "" && v.kind != KindLockedArchive {
		v.shown = shown
		if v.kind == KindArchive {
			v.kind = KindDocument
		}
	}
	return v
}

// member judges one file of a zip, which stands within depth others. office is whether the
// zip is an office file, whose own parts nobody opens in a browser.
func (r *reader) member(f *zip.File, names []string, office bool, depth int) verdict {
	if f.Flags&1 != 0 {
		return verdict{kind: KindLockedArchive}
	}
	unread := verdict{kind: KindUnknown, closed: true}
	in, err := f.Open()
	if err != nil {
		return unread
	}
	defer in.Close()
	data, err := io.ReadAll(io.LimitReader(in, headForText))
	if err != nil {
		return unread
	}
	is := func(name string) bool {
		return slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, name) })
	}
	manifest := is("META-INF/manifest.xml")
	if manifest || isZip(data) || bytes.HasPrefix(data, []byte(oleHead)) || bytes.Contains(data, []byte(pdfHead)) ||
		!office && isNamed(names, "xml", "xsl", "xslt") ||
		(isText(data) || isPageFile(names, "")) && ofText(names, "", data).shown != "text/plain" {
		left := maxUnpacked - r.unpacked
		if left < 0 {
			return unread
		}
		whole, err := io.ReadAll(io.LimitReader(io.MultiReader(bytes.NewReader(data), in), int64(len(data)+left)+1))
		if r.unpacked += len(whole) - len(data); err != nil || r.unpacked > maxUnpacked {
			return unread
		}
		data = whole
	}
	v := r.judge(names, "", data, depth+1)
	for _, name := range names {
		low := "/" + strings.ToLower(strings.ReplaceAll(name, `\`, "/"))
		if strings.HasSuffix(low, "/vbaproject.bin") || strings.Contains(low, "/macrosheets/") {
			v.worse(KindMacros, "")
		}
	}
	if manifest && bytes.Contains(data, []byte("encryption-data")) { // LibreOffice's file with a password
		v.worse(KindLockedDocument, "")
	}
	return v
}

// localNames judges a zip by the names that stand before the files themselves. Some
// programs go by these and not by the directory, which need not name each of them.
func (r *reader) localNames(data []byte, v *verdict) {
	const head = 30 // bytes before the name, its length and that of the fields behind it the last (APPNOTE.TXT, section 4.3.7)
	for {
		n := bytes.Index(data, []byte(zipLocal))
		if n < 0 || len(data)-n < head {
			return
		}
		if r.locals++; r.locals > maxMembers {
			v.closed = true
			return
		}
		data = data[n:]
		size, more := int(binary.LittleEndian.Uint16(data[head-4:])), int(binary.LittleEndian.Uint16(data[head-2:]))
		end := min(len(data), head+size)
		name := worstOf(r.zipNames(string(data[head:end]), data[end:min(len(data), end+more)]))
		v.worse(byEnding(ending(name)), shortName(name))
		if data[6]&1 != 0 { // it needs a password, which the directory says as well if there is one
			v.worse(KindLockedArchive, shortName(name))
		}
		data = data[len(zipLocal):]
	}
}

// zipNames are what programs may call a file in a zip: the name as it is written, and the
// one in UTF-8 that may stand in the fields behind it (APPNOTE.TXT, section 4.6.9).
func (r *reader) zipNames(name string, fields []byte) (names []string) {
	all := readings(name)
	for len(fields) >= 4 {
		id, size := binary.LittleEndian.Uint16(fields), int(binary.LittleEndian.Uint16(fields[2:]))
		if fields = fields[4:]; size > len(fields) {
			break
		}
		if id == 0x7075 && size > 5 { // behind its version and a checksum of the other name
			all = append(all, readings(string(fields[5:size]))...)
			break
		}
		fields = fields[size:]
	}
	for _, name := range all {
		names = append(names, r.path(name[max(0, len(name)-maxPath):]))
	}
	return names
}

// The types of Microsoft's office files of today.
const (
	typeWord   = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	typeExcel  = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	typeSlides = "application/vnd.openxmlformats-officedocument.presentationml.presentation"
)

// office is the type of an office file or a book, or nothing for any other zip, and
// whether one of LibreOffice's has macros. Those of Microsoft's are found by their names.
func office(z *zip.Reader) (shown string, macros bool) {
	open, scripts := "", false
	for _, f := range z.File {
		// The case of a name does not count, and some programs write a path as Windows does.
		switch first, _, _ := strings.Cut(strings.ToLower(strings.ReplaceAll(f.Name, `\`, "/")), "/"); first {
		case "[content_types].xml":
			shown = cmp.Or(shown, "application/vnd.openxmlformats")
		case "word":
			shown = typeWord
		case "xl":
			shown = typeExcel
		case "ppt":
			shown = typeSlides
		case "basic", "scripts":
			scripts = true
		case "mimetype":
			open = openType(f)
		}
	}
	if open != "" {
		return open, scripts
	}
	return shown, false
}

// openType is the type that the file called mimetype gives an office file of LibreOffice's
// or a book, or nothing where it is neither.
func openType(f *zip.File) string {
	in, err := f.Open()
	if err != nil {
		return ""
	}
	defer in.Close()
	text, err := io.ReadAll(io.LimitReader(in, maxName))
	if err != nil {
		return ""
	}
	stated := string(text)
	if stated == "application/epub+zip" {
		return stated
	}
	document, ok := strings.CutPrefix(stated, "application/vnd.oasis.opendocument.")
	switch strings.TrimSuffix(document, "-template") { // no other words get into the copy as the type
	case "base", "chart", "database", "formula", "graphics", "image", "presentation", "spreadsheet", "text", "text-master",
		"text-web":
		if ok {
			return stated
		}
	}
	return ""
}
