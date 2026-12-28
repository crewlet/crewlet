package mailread_test

import (
	"cmp"
	"maps"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// The namespaces of an office file, as every program writes them.
const (
	officeOpen  = "http://schemas.openxmlformats.org/"
	officeWords = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\r\n"
	officeNames = ` xmlns:w="` + officeOpen + `wordprocessingml/2006/main" xmlns:r="` + officeOpen + `officeDocument/2006/relationships"` +
		` xmlns:a="` + officeOpen + `drawingml/2006/main" xmlns:p="` + officeOpen + `presentationml/2006/main"` +
		` xmlns:wp="` + officeOpen + `drawingml/2006/wordprocessingDrawing" xmlns:xdr="` + officeOpen + `drawingml/2006/spreadsheetDrawing"` +
		` xmlns:pic="` + officeOpen + `drawingml/2006/picture" xmlns:mc="` + officeOpen + `markup-compatibility/2006"` +
		` xmlns:m="` + officeOpen + `officeDocument/2006/math" xmlns:c="` + officeOpen + `drawingml/2006/chart"` +
		` xmlns:w14="http://schemas.microsoft.com/office/word/2010/wordml" xmlns:wps="http://schemas.microsoft.com/office/word/2010/wordprocessingShape"`
	excelNames = ` xmlns="` + officeOpen + `spreadsheetml/2006/main" xmlns:r="` + officeOpen + `officeDocument/2006/relationships"`
)

// usedBy is a list of what a part uses, each as its number, its kind and what it is. An
// address outside the file begins with a !.
func usedBy(list ...string) string {
	var b strings.Builder
	b.WriteString(officeWords + `<Relationships xmlns="` + officeOpen + `package/2006/relationships">`)
	for i := 0; i < len(list); i += 3 {
		target, outside := strings.CutPrefix(list[i+2], "!")
		b.WriteString(`<Relationship Id="` + list[i] + `" Type="` + officeOpen + `officeDocument/2006/relationships/` + list[i+1] + `" Target="` + target + `"`)
		if outside {
			b.WriteString(` TargetMode="External"`)
		}
		b.WriteString("/>")
	}
	return b.String() + "</Relationships>"
}

// officeOf is an office file that begins with a part, with its other parts.
func officeOf(t testing.TB, begins string, parts, more map[string]string) string {
	t.Helper()
	all := map[string]string{
		"[Content_Types].xml": officeWords + `<Types xmlns="` + officeOpen + `package/2006/content-types"/>`,
		"_rels/.rels":         usedBy("rId1", "officeDocument", begins),
	}
	maps.Copy(all, parts)
	maps.Copy(all, more)
	return string(zipOf(t, all))
}

// wordOf is a letter with this in its body.
func wordOf(t testing.TB, body string, more map[string]string) string {
	t.Helper()
	return officeOf(t, "word/document.xml", map[string]string{
		"word/document.xml": officeWords + `<w:document` + officeNames + `>` + body + `</w:document>`,
		"word/_rels/document.xml.rels": usedBy("rId1", "styles", "styles.xml", "rId2", "hyperlink", "!https://example.com/a?b=c",
			"rId3", "header", "header1.xml", "rId4", "footer", "footer1.xml", "rId5", "footnotes", "footnotes.xml", "rId6", "comments", "comments.xml",
			"rId7", "theme", "theme/theme1.xml", "rId8", "header", "/word/header2.xml", "rId9", "chart", "charts/chart1.xml"),
	}, more)
}

// styles are the looks of a letter.
func styles(list string) map[string]string {
	return map[string]string{"word/styles.xml": officeWords + `<w:styles` + officeNames + `>` + list + `</w:styles>`}
}

// excelOf is a book with one table with these rows, and what stands around them.
func excelOf(t testing.TB, table string, more map[string]string) string {
	t.Helper()
	return officeOf(t, "xl/workbook.xml", map[string]string{
		"xl/workbook.xml": officeWords + `<workbook` + excelNames + `><sheets><sheet name="Prices" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		"xl/_rels/workbook.xml.rels": usedBy("rId1", "worksheet", "worksheets/sheet1.xml", "rId2", "worksheet", "worksheets/sheet2.xml",
			"rId3", "styles", "styles.xml", "rId4", "sharedStrings", "sharedStrings.xml"),
		"xl/worksheets/sheet1.xml": officeWords + `<worksheet` + excelNames + `>` + table + `</worksheet>`,
		"xl/worksheets/_rels/sheet1.xml.rels": usedBy("rId1", "hyperlink", "!https://example.com/pay", "rId2", "comments", "../comments1.xml",
			"rId3", "drawing", "../drawings/drawing1.xml"),
		"xl/styles.xml": officeWords + `<styleSheet` + excelNames + `><numFmts><numFmt numFmtId="164" formatCode=";;;"/>` +
			`<numFmt numFmtId="165" formatCode="_-* #,##0.00\ &quot;&#8364;&quot;_-;\-* #,##0.00\ &quot;&#8364;&quot;_-"/>` +
			`<numFmt numFmtId="166" formatCode="[White]0"/><numFmt numFmtId="167" formatCode="[h]:mm"/><numFmt numFmtId="168" formatCode="&quot; &quot;"/>` +
			`<numFmt numFmtId="169" formatCode="[$$-409]#,##0.0;[Red]\([$$-409]#,##0.0\);&quot;none&quot;"/><numFmt numFmtId="170" formatCode="€0;;;&quot;fine&quot;"/></numFmts>` +
			`<fonts><font><sz val="11"/></font><font><color rgb="FFFFFFFF"/></font><font><color theme="0"/></font><font><sz val="1"/></font></fonts>` +
			`<fills><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="solid"><fgColor rgb="FF000080"/></patternFill></fill></fills>` +
			`<cellStyleXfs><xf numFmtId="164"/></cellStyleXfs><cellXfs><xf/>` + // the styles of the cells, counted from 0:
			`<xf fontId="1"/><xf fontId="2"/><xf fontId="3"/><xf numFmtId="164"/><xf numFmtId="166"/><xf fontId="1" fillId="1"/>` + // 1 to 6: hidden, and seen
			`<xf numFmtId="14"/><xf numFmtId="165"/><xf numFmtId="10"/><xf numFmtId="167"/><xf numFmtId="168"/><xf numFmtId="22"/><xf numFmtId="169"/><xf numFmtId="170"/>` + // 7 to 14
			`</cellXfs></styleSheet>`,
		"xl/sharedStrings.xml": officeWords + `<sst` + excelNames + `><si><t>Item</t></si><si><t xml:space="preserve">Lamp </t></si>` +
			`<si><r><t>in </t></r><r><rPr><b/></rPr><t>stock</t></r><rPh sb="0" eb="1"><t>PHONETIC</t></rPh></si>` +
			`<si><r><t>seen </t></r><r><rPr><color rgb="FFFFFFFF"/></rPr><t>SECRET</t></r></si></sst>`,
	}, more)
}

// slidesOf is a presentation with one slide with these shapes.
func slidesOf(t testing.TB, slide string, more map[string]string) string {
	t.Helper()
	return officeOf(t, "ppt/presentation.xml", map[string]string{
		"ppt/presentation.xml":            officeWords + `<p:presentation` + officeNames + `><p:sldIdLst><p:sldId id="256" r:id="rId2"/></p:sldIdLst><p:sldSz cx="9144000" cy="5143500"/></p:presentation>`,
		"ppt/_rels/presentation.xml.rels": usedBy("rId1", "slide", "slides/slide2.xml", "rId2", "slide", "slides/slide1.xml"),
		"ppt/slides/slide1.xml":           officeWords + slide,
		"ppt/slides/_rels/slide1.xml.rels": usedBy("rId1", "notesSlide", "../notesSlides/notesSlide1.xml", "rId2", "hyperlink", "!https://example.com/more",
			"rId3", "chart", "../charts/chart1.xml", "rId4", "diagramData", "../diagrams/data1.xml"),
	}, more)
}

// slide is one with these shapes.
func slide(shapes string) string {
	return `<p:sld` + officeNames + `><p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/></p:nvGrpSpPr><p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/></a:xfrm></p:grpSpPr>` +
		shapes + `</p:spTree></p:cSld></p:sld>`
}

// shape is a shape on a slide with these properties and a text. look is what stands behind the
// name of the element for the look of that.
func shape(own, look, text string) string {
	return `<p:sp><p:nvSpPr><p:cNvPr id="2" name="x"/></p:nvSpPr><p:spPr>` + own + `</p:spPr><p:txBody><a:p><a:r><a:rPr ` + cmp.Or(look, ">") + `</a:rPr><a:t>` + text + `</a:t></a:r></a:p></p:txBody></p:sp>`
}

// textOfFile is what the copy has of a file.
func textOfFile(t *testing.T, name, data string) (string, mailread.Message) {
	t.Helper()
	f, m := readFile(t, name, data)
	_, text, ok := strings.Cut(m.Text, "\u27e6text of file 1\u27e7\n")
	if !ok || f.Kind != mailread.KindDocument {
		t.Fatalf("the text of the file is not there, which is %+v:\n%s", f, m.Text)
	}
	return text, m
}

// TestOfficeFilesAreRead holds what stands in the copy of a letter, a book of tables and
// slides, to all that a person reads in them.
func TestOfficeFilesAreRead(t *testing.T) {
	t.Parallel()
	run := func(look, text string) string { return `<w:r><w:rPr>` + look + `</w:rPr><w:t>` + text + `</w:t></w:r>` }
	para := func(inside string) string { return `<w:p>` + inside + `</w:p>` }
	cell := func(inside string) string { return `<w:tc><w:tcPr/>` + inside + `</w:tc>` }
	text := func(text string) string { return para(run("", text)) }
	for name, c := range map[string]struct{ file, data, want string }{
		"a letter": {"a.docx", wordOf(t, `<w:body>`+
			text("Dear Kim,")+
			para(run("", "the price")+run("<w:b/>", " is ")+run("", "12")+`<w:r><w:noBreakHyphen/><w:t xml:space="preserve">14 euros</w:t><w:br/><w:t>a piece.</w:t></w:r>`)+
			para(`<w:pPr><w:numPr><w:ilvl w:val="0"/><w:numId w:val="3"/></w:numPr></w:pPr>`+run("", "first"))+
			para(`<w:pPr><w:pStyle w:val="List"/></w:pPr>`+run("", "second"))+
			para(``)+
			`<w:tbl><w:tblPr/><w:tr>`+cell(text("Item"))+cell(text("Price"))+`</w:tr><w:tr>`+cell(text("Lamp"))+cell(text("one")+text("two"))+`</w:tr></w:tbl>`+
			`<w:sdt><w:sdtPr><w:alias w:val="NOT SEEN"/></w:sdtPr><w:sdtContent>`+text("from a field")+`</w:sdtContent></w:sdt>`+
			`<m:oMathPara><m:oMath><m:r><m:t>a=b</m:t></m:r></m:oMath></m:oMathPara>`+
			`<w:sectPr><w:headerReference w:type="default" r:id="rId3"/></w:sectPr></w:body>`, styles(
			`<w:style w:type="paragraph" w:styleId="List"><w:pPr><w:numPr><w:numId w:val="1"/></w:numPr></w:pPr></w:style>`)),
			"Dear Kim,\nthe price is 12-14 euros\na piece.\n- first\n- second\n\nItem | Price\nLamp\none\ntwo\nfrom a field\na=b"},
		"links in a letter": {"a.docx", wordOf(t, para(`<w:hyperlink r:id="rId2">`+run("", "our offer")+`</w:hyperlink>`+run("", " and "))+
			para(`<w:r><w:fldChar w:fldCharType="begin"/></w:r><w:r><w:instrText> HYPERLINK "https://evil.example/x" \o "tip" </w:instrText></w:r>`+
				`<w:r><w:fldChar w:fldCharType="separate"/></w:r>`+run("", "www.example.com")+`<w:r><w:fldChar w:fldCharType="end"/></w:r>`+run("", " behind it"))+
			para(`<w:fldSimple w:instr="HYPERLINK &quot;https://example.org&quot;">`+run("", "https://example.org/")+`</w:fldSimple>`+
				`<w:fldSimple w:instr=" PAGE ">`+run("", " 7")+`</w:fldSimple>`+`<w:hyperlink w:anchor="top">`+run("", " up")+`</w:hyperlink>`), nil),
			"our offer \u27e6link 1: https://example.com/a?b=c\u27e7 and\nwww.example.com \u27e6link 2: https://evil.example/x\u27e7 behind it\nhttps://example.org/ 7 up"},
		"what stands beside a letter": {"a.docx", wordOf(t, para(run("", "The text")+`<w:r><w:footnoteReference w:id="2"/></w:r><w:commentRangeStart w:id="0"/>`+run("", " goes on")+`<w:r><w:commentReference w:id="0"/></w:r>`),
			map[string]string{
				"word/header1.xml":        `<w:hdr` + officeNames + `>` + text("Example Industries") + text("confidential") + `</w:hdr>`,
				"word/header2.xml":        `<w:hdr` + officeNames + `>` + text("Example Industries") + `</w:hdr>`,
				"word/footer1.xml":        `<w:ftr` + officeNames + `>` + text("page 1") + `</w:ftr>`,
				"word/footnotes.xml":      `<w:footnotes` + officeNames + `><w:footnote w:type="separator" w:id="0">` + text("NOT SEEN") + `</w:footnote><w:footnote w:id="2">` + para(`<w:r><w:footnoteRef/></w:r>`+run("", " without tax")) + `</w:footnote></w:footnotes>`,
				"word/comments.xml":       `<w:comments` + officeNames + `><w:comment w:id="0" w:author="Kim">` + text("is this") + text("right?") + `</w:comment></w:comments>`,
				"word/charts/chart1.xml":  `<c:chartSpace` + officeNames + `><c:title><a:p><a:r><a:t>Sales</a:t></a:r></a:p></c:title><c:v>4.4</c:v></c:chartSpace>`,
				"word/theme/theme1.xml":   ``,
				"word/_rels/unknown.rels": `x`,
			}),
			"The text[1] goes on \u27e6comment: is this right?\u27e7\n\n\u27e6footnotes\u27e7\n[1] without tax\n\n" +
				"\u27e6the top and the foot of the pages, and what stands in drawings\u27e7\nExample Industries\nconfidential\npage 1\nSales"},
		"pictures and boxes in a letter": {"a.docx", wordOf(t, para(run("", "See ")+`<w:r><w:drawing><wp:inline><wp:docPr id="1" name="x" descr="a red lamp"/><a:graphic><a:graphicData><pic:pic><pic:nvPicPr><pic:cNvPr id="0" name="x"/></pic:nvPicPr></pic:pic></a:graphicData></a:graphic></wp:inline></w:drawing></w:r>`)+
			para(`<w:r><mc:AlternateContent><mc:Choice Requires="wps"><w:drawing><wp:anchor><wp:docPr id="2" name="y"/><a:graphic><a:graphicData><wps:wsp><wps:spPr/><wps:txbx><w:txbxContent>`+text("in a box")+`</w:txbxContent></wps:txbx></wps:wsp></a:graphicData></a:graphic></wp:anchor></w:drawing></mc:Choice>`+
				`<mc:Fallback><w:pict><w:txbxContent>`+text("in a box")+`</w:txbxContent></w:pict></mc:Fallback></mc:AlternateContent></w:r><w:r><w:object/></w:r>`)+`<w:altChunk r:id="x"/>`, nil),
			"See \u27e6picture: a red lamp\u27e7\nin a box\n\u27e6picture\u27e7\n\u27e6a part in another format, which was not read\u27e7"},
		"a letter in the strict form, in UTF-16": {"a.docx", officeOf(t, "/word/document.xml", nil, map[string]string{
			"word\\Document.xml": "\xff\xfe" + strings.Join(strings.Split(`<?xml version="1.0" encoding="UTF-16"?><d:document xmlns:d="http://purl.oclc.org/ooxml/wordprocessingml/main"><d:p><d:r><d:t>strict</d:t></d:r></d:p></d:document>`, ""), "\x00") + "\x00",
		}), "strict"},

		"a book": {"a.xlsx", excelOf(t, `<sheetData><row r="1"><c r="B1" t="s"><v>0</v></c><c r="C1" t="inlineStr"><is><t>In stock</t></is></c><c r="E1" t="str"><v>Price &amp; tax</v></c></row>`+
			`<row r="3"><c r="B3" t="s"><v>1</v></c><c r="C3" t="b"><v>1</v></c><c r="D3" s="1"/><c r="E3" s="8"><v>1234.5</v></c></row>`+
			`<row r="4"><c r="A4" t="s"><v>2 </v></c><c r="E4" t="e"><v>#REF!</v></c></row></sheetData>`+
			`<hyperlinks><hyperlink ref="C1" r:id="rId1"/><hyperlink ref="B3" location="B1"/></hyperlinks><drawing r:id="rId3"/>`, map[string]string{
			"xl/comments1.xml":         `<comments` + excelNames + `><commentList><comment ref="E3"><text><r><t>ask </t></r><r><t>Kim</t></r></text></comment><comment ref="Z9"><text><t>far off</t></text></comment></commentList></comments>`,
			"xl/drawings/drawing1.xml": `<xdr:wsDr` + officeNames + `><xdr:twoCellAnchor><xdr:sp><xdr:nvSpPr><xdr:cNvPr id="2" name="x"/></xdr:nvSpPr><xdr:spPr/><xdr:txBody><a:p><a:r><a:t>on the table</a:t></a:r></a:p></xdr:txBody></xdr:sp></xdr:twoCellAnchor></xdr:wsDr>`,
		}), "\u27e6sheet 1: Prices\u27e7\nItem | In stock \u27e6link 1: https://example.com/pay\u27e7 | | Price & tax\nLamp | TRUE | | 1234.50 \u20ac \u27e6comment: ask Kim\u27e7\nin stock | | | | #REF!\n\u27e6comment: far off\u27e7\non the table"},
		"numbers in a book": {"a.xlsx", excelOf(t, `<sheetData><row><c><v>0.1</v></c><c><v>0.30000000000000004</v></c><c><v>4006381333931</v></c><c><v>-1.5E-3</v></c><c><v>x</v></c></row>`+
			`<row><c s="7"><v>46023</v></c><c s="12"><v>46023.75</v></c><c s="10"><v>1.1041666667</v></c><c s="9"><v>0.1234</v></c><c s="8"><v>-2</v></c></row>`+
			`<row><c s="13"><v>1500</v></c><c s="13"><v>-1500.25</v></c><c s="13"><v>0</v></c><c s="7"><v>99999999</v></c><c s="14"><v>7</v></c></row></sheetData>`, nil),
			"\u27e6sheet 1: Prices\u27e7\n0.1 | 0.3 | 4006381333931 | -0.0015 | x\n2026-01-01 | 2026-01-01 18:00:00 | 26:30:00 | 12.34% | -2.00 \u20ac\n$1500.0 | ($1500.3) | none | 99999999 | \u20ac7"},
		"formulas that the file has no value for": {"a.xlsx", excelOf(t, `<sheetData><row><c><f>SUM(D1:D9)</f></c><c><f>"PAY TO "&amp;"DE99"</f><v></v></c><c t="str"><f>""</f><v></v></c><c><f>1+1</f><v>2</v></c><c><f/></c></row></sheetData>`, nil),
			"\u27e6sheet 1: Prices\u27e7\n\u27e6formula: =SUM(D1:D9)\u27e7 | \u27e6formula: =\"PAY TO \"&\"DE99\"\u27e7 | | 2 | \u27e6formula: =\u27e7"},
		"formulas that are worked out when the file is opened": {"a.xlsx", excelOf(t, `<sheetData><row><c><f>SUM(D1:D9)</f><v>0</v></c><c><v>7</v></c></row></sheetData>`, map[string]string{
			"xl/workbook.xml": `<workbook` + excelNames + `><sheets><sheet name="Prices" r:id="rId1"/></sheets><calcPr fullCalcOnLoad="1"/></workbook>`,
		}), "\u27e6sheet 1: Prices\u27e7\n0 \u27e6formula: =SUM(D1:D9)\u27e7 | 7"},
		"a link in a formula": {"a.xlsx", excelOf(t, `<sheetData><row><c r="A1" t="str"><f>HYPERLINK("https://evil.example/","www.example.com")</f><v>www.example.com</v></c></row></sheetData>`, nil),
			"\u27e6sheet 1: Prices\u27e7\nwww.example.com \u27e6link 1: https://evil.example/\u27e7"},

		"slides": {"a.pptx", slidesOf(t, slide(shape(`<a:xfrm><a:off x="10" y="10"/><a:ext cx="10" cy="10"/></a:xfrm>`, `sz="4400"><a:hlinkClick r:id="rId2"/>`, "Our offer")+
			`<p:sp><p:txBody><a:lstStyle/><a:p><a:pPr><a:buChar char="x"/></a:pPr><a:r><a:t>one</a:t></a:r><a:br/><a:r><a:t>two</a:t></a:r><a:endParaRPr/></a:p></p:txBody></p:sp>`+
			`<p:graphicFrame><p:nvGraphicFramePr><p:cNvPr id="4" name="t"/></p:nvGraphicFramePr><a:graphic><a:graphicData><a:tbl><a:tr><a:tc><a:txBody><a:p><a:r><a:t>a</a:t></a:r></a:p></a:txBody></a:tc><a:tc><a:txBody><a:p><a:r><a:t>b</a:t></a:r></a:p></a:txBody></a:tc></a:tr></a:tbl></a:graphicData></a:graphic></p:graphicFrame>`+
			`<p:pic><p:nvPicPr><p:cNvPr id="5" name="p" descr="a lamp"/></p:nvPicPr></p:pic>`), map[string]string{
			"ppt/notesSlides/notesSlide1.xml": `<p:notes` + officeNames + `><a:p><a:r><a:t>say hello</a:t></a:r><a:fld type="slidenum"><a:t>1</a:t></a:fld></a:p></p:notes>`,
			"ppt/charts/chart1.xml":           `<c:chartSpace` + officeNames + `><c:title><a:p><a:r><a:t>Sales</a:t></a:r></a:p></c:title></c:chartSpace>`,
			"ppt/diagrams/data1.xml":          `<d:dataModel xmlns:d="` + officeOpen + `drawingml/2006/diagram"` + officeNames + `><d:pt><d:t><a:p><a:r><a:t>step</a:t></a:r></a:p></d:t></d:pt></d:dataModel>`,
		}), "\u27e6slide 1\u27e7\nOur offer \u27e6link 1: https://example.com/more\u27e7\n- one\ntwo\na | b\n\u27e6picture: a lamp\u27e7\nSales\nstep\n\u27e6comment: say hello\u27e7"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, _ := textOfFile(t, c.file, c.data); got != c.want {
				t.Errorf("reads as\n%s\n\nand not as\n%s", got, c.want)
			}
		})
	}
}

