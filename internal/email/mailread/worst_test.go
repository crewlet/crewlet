package mailread_test

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"encoding/base64"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// fill is text as often as length bytes hold it.
func fill(text string, length int) string { return strings.Repeat(text, max(0, length)/len(text)) }

// letterOf is a message of length bytes with one part of this type. body gets how many
// bytes are left for it.
func letterOf(length int, kind string, body func(length int) string) []byte {
	head := "Subject: worst\r\nContent-Type: " + kind + "\r\n\r\n"
	return []byte(head + body(length-len(head)))
}

// encoded is data in base64, on lines as mail programs write them.
func encoded(data []byte) string {
	text := base64.StdEncoding.EncodeToString(data)
	var b strings.Builder
	for len(text) > 76 {
		b.WriteString(text[:76] + "\r\n")
		text = text[76:]
	}
	return b.String() + text + "\r\n"
}

// withFile is a message with one file.
func withFile(name string, data []byte) []byte {
	return []byte("Subject: a file\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n\r\nSee the file.\r\n--b\r\n" +
		"Content-Type: application/octet-stream; name=\"" + name + "\"\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
		encoded(data) + "--b--\r\n")
}

// zipOf is a zip with these files.
func zipOf(t testing.TB, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		w, err := z.Create(name)
		if err == nil {
			_, err = io.WriteString(w, files[name])
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// bomb is a zip whose files, count of them, are each size bytes of zeros behind head.
func bomb(t testing.TB, count int, name, head string, size int) []byte {
	t.Helper()
	var packed bytes.Buffer
	w, err := flate.NewWriter(&packed, flate.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	sum := crc32.NewIEEE()
	zeros := make([]byte, 1<<16)
	out := io.MultiWriter(w, sum)
	_, err = io.WriteString(out, head)
	for left := size; left > 0 && err == nil; left -= len(zeros) {
		_, err = out.Write(zeros[:min(left, len(zeros))])
	}
	if err := errors.Join(err, w.Close()); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for i := range count {
		raw, err := z.CreateRaw(&zip.FileHeader{
			Name: fmt.Sprintf(name, i), Method: zip.Deflate, CRC32: sum.Sum32(),
			CompressedSize64: uint64(packed.Len()), UncompressedSize64: uint64(size + len(head)),
		})
		if err == nil {
			_, err = raw.Write(packed.Bytes())
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// worst are the messages of at most length bytes that take the most work, each of one kind.
func worst(t testing.TB, length int) map[string]func() []byte {
	letter := func(kind string, body func(length int) string) func() []byte {
		return func() []byte { return letterOf(length, kind, body) }
	}
	page := func(source func(length int) string) func() []byte { return letter("text/html; charset=utf-8", source) }
	parts := func(body func(length int) string) func() []byte { return letter("multipart/mixed; boundary=b", body) }
	return map[string]func() []byte{
		"one line":               letter("text/plain", func(n int) string { return strings.Repeat("a", n) }),
		"one line in an old set": letter("text/plain; charset=windows-1252", func(n int) string { return strings.Repeat("\x80", n) }),
		"letters without width":  letter("text/plain; charset=utf-8", func(n int) string { return fill("a\u200b\U000e0041", n) }),
		"quotes":                 letter("text/plain", func(n int) string { return fill("From: a\r\n> b\r\n", n) }),
		"lines, every other one quoted": letter("text/plain\r\nContent-Transfer-Encoding: base64", func(n int) string {
			return encoded([]byte(fill("a\n>\n", n*18/25)))
		}),
		"quote signs":                   letter("text/plain", func(n int) string { return strings.Repeat(">", n) }),
		"hosts":                         letter("text/plain; charset=utf-8", func(n int) string { return fill("p\u0430y.com ", n) }),
		"characters that are no base64": letter("text/plain\r\nContent-Transfer-Encoding: base64", func(n int) string { return fill("!A", n) }),
		"nothing but =":                 letter("text/plain\r\nContent-Transfer-Encoding: quoted-printable", func(n int) string { return fill("= ", n) }),
		"empty parts":                   parts(func(n int) string { return fill("--b\r\n\r\n", n) }),
		"empty files":                   parts(func(n int) string { return fill("--b\r\nContent-Type: a/b\r\n\r\n", n) }),
		"header lines":                  parts(func(n int) string { return fill("--b\r\n"+strings.Repeat("a:\r\n", 20_000)+"\r\n", n) }),
		"names of files": parts(func(n int) string {
			return fill("--b\r\nContent-Type: a/b"+strings.Repeat(";name=\u00e4", 11_000)+"\r\n\r\n", n)
		}),
		"a long name of a file beside many": parts(func(n int) string {
			return fill("--b\r\nContent-Type: a/b;name="+strings.Repeat("a", 50_000)+strings.Repeat(";name=b", 7_000)+"\r\n\r\n", n)
		}),
		"boundaries of a hundred levels": func() []byte {
			var b strings.Builder
			for i := range mailread.MaxLevels {
				fmt.Fprintf(&b, "Content-Type: multipart/mixed; boundary=%d\r\n\r\n--%d\r\n", 1000+i, 1000+i)
			}
			return []byte(b.String() + "\r\n" + fill("--1\r\n", length-b.Len()-2))
		},
		"boundaries that are read in several ways": func() []byte {
			var b strings.Builder
			for i := range mailread.MaxLevels {
				fmt.Fprintf(&b, "Content-Type: multipart/mixed; boundary=%d(a b\r\n\r\n--%d(a b\r\n", 1000+i, 1000+i)
			}
			return []byte(b.String() + "\r\n" + fill("--1000(\r\n", length-b.Len()-2))
		},
		"messages in messages, in base64": func() []byte {
			text := withFile("a.zip", bomb(t, 1, "%d.html", "\xff\xfe", length-1<<10))
			for range 3 { // each takes four thirds of what is in it
				text = append(text, fill("x\r\n", length*2/5-len(text))...)
				text = append([]byte("Content-Type: message/rfc822\r\nContent-Transfer-Encoding: base64\r\n\r\n"), encoded(text)...)
			}
			return text[:min(len(text), length)]
		},
		"messages in messages, encoded": func() []byte {
			text := []byte(fill("a", length/2))
			for range 3 {
				text = append([]byte("Content-Type: message/rfc822\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n"), text...)
			}
			return text
		},
		"pages that say other things": letter("multipart/alternative; boundary=b", func(n int) string {
			return fill("--b\r\nContent-Type: text/html\r\n\r\n"+strings.Repeat("<p>some word", 4_000)+"\r\n", n)
		}),
		"texts": parts(func(n int) string {
			one := "--b\r\nContent-Type: text/csv; name=a.csv\r\n\r\n" + strings.Repeat("a,b,c\r\n", n/7/mailread.MaxFiles-20) + "\r\n"
			return strings.Repeat(one, mailread.MaxFiles)
		}),
		"open paragraphs": page(func(n int) string { return fill("<p>x", n) }),
		"open letters":    page(func(n int) string { return fill("<b>x", n) }),
		"open letters, each another": page(func(n int) string {
			var b strings.Builder
			for i := 0; b.Len() < n-40; i++ {
				fmt.Fprintf(&b, "<b id=%d>", i)
			}
			return b.String()
		}),
		"letters opened anew": page(func(n int) string {
			var b strings.Builder
			for i := range 450 {
				fmt.Fprintf(&b, "<b id=%d>", i)
			}
			return "<p>" + b.String() + fill("<p>x", n-b.Len()-3)
		}),
		"letters opened anew by a small page": page(func(int) string {
			var b strings.Builder
			for i := range 450 {
				fmt.Fprintf(&b, "<b id=%d>", i)
			}
			return "<p>" + b.String() + strings.Repeat("<p>x", 8_000)
		}),
		"letters that seem ended": page(func(int) string {
			var b strings.Builder
			for i := range 450 {
				fmt.Fprintf(&b, "<b id=%d>%s</b>%s", i, strings.Repeat("<p><div></p>", 10), strings.Repeat("</div>", 10))
			}
			return b.String() + strings.Repeat("<p>x", 8_000)
		}),
		"end tags of nothing": page(func(n int) string { return strings.Repeat("<div>", 480) + fill("</p>", n-5*480) }),
		"tables in tables":    page(func(n int) string { return fill("<table><tr><td>x", n) }),
		"text between cells":  page(func(n int) string { return "<table>" + fill("<tr>x<td>y", n-7) }),
		"attributes": page(func(n int) string {
			return "<p " + fill("a ", n-4) + ">"
		}),
		"classes of a reopened element": page(func(n int) string {
			var b strings.Builder
			for i := range min(200_000, n/16) {
				fmt.Fprintf(&b, "c%d ", i)
			}
			return "<p><b class='" + b.String() + "'>" + strings.Repeat("<p>x", 30_000)
		}),
		"style of a reopened element": page(func(n int) string {
			return "<p><b style='" + fill("color:red;", min(1_000_000, n/2)) + "'>" + strings.Repeat("<p>x", 30_000)
		}),
		"address of a reopened link": page(func(n int) string {
			return "<p><a href='http://example.com/" + strings.Repeat("a", min(1_000_000, n/2)) + "'>" + strings.Repeat("<p>x", 30_000)
		}),
		"a host of nothing but dots in a reopened link": page(func(n int) string {
			return "<p><a href='http://" + fill("1.", min(1_000_000, n/2)) + "com'>" + strings.Repeat("<p>a.com ", 30_000)
		}),
		"links behind a long base": page(func(n int) string {
			var b strings.Builder
			b.WriteString("<base href='https://example.com/" + fill("a/", min(1_000_000, n/4)) + "'>")
			for i := range 32_000 {
				fmt.Fprintf(&b, "<a href=%d>x</a>", i)
			}
			return b.String()
		}),
		"links": page(func(n int) string {
			var b strings.Builder
			for i := 0; b.Len() < n-60; i++ {
				fmt.Fprintf(&b, "<a href=http://\u00fc%d.example.com/>a.com</a>", i)
			}
			return b.String()
		}),
		"rules for each element": page(func(n int) string {
			return "<style>" + strings.Repeat("*{color:red}", 10_000) + "</style>" + fill("<p>x", n-130_000)
		}),
		"rules for elements in elements": page(func(int) string {
			return "<style>" + strings.Repeat("a "+strings.Repeat("div ", 14)+"p{color:red}", 5_000) + "</style>" +
				strings.Repeat("<div>", 400) + strings.Repeat("<p>x", 40_000)
		}),
		"a style sheet": page(func(n int) string { return "<style>" + fill(".a{color:red}", n-7) }),
		// A value is read once, however long it is and however many elements have it.
		"a turn of many turns": page(func(n int) string {
			return "<style>p{transform:" + fill("rotate(1deg) ", n/2) + "}</style>" + fill("<p>x", n/2-40)
		}),
		"a shape of many points": page(func(n int) string {
			return "<style>p{clip-path:polygon(" + fill("9px 9px,", n/2) + "9px 9px)}</style>" + fill("<p>x", n/2-60)
		}),
		"a value of the most tokens": page(func(n int) string {
			return "<style>" + fill("p{transform:"+strings.Repeat("rotate(1deg)", 333)+"}", n/2) + "</style>" + fill("<p>x", n/2-15)
		}),
		"a sum of many blanks": page(func(n int) string {
			return "<style>p{left:calc(" + strings.Repeat(" ", n/2) + "1px)}</style>" + fill("<p>x", n/2-40)
		}),
		"a color of many blanks": page(func(n int) string {
			return "<style>p{color:rgb(0 0 0" + strings.Repeat(" ", n/2) + ")}</style>" + fill("<p>x", n/2-40)
		}),
		"a number of many digits": page(func(n int) string {
			return "<style>p{font-size:1" + strings.Repeat("0", n/2) + "e-9px}</style>" + fill("<p>x", n/2-40)
		}),
		"a style on each element": page(func(n int) string {
			var b strings.Builder
			for i := 0; b.Len() < n-100; i++ {
				fmt.Fprintf(&b, "<p style='color:#%06x;margin:%dpx;transform:translate(1px)'>x", i, i)
			}
			return b.String()
		}),
		"names for a set":                letter("text/html", func(n int) string { return fill("<meta charset=x>", n) }),
		"a name for a set, in many ways": letter("text/html", func(n int) string { return "<meta " + fill("charset=x ", n-10) + ">" }),
		"a name for a set behind many words": letter("text/html", func(n int) string {
			return "<meta http-equiv=content-type content='" + fill("charset ", n-50) + "'>"
		}),
		"a name for a set, in references": letter("text/html", func(n int) string { return "<meta charset='" + fill("&amp", n-30) + "'>" }),
		"scripts in scripts":              letter("text/html", func(n int) string { return fill("<script><!--<1<script></script></script>", n) }),
		"a page of letters of two bytes":  letter("text/html; charset=shift_jis", func(n int) string { return fill("\x93\xfa", n) }),
		"a page of letters of four bytes": letter("text/html; charset=gb18030", func(n int) string { return fill("\x81\x30\x81\x30", n) }),
		"a page of escapes":               letter("text/html; charset=iso-2022-jp", func(n int) string { return fill("\x1b$B\x1b(B", n) }),
		"a selector of many parts":        page(func(n int) string { return "<style>" + fill("a ", n-30) + "{color:red}</style><p>x" }),
		"a selector of many classes":      page(func(n int) string { return "<style>" + fill(".a", n-30) + "{color:red}</style><p>x" }),
		"a list of many selectors":        page(func(n int) string { return "<style>" + fill("a,", n-40) + "a{color:red}</style><p>x" }),
		"brackets":                        page(func(n int) string { return "<style>" + fill("(", n-30) }),
		"brackets of a selector":          page(func(n int) string { return "<style>" + fill(":not(", n-30) }),
		"brackets of a condition":         page(func(n int) string { return "<style>@supports " + fill("(", n-30) + "{" }),
		"many short styles":               page(func(n int) string { return fill("<style>*{color:red}</style>", n) }),
		"rules in rules": page(func(n int) string {
			return "<style>" + strings.Repeat("a,b,c,p{", 7) + strings.Repeat("color:red;b:c{}", (n-200_000)/15) + "</style>" + strings.Repeat("<p>x", 40_000)
		}),
		"lines that could be rules": page(func(n int) string { return "<style>" + fill("a{", 7) + fill("a:", n-30) }),
		"layers": page(func(n int) string {
			var b strings.Builder
			for i := 0; b.Len() < n-60; i++ {
				fmt.Fprintf(&b, "@layer a%d.b%d,c;", i, i)
			}
			return "<style>" + b.String()
		}),
		"layers in layers": page(func(n int) string {
			var b strings.Builder
			for i := 0; b.Len() < n-5_000; i++ {
				b.WriteString("@layer x" + strconv.Itoa(i) + strings.Repeat(".a", 2_000) + ";")
			}
			return "<style>" + b.String()
		}),
		"rules in a long list of selectors": page(func(n int) string {
			return "<style>" + strings.Repeat("a,", 9_999) + "a{" + fill("b{}", n-25_000)
		}),
		"variables of many tokens": page(func(n int) string {
			var b strings.Builder
			for i := 0; b.Len() < n-2_000; i++ {
				fmt.Fprintf(&b, "--a%d:%s;", i, strings.Repeat(",", 990))
			}
			return "<style>:root{" + b.String()
		}),
		"rules of many lines": page(func(n int) string {
			one := "a{top:1px;left:1px;right:1px;bottom:1px;width:1px;height:1px;color:red;zoom:1;clip:auto;scale:1;filter:none;margin:1px;padding:1px;inset:1px}"
			return "<style>" + fill(one, n-7)
		}),
		"colors of a gradient": page(func(n int) string {
			return "<style>" + fill("a{background:linear-gradient("+strings.Repeat("red,", 490)+"red)}", n-7)
		}),
		"words that a style writes in pieces": page(func(n int) string {
			one := "p::before{content:" + strings.Repeat("'"+strings.Repeat("a", 1_000)+"' ", 490) + "}"
			return "<style>" + fill(one, n-10)
		}),
		"variables that name each other": page(func(n int) string {
			var b strings.Builder
			for i := range 9 {
				fmt.Fprintf(&b, "--a%d:%s;", i, strings.Repeat(fmt.Sprintf("var(--a%d)", i+1), 90))
			}
			return "<style>:root{" + b.String() + "--a9:}" + fill("p{color:var(--a0)}", min(n-20_000, 8_000_000)) + "</style><p>x"
		}),
		"words that a style writes": page(func(n int) string {
			return "<style>p::before{content:'" + strings.Repeat("a ", 50_000) + "'}</style>" + fill("<p>x", n-100_100)
		}),
		"braces":   page(func(n int) string { return "<style>" + fill("@media screen{", n-7) }),
		"comments": page(func(n int) string { return fill("<!--", n) }),
		"drawings": page(func(n int) string { return fill("<svg><style>x</style><p>x", n) }),
		"a style in a drawing, in pieces": page(func(n int) string {
			return "<svg><style>" + fill(strings.Repeat("a", 30)+"<g/>", n-12)
		}),
		"templates": page(func(n int) string { return fill("<template><td>x", n) }),
		"choices":   page(func(n int) string { return fill("<select><option label=x>x</select>", n) }),
		"pictures":  page(func(n int) string { return fill("<img>", n) }),
		"a picture in the page": page(func(n int) string {
			return "<img src='data:image/png;base64," + strings.Repeat("A", n-40) + "'>"
		}),
		"hidden words": page(func(n int) string { return fill("<i hidden>x</i>", n) }),
		"lines":        page(func(n int) string { return "<pre>" + fill("x\r\n", n-5) }),
		"a zip of nothing but beginnings": func() []byte {
			return withFile("a.zip", bytes.Repeat([]byte("PK\x03\x04"), length*2/3/4))
		},
		"zips in a zip, of nothing but beginnings": func() []byte {
			return withFile("a.zip", bomb(t, min(9_000, length/2_000), "%d.zip", strings.Repeat("PK\x03\x04", 10_008), 1))
		},
		"a zip bomb": func() []byte {
			return withFile("a.zip", bomb(t, length/2_900, "%d.html", "<html>", 1<<20))
		},
		"a zip with too many files": func() []byte { return withFile("a.zip", bomb(t, length/440, "%d", "", 1)) },
		"a zip with a long page": func() []byte {
			return withFile("a.zip", zipOf(t, map[string]string{"a.html": fill("&amp; on\t<p>", length-1<<20)}))
		},
		"a long page as a file, in UTF-16": func() []byte {
			return withFile("a.html", []byte("\xff\xfe"+fill("\x00\x4e", length*2/3)))
		},
		"a long page as a file": func() []byte { return withFile("a.html", []byte(fill("&amp; on\t<p>", length*2/3))) },
	}
}

// TestWorstMessages holds that every message is read, whatever stands in it: with work that
// grows with its length and no faster, or the test would not end. A megabyte of each is
// enough to tell, and the race detector takes ten times as long as the engine.
func TestWorstMessages(t *testing.T) {
	t.Parallel()
	const length = mailread.MaxMessage / 25
	for name, build := range worst(t, length) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			message := build()
			if len(message) > length {
				t.Fatalf("the message has %d bytes", len(message))
			}
			if err := mailread.Read(message).Validate(); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestAMillionOfOneThing holds what comes of the three messages that everybody thinks of
// first, in full length.
func TestAMillionOfOneThing(t *testing.T) {
	t.Parallel()
	t.Run("letters in a line", func(t *testing.T) {
		t.Parallel()
		m := mailread.Read(letterOf(mailread.MaxMessage, "text/plain", func(n int) string { return strings.Repeat("a", n) }))
		if !strings.HasSuffix(m.Text, "a\n\n\u27e6cut, about 24.9 MiB more\u27e7") || m.Validate() != nil {
			t.Errorf("it ends with %q", m.Text[len(m.Text)-100:])
		}
	})
	t.Run("empty parts", func(t *testing.T) {
		t.Parallel()
		m := mailread.Read([]byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n" + strings.Repeat("--b\r\n\r\n", 1_000_000) + "--b--\r\n"))
		if m.Broken != mailread.BrokenTooManyParts {
			t.Errorf("it is broken by %q", m.Broken)
		}
	})
	t.Run("open tags", func(t *testing.T) {
		t.Parallel()
		m := readPage(t, "<p>before"+strings.Repeat("<b>", 1_000_000)+"behind")
		if !strings.Contains(m.Text, "before") || !strings.Contains(m.Text, "\u27e6cut, ") {
			t.Errorf("it reads as %q", m.Text)
		}
	})
}

// BenchmarkWorstMessages is where the package doc has its numbers from: how long each takes, and
// the most memory that a process has which reads it once (with -benchtime=1x), the message in it.
func BenchmarkWorstMessages(b *testing.B) {
	all := worst(b, mailread.MaxMessage)
	maps.Copy(all, worstFiles(b, mailread.MaxMessage))
	for _, name := range slices.Sorted(maps.Keys(all)) {
		b.Run(strings.ReplaceAll(name, " ", "-"), func(b *testing.B) {
			message := all[name]()
			debug.FreeOSMemory()
			peak()
			for b.Loop() {
				mailread.Read(message)
			}
			b.ReportMetric(peak(), "MB")
		})
	}
}

// peak is the most memory that this process had since it was asked last, in MB, or 0 where the
// system does not say (VmHWM and clear_refs, proc_pid_status(5) and proc_pid_clear_refs(5)).
func peak() (mb float64) {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil || os.WriteFile("/proc/self/clear_refs", []byte("5"), 0) != nil {
		return 0
	}
	if _, most, ok := strings.Cut(string(status), "VmHWM:"); ok {
		if _, err := fmt.Sscan(most, &mb); err != nil {
			return 0
		}
	}
	return mb / 1024
}
