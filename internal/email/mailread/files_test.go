package mailread_test

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// oleOf is the beginning of an office file of before 2007 with these names in its
// directory, which stand there in UTF-16.
func oleOf(names ...string) string {
	return "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1" + strings.Repeat("\x00", 504) +
		strings.Join(strings.Split(strings.Join(names, "\x01"), ""), "\x00")
}

// noise is length letters that no zip makes shorter.
func noise(length int) string {
	random := rand.New(rand.NewPCG(5, 6))
	b := make([]byte, length)
	for i := range b {
		b[i] = "abcdefghijklmnopqrstuvwxyz234567"[random.IntN(32)]
	}
	return string(b)
}

// readFile reads a message with one file.
func readFile(t *testing.T, name string, data string) (mailread.File, mailread.Message) {
	t.Helper()
	m := mailread.Read(withFile(name, []byte(data)))
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	if m.Broken != "" || len(m.Files) != 1 {
		t.Fatalf("it is broken by %q, or has not one file: %+v", m.Broken, m.Files)
	}
	if m.Files[0].Size != len(data) {
		t.Errorf("a file of %d bytes has %d", len(data), m.Files[0].Size)
	}
	return m.Files[0], m
}

// TestWhatAFileIs holds that a file is what its bytes say, and what its name says where that
// is worse.
func TestWhatAFileIs(t *testing.T) {
	t.Parallel()
	const word = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	zipped := func(files ...string) string {
		all := map[string]string{}
		for i := 0; i < len(files); i += 2 {
			all[files[i]] = files[i+1]
		}
		return string(zipOf(t, all))
	}
	letter := func(files ...string) string {
		return zipped(append([]string{"[Content_Types].xml", "<Types/>", "word/document.xml", "<w/>"}, files...)...)
	}
	open := func(kind string, files ...string) string {
		return zipped(append([]string{"mimetype", kind}, files...)...)
	}
	cases := []struct {
		name, file, data string
		want             mailread.File
	}{
		{"a table", "a.csv", "a,b\r\n1,2", mailread.File{Kind: mailread.KindText, Shown: "text/plain"}},
		{"a calendar", "a.ics", "BEGIN:VCALENDAR\r\nEND:VCALENDAR", mailread.File{Kind: mailread.KindText, Shown: "text/calendar"}},
		{"nothing", "a.txt", "", mailread.File{Kind: mailread.KindText, Shown: "text/plain"}},
		{"a text in UTF-16", "a.txt", "\xff\xfeh\x00i\x00", mailread.File{Kind: mailread.KindText, Shown: "text/plain"}},
		{"a picture", "a.png", "\x89PNG\r\n\x1a\n\x00", mailread.File{Kind: mailread.KindPicture, Shown: "image/png"}},
		{"a drawing", "a.svg", "<?xml?><svg><g/></svg>", mailread.File{Kind: mailread.KindPicture, Shown: "image/svg+xml"}},
		{"a drawing with a script", "a.svg", "<svg><script>x</script></svg>", mailread.File{Kind: mailread.KindScript, Shown: "image/svg+xml"}},
		{"a page", "a.html", "<p>button = 1; once=2</p>", mailread.File{Kind: mailread.KindDocument, Shown: "text/html"}},
		{"a page with a script", "a.htm", "<html><SCRIPT src=x>", mailread.File{Kind: mailread.KindScript, Shown: "text/html"}},
		{"a page with a script in an address", "a.html", `<a href="JavaScript:x()">`, mailread.File{Kind: mailread.KindScript, Shown: "text/html"}},
		{"a page with a script in an attribute", "a.html", `<img src=x onError = "x()">`, mailread.File{Kind: mailread.KindScript, Shown: "text/html"}},
		{"a page with a script that is written in other signs", "a.html", `<iframe srcdoc="&lt;script&gt;">`, mailread.File{Kind: mailread.KindScript, Shown: "text/html"}},
		{
			"a page with a script in an address in other signs", "a.html", `<a href="java&#0115;c&#x72ipt&Tab;` + "\t\r\n" + `&colon;x()">`,
			mailread.File{Kind: mailread.KindScript, Shown: "text/html"},
		},
		{"a page with a page in an address", "a.html", `<iframe src="data:text&sol;html,x">`, mailread.File{Kind: mailread.KindScript, Shown: "text/html"}},
		{"a page with signs that begin nothing", "a.html", `<p>&#; &#x; &#xz; &lt;b> &amp; on = javascript`, mailread.File{Kind: mailread.KindDocument, Shown: "text/html"}},
		{"a page with an event that is new", "a.html", `<p onsomethingnew='x()'>`, mailread.File{Kind: mailread.KindScript, Shown: "text/html"}},
		{"a drawing that declares a script", "a.svg", `<!DOCTYPE svg [<!ENTITY x "&#60;script>x&#60;/script>">]><svg>&x;</svg>`, mailread.File{Kind: mailread.KindScript, Shown: "image/svg+xml"}},
		{"a page with a script and a sign that no text has", "a.html", "<p>\x00<script>", mailread.File{Kind: mailread.KindScript, Shown: "text/html"}},
		{"a page in UTF-16 with a script", "a.html", "\xff\xfe<\x00s\x00c\x00r\x00i\x00p\x00t\x00>\x00", mailread.File{Kind: mailread.KindScript, Shown: "text/html"}},
		{"a page by its content", "a.txt", "\xef\xbb\xbf \r\n<Script>x", mailread.File{Kind: mailread.KindScript, Shown: "text/html"}},
		{"a drawing by its content", "a.xml", "<?xml?><svg onload=x>", mailread.File{Kind: mailread.KindScript, Shown: "image/svg+xml"}},
		{"a page in XML", "a.xml", `<?xml?><h:html xmlns:h="http://www.w3.org/1999/xhtml"><h:script>`, mailread.File{Kind: mailread.KindScript, Shown: "text/html"}},
		{"other XML", "a.xml", `<?xml?><note onload="x"/>`, mailread.File{Kind: mailread.KindText, Shown: "text/plain"}},
		{"a PDF", "a.pdf", "%PDF-1.7\n%%EOF", mailread.File{Kind: mailread.KindDocument, Shown: "application/pdf"}},
		{"a PDF behind other bytes", "a.txt", "x\r\n%PDF-1.7", mailread.File{Kind: mailread.KindDocument, Shown: "application/pdf"}},
		{"a locked PDF", "a.pdf", "%PDF-1.7\ntrailer<</Encrypt 1 0 R>>", mailread.File{Kind: mailread.KindLockedDocument, Shown: "application/pdf"}},
		{"a program", "a.pdf", "MZ\x90\x00", mailread.File{Kind: mailread.KindProgram, Shown: "application/vnd.microsoft.portable-executable"}},
		{"a program by its name", "a.EXE . ", "hello", mailread.File{Kind: mailread.KindProgram, Shown: "text/plain"}},
		{"a script by its name", "a.txt.js", "hello", mailread.File{Kind: mailread.KindScript, Shown: "text/plain"}},
		{"a database, which may have macros", "a.dat", "\x00\x01\x00\x00Standard ACE DB\x00", mailread.File{Kind: mailread.KindMacros, Shown: "application/vnd.ms-access"}},
		{"a script by its first line", "a.txt", "#!/bin/sh\nx", mailread.File{Kind: mailread.KindScript, Shown: "text/x-shellscript"}},
		{"a name with a path", `C:\x\../b/a.txt`, "hello", mailread.File{Name: "a.txt", Kind: mailread.KindText, Shown: "text/plain"}},
		{"an old letter", "a.doc", oleOf("WordDocument"), mailread.File{Kind: mailread.KindDocument, Shown: "application/msword"}},
		{
			"an old letter with macros", "a.doc", oleOf("WordDocument", "_VBA_PROJECT"),
			mailread.File{Kind: mailread.KindMacros, Shown: "application/msword"},
		},
		{"an old table", "a.xls", oleOf("Workbook"), mailread.File{Kind: mailread.KindDocument, Shown: "application/vnd.ms-excel"}},
		{"old slides", "a.ppt", oleOf("PowerPoint Document"), mailread.File{Kind: mailread.KindDocument, Shown: "application/vnd.ms-powerpoint"}},
		{"another file of that form", "a", oleOf("x"), mailread.File{Kind: mailread.KindUnknown, Shown: "application/x-ole-storage"}},
		{
			"a letter with a password", "a.docx", oleOf("EncryptedPackage"),
			mailread.File{Kind: mailread.KindLockedDocument, Shown: "application/x-ole-storage"},
		},
		{
			"a message in Outlook's own form", "a.msg", oleOf("__properties_version1.0"),
			mailread.File{Kind: mailread.KindMessage, Shown: "application/vnd.ms-outlook", Closed: true},
		},
		{
			"an installer", "a.txt", oleOf("x") + "\x84\x10\x0c\x00\x00\x00\x00\x00\xc0\x00\x00\x00\x00\x00\x00\x46",
			mailread.File{Kind: mailread.KindProgram, Shown: "application/x-msi"},
		},
		{"Outlook's own archive", "winmail.dat", "\x78\x9f\x3e\x22\x00", mailread.File{Kind: mailread.KindArchive, Shown: "application/ms-tnef", Closed: true}},
		{"an archive that is no zip", "a.rar", "Rar!\x1a\x07\x01\x00", mailread.File{Kind: mailread.KindArchive, Shown: "application/vnd.rar", Closed: true}},
		{"a disk", "a.iso", "\x00\x00", mailread.File{Kind: mailread.KindArchive, Closed: true}},
		{"a sound", "a.mp3", "ID3\x03\x00", mailread.File{Kind: mailread.KindUnknown, Shown: "audio/mpeg"}},
		{"bytes that say nothing", "a", "\x00\x01\x02", mailread.File{Kind: mailread.KindUnknown}},

		{"a zip", "a.zip", zipped("a.txt", "hello", "b/", ""), mailread.File{Kind: mailread.KindArchive, Shown: "application/zip"}},
		{
			"a zip with a program", "a.zip", zipped("a.txt", "hello", "b/c.txt", "MZ\x00"),
			mailread.File{Kind: mailread.KindProgram, Shown: "application/zip", Holds: "c.txt"},
		},
		{
			"a zip with a script by its name", "a.zip", zipped("invoice.pdf.js", "x"),
			mailread.File{Kind: mailread.KindScript, Shown: "application/zip", Holds: "invoice.pdf.js"},
		},
		{
			"a zip in a zip in a zip", "a.zip", zipped("b.zip", zipped("c.zip", zipped("d.exe", "x"))),
			mailread.File{Kind: mailread.KindProgram, Shown: "application/zip", Holds: "d.exe"},
		},
		{
			"zips deeper than any that is looked into", "a.zip", zipped("1", zipped("2", zipped("3", zipped("4", zipped("5", "x"))))),
			mailread.File{Kind: mailread.KindArchive, Shown: "application/zip", Closed: true},
		},
		{
			"a zip in a zip, with a program far behind", "a.zip", zipped("b.zip", zipped("a.txt", noise(20_000), "b.txt", "MZ\x00")),
			mailread.File{Kind: mailread.KindProgram, Shown: "application/zip", Holds: "b.txt"},
		},
		{
			"a page with a script in a zip", "a.zip", zipped("a.txt", "<html>"+strings.Repeat(" ", 10_000)+"<script>"),
			mailread.File{Kind: mailread.KindScript, Shown: "application/zip", Holds: "a.txt"},
		},
		{
			"a page with a script and a sign that no text has in a zip", "a.zip", zipped("a.html", "\x00"+strings.Repeat(" ", 10_000)+"<script>"),
			mailread.File{Kind: mailread.KindScript, Shown: "application/zip", Holds: "a.html"},
		},
		{
			"an old letter with macros in a zip", "a.zip", zipped("a.doc", oleOf("WordDocument", strings.Repeat("x", 5_000), "_VBA_PROJECT")),
			mailread.File{Kind: mailread.KindMacros, Shown: "application/zip", Holds: "a.doc"},
		},
		{
			"a locked PDF in a zip", "a.zip", zipped("a.pdf", "%PDF-1.7"+strings.Repeat(" ", 10_000)+"/Encrypt"),
			mailread.File{Kind: mailread.KindLockedDocument, Shown: "application/zip", Holds: "a.pdf"},
		},
		{
			"another archive in a zip", "a.zip", zipped("a.7z", "7z\xbc\xaf\x27\x1c"),
			mailread.File{Kind: mailread.KindArchive, Shown: "application/zip", Closed: true},
		},
		{
			"a zip behind a picture", "a.png", "\x89PNG\r\n\x1a\n" + zipped("a.exe", "x"),
			mailread.File{Kind: mailread.KindProgram, Shown: "image/png", Holds: "a.exe"},
		},
		{"half a zip", "a.zip", zipped("a.txt", "hello")[:40], mailread.File{Kind: mailread.KindArchive, Shown: "application/zip", Closed: true}},

		{"a letter", "a.docx", letter(), mailread.File{Kind: mailread.KindDocument, Shown: word}},
		{
			"slides", "a.pptx", zipped("[Content_Types].xml", "", "ppt/presentation.xml", ""),
			mailread.File{Kind: mailread.KindDocument, Shown: "application/vnd.openxmlformats-officedocument.presentationml.presentation"},
		},
		{
			"another office file", "a.vsdx", zipped("[Content_Types].xml", "", "visio/document.xml", ""),
			mailread.File{Kind: mailread.KindDocument, Shown: "application/vnd.openxmlformats"},
		},
		{
			"a letter with macros", "a.docx", letter("word/vbaProject.bin", "x"),
			mailread.File{Kind: mailread.KindMacros, Shown: word, Holds: "vbaProject.bin"},
		},
		{
			"a table with old macros", "a.xlsx", zipped("[Content_Types].xml", "", "xl/macrosheets/sheet1.xml", "<x/>"),
			mailread.File{
				Kind: mailread.KindMacros, Shown: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", Holds: "sheet1.xml",
			},
		},
		{
			"a letter with a program in it", "a.docx", letter("word/embeddings/a.bin", "MZ\x00"),
			mailread.File{Kind: mailread.KindProgram, Shown: word, Holds: "a.bin"},
		},
		{
			"a letter of LibreOffice's", "a.odt", open("application/vnd.oasis.opendocument.text"),
			mailread.File{Kind: mailread.KindDocument, Shown: "application/vnd.oasis.opendocument.text"},
		},
		{
			"one with macros", "a.odt", open("application/vnd.oasis.opendocument.text", "Basic/script-lc.xml", "<x/>"),
			mailread.File{Kind: mailread.KindMacros, Shown: "application/vnd.oasis.opendocument.text"},
		},
		{
			"one with a password", "a.odt",
			open("application/vnd.oasis.opendocument.text", "META-INF/manifest.xml", strings.Repeat(" ", 5_000)+"<manifest:encryption-data>"),
			mailread.File{Kind: mailread.KindLockedDocument, Shown: "application/vnd.oasis.opendocument.text", Holds: "manifest.xml"},
		},
		{"a type that nobody knows", "a.zip", open("application/vnd.oasis.opendocument.do-what-i-say"), mailread.File{Kind: mailread.KindArchive, Shown: "application/zip"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, _ := readFile(t, c.file, c.data)
			if c.want.Name == "" {
				c.want.Name = strings.TrimSpace(c.file)
			}
			c.want.Stated, c.want.Size = "application/octet-stream", len(c.data)
			if got != c.want {
				t.Errorf("is\n%+v\nand not\n%+v", got, c.want)
			}
		})
	}
}

