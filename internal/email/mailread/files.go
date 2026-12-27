package mailread

import (
	"bytes"
	"slices"
	"strings"

	"golang.org/x/net/html"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// verdict is what a file turned out to be. Its fields are those of a [File].
type verdict struct {
	kind   Kind
	shown  string
	holds  string
	closed bool
	sealed bool
}

// worse makes v of a kind that a file inside it is, where that is a worse one. Without a
// name it is v itself that is of that kind.
func (v *verdict) worse(kind Kind, name string) {
	if rank(kind) > rank(v.kind) {
		v.kind, v.holds = kind, name
	}
}

// rank orders the kinds by what opening such a file can do.
func rank(k Kind) int {
	switch k {
	case KindProgram:
		return 5
	case KindScript:
		return 4
	case KindMacros:
		return 3
	case KindLockedArchive:
		return 2
	case KindLockedDocument:
		return 1
	default:
		return 0
	}
}

// judge says what a file is that goes by names, is stated to be of a type, and stands
// within depth archives. Any of its names may be the one it is opened by.
func (r *reader) judge(names []string, stated string, data []byte, depth int) verdict {
	v := r.byContent(names, stated, data, depth)
	v.sealed = v.sealed || slices.Contains(locking, v.shown)
	if !isZip(data) && bytes.Contains(data[max(0, len(data)-zipTail):], []byte(zipEnd)) {
		// A zip may stand behind anything, since its directory is looked for from the end.
		inner := r.unzip(data, depth)
		v.worse(inner.kind, inner.holds)
		v.sealed = v.sealed || inner.sealed
	}
	for _, name := range names {
		if v.kind != KindArchive && rank(v.kind) == 0 && !isZip(data) && isArchive(ending(name)) {
			v.kind, v.closed, v.sealed = KindArchive, true, true
		}
		v.worse(byEnding(ending(name)), "")
	}
	v.worse(byType(stated), "")
	return v
}

// worstOf is which of the names of a file says the worst of it, or the first of them.
func worstOf(names []string) (worst string) {
	most := -1
	for _, name := range names {
		if bad := rank(byEnding(ending(name))); bad > most {
			worst, most = name, bad
		}
	}
	return worst
}

// baseName is a name without the path before it, as either kind of system writes one.
func baseName(name string) string {
	return name[strings.LastIndexAny(name, `/\`)+1:]
}

// ending is what stands behind the last dot of a name, in lower case. Windows drops the
// dots and blanks at a name's end, so they are not part of it.
func ending(name string) string {
	name = strings.TrimRight(baseName(name), ". ")
	if dot := strings.LastIndexByte(name, '.'); dot >= 0 {
		return strings.ToLower(name[dot+1:])
	}
	return ""
}

// byEnding is what a file is that a computer runs when it is opened, by the ending of its
// name, and no kind for any other. They are the endings that Gmail and Outlook refuse
// (support.google.com/mail/answer/6590 and Microsoft's "Blocked attachments in Outlook", 27
// December 2026), and their like on a Mac and on Linux. Left out are certificates (cer, crt,
// der), stores of mail (pst), pages (asp, aspx, mht, mhtml), playlists (asx) and what a
// program leaves behind (tmp), which start nothing by themselves, and archives and disks,
// which are known by what is in them.
func byEnding(end string) Kind {
	switch end {
	case "apk", "app", "appcontent-ms", "appimage", "application", "appref-ms", "appx", "appxbundle", "bgi", "chm", "class",
		"cnt", "com", "cpl", "deb", "desktop", "diagcab", "diagcfg", "diagpkg", "dll", "dylib", "ex", "ex_", "exe", "fxp",
		"gadget", "grp", "hlp", "hpj", "its", "jar", "jnlp", "lib", "library-ms", "lnk", "mcf", "msc", "msi", "msix",
		"msixbundle", "msp", "mst", "msu", "ocx", "osd", "pcd", "pif", "pkg", "prg", "printerexport", "reg", "rpm", "run",
		"scf", "scr", "search-ms", "settingcontent-ms", "shs", "so", "sys", "theme", "themepack", "udl", "url", "vsw", "vxd",
		"webloc", "webpnp", "website", "xbap", "xll", "xnk":
		return KindProgram
	case "applescript", "bas", "bash", "bat", "cdxml", "cmd", "command", "csh", "hta", "htc", "inf", "ins", "isp", "js", "jse",
		"ksh", "mjs", "msh", "msh1", "msh1xml", "msh2", "msh2xml", "mshxml", "nsh", "ops", "pl", "plg", "prf", "ps1", "ps1xml",
		"ps2", "ps2xml", "psc1", "psc2", "psd1", "psdm1", "psm1", "pssc", "py", "pyc", "pyo", "pyw", "pyz", "pyzw", "scpt",
		"sct", "sh", "shb", "vb", "vbe", "vbp", "vbs", "ws", "wsb", "wsc", "wsf", "wsh", "zsh":
		return KindScript
	case "accda", "accde", "accdr", "ade", "adp", "mad", "maf", "mag", "mam", "maq", "mar", "mas", "mat", "mau", "mav", "maw",
		"mda", "mdb", "mde", "mdt", "mdw", "mdz", "vsmacros":
		return KindMacros // a database of Access, or a piece of one
	}
	return ""
}

// byType is what [byEnding] is for the type that the message states, which decides on some
// systems which program opens a file.
func byType(stated string) Kind {
	switch stated {
	case "application/java-archive", "application/vnd.android.package-archive", "application/vnd.debian.binary-package",
		"application/vnd.microsoft.portable-executable", "application/x-dosexec", "application/x-ms-installer",
		"application/x-ms-shortcut", "application/x-msdos-program", "application/x-msdownload", "application/x-msi":
		return KindProgram
	case "application/hta", "application/javascript", "application/x-bat", "application/x-javascript",
		"application/x-powershell", "application/x-sh", "application/x-shellscript", "text/javascript", "text/vbscript",
		"text/x-python", "text/x-shellscript":
		return KindScript
	}
	return ""
}

// isArchive is whether a name with this ending is one of an archive or of a whole disk. What
// opens such a file goes by its name, or looks for its beginning further in, so one whose
// first bytes show something else could not be looked through.
func isArchive(end string) bool {
	switch end {
	case "7z", "ace", "arj", "bz2", "cab", "cpio", "dmg", "gz", "img", "iso", "lha", "lzh", "rar", "tar", "tbz", "tgz", "txz",
		"vhd", "vhdx", "wim", "xz", "z", "zip", "zipx", "zst":
		return true
	}
	return false
}

// locking are the archives that may have a password, which only somebody who opens them sees.
var locking = []string{
	"application/x-7z-compressed", "application/vnd.rar", "application/x-arj", "application/x-ace-compressed", "application/x-vhdx",
}

// signature is the bytes that every file of a type has at one place.
type signature struct {
	at     int
	bytes  string
	kind   Kind
	shown  string
	closed bool
}

// signatures are the types that are known by such bytes. One stands before another whose
// bytes it holds.
var signatures = []signature{
	{0, "\x89PNG\r\n\x1a\n", KindPicture, "image/png", false},
	{0, "\xff\xd8\xff", KindPicture, "image/jpeg", false},
	{0, "GIF8", KindPicture, "image/gif", false},
	{8, "WEBP", KindPicture, "image/webp", false},
	{0, "II*\x00", KindPicture, "image/tiff", false},
	{0, "MM\x00*", KindPicture, "image/tiff", false},
	{0, "\x00\x00\x01\x00", KindPicture, "image/vnd.microsoft.icon", false},
	{0, "BM", KindPicture, "image/bmp", false},
	{0, "8BPS", KindPicture, "image/vnd.adobe.photoshop", false},
	{0, "\xd7\xcd\xc6\x9a", KindPicture, "image/wmf", false},
	{40, " EMF", KindPicture, "image/emf", false},
	{4, "ftyphei", KindPicture, "image/heic", false},
	{4, "ftypmif1", KindPicture, "image/heif", false},
	{4, "ftypavif", KindPicture, "image/avif", false},
	{0, "MZ", KindProgram, "application/vnd.microsoft.portable-executable", false},
	{0, "\x7fELF", KindProgram, "application/x-elf", false},
	{0, "\xfe\xed\xfa\xce", KindProgram, "application/x-mach-binary", false},
	{0, "\xfe\xed\xfa\xcf", KindProgram, "application/x-mach-binary", false},
	{0, "\xce\xfa\xed\xfe", KindProgram, "application/x-mach-binary", false},
	{0, "\xcf\xfa\xed\xfe", KindProgram, "application/x-mach-binary", false},
	{0, "\xca\xfe\xba\xbe", KindProgram, "application/java-vm", false},
	{0, "dex\n", KindProgram, "application/vnd.android.dex", false},
	{0, "\x00asm", KindProgram, "application/wasm", false},
	{0, "L\x00\x00\x00\x01\x14\x02\x00", KindProgram, "application/x-ms-shortcut", false},
	{0, "ITSF", KindProgram, "application/vnd.ms-htmlhelp", false},
	{0, "!<arch>\n", KindProgram, "application/x-archive", false},
	{0, "\xed\xab\xee\xdb", KindProgram, "application/x-rpm", false},
	{0, "xar!", KindProgram, "application/x-xar", false},
	{0, "\x1f\x8b", KindArchive, "application/gzip", true},
	{4, "1AY&SY", KindArchive, "application/x-bzip2", true},
	{0, "\xfd7zXZ\x00", KindArchive, "application/x-xz", true},
	{0, "\x28\xb5\x2f\xfd", KindArchive, "application/zstd", true},
	{0, "7z\xbc\xaf\x27\x1c", KindArchive, "application/x-7z-compressed", true},
	{0, "Rar!\x1a\x07", KindArchive, "application/vnd.rar", true},
	{0, "MSCF", KindArchive, "application/vnd.ms-cab-compressed", true},
	{257, "ustar", KindArchive, "application/x-tar", true},
	{2, "-lh", KindArchive, "application/x-lzh-compressed", true},
	{0, "\x60\xea", KindArchive, "application/x-arj", true},
	{7, "**ACE**", KindArchive, "application/x-ace-compressed", true},
	{0x8001, "CD001", KindArchive, "application/x-iso9660-image", true},
	{0, "vhdxfile", KindArchive, "application/x-vhdx", true},
	{0, "\x78\x9f\x3e\x22", KindArchive, "application/ms-tnef", true},                    // winmail.dat, Outlook's own
	{0, "\xe4\x52\x5c\x7b\x8c\xd8\xa7\x4d", KindDocument, "application/msonenote", true}, // which holds files
	{4, "Standard Jet DB", KindMacros, "application/vnd.ms-access", false},               // nobody can tell from outside
	{4, "Standard ACE DB", KindMacros, "application/vnd.ms-access", false},               // which of them has none
	{0, "SQLite format 3\x00", KindUnknown, "application/vnd.sqlite3", false},
	{0, "ID3", KindUnknown, "audio/mpeg", false},
	{0, "\xff\xfb", KindUnknown, "audio/mpeg", false},
	{0, "#!AMR", KindUnknown, "audio/amr", false},
	{0, "OggS", KindUnknown, "audio/ogg", false},
	{0, "fLaC", KindUnknown, "audio/flac", false},
	{8, "WAVE", KindUnknown, "audio/wav", false},
	{8, "AVI ", KindUnknown, "video/x-msvideo", false},
	{4, "ftyp", KindUnknown, "video/mp4", false},
	{0, "\x1a\x45\xdf\xa3", KindUnknown, "video/webm", false},
}

// The beginnings of the formats that hold others.
const (
	oleHead = "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1" // the office files of before 2007
	pdfHead = "%PDF-"
)

// The numbers of what a message in S/MIME can hold (RFC 5652): the text itself, one in a
// signature, and one that is encrypted.
const (
	cmsData      = "\x2a\x86\x48\x86\xf7\x0d\x01\x07\x01"
	cmsSigned    = "\x2a\x86\x48\x86\xf7\x0d\x01\x07\x02"
	cmsEnveloped = "\x2a\x86\x48\x86\xf7\x0d\x01\x07\x03"
)

// bySignature is what data is by the bytes that it has from the place from on.
func bySignature(data []byte, from int) (verdict, bool) {
	for _, s := range signatures {
		if s.at >= from && len(data) > s.at && bytes.HasPrefix(data[s.at:], []byte(s.bytes)) {
			return verdict{kind: s.kind, shown: s.shown, closed: s.closed}, true
		}
	}
	return verdict{}, false
}

// byContent is what data is by its bytes.
func (r *reader) byContent(names []string, stated string, data []byte, depth int) verdict {
	head := data[:min(len(data), 1024)]
	outer := head[:min(len(head), 64)] // which says what a file of S/MIME is
	switch {
	case isZip(data):
		return r.unzip(data, depth)
	case bytes.HasPrefix(head, []byte(oleHead)):
		return ofOLE(data)
	case bytes.Contains(head, []byte(pdfHead)): // which programs look for in as many bytes
		if bytes.Contains(data, []byte("/Encrypt")) {
			return verdict{kind: KindLockedDocument, shown: "application/pdf"}
		}
		return verdict{kind: KindDocument, shown: "application/pdf"}
	case bytes.HasPrefix(head, []byte(`{\rt`)):
		return verdict{kind: KindDocument, shown: "application/rtf"}
	case bytes.HasPrefix(head, []byte("%!PS")):
		return verdict{kind: KindDocument, shown: "application/postscript"}
	case bytes.Contains(outer, []byte(cmsEnveloped)):
		return verdict{kind: KindLockedDocument, shown: "application/pkcs7-mime"}
	case bytes.Contains(outer, []byte(cmsSigned)):
		// A whole message can stand in its signature. In one that stands apart the sequence
		// that would hold it ends with the number: it is eleven bytes long, or ends with two
		// zeros.
		apart := bytes.Contains(head, []byte("\x30\x0b\x06\x09"+cmsData)) || bytes.Contains(head, []byte(cmsData+"\x00\x00"))
		if apart && !isNamed(names, "p7m") {
			return verdict{kind: KindUnknown, shown: "application/pkcs7-signature"}
		}
		return verdict{kind: KindMessage, shown: "application/pkcs7-mime", closed: true}
	}
	// A disk and an archive begin with whatever they like, also with 4 KB of text.
	if v, ok := bySignature(data, 100); ok {
		return v
	}
	if isText(data) || isPageFile(names, stated) || isDrawingFile(names, stated) {
		return ofText(names, stated, data)
	}
	if v, ok := bySignature(data, 0); ok {
		return v
	}
	return verdict{kind: KindUnknown}
}

// ofOLE is what an office file of before 2007 is. It is a small disk, whose directory
// names what is in it in UTF-16, in letters whose case does not count.
func ofOLE(data []byte) verdict {
	low := lower(data)
	has := func(name string) bool {
		return bytes.Contains(low, []byte(strings.Join(strings.Split(strings.ToLower(name), ""), "\x00")))
	}
	v := verdict{kind: KindDocument}
	switch {
	case has("__properties_version1"):
		v.kind, v.shown, v.closed = KindMessage, "application/vnd.ms-outlook", true
	case has("EncryptedPackage"): // a newer office file with a password
		v.kind, v.shown = KindLockedDocument, "application/x-ole-storage"
	case has("WordDocument"):
		v.shown = "application/msword"
	case has("Workbook"):
		v.shown = "application/vnd.ms-excel"
	case has("PowerPoint Document"):
		v.shown = "application/vnd.ms-powerpoint"
	default:
		v.kind, v.shown = KindUnknown, "application/x-ole-storage"
	}
	if has("_VBA_PROJECT") {
		v.kind = KindMacros
	}
	// The class of an installer: 000C1084-0000-0000-C000-000000000046.
	if bytes.Contains(data, []byte("\x84\x10\x0c\x00\x00\x00\x00\x00\xc0\x00\x00\x00\x00\x00\x00\x46")) {
		v.kind, v.shown = KindProgram, "application/x-msi"
	}
	return v
}

// The byte order marks of the character sets that write one.
const (
	markUTF8    = "\xef\xbb\xbf"
	markLittle  = "\xff\xfe"
	markBig     = "\xfe\xff"
	headForText = 4096
)

// isText is whether data is text in some character set: nothing in its first 4 KB, which
// is a page of it, is a byte that no text has.
func isText(data []byte) bool {
	head := data[:min(len(data), headForText)]
	if bytes.HasPrefix(head, []byte(markLittle)) || bytes.HasPrefix(head, []byte(markBig)) {
		return true
	}
	return !bytes.ContainsFunc(head, func(c rune) bool {
		return c < ' ' && !strings.ContainsRune("\t\n\f\r\x1b", c) || c == 0x7f
	})
}

// isPageFile and isDrawingFile are whether a browser opens a file as a page or as an SVG
// drawing, whatever stands in it.
func isPageFile(names []string, stated string) bool {
	return stated == "text/html" || stated == "application/xhtml+xml" ||
		isNamed(names, "htm", "html", "xhtml", "xht", "shtml", "mht", "mhtml")
}

func isDrawingFile(names []string, stated string) bool {
	return stated == "image/svg+xml" || isNamed(names, "svg")
}

// isNamed is whether one of names ends as one of ends says.
func isNamed(names []string, ends ...string) bool {
	return slices.ContainsFunc(names, func(name string) bool { return slices.Contains(ends, ending(name)) })
}

// ofText is what a text is that goes by names and is stated to be of a type.
func ofText(names []string, stated string, data []byte) verdict {
	if !bytes.HasPrefix(data, []byte(markUTF8)) && len(data) > 0 && data[0] >= 0xfe {
		data = []byte(decode("", data)) // UTF-16
	}
	head := lower(data[:min(len(data), 1024)])
	head = bytes.TrimLeft(bytes.TrimPrefix(head, []byte(markUTF8)), " \t\r\n")
	begins := func(with ...string) bool {
		return slices.ContainsFunc(with, func(w string) bool { return bytes.HasPrefix(head, []byte(w)) })
	}
	// as is what a text is that a browser opens as this type.
	as := func(kind Kind, shown string) verdict {
		if hasScript(data) {
			kind = KindScript
		}
		return verdict{kind: kind, shown: shown}
	}
	switch {
	case bytes.Contains(data, []byte("QWN0aXZlTWltZQ")):
		// ActiveMime in base64, with which the macros begin in a Word file that is saved
		// as a page.
		return verdict{kind: KindMacros, shown: "text/plain"}
	case begins("#!"):
		return verdict{kind: KindScript, shown: "text/x-shellscript"}
	case isDrawingFile(names, stated) || begins("<svg") ||
		begins("<?xml", "<!doctype svg") && bytes.Contains(head, []byte("<svg")):
		return as(KindPicture, "image/svg+xml")
	case isPageFile(names, stated) || begins("<!doctype html", "<html", "<head", "<body", "<script", "<meta") ||
		bytes.Contains(head, []byte("<html")) || begins("<?xml") && bytes.Contains(data, []byte("w3.org/1999/xhtml")):
		v := as(KindDocument, "text/html")
		v.closed = isNamed(names, "mht", "mhtml") // whose parts are encoded
		return v
	case begins("<") && isActive(data) && hasScript(data):
		return verdict{kind: KindScript, shown: "text/xml"}
	case begins("-----begin pgp message-----"):
		return verdict{kind: KindLockedDocument, shown: "application/pgp-encrypted"}
	case begins("begin:vcalendar"):
		return verdict{kind: KindText, shown: "text/calendar"}
	case begins("begin:vcard"):
		return verdict{kind: KindText, shown: "text/vcard"}
	}
	return verdict{kind: KindText, shown: "text/plain"}
}

// isActive is whether a browser that opens this XML runs a script in it: where it names the
// elements of pages or of drawings, or declares something that may name them.
func isActive(xml []byte) bool {
	text := html.UnescapeString(string(xml))
	return strings.Contains(text, "w3.org/1999/xhtml") || strings.Contains(text, "w3.org/2000/svg") || strings.Contains(text, "<!ENTITY")
}

// hasScript is whether a page or a drawing has a script in it. It looks for what one begins
// with, wherever that stands, also written as numbers and names: a page can stand in an
// attribute of another one, and hold a third in the same way. One that has more to read behind
// the fourth counts as a script.
func hasScript(page []byte) bool {
	text := strings.ReplaceAll(string(page), "\x00", "") // UTF-16 that does not say so has them
	for range 4 {
		read := html.UnescapeString(text)
		if runs(lower([]byte(read))) {
			return true
		}
		if read == text || !strings.Contains(strings.ToLower(read), "srcdoc") {
			return false
		}
		text = read
	}
	return true
}

// runs is whether a page in lower case, with nothing in it written as a number or a name,
// has an element with a script, an attribute that runs one, or an address that is one or
// holds a page.
func runs(page []byte) bool {
	has := func(text string) bool { return bytes.Contains(page, []byte(text)) }
	if hasEvent(page) {
		return true
	}
	// Line ends and tabs in an address are passed over.
	page = slices.DeleteFunc(page, func(c byte) bool { return c == '\t' || c == '\r' || c == '\n' })
	if has("<script") || has(":script") || has("javascript:") || has("vbscript:") {
		return true
	}
	// In a frame a drawing runs its scripts, and in a picture it does not.
	framed := has("<iframe") || has("<frame") || has("<object") || has("<embed")
	for rest := page; ; {
		var ok bool
		if _, rest, ok = bytes.Cut(rest, []byte("data:")); !ok {
			return false
		}
		rest = bytes.TrimLeft(rest, " ")
		end := 0
		for end < len(rest) && (isNameByte(rest[end]) || strings.IndexByte("/+.", rest[end]) >= 0) {
			end++
		}
		kind := rest[:end]
		_, minor, _ := bytes.Cut(kind, []byte("/"))
		if bytes.Contains(minor, []byte("html")) || bytes.Contains(minor, []byte("xsl")) ||
			bytes.Contains(minor, []byte("xml")) && (framed || string(kind) != "image/svg+xml") {
			return true
		}
	}
}

// lower is data with the letters of ASCII in lower case. No other character becomes one of
// them, as a K for kelvin would.
func lower(data []byte) []byte {
	low := make([]byte, len(data))
	for i, c := range data {
		if low[i] = c; 'A' <= c && c <= 'Z' {
			low[i] |= 0x20
		}
	}
	return low
}

// onWords are the words that begin like the name of an attribute that runs a script, and
// are none. The longest is "online".
var onWords = []string{"on", "once", "one", "ones", "online", "only", "onto"}

// hasEvent is whether a page in lower case has an attribute that runs a script. The names of
// those begin with "on". Browsers get new ones every year, so they are told by the few words
// that begin so and are none ([onWords]).
func hasEvent(page []byte) bool {
	const blanks = " \t\r\n\f"
	for at := 0; ; {
		n := bytes.Index(page[at:], []byte("on"))
		if n < 0 {
			return false
		}
		from := at + n
		for at = from + 2; at < len(page) && 'a' <= page[at] && page[at] <= 'z'; {
			at++
		}
		if from == 0 || !strings.ContainsRune(blanks+"/\"'", rune(page[from-1])) ||
			!bytes.HasPrefix(bytes.TrimLeft(page[at:], blanks), []byte("=")) {
			continue
		}
		if at-from > len("online") || !slices.Contains(onWords, string(page[from:at])) {
			return true
		}
	}
}

// decode is text of a character set in UTF-8, without a byte order mark. The mark says
// more than the name, and text in a set with a wrong name is most likely UTF-8.
func decode(set string, text []byte) string {
	switch {
	case bytes.HasPrefix(text, []byte(markLittle)):
		set = "utf-16le"
	case bytes.HasPrefix(text, []byte(markBig)):
		set = "utf-16be"
	case bytes.HasPrefix(text, []byte(markUTF8)):
		set = "utf-8"
	}
	return strings.TrimPrefix(mailtext.Decode(set, text), "\ufeff")
}
