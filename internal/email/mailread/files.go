package mailread

import (
	"bytes"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// verdict is what a file turned out to be. Its fields are those of a [File].
type verdict struct {
	kind   Kind
	shown  string
	holds  string
	closed bool
}

// worse makes v of a kind that a file inside it is, where that is a worse one.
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
	if !isZip(data) && bytes.Contains(data[max(0, len(data)-zipTail):], []byte(zipEnd)) {
		// A zip may stand behind anything, since its directory is looked for from the end.
		inner := r.unzip(data, depth)
		v.worse(inner.kind, inner.holds)
	}
	for _, name := range names {
		if v.kind == KindUnknown && isImage(ending(name)) {
			v.kind, v.closed = KindArchive, true
		}
		if k := byEnding(ending(name)); rank(k) > rank(v.kind) {
			v.kind = k
		}
	}
	if k := byType(stated); rank(k) > rank(v.kind) {
		v.kind = k
	}
	return v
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
// name, and no kind for any other. They are the endings that Gmail and Outlook take no
// file with, without those of databases and certificates, and their like on a Mac and on
// Linux.
func byEnding(end string) Kind {
	switch end {
	case "apk", "app", "appimage", "application", "appref-ms", "appx", "appxbundle", "chm", "class", "com", "cpl", "deb",
		"desktop", "diagcab", "diagcfg", "diagpack", "dll", "dylib", "ex_", "exe", "gadget", "hlp", "jar", "jnlp",
		"library-ms", "lnk", "msc", "msi", "msix", "msixbundle", "msp", "mst", "msu", "ocx", "pif", "pkg", "reg", "rpm",
		"run", "scf", "scr", "search-ms", "settingcontent-ms", "so", "sys", "theme", "themepack", "url", "vxd", "webloc",
		"website", "xbap", "xll":
		return KindProgram
	case "applescript", "bas", "bash", "bat", "cmd", "command", "csh", "hta", "htc", "inf", "ins", "isp", "js", "jse",
		"ksh", "mjs", "msh", "nsh", "pl", "ps1", "ps1xml", "psc1", "psd1", "psm1", "py", "pyc", "pyo", "pyw", "pyz",
		"pyzw", "scpt", "sct", "sh", "shb", "vb", "vbe", "vbs", "ws", "wsc", "wsf", "wsh", "zsh":
		return KindScript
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

// isImage is whether a name with this ending is one of a whole disk, whose first bytes
// need not show it.
func isImage(end string) bool {
	switch end {
	case "dmg", "img", "iso", "vhd", "vhdx":
		return true
	}
	return false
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

// byContent is what data is by its bytes.
func (r *reader) byContent(names []string, stated string, data []byte, depth int) verdict {
	head := data[:min(len(data), 1024)]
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
	case bytes.Contains(head[:min(len(head), 64)], []byte("\x2a\x86\x48\x86\xf7\x0d\x01\x07\x03")):
		// The number of enveloped data (RFC 5652, section 6.1), with which an
		// encrypted S/MIME message begins.
		return verdict{kind: KindLockedDocument, shown: "application/pkcs7-mime"}
	case isText(data) || isPageFile(names, stated) || isDrawingFile(names, stated):
		return ofText(names, stated, data)
	}
	for _, s := range signatures {
		if len(data) > s.at && bytes.HasPrefix(data[s.at:], []byte(s.bytes)) {
			return verdict{kind: s.kind, shown: s.shown, closed: s.closed}
		}
	}
	return verdict{kind: KindUnknown}
}

// ofOLE is what an office file of before 2007 is. It is a small disk, whose directory
// names what is in it in UTF-16.
func ofOLE(data []byte) verdict {
	has := func(name string) bool {
		return bytes.Contains(data, []byte(strings.Join(strings.Split(name, ""), "\x00")))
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
	data = bytes.ToLower(data)
	head := bytes.TrimLeft(bytes.TrimPrefix(data[:min(len(data), 1024)], []byte(markUTF8)), " \t\r\n\ufeff")
	begins := func(with ...string) bool {
		for _, w := range with {
			if bytes.HasPrefix(head, []byte(w)) {
				return true
			}
		}
		return false
	}
	switch {
	case bytes.Contains(data, []byte("qwn0axzltwltzq")):
		// The beginning of the macros in a Word file that is saved as a page, in
		// base64: ActiveMime.
		return verdict{kind: KindMacros, shown: "text/plain"}
	case begins("#!"):
		return verdict{kind: KindScript, shown: "text/x-shellscript"}
	case isDrawingFile(names, stated) || begins("<svg") ||
		begins("<?xml", "<!doctype svg") && bytes.Contains(head, []byte("<svg")):
		if hasScript(data) {
			return verdict{kind: KindScript, shown: "image/svg+xml"}
		}
		return verdict{kind: KindPicture, shown: "image/svg+xml"}
	case isPageFile(names, stated) || begins("<!doctype html", "<html", "<head", "<body", "<script", "<meta") ||
		bytes.Contains(head, []byte("<html")) || begins("<?xml") && bytes.Contains(data, []byte("w3.org/1999/xhtml")):
		if hasScript(data) {
			return verdict{kind: KindScript, shown: "text/html"}
		}
		return verdict{kind: KindDocument, shown: "text/html"}
	case begins("-----begin pgp message-----"):
		return verdict{kind: KindLockedDocument, shown: "application/pgp-encrypted"}
	case begins("begin:vcalendar"):
		return verdict{kind: KindText, shown: "text/calendar"}
	case begins("begin:vcard"):
		return verdict{kind: KindText, shown: "text/vcard"}
	}
	return verdict{kind: KindText, shown: "text/plain"}
}

// hasScript is whether a page, in lower case, has a script in it: an element, an address
// that is one or that is a page, or an attribute that holds one. It writes into page.
func hasScript(page []byte) bool {
	page = spelled(page)
	for _, sign := range []string{"<script", ":script", "data:text/html", "data:application/xhtml"} {
		if bytes.Contains(page, []byte(sign)) {
			return true
		}
	}
	for at := 0; ; at++ {
		n := bytes.IndexByte(page[at:], ':')
		if n < 0 {
			break
		}
		at += n
		if endsAs(page[:at], "javascript") || endsAs(page[:at], "vbscript") {
			return true
		}
	}
	for at := 0; ; {
		n := bytes.Index(page[at:], []byte("on"))
		if n < 0 {
			return false
		}
		from := at + n
		at = from + 2
		for at < len(page) && 'a' <= page[at] && page[at] <= 'z' {
			at++
		}
		if from > 0 && strings.ContainsRune(" \t\r\n\f/\"'", rune(page[from-1])) &&
			bytes.HasPrefix(bytes.TrimLeft(page[at:min(len(page), at+32)], " \t\r\n\f"), []byte("=")) &&
			strings.Contains(events, " "+string(page[from+2:min(at, from+32)])+" ") {
			return true
		}
	}
}

// endsAs is whether text ends as word, with nothing but line ends and tabs between the
// letters. Those are passed over in an address.
func endsAs(text []byte, word string) bool {
	for i := len(text) - 1; i >= 0; i-- {
		switch c := text[i]; {
		case c == '\t' || c == '\r' || c == '\n':
		case c != word[len(word)-1]:
			return false
		case len(word) == 1:
			return true
		default:
			word = word[:len(word)-1]
		}
	}
	return false
}

// spelled is page with the signs in it that it writes by a number or by a name: of the
// names those that a script can begin with. It stands in the place of page, since each
// takes more bytes written so than as it is.
func spelled(page []byte) []byte {
	out := page[:0]
	for len(page) > 0 {
		n := bytes.IndexByte(page, '&')
		if n < 0 {
			n = len(page)
		}
		out = append(out, page[:n]...)
		if page = page[n:]; len(page) == 0 {
			break
		}
		sign, size := reference(page)
		out = append(out, sign...)
		page = page[size:]
	}
	return out
}

// reference reads the sign that page, in lower case, begins with behind an &, and says how
// many bytes it takes. An & that begins none stands for itself.
func reference(page []byte) (sign string, size int) {
	for _, name := range []string{"<&lt", ":&colon", "/&sol", "\t&tab", "\n&newline"} {
		if rest, ok := bytes.CutPrefix(page, []byte(name[1:])); ok {
			return name[:1], len(name) - 1 + semicolon(rest)
		}
	}
	digits, ok := bytes.CutPrefix(page, []byte("&#"))
	if !ok {
		return "&", 1
	}
	base := 10
	if hex, ok := bytes.CutPrefix(digits, []byte("x")); ok {
		digits, base = hex, 16
	}
	number, count := 0, 0
	for ; count < len(digits); count++ {
		v := hexDigit(digits[count])
		if v < 0 || v >= base {
			break
		}
		number = min(number*base+v, utf8.MaxRune+1)
	}
	if count == 0 {
		return "&", 1
	}
	return strings.ToLower(string(rune(number))), len(page) - len(digits) + count + semicolon(digits[count:])
}

// semicolon is 1 where text begins with one.
func semicolon(text []byte) int {
	if bytes.HasPrefix(text, []byte(";")) {
		return 1
	}
	return 0
}

// events are what a page can run a script for, by the HTML and SVG standards: the names
// of the attributes that hold one, without the "on" that each begins with.
const events = " abort afterprint animationend animationiteration animationstart auxclick beforecopy beforecut " +
	"beforeinput beforeprint beforetoggle beforeunload begin blur cancel canplay canplaythrough change click close " +
	"contextmenu copy cuechange cut dblclick drag dragend dragenter dragleave dragover dragstart drop durationchange " +
	"emptied end ended error focus focusin focusout formdata gotpointercapture hashchange input invalid keydown " +
	"keypress keyup languagechange load loadeddata loadedmetadata loadstart lostpointercapture message mousedown " +
	"mouseenter mouseleave mousemove mouseout mouseover mouseup mousewheel offline online pagehide pageshow paste " +
	"pause play playing pointercancel pointerdown pointerenter pointerleave pointermove pointerout pointerover " +
	"pointerup popstate progress ratechange repeat reset resize scroll scrollend search seeked seeking select " +
	"selectionchange selectstart slotchange stalled storage submit suspend timeupdate toggle touchcancel touchend " +
	"touchmove touchstart transitionend transitionrun transitionstart unload volumechange waiting wheel "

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