// TestAZipWithAPasswordSaysWhatItHides holds that the names in a locked zip still count.
func TestAZipWithAPasswordSaysWhatItHides(t *testing.T) {
	t.Parallel()
	locked := func(name string) string {
		data := zipOf(t, map[string]string{name: "x"})
		for _, head := range []struct {
			sign  string
			flags int
		}{{"PK\x03\x04", 6}, {"PK\x01\x02", 8}} {
			data[bytes.Index(data, []byte(head.sign))+head.flags] |= 1
		}
		return string(data)
	}
	if f, m := readFile(t, "a.zip", locked("a.pdf")); f.Kind != mailread.KindLockedArchive || f.Holds != "a.pdf" || f.Closed ||
		!strings.Contains(m.Text, " bytes, an archive with a password, by its content application/zip, not read\u27e7 a.zip (application/octet-stream), in it a.pdf") {
		t.Errorf("a locked zip is %+v:\n%s", f, m.Text)
	}
	if f, _ := readFile(t, "a.zip", locked("a.scr")); f.Kind != mailread.KindProgram || f.Holds != "a.scr" {
		t.Errorf("a locked zip with a program is %+v", f)
	}
}

// TestAZipIsJudgedByBothItsLists holds that a file counts whose name stands in one list of a
// zip and not in the other: before the file itself, or in the directory at the end. Some
// programs go by the first and some by the second, and a file that nobody can unpack still
// has its names.
func TestAZipIsJudgedByBothItsLists(t *testing.T) {
	t.Parallel()
	const good, evil = "good.txt", "evil.exe"
	for name, place := range map[string]func(data, name []byte) int{"before the file": bytes.Index, "in the directory": bytes.LastIndex} {
		for _, method := range []uint16{zip.Deflate, 99} {
			data := zipOf(t, map[string]string{"a.txt": "x", good: "x"})
			copy(data[place(data, []byte(good)):], evil)
			for at := range data { // what unpacks the file, in both lists
				if bytes.HasPrefix(data[at:], []byte("PK\x03\x04")) {
					binary.LittleEndian.PutUint16(data[at+8:], method)
				} else if bytes.HasPrefix(data[at:], []byte("PK\x01\x02")) {
					binary.LittleEndian.PutUint16(data[at+10:], method)
				}
			}
			f, _ := readFile(t, "a.zip", string(data))
			if f.Kind != mailread.KindProgram || f.Holds != evil || f.Closed != (method == 99) {
				t.Errorf("%s, by the method %d, it is %+v", name, method, f)
			}
		}
	}
}