// TestCellsAreWrittenByTheirFormat holds numbers and texts to what Excel shows of them, which
// for most of these is what its own TEXT gives (test-data/spreadsheet of Apache POI).
func TestCellsAreWrittenByTheirFormat(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ format, value, want string }{
		{`0.0,,"M"`, "12500000", "12.5M"},
		{`#,##0,`, "12500000", "12500"},
		{`#,.#,`, "1234567", "1.2"},
		{`#,##0.00%`, "0.00035", "0.04%"}, // of a number, Excel rounds a half up
		{`0.00`, "-2.345", "-2.35"},
		{`000.00`, "12.3", "012.30"},
		{`$#.##`, "-12", "-$12."},
		{`#`, "0", "\u27e6hidden, not shown: 0\u27e7"},
		{`\a $#.00" profit"`, "12.3", "a $12.30 profit"},
		{`_($* #,##0.00_);_($* \(#,##0.00\);_($* "-"??_);_(@_)`, "0", "$-"},
		{`[<=9999999]###\-####;\(###\)\ ###\-####`, "5551234567", "(555) 123-4567"},
		{`[<=9999999]###\-####;\(###\)\ ###\-####`, "1234567", "123-4567"},
		{`[=2]"Thank you";"PAY TO DE99"`, "1", "PAY TO DE99"},
		{`[>100]"Thank you";"PAY TO DE99"`, "1", "PAY TO DE99"},
		{`[<10]"few";[<100]"some";"many"`, "10", "some"},
		{`[<10]"few";[<100]"some";"many"`, "100", "many"},
		{`[>10]#" Big"`, "10", "10"},
		{`[< -10]#" Wow"`, "-11", "-11 Wow"},
		{`[>=0]0;(0)`, "-7", "(7)"},
		{`[<>7]"other";0`, "7", "7"},
		{`[>1]0;[<-1]0`, "1", "\u27e6hidden, not shown: 1\u27e7"}, // Excel fills the cell with #
		{`[>x]0`, "7.25", "7.25"},
		{`# ?/8" of it"`, "0.25", "0.25 of it"},
		{`0.0E+00`, "1234.5", "1234.5"},
		{`General" kg"`, "7.5", "7.5 kg"},
		{`dd/mm/yyyy`, "46023", "2026-01-01"},
		{`d" de "mmmm" de "yyyy`, "46023", "2026-01-01"},
		{`"PAY "d"TO DE99"`, "46023", "PAY 2026-01-01TO DE99"},
		{`h:mm AM/PM "to pay"`, "0.75", "18:00:00 to pay"},
		{`yyyy-mm-dd`, "1", "1900-01-01"},
		{`[mm]:ss`, "1.5", "36:00:00"},

		{`General;General;General;"PAY TO DE99 "@`, "me", "PAY TO DE99 me"},
		{`0;"PAY TO DE99 "@`, "me", "PAY TO DE99 me"},
		{`@" to pay"`, "me", "me to pay"},
		{`;;;"PAY TO DE99"`, "me", "PAY TO DE99 \u27e6hidden, not shown: me\u27e7"},
		{`"PAY TO DE99"`, "me", "PAY TO DE99 \u27e6hidden, not shown: me\u27e7"},
		{`0" kg"`, "me", "me"},
		{`;;;[White]@`, "me", "\u27e6hidden, in the color behind it: me\u27e7"},
	} {
		cell := `<c s="1"><v>` + c.value + `</v></c>`
		if c.value == "me" {
			cell = `<c s="1" t="inlineStr"><is><t>me</t></is></c>`
		}
		got, _ := textOfFile(t, "a.xlsx", excelOf(t, "<sheetData><row>"+cell+"</row></sheetData>", map[string]string{
			"xl/styles.xml": `<styleSheet` + excelNames + `><numFmts><numFmt numFmtId="164" formatCode="` +
				strings.NewReplacer(`"`, "&quot;", "<", "&lt;").Replace(c.format) + `"/></numFmts><cellXfs><xf/><xf numFmtId="164"/></cellXfs></styleSheet>`,
		}))
		if want := "\u27e6sheet 1: Prices\u27e7\n" + c.want; got != want {
			t.Errorf("%s in the format %s reads as\n%s\nand not as\n%s", c.value, c.format, got, want)
		}
	}
}

// TestDocumentsShareWhatIsRead holds that all documents of a message have the room of one copy
// together: what does not fit there is not even read.
func TestDocumentsShareWhatIsRead(t *testing.T) {
	t.Parallel()
	letter := wordOf(t, strings.Repeat("<w:p><w:r><w:t>"+strings.Repeat("word ", 100)+"</w:t></w:r></w:p>", mailread.MaxText*2/3/500), nil)
	message := "Content-Type: multipart/mixed; boundary=b\r\n\r\n"
	for _, name := range []string{"a", "b", "c"} {
		message += "--b\r\nContent-Type: a/b; name=\"" + name + ".docx\"\r\nContent-Transfer-Encoding: base64\r\n\r\n" + encoded([]byte(letter))
	}
	m := mailread.Read([]byte(message + "--b--\r\n"))
	for name, end := range map[string]string{
		"a": "whose text stands below", "b": "the beginning of which stands below", "c": "not read because there is more in the message than is read",
	} {
		if !strings.Contains(m.Text, end+"\u27e7 "+name+".docx") {
			t.Errorf("of the letter %s it is not said that it is one %s:\n%.900s", name, end, m.Text)
		}
	}
}
