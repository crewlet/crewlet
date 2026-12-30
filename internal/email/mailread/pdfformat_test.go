package mailread_test

import (
	"bytes"
	"compress/flate"
	"compress/lzw"
	"encoding/ascii85"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	"golang.org/x/text/encoding/unicode"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// TestAStreamIsReadThroughItsFilters holds that the text of a page is read whichever way it was
// packed in (ISO 32000-1, section 7.4).
func TestAStreamIsReadThroughItsFilters(t *testing.T) {
	t.Parallel()
	content := strings.Repeat(" ", 3_000) + words(50, 700, "the text") // so long that the codes of LZW reach every length
	written := func(w func(*bytes.Buffer)) string {
		var b bytes.Buffer
		w(&b)
		return b.String()
	}
	in85 := func(data string) string {
		return written(func(b *bytes.Buffer) {
			w := ascii85.NewEncoder(b)
			_, _ = w.Write([]byte(data))
			_ = w.Close()
			b.WriteString("~>")
		})
	}
	for name, stream := range map[string]string{
		"deflated":                 packed(t, "", content),
		"deflated, without a head": streamOf("/Filter/FlateDecode", deflated(t, content)[2:]),
		"deflated, and broken off": streamOf("/Filter/FlateDecode", written(func(b *bytes.Buffer) {
			w, _ := flate.NewWriter(b, flate.BestSpeed)
			_, _ = w.Write([]byte(content))
			_ = w.Flush()
		})),
		"in hex":            streamOf("/Filter/ASCIIHexDecode", hex.EncodeToString([]byte(content))+">"),
		"in letters":        streamOf("/Filter/ASCII85Decode", in85(content)),
		"in letters, twice": streamOf("/Filter[/ASCII85Decode/FlateDecode]", in85(deflated(t, content))),
		"LZW":               streamOf("/Filter/LZWDecode", asLZW(content)),
		"LZW as others do it": streamOf("/Filter/LZWDecode/DecodeParms<</EarlyChange 0>>", written(func(b *bytes.Buffer) {
			w := lzw.NewWriter(b, lzw.MSB, 8)
			_, _ = w.Write([]byte(content))
			_ = w.Close()
		})),
		"by what differs from its row above": packed(t, "/DecodeParms<</Predictor 15/Columns 8>>", asRows(content)),
		"by what differs from its neighbor":  packed(t, "/DecodeParms<</Predictor 2/Columns 8>>", asDifferences(content)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const want = "\u27e6page 1\u27e7\nthe text"
			if got, _ := textOfFile(t, "a.pdf", pdfOf("", pageObjects(stream, "")...)); got != want {
				t.Errorf("reads as\n%s\n\nand not as\n%s", got, want)
			}
		})
	}
}

// asLZW is data in the codes of LZW, each byte by itself. A code is a bit longer from the one on
// that is one before the last of its length.
func asLZW(data string) string {
	const clear, end = 256, 257
	var out []byte
	bits, have, width := 0, 0, 9
	put := func(code int) {
		for bits, have = bits<<width|code, have+width; have >= 8; have -= 8 {
			out = append(out, byte(bits>>(have-8)))
		}
		bits &= 1<<have - 1
	}
	put(clear)
	for i := range len(data) {
		put(int(data[i]))
		if known := end + 1 + i; known+1 == 1<<width {
			width++
		}
	}
	put(end)
	width = 8
	put(0)
	return string(out)
}

// asRows is data in rows of eight bytes, of which each is written in another of the five ways of
// a PNG (W3C, Portable Network Graphics, section 9.2).
func asRows(data string) string {
	const row = 8
	var out []byte
	above := make([]byte, row)
	for i := 0; i*row < len(data); i++ {
		now := []byte((data[i*row:] + strings.Repeat(" ", row))[:row])
		out = append(out, byte(i%5))
		for at, c := range now {
			var left, corner int
			if at > 0 {
				left, corner = int(now[at-1]), int(above[at-1])
			}
			up := int(above[at])
			nearest := slices.MinFunc([]int{left, up, corner}, func(a, b int) int {
				return max(a-left-up+corner, left+up-corner-a) - max(b-left-up+corner, left+up-corner-b)
			})
			out = append(out, c-byte([]int{0, left, up, (left + up) / 2, nearest}[i%5]))
		}
		above = now
	}
	return string(out)
}

// asDifferences is data in rows of eight bytes, of which each is what it differs by from the one
// before it (TIFF 6.0, section 14).
func asDifferences(data string) string {
	out := []byte(data)
	for i := range out {
		if i%8 > 0 {
			out[i] -= data[i-1]
		}
	}
	return string(out)
}