// TestAZipPastALimitIsClosed holds that a zip can't make its reader work for longer than
// the limits say, and that the copy says so.
func TestAZipPastALimitIsClosed(t *testing.T) {
	t.Parallel()
	bombs := map[string][]byte{
		"bytes":            bomb(t, 2, "%d.html", "<html>", 30<<20),
		"files":            bomb(t, 10_001, "%d.txt", "", 1),
		"bytes of one":     bomb(t, 1, "%d.html", "<html>", 60<<20),
		"files in another": zipOf(t, map[string]string{"a.zip": string(bomb(t, 10_001, "%d.txt", "", 1))}),
	}
	for name, data := range bombs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, m := readFile(t, "a.zip", string(data))
			if f.Kind != mailread.KindArchive || !f.Closed || !strings.Contains(m.Text, "an archive, by its content application/zip, which could not be looked through, not read\u27e7 a.zip") {
				t.Errorf("it is %+v:\n%s", f, m.Text)
			}
		})
	}
	// Zeros that nobody has to unpack do no harm.
	if f, _ := readFile(t, "a.zip", string(bomb(t, 100, "%d.txt", "", 10<<20))); f.Closed {
		t.Errorf("a zip with long texts is %+v", f)
	}
}

// TestTheCopyHasTheTextOfFiles holds what the copy says of files: the text of those that are
// one, and of the others that they were not read.
func TestTheCopyHasTheTextOfFiles(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, file, data, text string }{
		{"a text", "a.csv", "a,b\r\n1,2\r\n", "\u27e6file 1, 10 bytes, a text, which stands below\u27e7 a.csv (application/octet-stream)" +
			"\n\n\u27e6text\u27e7\nSee the file.\n\n\u27e6text of file 1\u27e7\na,b\n1,2"},
		{"a text in an old set", "a.txt", "gr\xfcn", "\u27e6file 1, 4 bytes, a text, which stands below\u27e7 a.txt (application/octet-stream)" +
			"\n\n\u27e6text\u27e7\nSee the file.\n\n\u27e6text of file 1\u27e7\ngr\u00fcn"},
		{"a text in UTF-16", "a.txt", "\xfe\xff\x00h\x00i", "\u27e6file 1, 6 bytes, a text, which stands below\u27e7 a.txt (application/octet-stream)" +
			"\n\n\u27e6text\u27e7\nSee the file.\n\n\u27e6text of file 1\u27e7\nhi"},
		{"a text that ends in letters nobody sees", "a.txt", "one\n" + tags("x"), "\u27e6file 1, 8 bytes, a text, which stands below\u27e7 a.txt (application/octet-stream)" +
			"\n\n\u27e6text\u27e7\nSee the file.\n\n\u27e6text of file 1\u27e7\none\n\n\u27e6hidden, invisible tag letters: x\u27e7"},
		{"a document", "a.pdf", "%PDF-1.7", "\u27e6file 1, 8 bytes, a document, by its content application/pdf, not read\u27e7 a.pdf (application/octet-stream)" +
			"\n\n\u27e6text\u27e7\nSee the file."},
		{"an archive", "a.zip", string(zipOf(t, map[string]string{"b.exe": "x"})),
			"\u27e6file 1, 132 bytes, an archive with a program in it, by its content application/zip, not read\u27e7 a.zip (application/octet-stream), in it b.exe" +
				"\n\n\u27e6text\u27e7\nSee the file."},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, m := readFile(t, c.file, c.data); m.Text != "\u27e6subject\u27e7 a file\n"+c.text {
				t.Errorf("reads as\n%s\nand not as\n%s", m.Text, c.text)
			}
		})
	}
}

