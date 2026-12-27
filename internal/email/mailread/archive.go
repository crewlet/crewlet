package mailread

import (
	"archive/zip"
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"io"
	"strings"
)

// How far the archives of one message are looked into. One that goes past a limit is
// [File.Closed].
const (
	// maxMembers is how many files may stand in them: ClamAV's own limit (MaxFiles).
	maxMembers = 10_000
	// maxInside is how deep they may stand in one another. A table in a letter in an
	// archive that was packed once more stands three deep.
	maxInside = 4
	// maxUnpacked is what may be unpacked of them: twice what a message may come to. The
	// first 4 KB are enough for most files. Only one that holds others, or that can hide a
	// script or a password further in, is unpacked whole.
	maxUnpacked = 2 * MaxMessage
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
	for _, f := range z.File {
		if strings.HasSuffix(f.Name, "/") {
			continue
		}
		path := r.path(f.Name[max(0, len(f.Name)-maxPath):])
		inner := r.member(f, path, depth)
		inner.worse(byEnding(ending(path)), "") // of one that can't be read nothing else is known
		if inner.holds == "" {
			inner.holds = shortName(path)
		}
		v.worse(inner.kind, inner.holds)
		v.closed = v.closed || inner.closed
	}
	shown, macros := office(z)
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

// member judges one file of a zip, which stands within depth others.
func (r *reader) member(f *zip.File, path string, depth int) verdict {
	if f.Flags&1 != 0 {
		return verdict{kind: KindLockedArchive}
	}
	unread := verdict{kind: KindUnknown, closed: true}
	in, err := f.Open()
	if err != nil {
		return unread
	}
	defer in.Close()
	names, manifest := []string{path}, strings.EqualFold(path, "META-INF/manifest.xml")
	data, err := io.ReadAll(io.LimitReader(in, headForText))
	if err != nil {
		return unread
	}
	if manifest || isZip(data) || bytes.HasPrefix(data, []byte(oleHead)) || bytes.Contains(data, []byte(pdfHead)) ||
		(isText(data) || isPageFile(names, "")) && ofText(names, "", data).shown != "text/plain" {
		rest, err := io.ReadAll(io.LimitReader(in, int64(maxUnpacked-r.unpacked)+1))
		if r.unpacked += len(rest); err != nil || r.unpacked > maxUnpacked {
			return unread
		}
		data = append(data, rest...)
	}
	v := r.judge(names, "", data, depth+1)
	low := "/" + strings.ToLower(strings.ReplaceAll(path, `\`, "/"))
	if strings.HasSuffix(low, "/vbaproject.bin") || strings.Contains(low, "/macrosheets/") {
		v.worse(KindMacros, "")
	}
	if manifest && bytes.Contains(data, []byte("encryption-data")) { // LibreOffice's file with a password
		v.worse(KindLockedDocument, "")
	}
	return v
}

// localNames judges a zip by the names that stand before the files themselves. Some
// programs go by these and not by the directory, which need not name each of them.
func (r *reader) localNames(data []byte, v *verdict) {
	for range maxMembers {
		n := bytes.Index(data, []byte(zipLocal))
		if n < 0 {
			return
		}
		data = data[n:]
		if len(data) < 30 { // what stands before the name (APPNOTE.TXT, section 4.3.7)
			return
		}
		name := data[30:]
		name = name[:min(len(name), int(binary.LittleEndian.Uint16(data[26:])))]
		path := r.path(string(name[max(0, len(name)-maxPath):]))
		v.worse(byEnding(ending(path)), shortName(path))
		data = data[len(zipLocal):]
	}
	v.closed = true
}

// office is the type of an office file or a book, or nothing for any other zip, and
// whether one of LibreOffice's has macros. Those of Microsoft's are found by their names.
func office(z *zip.Reader) (shown string, macros bool) {
	const microsoft = "application/vnd.openxmlformats-officedocument."
	open, scripts := "", false
	for _, f := range z.File {
		switch first, _, _ := strings.Cut(f.Name, "/"); first {
		case "[Content_Types].xml":
			shown = cmp.Or(shown, "application/vnd.openxmlformats")
		case "word":
			shown = microsoft + "wordprocessingml.document"
		case "xl":
			shown = microsoft + "spreadsheetml.sheet"
		case "ppt":
			shown = microsoft + "presentationml.presentation"
		case "Basic", "Scripts":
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
