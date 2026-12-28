package mailread_test

import (
	"bytes"
	"compress/zlib"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rc4"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// pdfOf is a PDF of these objects, the first one numbered 1 and the first of the file.
// trailer is what its end says besides.
func pdfOf(trailer string, objects ...string) string {
	var b strings.Builder
	b.WriteString("%PDF-1.7\n")
	places := fmt.Sprintf("xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for i, o := range objects {
		places += fmt.Sprintf("%010d 00000 n \n", b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	at := b.Len()
	fmt.Fprintf(&b, "%strailer\n<</Size %d/Root 1 0 R%s>>\nstartxref\n%d\n%%%%EOF\n", places, len(objects)+1, trailer, at)
	return b.String()
}

// streamOf is a stream with these bytes.
func streamOf(about, data string) string {
	return fmt.Sprintf("<<%s/Length %d>>\nstream\n%s\nendstream", about, len(data), data)
}

// packed is a stream with these bytes, packed as nearly every program does it.
func packed(t testing.TB, about, data string) string {
	t.Helper()
	return streamOf(about+"/Filter/FlateDecode", deflated(t, data))
}

func deflated(t testing.TB, data string) string {
	t.Helper()
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	if _, err := w.Write([]byte(data)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// pageOf is a PDF of one page of 600 by 800 points that paints this. Its font F is Helvetica,
// and what more there is begins with the object 7.
func pageOf(content, notes string, more ...string) string {
	return pdfOf("", pageObjects(streamOf("", content), notes, more...)...)
}

func pageObjects(content, notes string, more ...string) []string {
	return append([]string{
		"<</Type/Catalog/Pages 2 0 R/OCProperties<</D<</OFF[7 0 R]>>>>>>", "<</Type/Pages/Kids[3 0 R]/Count 1/MediaBox[0 0 600 800]>>",
		"<</Type/Page/Parent 2 0 R/Contents 4 0 R/Resources 5 0 R/Annots[" + notes + "]>>", content,
		"<</Font<</F 6 0 R/G 7 0 R>>/XObject<</X 7 0 R>>/ExtGState<</S 7 0 R>>/Properties<</L 7 0 R>>>>",
		"<</Type/Font/Subtype/Type1/BaseFont/Helvetica/Encoding/WinAnsiEncoding>>",
	}, more...)
}

// words paints a text at a place.
func words(x, y int, text string) string {
	return fmt.Sprintf("BT /F 12 Tf %d %d Td (%s) Tj ET\n", x, y, text)
}

// packedPDF is a PDF as programs write them now: its objects stand packed in one stream, and
// the places of all in another.
func packedPDF(t testing.TB, objects []string) string {
	t.Helper()
	var heads, values, places strings.Builder
	file := "%PDF-1.7\n"
	place := func(kind, at, index int) { places.Write([]byte{byte(kind), byte(at >> 8), byte(at), byte(index)}) }
	place(0, 0, 0)
	pack, index := len(objects)+1, 0
	for i, o := range objects {
		if strings.Contains(o, "stream") {
			place(1, len(file), 0)
			file += fmt.Sprintf("%d 0 obj\n%s\nendobj\n", i+1, o)
			continue
		}
		fmt.Fprintf(&heads, "%d %d ", i+1, values.Len())
		values.WriteString(o + "\n")
		place(2, pack, index)
		index++
	}
	place(1, len(file), 0)
	file += fmt.Sprintf("%d 0 obj\n%s\nendobj\n", pack, packed(t, fmt.Sprintf("/Type/ObjStm/N %d/First %d", index, heads.Len()), heads.String()+values.String()))
	at := len(file)
	place(1, at, 0)
	table := packed(t, fmt.Sprintf("/Type/XRef/W[1 2 1]/Size %d/Root 1 0 R", pack+2), places.String())
	return file + fmt.Sprintf("%d 0 obj\n%s\nendobj\nstartxref\n%d\n%%%%EOF\n", pack+1, table, at)
}

// lockedPDF is a page that is encrypted with a password, as before 2008 with RC4 or as now
// with AES (ISO 32000-2, section 7.6). The page says "the text", and a note on it "a note".
func lockedPDF(t testing.TB, now bool, password string) string {
	t.Helper()
	const pad = "\x28\xbf\x4e\x5e\x4e\x75\x8a\x41\x64\x00\x4e\x56\xff\xfa\x01\x08\x2e\x2e\x00\xb6\xd0\x68\x3e\x80\x2f\x0c\xa9\xfe\x64\x53\x69\x7a"
	withRC4 := func(key []byte, data string) []byte {
		c, err := rc4.NewCipher(key)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]byte, len(data))
		c.XORKeyStream(out, []byte(data))
		return out
	}
	withAES := func(key, start []byte, data string) []byte {
		c, err := aes.NewCipher(key)
		if err != nil {
			t.Fatal(err)
		}
		out := []byte(data)
		cipher.NewCBCEncrypter(c, start).CryptBlocks(out, out)
		return out
	}
	var about string
	var seal func(object byte, text string) string
	if now {
		hash := func(salt string) []byte {
			sum := sha256.Sum256([]byte(password + salt))
			key := sum[:]
			for round := 0; ; round++ {
				text := withAES(key[:16], key[16:32], strings.Repeat(password+string(key), 64))
				rest := 0
				for _, c := range text[:16] {
					rest += int(c)
				}
				switch rest % 3 {
				case 0:
					sum := sha256.Sum256(text)
					key = sum[:]
				case 1:
					sum := sha512.Sum384(text)
					key = sum[:]
				default:
					sum := sha512.Sum512(text)
					key = sum[:]
				}
				if round >= 63 && int(text[len(text)-1]) <= round-31 {
					return key[:32]
				}
			}
		}
		key, zeros := []byte(strings.Repeat("key!", 8)), make([]byte, aes.BlockSize)
		about = fmt.Sprintf("/V 5/R 6/Length 256/P -4/O<%x>/U<%x>/UE<%x>/StmF/A/StrF/A/CF<</A<</CFM/AESV3>>>>", make([]byte, 48),
			string(hash("checking"))+"checking"+"openings", withAES(hash("openings"), zeros, string(key)))
		seal = func(_ byte, text string) string {
			more := aes.BlockSize - len(text)%aes.BlockSize
			return string(zeros) + string(withAES(key, zeros, text+strings.Repeat(string(rune(more)), more)))
		}
	} else {
		owner := strings.Repeat("o", 32)
		sum := md5.Sum([]byte((password + pad)[:32] + owner + "\xfc\xff\xff\xff" + "id"))
		for range 50 {
			sum = md5.Sum(sum[:])
		}
		key := sum
		sum = md5.Sum([]byte(pad + "id"))
		proof := string(sum[:])
		for i := range byte(20) {
			turned := bytes.Clone(key[:])
			for at := range turned {
				turned[at] ^= i
			}
			proof = string(withRC4(turned, proof))
		}
		about = fmt.Sprintf("/V 2/R 3/Length 128/P -4/O<%x>/U<%x>", owner, proof+strings.Repeat("\x00", 16))
		seal = func(object byte, text string) string {
			sum := md5.Sum(append(bytes.Clone(key[:]), object, 0, 0, 0, 0))
			return string(withRC4(sum[:], text))
		}
	}
	return pdfOf("/ID[(id)(id)]/Encrypt 7 0 R", pageObjects(streamOf("", seal(4, words(50, 700, "the text"))), "8 0 R",
		"<</Filter/Standard"+about+">>", "<</Subtype/Text/Rect[0 0 9 9]/Contents<"+hex.EncodeToString([]byte(seal(8, "a note")))+">>>")...)
}

// TestPDFsAreRead holds what stands in the copy of a PDF to what a person reads on its pages.
func TestPDFsAreRead(t *testing.T) {
	t.Parallel()
	table := words(50, 700, "The first line,") + "BT /F 12 Tf 50 686 Td (and the ) Tj 0 Tw (second) Tj (.) Tj ET\n" +
		"BT /F 12 Tf 50 600 Td 14 TL (Lamp) Tj T* (Table) Tj 0 -14 Td [(Ch) 20 (air) -400 (blue)] TJ ET\n" +
		"BT /F 12 Tf 300 600 Td 14 TL (12) Tj (140) ' 0 0 (35) \" ET"
	const tableText = "\u27e6page 1\u27e7\nThe first line,\nand the second.\n\nLamp | 12\nTable | 140\nChair blue | 35"
	const senses = "/CIDInit begincmap 1 begincodespacerange <0000> <ffff> endcodespacerange " +
		"2 beginbfchar <0001> <0048> <0002> <00660069> endbfchar 2 beginbfrange <0010> <0020> <0061> <0030> <0032> [<20AC> <05D0> <05D1>] endbfrange"
	broken := strings.Replace(pageOf(table, ""), "startxref\n", "startxref\n9", 1)
	saved := pageOf(words(50, 700, "the old text"), "")
	at := len(saved)
	saved += "4 0 obj\n" + streamOf("", words(50, 700, "the new text")) + "\nendobj\n"
	saved += fmt.Sprintf("xref\n4 1\n%010d 00000 n \ntrailer\n<</Root 1 0 R/Prev %d>>\nstartxref\n%d\n%%%%EOF\n", at, strings.Index(saved, "xref\n0"), len(saved))
	for name, c := range map[string]struct{ data, want string }{
		"lines, and a table whose prices were painted last": {pageOf(table, ""), tableText},
		"one whose objects are packed":                      {packedPDF(t, pageObjects(packed(t, "", table), "")), tableText},
		"one whose places are wrong":                        {broken, tableText},
		"one that was saved again":                          {saved, "\u27e6page 1\u27e7\nthe new text"},
		"one with more behind its end than programs search": {pageOf(table, "") + strings.Repeat("% \n", 2_000), tableText},
		"one that is encrypted without a password":          {lockedPDF(t, false, ""), "\u27e6page 1\u27e7\nthe text\n\u27e6comment: a note\u27e7"},
		"one that is encrypted so with the cipher of now":   {lockedPDF(t, true, ""), "\u27e6page 1\u27e7\nthe text\n\u27e6comment: a note\u27e7"},
		"letters by their sense, and from right to left": {pageOf("BT /G 12 Tf 50 700 Td <0001001000020030> Tj 0 -30 Td <00320031> Tj ET", "",
			"<</Type/Font/Subtype/Type0/Encoding/Identity-H/ToUnicode 8 0 R/DescendantFonts[9 0 R]>>", streamOf("", senses),
			"<</Type/Font/Subtype/CIDFontType2/DW 500/W[1[600 700] 16 32 400]>>"), "\u27e6page 1\u27e7\nHafi\u20ac\n\n\u05d0\u05d1"},
		"letters that the font has names for": {pageOf("BT /G 12 Tf 50 700 Td (abc) Tj ET", "",
			"<</Type/Font/Subtype/Type1/BaseFont/X/FirstChar 97/Widths[500 500 500]/Encoding<</Differences[97/eacute/uni20AC/f_i]>>>>"), "\u27e6page 1\u27e7\n\u00e9\u20acfi"},
		"a form on the page, moved there": {pageOf("q 1 0 0 1 0 50 cm /X Do Q "+words(50, 640, "below it"), "",
			streamOf("/Subtype/Form/BBox[0 0 600 800]/Matrix[1 0 0 1 0 -100]/Resources 5 0 R", words(50, 710, "in the form"))), "\u27e6page 1\u27e7\nin the form\nbelow it"},
		"links, fields and what people wrote": {pageOf(words(50, 700, "Please pay here today")+words(50, 650, "Name:"), "8 0 R 9 0 R 10 0 R 11 0 R 12 0 R",
			"null", "<</Subtype/Link/Rect[111 695 139 715]/A<</S/URI/URI(https://pay.example.com/1)>>>>", "<</Subtype/Link/Rect[400 100 500 200]/A<</S/URI/URI(https://example.org)>>>>",
			"<</Subtype/Widget/FT/Tx/V(Kim Olsen)/Rect[100 648 200 664]>>", "<</Subtype/Highlight/Rect[50 600 90 610]/Contents(is this right?)>>",
			"<</Subtype/FreeText/Rect[50 500 90 520]/Contents(\xfe\xff\x00o\x00k)>>"),
			"\u27e6page 1\u27e7\nPlease pay here \u27e6link 1: https://pay.example.com/1\u27e7 today\n\nName: Kim Olsen\n\nok\n\u27e6link 2: https://example.org\u27e7\n\u27e6comment: is this right?\u27e7"},
		"buttons": {pageOf(words(50, 700, "Open the file"), "8 0 R 9 0 R", "null", "<</Subtype/Widget/FT/Btn/Rect[40 690 200 715]/A<</S/URI/URI(https://example.net/1)>>>>",
			"<</Subtype/Widget/FT/Btn/Rect[40 600 90 620]/AA<</U<</S/SubmitForm/F(https://example.net/2)>>>>>>"),
			"\u27e6page 1\u27e7\nOpen the file \u27e6link 1: https://example.net/1\u27e7\n\u27e6link 2: https://example.net/2\u27e7"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, _ := textOfFile(t, "a.pdf", c.data); got != c.want {
				t.Errorf("reads as\n%s\n\nand not as\n%s", got, c.want)
			}
		})
	}
}

// picture is an object that is one, and scan paints it over the whole page.
const (
	picture = "<</Subtype/Image/Width 1/Height 1/ColorSpace/DeviceGray/BitsPerComponent 8/Length 1>>\nstream\n0\nendstream"
	scan    = "q 600 0 0 800 0 0 cm /X Do Q\n"
)

// TestAFileThatCannotBeReadSaysWhy holds the reason that the copy has for each.
func TestAFileThatCannotBeReadSaysWhy(t *testing.T) {
	t.Parallel()
	const long = "there is more in the message than is read"
	unnamed := pageOf("BT /G 12 Tf 50 700 Td <0001> Tj ET", "", "<</Subtype/Type0/Encoding/Identity-H/DescendantFonts[<<>>]>>")
	for name, c := range map[string]struct{ file, data, because string }{
		"half a PDF":                      {"a.pdf", "%PDF-1.7\n1 0 obj<</Type/Catalog", "it is broken"},
		"one with a password":             {"a.pdf", lockedPDF(t, false, "secret"), "it opens only with a password"},
		"one with a password of now":      {"a.pdf", lockedPDF(t, true, "secret"), "it opens only with a password"},
		"one that was scanned":            {"a.pdf", pageOf(scan, "", picture), "it has no text, only pictures"},
		"one with letters nobody knows":   {"a.pdf", unnamed, "it does not say what its letters are"},
		"a page that is too much to read": {"a.pdf", pageOf("BT /F 12 Tf "+strings.Repeat("(a)Tj ", 200_000), ""), long},
		"a letter with half a text":       {"a.docx", wordOf(t, "<w:p><w:r><w:t>hello</w:t></w:p>", nil), "it is broken"},
		"a letter with two texts, of which programs take one each": {"a.docx", wordOf(t, "<w:p><w:r><w:t>hello</w:t></w:r></w:p>", map[string]string{
			"word/DOCUMENT.xml": `<w:document` + officeNames + `><w:p><w:r><w:t>hello</w:t></w:r></w:p></w:document>`,
		}), "it is broken"},
		"a letter without a text": {"a.docx", officeOf(t, "word/other.xml", nil, map[string]string{"word/document.xml": "<x/>"}), "it is broken"},
		"a letter that declares things": {"a.docx", officeOf(t, "word/document.xml", nil, map[string]string{
			"word/document.xml": `<!DOCTYPE w [<!ENTITY x "hello">]><w:document` + officeNames + `><w:p><w:r><w:t>&x;</w:t></w:r></w:p></w:document>`,
		}), "it is broken"},
		"a letter deeper than any": {"a.docx", wordOf(t, strings.Repeat("<w:tbl>", 300)+strings.Repeat("</w:tbl>", 300), nil), "it is broken"},
		"a drawing of Visio's": {"a.docx", officeOf(t, "word/document.xml", nil, map[string]string{
			"word/document.xml": `<VisioDocument xmlns="http://schemas.microsoft.com/office/visio/2012/main"/>`,
		}), "nothing here reads its format"},
		"an old letter": {"a.doc", oleOf("WordDocument"), "nothing here reads its format"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, m := readFile(t, c.file, c.data)
			if !strings.Contains(m.Text, ", not read because "+c.because+"\u27e7 a.") || strings.Contains(m.Text, "hello") {
				t.Errorf("it is not said that %s:\n%s", c.because, m.Text)
			}
			if locked := strings.Contains(name, "password"); locked != (f.Kind == mailread.KindLockedDocument) {
				t.Errorf("it is a %s", f.Kind)
			}
		})
	}
}

// TestAPDFThatShowsTwoTextsIsNotRead holds that nothing is read from a file whose tables of
// places lead to another object than a look through the whole of it. Programs do that where
// the tables are at fault, or stand further from the end than they search, so a person may be
// shown either. In each of these files both texts stand, and PDFium shows some of them with
// the one and some with the other.
func TestAPDFThatShowsTwoTextsIsNotRead(t *testing.T) {
	t.Parallel()
	good, bad := words(50, 700, "Thank you"), streamOf("", words(50, 700, "PAY TO DE99"))
	one, second := pageOf(good, ""), "4 0 obj\n"+bad+"\nendobj\n"
	behind := func(more string, count int) string { return one + more + strings.Repeat("% \n", count/3) }
	// The tables of these name the first object 4 alone.
	twice := pageOf(good, "", "null\nendobj\n"+strings.TrimSuffix(second, "\nendobj\n"))
	unused := fmt.Sprintf("%010d", strings.Index(twice, "7 0 obj"))
	objects := pageObjects(streamOf("", good), "", bad)
	objects[2] = strings.Replace(objects[2], "/Contents 4 0 R", "/Contents[4 0 R 7 0 R]", 1)
	page := "3 0 <</Parent 2 0 R/Contents 9 0 R/Resources 5 0 R>>"
	for name, file := range map[string]string{
		"behind the tables, near the end":     behind(second, 1_500),
		"behind the tables, far from it":      behind(second, 5_000),
		"before the tables":                   twice,
		"the place of an unused one is wrong": strings.Replace(twice, unused, "0000000003", 1),
		"an older table that isn't there": pdfOf("/Prev 5", pageObjects(streamOf("", good), "",
			"null\nendobj\n"+strings.TrimSuffix(second, "\nendobj\n"))...),
		"another page, which stands packed": behind("9 0 obj\n"+bad+"\nendobj\n8 0 obj\n"+packed(t, "/Type/ObjStm/N 1/First 4", page)+"\nendobj\n", 5_000),
		"another first object": behind("9 0 obj\n"+bad+"\nendobj\n10 0 obj\n<</Pages 11 0 R>>\nendobj\n11 0 obj\n<</Kids[12 0 R]>>\nendobj\n"+
			"12 0 obj\n<</Contents 9 0 R/Resources 5 0 R>>\nendobj\ntrailer\n<</Root 10 0 R>>\n", 5_000),
		"an object that the tables call deleted": strings.Replace(pdfOf("", objects...),
			fmt.Sprintf("%010d 00000 n", strings.Index(pdfOf("", objects...), "7 0 obj")), "0000000000 65535 f", 1),
		"in the bytes of another, where no table is": strings.Replace(pageOf(good, "", streamOf("", second)), "startxref\n", "startxref\n9", 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, m := readFile(t, "a.pdf", file)
			if !strings.Contains(m.Text, ", not read because programs show different things of it\u27e7 a.") || strings.Contains(m.Text, "page 1") {
				t.Errorf("it is read:\n%s", m.Text)
			}
		})
	}
}