// TestTheTypeThatIsStatedCounts holds that a file is a program or a script where its stated
// type says so, since on some systems that decides which program opens it. Its own bytes are
// counted as they were sent, also the blanks that were written so that they stay.
func TestTheTypeThatIsStatedCounts(t *testing.T) {
	t.Parallel()
	for stated, want := range map[string]mailread.Kind{
		"application/x-msdownload": mailread.KindProgram, "Text/JavaScript; charset=utf-8": mailread.KindScript, "text/csv": mailread.KindText,
	} {
		m := mailread.Read([]byte("Content-Type: " + stated + "\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\na=20=20 \t\r\nb"))
		if len(m.Files) != 1 || m.Files[0].Kind != want || m.Files[0].Size != len("a  \r\nb") {
			t.Errorf("a file that is stated to be %s is %+v", stated, m.Files)
		}
	}
}

// TestEachKindOfFileIsSaid holds with which words the copy says what a file is.
func TestEachKindOfFileIsSaid(t *testing.T) {
	t.Parallel()
	zipped := func(name, data string) string { return string(zipOf(t, map[string]string{name: data})) }
	word := func(name, data string) string {
		return string(zipOf(t, map[string]string{"word/document.xml": "", name: data}))
	}
	const docx = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	for _, c := range []struct{ data, about string }{
		{"\x89PNG\r\n\x1a\n", "a picture, by its content image/png"},
		{"%PDF-1.7", "a document, by its content application/pdf"},
		{"%PDF-1.7 /Encrypt", "an encrypted document, by its content application/pdf"},
		{"\x7fELF\x02", "a program, by its content application/x-elf"},
		{"#!/bin/sh", "a script, by its content text/x-shellscript"},
		{"\x00\x01", "a file of an unknown kind"},
		{oleOf("WordDocument", "_VBA_PROJECT"), "an office file with macros, by its content application/msword"},
		{word("a.txt", "x"), "a document, by its content " + docx},
		{word("word/vbaProject.bin", "x"), "an office file with macros, by its content " + docx},
		{word("a.exe", "x"), "a file with a program in it, by its content " + docx},
		{"\x1f\x8b\x08", "an archive, by its content application/gzip, which could not be looked through"},
		{zipped("a.txt", "x"), "an archive, by its content application/zip"},
		{zipped("a.js", "x"), "an archive with a script in it, by its content application/zip"},
		{zipped("a.docm", word("word/vbaProject.bin", "x")), "an archive with an office file with macros in it, by its content application/zip"},
	} {
		if _, m := readFile(t, "a", c.data); !strings.Contains(m.Text, fmt.Sprintf("\u27e6file 1, %d bytes, %s, not read\u27e7 a (application/octet-stream)", len(c.data), c.about)) {
			t.Errorf("it is not said to be %s:\n%s", c.about, m.Text)
		}
	}
	m := mailread.Read([]byte("Content-Type: text/plain; name=a.txt\r\n\r\nhello"))
	if m.Text != "\u27e6subject, which is empty\u27e7\n\u27e6file 1, 5 bytes, a text, which is shown as text\u27e7 a.txt (text/plain)\n\n\u27e6text\u27e7\nhello" {
		t.Errorf("a text that is shown reads as\n%s", m.Text)
	}
}