// TestTheLettersOfAFont holds which text a page has in fonts whose codes are not those of Latin
// letters, and in ones that are said to be others than they are.
func TestTheLettersOfAFont(t *testing.T) {
	t.Parallel()
	const thanks, pay = "BT /G 12 Tf 50 700 Td (PAY) Tj ET", "/ToUnicode 8 0 R"
	const senses = "2 beginbfchar <50> <0054> <41> <0048> endbfchar"
	font := func(about string) string {
		return pageOf(thanks, "", "<</Type/Font/Subtype/Type1/BaseFont/Helvetica"+about+">>", streamOf("", senses), "<</FontFile3 10 0 R>>", streamOf("", "x"))
	}
	coded := func(name string, in encoding.Encoding, text string) string {
		codes, err := in.NewEncoder().String(text)
		if err != nil {
			t.Fatal(err)
		}
		return pageOf(fmt.Sprintf("BT /G 12 Tf 50 700 Td <%x> Tj ET", codes), "",
			"<</Type/Font/Subtype/Type0/BaseFont/X/Encoding/"+name+"/DescendantFonts[<</Subtype/CIDFontType0>>]>>")
	}
	const japan, china, taiwan, korea = "ご請求 100 円", "发票 100 元", "發票 100 元", "청구서 100 원"
	for name, c := range map[string]struct {
		file, want string
		other      bool
	}{
		"Japanese as on Windows":              {coded("90ms-RKSJ-H", japanese.ShiftJIS, japan+"ｱ"), japan + "ｱ", false},
		"Japanese as on Unix":                 {coded("EUC-H", japanese.EUCJP, japan), japan, false},
		"Japanese in Unicode":                 {coded("UniJIS-UCS2-H", unicode.UTF16(unicode.BigEndian, unicode.IgnoreBOM), japan), japan, false},
		"Chinese":                             {coded("GBK-EUC-H", simplifiedchinese.GBK, china), china, false},
		"Chinese as in Taiwan":                {coded("ETen-B5-H", traditionalchinese.Big5, taiwan), taiwan, false},
		"Korean":                              {coded("KSCms-UHC-H", korean.EUCKR, korea), korea, false},
		"a font that the file has":            {font("/FontDescriptor 9 0 R/Encoding/WinAnsiEncoding" + pay), "THY", false},
		"one that it hasn't, by its encoding": {font("/Encoding/WinAnsiEncoding" + pay), "PAY", true},
		"one of which it says no encoding":    {font(pay), "THY", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, m := textOfFile(t, "a.pdf", c.file)
			if want := "\u27e6page 1\u27e7\n" + c.want; got != want {
				t.Errorf("reads as\n%s\n\nand not as\n%s", got, want)
			}
			if other := slices.Contains(m.Signs, mailread.Sign{Kind: mailread.SignOtherLetters, Count: 1, Example: c.want}); other != c.other {
				t.Errorf("that it says other letters is %t: %v", other, m.Signs)
			}
		})
	}
}

// TestWhereAPageHasItsText holds that text stands in the copy as it stands on the page, whatever
// moved it there (sections 9.3 and 9.4).
func TestWhereAPageHasItsText(t *testing.T) {
	t.Parallel()
	next := func(x int) string { return fmt.Sprintf(" ET BT /F 12 Tf %d 700 Td (s) Tj ET", x) }
	const at = "BT /F 12 Tf 50 700 Td "
	for name, c := range map[string]struct{ content, want string }{
		"letters further apart":         {at + "3 Tc (Chair) Tj" + next(92), "Chairs"},
		"wider letters":                 {at + "200 Tz (Chair) Tj" + next(105), "Chairs"},
		"wider blanks":                  {at + "20 Tw (a Chair) Tj" + next(108), "a Chairs"},
		"letters that are raised":       {at + "(first) Tj 30 Ts (above) Tj ET", "first\n\nabove"},
		"lines by the one before":       {at + "(one) Tj 0 -14 TD (two) Tj T* (three) Tj ET", "one\ntwo\nthree"},
		"the same letters twice":        {at + "(Total) Tj ET BT /F 12 Tf 50.4 700 Td (Total) Tj ET", "Total"},
		"the same letters side by side": {at + "(ll) Tj ET BT /F 12 Tf 55.4 700 Td (l) Tj ET", "lll"},
		"a word before its neighbor":    {words(80, 700, "world") + words(50, 700, "hello"), "hello world"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, _ := textOfFile(t, "a.pdf", pageOf(c.content, "")); got != "\u27e6page 1\u27e7\n"+c.want {
				t.Errorf("reads as\n%s\n\nand not as\n%s", got, c.want)
			}
		})
	}
}
