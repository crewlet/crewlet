package mailread_test

import (
	"fmt"
	"maps"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// many is what one of them is, each with its number, as often as count says.
func many(count int, one string) string {
	var b strings.Builder
	for i := range count {
		b.WriteString(strings.ReplaceAll(one, "#", strconv.Itoa(i)))
	}
	return b.String()
}

// worstFiles are the messages with a file that takes the most work, each of one kind and of at
// most length bytes. Nearly all are small: what they do is said in few words.
func worstFiles(t testing.TB, length int) map[string]func() []byte {
	room := length*70/100 - 2<<10 // of a file that is sent in base64
	pdf := func(data string) []byte { return withFile("a.pdf", []byte(data)) }
	page := func(content string, more ...string) []byte {
		return pdf(pdfOf("", pageObjects(packed(t, "", content), "", more...)...))
	}
	fonts := func(font string, more ...string) []byte { // a thousand of one kind
		objects := pageObjects(packed(t, "", "BT "+many(1_000, "/F# 9 Tf (abab) Tj ")), "", more...)
		objects[4] = "<</Font<<" + many(1_000, "/F# "+font) + ">>>>"
		return pdf(pdfOf("", objects...))
	}
	word := func(body, looks string) []byte { return withFile("a.docx", []byte(wordOf(t, body, styles(looks)))) }
	book := func(table string, more map[string]string) []byte {
		return withFile("a.xlsx", []byte(excelOf(t, table, more)))
	}
	const run, codes = `<w:p><w:r><w:t>a</w:t></w:r></w:p>`, "<</Subtype/Type0/Encoding 8 0 R/DescendantFonts[9 0 R]/ToUnicode 8 0 R>>"
	long := strings.Repeat("a", 100_000)
	return map[string]func() []byte{
		"letters of a page, each by itself": func() []byte { return page("BT /F 9 Tf " + many(3_000_000, "(a)Tj ")) },
		"words on one spot":                 func() []byte { return page("BT /F 9 Tf " + many(90_000, "1 0 0 1 50 700 Tm (a#)Tj ")) },
		"words that stand before one another": func() []byte {
			return page("BT /F 1 Tf -10 0 0 9 500 700 Tm " + many(90_000, "1 0 0 1 -10 0 Tm (a#)Tj "))
		},
		"words over many boxes": func() []byte {
			return page(many(20_000, "9 9 5 5 re f ") + "BT /F 9 Tf " + many(90_000, "1 0 0 1 550 700 Tm (a#)Tj "))
		},
		"corners of a path":   func() []byte { return page(strings.Repeat("0 0 m "+strings.Repeat("9 9 l ", 40)+"f ", 60_000)) },
		"looks that are kept": func() []byte { return page(strings.Repeat("q ", 3_000_000) + words(50, 700, "a")) },
		"codes of four bytes": func() []byte {
			var b strings.Builder
			for i := range 100_000 {
				fmt.Fprintf(&b, "%08d", i)
			}
			return page("BT /G 9 Tf <"+b.String()+"> Tj", codes, packed(t, "", "begincodespacerange <00000000> <ffffffff> endcodespacerange"), "<<>>")
		},
		"lengths of codes": func() []byte {
			return page("BT /G 9 Tf ("+strings.Repeat("abcd", 100_000)+") Tj", codes,
				packed(t, "", "begincodespacerange "+strings.Repeat("<00000001> <00000001> ", 100_000)+" endcodespacerange"), "<<>>")
		},
		"parts of a page that a layer has": func() []byte {
			return page(strings.Repeat("/OC /L BDC EMC ", 200_000), "<</OCGs 8 0 R>>", "["+strings.Repeat("9 0 R ", 100_000)+"]")
		},
		"forms in forms": func() []byte {
			return page("/X Do", streamOf("/Subtype/Form/Resources<</XObject<</X 8 0 R>>>>", strings.Repeat("/X Do ", 1_000)),
				streamOf("/Subtype/Form/Resources<</XObject<</X 9 0 R>>>>", strings.Repeat("/X Do ", 1_000)), streamOf("/Subtype/Form/Resources 5 0 R", strings.Repeat("0 g ", 1_000)))
		},
		"widths that all fonts share": func() []byte {
			return fonts("<</Subtype/TrueType/FirstChar 0/Widths 7 0 R>>", "["+strings.Repeat("1 ", room/2-60_000)+"]")
		},
		"a width for every letter": func() []byte {
			return fonts("<</Subtype/Type0/Encoding/Identity-H/DescendantFonts[7 0 R]>>", "<</W["+strings.Repeat("1 1 1 ", room/6-20_000)+"]>>")
		},
		"letters that all fonts have a sense for": func() []byte {
			return fonts("<</Subtype/TrueType/ToUnicode 7 0 R>>",
				packed(t, "", "beginbfchar "+strings.Repeat("<01> <0041> ", 1_000_000)+"endbfchar"))
		},
		"notes that all pages share": func() []byte {
			objects := pageObjects("null", "", "["+strings.Repeat("8 0 R ", room/8)+"]", "<</Subtype/Link/Rect[0 0 9 9]/A<</S/URI/URI(http://a.example)>>>>")
			objects[1], objects[2] = "<</Kids["+strings.Repeat("3 0 R ", 1_000)+"]>>", "<</Contents 4 0 R/Annots 7 0 R>>"
			return pdf(pdfOf("", objects...))
		},
		"links on every letter": func() []byte {
			objects := pageObjects(packed(t, "", "BT /F 9 Tf 50 700 Td ("+strings.Repeat("a", 90_000)+") Tj"), "", "<</Subtype/Link/Rect[0 0 9 9]/A<</S/URI/URI(http://a.example)>>>>")
			objects[2] = "<</Parent 2 0 R/Contents 4 0 R/Resources 5 0 R/Annots[" + strings.Repeat("7 0 R ", 30_000) + "]>>"
			return pdf(pdfOf("", objects...))
		},
		"pages of pages": func() []byte {
			objects := pageObjects("null", "")
			objects[1] = "<</Kids[" + strings.Repeat("2 0 R ", 1_000) + "]>>"
			return pdf(pdfOf("", objects...))
		},
		"lengths that stand elsewhere, one behind another": func() []byte {
			return pdf("%PDF-1.7 1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj 2 0 obj<</Kids[3 0 R]>>endobj 3 0 obj<</Contents 10 0 R>>endobj " +
				strings.ReplaceAll(many(min(room/60, 300_000), "1# 0 obj<</Length 1@ 0 R>>stream\nendstream endobj "), "@", "0"))
		},
		"tables of places with one long text": func() []byte {
			const tables, each = 1_000, "xref 0 1 5 (" // of which every one begins in the text of the one before
			b := strings.Builder{}
			b.WriteString("%PDF-1.7 " + strings.Repeat(each, tables) + strings.Repeat("a", room-60*tables))
			for i := range tables {
				fmt.Fprintf(&b, ") f trailer<</Root 1 0 R/Prev %d>>", len("%PDF-1.7 ")+len(each)*(tables-i))
			}
			return pdf(b.String() + " startxref 9")
		},
		"ends of a file":        func() []byte { return pdf(pageOf("", "")[:200] + many(room/40, "trailer<</Root 1 0 R/A# 1>>")) },
		"beginnings of objects": func() []byte { return pdf("%PDF-1.7 " + fill("1 0 obj ", room)) },
		"empty dictionaries":    func() []byte { return pdf("%PDF-1.7 1 0 obj[" + fill("<<>>", room)) },
		"a stream that is packed eight times": func() []byte {
			content := strings.Repeat(" ", 15<<20)
			for range 8 {
				content = deflated(t, content)
			}
			return pdf(pdfOf("", pageObjects(streamOf("/Filter["+strings.Repeat("/FlateDecode", 8)+"]", content), "")...))
		},
		"lists in lists of a page":    func() []byte { return page(strings.Repeat("[", 22_000_000)) },
		"numbers without an operator": func() []byte { return page(strings.Repeat("0 ", 11_000_000)) },
		"a page of blanks":            func() []byte { return page(strings.Repeat(" ", 16<<20)) },
		"rows of a picture with large numbers": func() []byte {
			return pdf(pdfOf("", pageObjects(packed(t, "/DecodeParms<</Predictor 12/Colors 65536/BitsPerComponent 65536/Columns 65536>>", "abc"), "")...))
		},
		"texts that do not end": func() []byte { return pdf("%PDF-1.7 " + fill("1 0 obj(/XRef ", room)) },
		"one long text that all objects of a stream are": func() []byte {
			heads := many(300_000, "# 0 ")
			return pdf("%PDF-1.7\n1 0 obj " + packed(t, fmt.Sprintf("/Type/ObjStm/N 9/First %d", len(heads)), heads+"("+strings.Repeat("a", 10<<20)+")") + " endobj")
		},
		"streams without anything in them": func() []byte {
			objects := pageObjects("["+strings.Repeat("7 0 R ", room/8)+"]", "", packed(t, "", ""))
			return pdf(pdfOf("", objects...))
		},
		"links with one long address on a page": func() []byte {
			objects := pageObjects("null", "", "<</Subtype/Link/Rect[0 0 9 9]/A<</S/URI/URI 8 0 R>>>>", "(http://"+strings.Repeat("a", room/2)+")")
			objects[2] = "<</Contents 4 0 R/Annots[" + strings.Repeat("7 0 R ", 40_000) + "]>>"
			return pdf(pdfOf("", objects...))
		},
		"a color of many parts": func() []byte {
			objects := pageObjects(packed(t, "", "/C cs "+strings.Repeat("0 sc ", 1_000_000)), "", "<</N 2147483647>>")
			objects[4] = "<</ColorSpace<</C[/Indexed[/ICCBased 7 0 R]9(abc)]>>>>"
			return pdf(pdfOf("", objects...))
		},
		"names of letters that all fonts have": func() []byte {
			return fonts("<</Subtype/Type1/Encoding<</Differences 7 0 R>>>>", "["+strings.Repeat("/a_b_x ", room/8)+"]")
		},
		"a font with a long name": func() []byte {
			objects := pageObjects(packed(t, "", "BT "+strings.Repeat("/F 9 Tf ", 1_000_000)), "")
			objects[4] = "<</Font<</F<</Subtype/Type1/BaseFont/" + strings.Repeat("a", room/2) + ">>>>>>"
			return pdf(pdfOf("", objects...))
		},
		"letters that say a lot": func() []byte {
			var all strings.Builder
			for i := range 1 << 16 {
				all.Write([]byte{'\\', byte(i >> 8), '\\', byte(i)})
			}
			return page("BT /G 9 Tf ("+all.String()+") Tj", "<</Subtype/Type0/Encoding/Identity-H/DescendantFonts[<<>>]/ToUnicode 8 0 R>>",
				packed(t, "", "beginbfrange <0000> <ffff> <"+strings.Repeat("0061", 100_000)+"> endbfrange"))
		},
		"all letters of many fonts": func() []byte {
			var codes strings.Builder
			for i := range 100 * 100 {
				codes.Write([]byte{byte(0x5d + i/100), byte(0x5d + i%100)})
			}
			objects := pageObjects(packed(t, "", "BT "+many(700, "/F# 9 Tf ("+codes.String()+") Tj ")), "", "<</Subtype/Type0/Encoding/Identity-H/DescendantFonts[<<>>]/ToUnicode 0 0 R>>")
			objects[4] = "<</Font<<" + many(700, "/F# <</Subtype/Type0/Encoding/Identity-H/DescendantFonts[<<>>]>>") + ">>>>"
			return pdf(pdfOf("", objects...))
		},
		"words on two lines in turns": func() []byte {
			return page("BT /F 9 Tf " + many(50_000, "1 0 0 1 # 700 Tm (a) Tj 1 0 0 1 # 600 Tm (b) Tj "))
		},
		"many pages of pages": func() []byte {
			objects := pageObjects("null", "")
			objects[1] = "<</Kids[" + strings.Repeat("2 0 R ", room/8) + "]>>"
			return pdf(pdfOf("", objects...))
		},
		"attributes of an element":       func() []byte { return word("<w:p "+strings.Repeat(`a="" `, 4<<20)+"/>", "") },
		"elements in elements of a file": func() []byte { return word(strings.Repeat("<w:sdt>", room/8), "") },
		"paragraphs of a letter":         func() []byte { return word(strings.Repeat(run, 700_000), "") },
		"hidden paragraphs": func() []byte {
			return word(strings.Repeat(`<w:p><w:r><w:rPr><w:vanish/></w:rPr><w:t>a</w:t></w:r></w:p>`, 400_000), "")
		},
		"styles of a letter": func() []byte {
			return word(strings.Repeat(`<w:p><w:pPr><w:pStyle w:val="S9"/></w:pPr></w:p>`, 200_000), many(100_000, `<w:style w:styleId="S#"><w:basedOn w:val="S#"/><w:rPr><w:b/></w:rPr></w:style>`))
		},
		"prefixes that are declared": func() []byte {
			return word(strings.Repeat("<w:p "+many(60_000, `xmlns:a#="" `)+">", min(room/200_000, 20)), "")
		},
		"versions that need a lot": func() []byte {
			return word("<a "+many(20_000, `xmlns:a#="" `)+` xmlns:w="`+officeOpen+`wordprocessingml/2006/main">`+
				strings.Repeat(`<mc:AlternateContent><mc:Choice Requires="w w w w w w w w w w w w w"/></mc:AlternateContent>`, 200_000)+"</a>", "")
		},
		"lists of a letter": func() []byte {
			return withFile("a.docx", []byte(wordOf(t, "", map[string]string{"word/numbering.xml": `<w:numbering` + officeNames + `>` +
				many(min(room/9, 200_000), `<w:abstractNum w:abstractNumId="#"><w:lvl/></w:abstractNum>`) + many(min(room/9, 300_000), `<w:num w:numId="#"/>`) + `</w:numbering>`})))
		},
		"items with a long label": func() []byte {
			const item = `<w:p><w:pPr><w:numPr><w:ilvl w:val="8"/><w:numId w:val="1"/></w:numPr></w:pPr></w:p>`
			return withFile("a.docx", []byte(wordOf(t, strings.Repeat(item, 300_000), map[string]string{"word/numbering.xml": `<w:numbering` + officeNames + `>` +
				`<w:abstractNum w:abstractNumId="1">` + many(9, `<w:lvl w:ilvl="#"><w:start w:val="780"/><w:numFmt w:val="lowerLetter"/><w:lvlText w:val="`+strings.Repeat("%9%8", 60)+`"/><w:rPr><w:vanish/></w:rPr></w:lvl>`) +
				`</w:abstractNum><w:num w:numId="1"><w:abstractNumId w:val="1"/></w:num></w:numbering>`})))
		},
		"footnotes of a letter": func() []byte { return word("<w:p>"+many(200_000, `<w:footnoteReference w:id="#"/>`)+"</w:p>", "") },
		"fields of a letter": func() []byte {
			return word("<w:p>"+strings.Repeat(`<w:fldChar w:fldCharType="begin"/><w:instrText>x</w:instrText>`, 200_000)+"</w:p>", "")
		},
		"old drawings of a letter": func() []byte {
			return word("<w:p><w:r><w:pict>"+many(100_000, `<v:shapetype id="#" path="m"/><v:rect type="#" fillcolor="red [9]"/>`)+"</w:pict></w:r></w:p>", "")
		},
		"old drawings with one long color": func() []byte {
			return word("<w:p><w:r><w:pict>"+`<v:shapetype id="a" fillcolor="`+strings.Repeat("aB", 100_000)+`"/>`+strings.Repeat(`<v:rect type="#a"/>`, length/50)+"</w:pict></w:r></w:p>", "")
		},
		"fills of an old drawing with one": func() []byte {
			return word("<w:p><w:r><w:pict>"+`<v:rect fillcolor="`+strings.Repeat("aB", 100_000)+`">`+strings.Repeat(`<v:fill/>`, length/40)+"</v:rect></w:pict></w:r></w:p>", "")
		},
		"attributes in an old drawing": func() []byte {
			return word("<w:p><w:r><w:pict><v:rect>"+strings.Repeat("<v:fill "+strings.Repeat(`a="" `, 1_000)+"/>", length/7_000)+"</v:rect></w:pict></w:r></w:p>", "")
		},
		"colors that an old drawing runs through": func() []byte {
			return word("<w:p><w:r><w:pict><v:rect>"+strings.Repeat(`<v:fill colors="`+strings.Repeat("0 a;", 1_000)+`"/>`, length/6_000)+"</v:rect></w:pict></w:r></w:p>", "")
		},
		"old drawings in old drawings": func() []byte {
			return word("<w:p><w:r><w:pict>"+strings.Repeat(strings.Repeat("<v:rect>", 80)+strings.Repeat("<w:p/>", 2_000)+strings.Repeat("</v:rect>", 80), 200)+"</w:pict></w:r></w:p>", "")
		},
		"links of one long namespace": func() []byte {
			return word(`<w:p xmlns:x="`+strings.Repeat("aB", 400_000)+`">`+strings.Repeat(`<w:hyperlink x:id="a"/>`, 500_000)+"</w:p>", "")
		},
		"lines of old WordArt": func() []byte {
			return word("<w:p><w:r><w:pict>"+strings.Repeat(`<v:shape><v:textpath string="`+strings.Repeat("a&#10;", 1_000)+`"/></v:shape>`, length/10_000)+"</w:pict></w:r></w:p>", "")
		},
		"tables in tables of a letter": func() []byte {
			return word(strings.Repeat(strings.Repeat("<w:tbl><w:tr><w:tc>", 80)+run+strings.Repeat("</w:tc></w:tr></w:tbl>", 80), 1_000), "")
		},
		"cells that share one long text": func() []byte {
			return book("<sheetData><row>"+strings.Repeat(`<c t="s"><v>0</v></c>`, 600_000)+"</row></sheetData>", map[string]string{
				"xl/sharedStrings.xml": `<sst` + excelNames + `><si>` + strings.Repeat(`<t>`+strings.Repeat("a ", 400_000)+`</t>`, 10) + `</si></sst>`,
			})
		},
		"hidden cells that do": func() []byte {
			return book(`<sheetData><row hidden="1">`+strings.Repeat(`<c t="s"><v>0</v></c>`, 600_000)+"</row></sheetData>", map[string]string{
				"xl/sharedStrings.xml": `<sst` + excelNames + `><si>` + strings.Repeat(`<t>`+strings.Repeat("a ", 400_000)+`</t>`, 10) + `</si></sst>`,
			})
		},
		"a long format that all numbers have": func() []byte {
			return book("<sheetData><row>"+strings.Repeat(`<c s="1"><v>1</v></c>`, 500_000)+"</row></sheetData>", map[string]string{
				"xl/styles.xml": `<styleSheet` + excelNames + `><numFmts><numFmt numFmtId="164" formatCode="0` + strings.Repeat("_x", 250_000) + `"/></numFmts><cellXfs><xf/>` + strings.Repeat(`<xf numFmtId="164"/>`, 10_000) + `</cellXfs></styleSheet>`,
			})
		},
		"texts in a long format": func() []byte {
			return book("<sheetData><row>"+strings.Repeat(`<c s="1" t="str"><v>1</v></c>`, 3_000)+"</row></sheetData>", map[string]string{
				"xl/styles.xml": `<styleSheet` + excelNames + `><numFmts><numFmt numFmtId="164" formatCode="@` + strings.Repeat("_x", 100_000) + `"/></numFmts><cellXfs><xf/><xf numFmtId="164"/></cellXfs></styleSheet>`,
			})
		},
		"formats of many words": func() []byte {
			return book("", map[string]string{"xl/styles.xml": `<styleSheet` + excelNames + `><numFmts>` +
				strings.Repeat(`<numFmt numFmtId="164" formatCode="@d`+strings.Repeat("x", 1_000_000)+`"/>`, 20) + `</numFmts></styleSheet>`})
		},
		"formats of many parts": func() []byte {
			return book("", map[string]string{"xl/styles.xml": `<styleSheet` + excelNames + `><numFmts>` +
				many(23_000, `<numFmt numFmtId="#" formatCode="`+strings.Repeat(";", 1_020)+`"/>`) + `</numFmts></styleSheet>`})
		},
		"looks of cells": func() []byte {
			return book("", map[string]string{"xl/styles.xml": `<styleSheet` + excelNames + `><cellXfs>` + strings.Repeat(`<xf/>`, 4_700_000) + `</cellXfs></styleSheet>`})
		},
		"cells that are merged again and again": func() []byte {
			return book("<sheetData>"+strings.Repeat("<row><c><v>1</v></c></row>", 10_000)+"</sheetData><mergeCells>"+
				strings.Repeat(`<mergeCell ref="A1:Z99999"/>`, 500_000)+"</mergeCells>", nil)
		},
		"hidden columns of a table": func() []byte {
			return book("<cols>"+strings.Repeat(`<col min="9" max="9" hidden="1"/>`, 200_000)+"</cols><sheetData>"+strings.Repeat(`<row><c><v>1</v></c></row>`, 200_000)+"</sheetData>", nil)
		},
		"tables of a book": func() []byte {
			return book("", map[string]string{"xl/workbook.xml": `<workbook` + excelNames + `><sheets>` + strings.Repeat(`<sheet name="a" r:id="rId1"/>`, 500_000) + `</sheets></workbook>`})
		},
		// These say one long name and lead to it from everywhere, and nothing else in them is much.
		"styles with a long name": func() []byte {
			return word("", strings.ReplaceAll(`<w:style w:styleId="a"><w:basedOn w:val="@"/></w:style><w:style w:styleId="@"><w:basedOn w:val="@"/></w:style>`, "@", long)+
				many(3_000, `<w:style w:styleId="#"><w:basedOn w:val="a"/></w:style>`))
		},
		"a list with a long name": func() []byte {
			return word(strings.Repeat(`<w:p><w:pPr><w:pStyle w:val="a"/></w:pPr></w:p>`, 3_000), `<w:style w:styleId="a"><w:pPr><w:numPr><w:numId w:val="`+long+`"/></w:numPr></w:pPr></w:style>`)
		},
		"elements of a long namespace": func() []byte {
			return word(`<a xmlns:x="`+long+`">`+strings.Repeat("<x:a/>", 3_000)+"</a>", "")
		},
		"fields with a long link": func() []byte {
			return word(`<w:p><w:fldChar w:fldCharType="begin"/><w:instrText>HYPERLINK "https://`+strings.Repeat("a", 500_000)+`"</w:instrText>`+
				strings.Repeat(`<w:fldChar w:fldCharType="separate"/>`, 1_000_000)+"</w:p>", "")
		},
		"links with one long address": func() []byte {
			return withFile("a.docx", []byte(wordOf(t, "<w:p>"+strings.Repeat(`<w:hyperlink r:id="a"/>`, 1_000_000)+"</w:p>", map[string]string{
				"word/_rels/document.xml.rels": usedBy("a", "hyperlink", "!https://"+strings.Repeat("a", 500_000)),
			})))
		},
		"a comment without words that all have": func() []byte {
			return withFile("a.docx", []byte(wordOf(t, "<w:p>"+strings.Repeat(`<w:commentReference w:id="0"/>`, 1_000_000)+"</w:p>", map[string]string{
				"word/comments.xml": `<w:comments` + officeNames + `><w:comment w:id="0"><w:t>` + strings.Repeat("\u200b", 1_000) + `</w:t></w:comment></w:comments>`,
			})))
		},
		"tops of the page that are empty": func() []byte {
			return withFile("a.docx", []byte(wordOf(t, "", map[string]string{
				"word/_rels/document.xml.rels": strings.Replace(usedBy("a", "x", "x"), "<Relationship ", strings.Repeat(`<Relationship Type="header" Target="a"/>`, 600_000)+"<Relationship ", 1), "word/a": "",
			})))
		},
		"a text of many pieces in all cells": func() []byte {
			return book("<sheetData><row>"+strings.Repeat(`<c t="s"><v>0</v></c>`, 600_000)+"</row></sheetData>", map[string]string{
				"xl/sharedStrings.xml": `<sst` + excelNames + `><si>` + strings.Repeat(`<t/>`, 100_000) + `</si></sst>`,
			})
		},
		"links of one cell": func() []byte {
			return book(`<sheetData><row><c r="A1"><v>1</v></c></row></sheetData><hyperlinks>`+strings.Repeat(`<hyperlink ref="A1" r:id="rId1"/>`, 1_000_000)+"</hyperlinks>", nil)
		},
		"slides with a long name": func() []byte {
			name := strings.Repeat("a", 60_000)
			return withFile("a.pptx", []byte(slidesOf(t, "", map[string]string{
				"ppt/" + name: slide(""), "ppt/_rels/presentation.xml.rels": usedBy("a", "slide", name),
				"ppt/presentation.xml": `<p:presentation` + officeNames + `><p:sldIdLst>` + strings.Repeat(`<p:sldId r:id="a"/>`, 1_000_000) + `</p:sldIdLst></p:presentation>`,
			})))
		},
		"slides that are one in UTF-16": func() []byte {
			return withFile("a.pptx", []byte(slidesOf(t, "", map[string]string{
				"ppt/slides/slide1.xml": "\xff\xfe" + strings.Repeat(" \x00", 1<<20),
				"ppt/presentation.xml":  `<p:presentation` + officeNames + `><p:sldIdLst>` + strings.Repeat(`<p:sldId r:id="rId2"/>`, 500_000) + `</p:sldIdLst></p:presentation>`,
			})))
		},
		"boxes behind one another": func() []byte {
			const own = `<a:xfrm><a:off x="9" y="9"/><a:ext cx="9" cy="9"/></a:xfrm><a:prstGeom prst="rect"/><a:pattFill/>`
			return withFile("a.pptx", []byte(slidesOf(t, slide(`<p:sp><p:spPr>`+strings.ReplaceAll(own, "9", "99")+`</p:spPr></p:sp>`+strings.Repeat(`<p:sp><p:spPr>`+own+`</p:spPr></p:sp>`, 60_000)), nil)))
		},
		"pictures with a long name": func() []byte {
			return withFile("a.pptx", []byte(slidesOf(t, slide(strings.Repeat(`<p:pic><p:blipFill><a:blip r:embed="a"/></p:blipFill></p:pic>`, 3_000)), map[string]string{
				"ppt/slides/_rels/slide1.xml.rels": usedBy("a", "image", long),
			})))
		},
		"boxes that say nothing": func() []byte {
			return withFile("a.pptx", []byte(slidesOf(t, slide(strings.Repeat(`<p:sp/>`, 2_000_000)), nil)))
		},
		"points of a shape": func() []byte {
			return withFile("a.pptx", []byte(slidesOf(t, slide(shape(`<a:custGeom><a:path w="900" h="900">`+strings.Repeat(`<a:pt x="1" y="1"/>`, 500_000)+`</a:path></a:custGeom>`, "", "a")), nil)))
		},
		"boxes over the cells of a table": func() []byte {
			anchor := `<xdr:twoCellAnchor><xdr:to><xdr:col>99</xdr:col><xdr:row>999999</xdr:row></xdr:to>` + strings.ReplaceAll(shape(`<a:xfrm><a:off x="0" y="0"/><a:ext cx="9" cy="9"/></a:xfrm><a:prstGeom prst="rect"/><a:pattFill/>`, "", ""), "p:", "xdr:") + `</xdr:twoCellAnchor>`
			return book("<sheetData>"+strings.Repeat("<row><c><v>1</v></c></row>", 10_000)+"</sheetData>", map[string]string{
				"xl/drawings/drawing1.xml": `<xdr:wsDr` + officeNames + `>` + strings.Repeat(anchor, 30_000) + `</xdr:wsDr>`,
			})
		},
		"texts over the boxes of a layout": func() []byte {
			const place = `<p:spPr><a:xfrm><a:off x="#" y="#"/><a:ext cx="9" cy="9"/></a:xfrm>`
			return withFile("a.pptx", []byte(deck{
				layout: strings.Repeat(`<p:sp>`+strings.ReplaceAll(place, "#", "9000000")+`<a:pattFill/></p:spPr></p:sp>`, 20_000),
				shapes: strings.Repeat(`<p:sp>`+strings.ReplaceAll(place, "#", "9")+`</p:spPr><p:txBody><a:p/></p:txBody></p:sp>`, 40_000),
			}.file(t)))
		},
		"paragraphs that take their looks from others": func() []byte {
			held := box(`<p:ph/>`, "", lists("a:lstStyle", 1, inks("tx1")))
			return withFile("a.pptx", []byte(deck{layout: held, master: held + lists("p:bodyStyle", 1, inks("tx1")), shapes: box(`<p:ph/>`, "", strings.Repeat(`<a:p/>`, 2_000_000))}.file(t)))
		},
		"steps of a color that all shapes take": func() []byte { // each of them anew, and its paragraphs once
			list := lists("p:bodyStyle", 1, shade(`schemeClr val="tx1"`, strings.Repeat(`<a:tint val="1"/><a:gray/>`, 10_000)))
			return withFile("a.pptx", []byte(deck{layout: box(`<p:ph/>`, "", ""), master: usualNames + list, theme: usualTheme, shapes: strings.Repeat(box(`<p:ph/>`, "", `<a:p/>`), 1_000)}.file(t)))
		},
		"shades of a color that has a name": func() []byte {
			one := `<a:p><a:r><a:rPr>` + shade(`schemeClr val="tx1"`, `<a:gray/>`) + `</a:rPr></a:r></a:p>`
			return withFile("a.pptx", []byte(deck{master: usualNames, theme: usualTheme, shapes: box("", "", strings.Repeat(one, 400_000))}.file(t)))
		},
		"titles of a chart": func() []byte {
			return withFile("a.docx", []byte(wordOf(t, "", map[string]string{
				"word/charts/chart1.xml": `<c:chartSpace` + officeNames + `><c:chart>` + strings.Repeat(`<c:title/>`, 1_500_000) + `</c:chart></c:chartSpace>`,
			})))
		},
		"charts that are one": func() []byte {
			return withFile("a.docx", []byte(wordOf(t, "", map[string]string{
				"word/_rels/document.xml.rels": strings.Replace(usedBy("a", "x", "x"), "<Relationship ", strings.Repeat(`<Relationship Type="chart" Target="a"/>`, 600_000)+"<Relationship ", 1), "word/a": "",
			})))
		},
		"lists of looks": func() []byte {
			return withFile("a.pptx", []byte(deck{shapes: strings.Repeat(box("", "", `<a:lstStyle><a:lvl1pPr><a:defRPr/></a:lvl1pPr></a:lstStyle>`), 200_000)}.file(t)))
		},
		"placeholders of a layout": func() []byte {
			return withFile("a.pptx", []byte(deck{layout: many(120_000, `<p:sp><p:nvSpPr><p:nvPr><p:ph idx="#"/></p:nvPr></p:nvSpPr></p:sp>`)}.file(t)))
		},
		"names for colors": func() []byte {
			return withFile("a.pptx", []byte(deck{master: strings.Repeat(usualNames, 100_000)}.file(t)))
		},
		"names of a theme": func() []byte {
			return withFile("a.pptx", []byte(deck{theme: `<a:themeElements><a:clrScheme>` + many(min(400_000, length/6), `<a:a#/>`) + `</a:clrScheme></a:themeElements>`}.file(t)))
		},
		"slides of nothing": func() []byte {
			return withFile("a.pptx", []byte(slidesOf(t, "", map[string]string{
				"ppt/presentation.xml": `<p:presentation` + officeNames + `><p:sldIdLst>` + strings.Repeat(`<p:sldId r:id="rId9"/>`, 1_000_000) + `</p:sldIdLst></p:presentation>`,
			})))
		},
		"slides that are one": func() []byte {
			return withFile("a.pptx", []byte(slidesOf(t, slide(strings.Repeat(shape("", "", " "), 20_000)), map[string]string{
				"ppt/presentation.xml": `<p:presentation` + officeNames + `><p:sldIdLst>` + strings.Repeat(`<p:sldId r:id="rId2"/>`, 500_000) + `</p:sldIdLst></p:presentation>`,
			})))
		},
	}
}

// TestEveryFileEndsInItsTimeAndRoom holds that no file makes its reader do more than it may,
// nor hold more than the process has that reads it. The reader gets a tenth of the work that it
// has in the engine, since what is held is that it stops there, and counts it, since a clock
// says how busy the machine is. BenchmarkWorstMessages has the time and the room of it all.
func TestEveryFileEndsInItsTimeAndRoom(t *testing.T) { // alone, since it looks at the memory of the process
	const (
		still = 16 << 20 // what one stream unpacks to, which is counted when it's done
		room  = 256      // MiB, half of what the process has
	)
	// What these would fill the stack and the memory with, a tenth of the work doesn't show.
	whole := []string{"lists in lists of a page", "numbers without an operator"}
	// These end at a limit. Any other one does something that isn't counted if it ends before
	// its work does.
	limited := []string{"attributes of an element", "elements in elements of a file", "lengths that stand elsewhere, one behind another", "rows of a picture with large numbers"}
	defer debug.SetGCPercent(debug.SetGCPercent(10)) // else half of the heap is what nobody holds any more
	all := worstFiles(t, mailread.MaxMessage/25)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for _, name := range slices.Sorted(maps.Keys(all)) {
		t.Run(name, func(t *testing.T) {
			message := all[name]()
			if len(message) > mailread.MaxMessage/25 {
				t.Fatalf("the message has %d bytes", len(message))
			}
			work := 10_000_000
			if slices.Contains(whole, name) {
				work *= 10
			}
			m, done := mailread.ReadWith(message, work)
			if done > work+still || done < work && !slices.Contains(limited, name) {
				t.Errorf("it does %d of %d", done, work)
			}
			if err := m.Validate(); err != nil || len(m.Files) != 1 {
				t.Errorf("%v, %d files", err, len(m.Files))
			}
			runtime.ReadMemStats(&after)
			if heap := (int64(after.HeapSys) - int64(before.HeapSys)) >> 20; heap > room {
				t.Errorf("the heap has grown by %d MiB", heap)
			}
		})
	}
}