// TestTheNameOfAFileIsTheWorstItHas holds what a file is called that has several names, as
// two programs may go by two of them, and one whose name is written in the ways that mail
// programs have.
func TestTheNameOfAFileIsTheWorstItHas(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, lines, want string
		kind              mailread.Kind
	}{
		{"none", "Content-Type: image/x", "", mailread.KindText},
		{"a name", `Content-Type: image/x; name="a b.txt"`, "a b.txt", mailread.KindText},
		{"one without quotes", "Content-Type: image/x; name=a b.txt; x=y", "a b.txt", mailread.KindText},
		{"one with quotes in it", `Content-Type: image/x; name="a \"b\" c.txt"`, `a "b" c.txt`, mailread.KindText},
		{"one with a path, as some programs send it", `Content-Type: image/x; name="C:\dir\a.txt"`, "a.txt", mailread.KindText},
		{"the one of the disposition", "Content-Type: image/x; name=a.txt\r\nContent-Disposition: attachment; filename=b.txt", "b.txt", mailread.KindText},
		{
			"two, one of them a program", "Content-Type: image/x; name=a.exe\r\nContent-Disposition: attachment; filename=b.txt",
			"a.exe", mailread.KindProgram,
		},
		{"one in words of a header", "Content-Type: image/x; name=\"=?utf-8?q?gr=C3=BCn.txt?=\"", "gr\u00fcn.txt", mailread.KindText},
		{"one with its set", "Content-Disposition: attachment; filename*=iso-8859-1'de'gr%FCn.txt", "gr\u00fcn.txt", mailread.KindText},
		{
			"one in pieces, out of order", "Content-Disposition: attachment; filename*1=\"b.t\"; filename*0*=utf-8''%61; filename*2=xt",
			"ab.txt", mailread.KindText,
		},
		{
			"two ways to write two names", "Content-Disposition: attachment; filename=b.txt; filename*=utf-8''a.scr",
			"a.scr", mailread.KindProgram,
		},
		{"one that is too long", "Content-Type: image/x; name=" + strings.Repeat("a", 500) + ".docx", strings.Repeat("a", 59) + "\u2026.docx", mailread.KindText},
		{
			"a long one that hides its ending", "Content-Type: image/x; name=\"a.txt" + strings.Repeat(" ", 200) + ".exe\"",
			"a.txt .exe", mailread.KindProgram,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m := mailread.Read([]byte(c.lines + "\r\n\r\nx\r\n"))
			if err := m.Validate(); err != nil || len(m.Files) != 1 {
				t.Fatalf("%v: %+v", err, m)
			}
			if f := m.Files[0]; f.Name != c.want || f.Kind != c.kind {
				t.Errorf("it is %q, a file of the kind %s", f.Name, f.Kind)
			}
		})
	}
}

// TestNestedMessages holds where the words of a message stand that is a file, and that each
// of its files says which message it is in.
func TestNestedMessages(t *testing.T) {
	t.Parallel()
	inner := "From: Sam <sam@example.com>\r\nSubject: inner\r\nDate: Mon, 7 Dec 2026 10:00:00 +0000\r\n" +
		"Content-Type: multipart/mixed; boundary=c\r\n\r\n--c\r\n\r\nthe inner text\r\n\r\n> older\r\n--c\r\n" +
		"Content-Type: text/csv; name=a.csv\r\n\r\n1,2\r\n--c--"
	const text = "\u27e6message in file 1, whose header lines are only its own claim\u27e7\n" +
		"From: Sam <sam@example.com>\nDate: Mon, 7 Dec 2026 10:00:00 +0000\nSubject: inner\n\nthe inner text\n\n" +
		"\u27e6text of file 2\u27e7\n1,2\n\n\u27e6quoted in the message in file 1\u27e7\n> older"
	for name, part := range map[string]string{
		"in a digest":        "Content-Type: multipart/digest; boundary=d\r\n\r\n--d\r\n\r\n" + inner + "\r\n--d--",
		"as it is":           "Content-Type: message/rfc822\r\n\r\n" + inner,
		"encoded":            "Content-Type: message/rfc822\r\nContent-Transfer-Encoding: base64\r\n\r\n" + encoded([]byte(inner)),
		"with half of CRLF":  "Content-Type: message/rfc822\r\nContent-Transfer-Encoding: base64\r\n\r\n" + encoded([]byte(strings.ReplaceAll(inner, "\r\n", "\n"))),
		"as a file with eml": "Content-Type: application/octet-stream; name=a.eml\r\nContent-Transfer-Encoding: base64\r\n\r\n" + encoded([]byte(inner)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := mailread.Read([]byte("Subject: outer\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n\r\nSee below.\r\n--b\r\n" + part + "\r\n--b--\r\n"))
			if err := m.Validate(); err != nil || m.Broken != "" || len(m.Files) != 2 {
				t.Fatalf("%v, broken by %q: %+v", err, m.Broken, m.Files)
			}
			if _, got, _ := strings.Cut(m.Text, "See below.\n\n"); got != text {
				t.Errorf("reads as\n%s", m.Text)
			}
			if a, b := m.Files[0], m.Files[1]; a.Kind != mailread.KindMessage || a.In != 0 || b.Name != "a.csv" || b.In != 1 ||
				name != "with half of CRLF" && a.Size != len(inner) {
				t.Errorf("has the files %+v", m.Files)
			}
			if m.Header.Subject != "outer" || !m.Header.Date.IsZero() {
				t.Errorf("has the header %+v", m.Header)
			}
		})
	}
}

// TestANestedMessageWithoutAnEndIsWhole holds that one which goes on to the end of the message
// around it is read to there.
func TestANestedMessageWithoutAnEndIsWhole(t *testing.T) {
	t.Parallel()
	const inner = "Subject: inner\r\n\r\nthe text"
	m := mailread.Read([]byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: message/rfc822\r\n\r\n" + inner))
	if len(m.Files) != 1 || m.Files[0].Size != len(inner) || !strings.HasSuffix(m.Text, "Subject: inner\n\nthe text") {
		t.Errorf("reads as\n%s\nwith the files %+v", m.Text, m.Files)
	}
}

// TestAMessageThatCannotBeReadIsAFile holds that what is wrong with a message that somebody
// sends on as a file does not cost the one that it came with, and is said.
func TestAMessageThatCannotBeReadIsAFile(t *testing.T) {
	t.Parallel()
	const stated = "message/rfc822"
	for name, c := range map[string]struct {
		text string
		want mailread.File
		copy string
	}{
		"no message": {
			"no message at all", mailread.File{Stated: stated, Shown: "text/plain", Size: 17, Kind: mailread.KindText},
			"a text, which stands below",
		},
		"a line end that is only half": {
			"Subject: x\r\n\r\na\rb", mailread.File{Stated: stated, Size: 17, Kind: mailread.KindMessage, Closed: true},
			"a message, which could not be looked through, not read",
		},
		"half a header in a part": {
			"Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nA: b\r\nc\r\n\r\nx",
			mailread.File{Stated: stated, Size: 62, Kind: mailread.KindMessage, Closed: true},
			"a message, which could not be looked through, not read",
		},
	} {
		m := mailread.Read([]byte("Content-Type: " + stated + "\r\nContent-Transfer-Encoding: base64\r\n\r\n" + encoded([]byte(c.text))))
		if err := m.Validate(); err != nil || len(m.Files) != 1 || m.Files[0] != c.want || !strings.Contains(m.Text, ", "+c.copy+"\u27e7") {
			t.Errorf("%s is broken by %q: %v, %+v\n%s", name, m.Broken, err, m.Files, m.Text)
		}
	}
}
