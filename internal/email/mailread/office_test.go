package mailread_test

import (
	"cmp"
	"fmt"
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
		` xmlns:w14="http://schemas.microsoft.com/office/word/2010/wordml" xmlns:wps="http://schemas.microsoft.com/office/word/2010/wordprocessingShape"` +
		` xmlns:wpg="http://schemas.microsoft.com/office/word/2010/wordprocessingGroup" xmlns:wpc="http://schemas.microsoft.com/office/word/2010/wordprocessingCanvas"` +
		` xmlns:lc="` + officeOpen + `drawingml/2006/lockedCanvas"` +
		` xmlns:v="urn:schemas-microsoft-com:vml" xmlns:o="urn:schemas-microsoft-com:office:office"`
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
			"rId7", "theme", "theme/theme1.xml", "rId8", "header", "/word/header2.xml", "rId9", "chart", "charts/chart1.xml",
			"rId10", "numbering", "numbering.xml", "rId11", "settings", "settings.xml"),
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
			`<fonts><font><sz val="11"/></font><font><color rgb="FFFFFFFF"/></font><font><color theme="0"/></font><font><sz val="1"/></font>` +
			`<font><color indexed="9"/></font><font><color indexed="8"/></font><font><color theme="0" tint="-0.5"/></font></fonts>` +
			`<fills><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="solid"><fgColor rgb="FF000080"/></patternFill></fill>` +
			`<fill><patternFill patternType="solid"><fgColor indexed="64"/></patternFill></fill><fill><patternFill patternType="gray125"><fgColor indexed="64"/></patternFill></fill></fills>` +
			`<cellStyleXfs><xf numFmtId="164"/></cellStyleXfs><cellXfs><xf/>` + // the styles of the cells, counted from 0:
			`<xf fontId="1"/><xf fontId="2"/><xf fontId="3"/><xf numFmtId="164"/><xf numFmtId="166"/><xf fontId="1" fillId="1"/>` + // 1 to 6: hidden, and seen
			`<xf numFmtId="14"/><xf numFmtId="165"/><xf numFmtId="10"/><xf numFmtId="167"/><xf numFmtId="168"/><xf numFmtId="22"/><xf numFmtId="169"/><xf numFmtId="170"/>` + // 7 to 14
			`<xf fontId="4"/><xf fontId="5"/><xf fontId="6"/><xf fontId="5" fillId="2"/><xf fontId="4" fillId="3"/>` + // 15 to 19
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
			"rId3", "chart", "../charts/chart1.xml", "rId4", "diagramData", "../diagrams/data1.xml", "rId5", "image", "../media/image1.jpg"),
	}, more)
}

// slide is one with these shapes.
func slide(shapes string) string {
	return `<p:sld` + officeNames + `><p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/></p:nvGrpSpPr><p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/></a:xfrm></p:grpSpPr>` +
		shapes + `</p:spTree></p:cSld></p:sld>`
}

// drawnInto are the parts of a chart, which lies in a folder, with this shape drawn into it.
func drawnInto(folder, chart, shape string) map[string]string {
	return map[string]string{
		folder + "/charts/chart1.xml":            `<c:chartSpace` + officeNames + `>` + chart + `</c:chartSpace>`,
		folder + "/charts/_rels/chart1.xml.rels": usedBy("rId1", "image", "../media/image1.png", "rId2", "chartUserShapes", "../drawings/drawing7.xml"),
		folder + "/drawings/drawing7.xml": officeWords + `<c:userShapes` + officeNames + ` xmlns:cdr="` + officeOpen + `drawingml/2006/chartDrawing"><cdr:relSizeAnchor>` +
			`<cdr:from><cdr:x>0.5</cdr:x><cdr:y>0.1</cdr:y></cdr:from><cdr:to><cdr:x>0.7</cdr:x><cdr:y>0.2</cdr:y></cdr:to>` +
			strings.NewReplacer("<p:", "<cdr:", "</p:", "</cdr:").Replace(shape) + `</cdr:relSizeAnchor></c:userShapes>`,
	}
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
	const sales = `<c:chart><c:title><a:p><a:r><a:t>Sales</a:t></a:r></a:p></c:title></c:chart>`
	overCells := drawnInto("xl", sales, shape("", "", "a record"))
	overCells["xl/drawings/drawing1.xml"] = `<xdr:wsDr` + officeNames + `/>`
	overCells["xl/drawings/_rels/drawing1.xml.rels"] = usedBy("rId1", "chart", "../charts/chart1.xml")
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
		"a letter with a tab": {"a.docx", wordOf(t, `<w:p><w:r><w:t>Total</w:t><w:tab/><w:t>100</w:t></w:r></w:p>`, nil), "Total 100"},
		"signs in a letter":   {"a.docx", wordOf(t, `<w:p><w:r><w:sym w:font="Wingdings" w:char="F0FC"/><w:sym w:font="Arial" w:char=" 0041 "/></w:r></w:p>`, nil), "\u2713A"},
		"days that are counted from 1904": {"a.xlsx", excelOf(t, `<sheetData><row><c s="7"><v>1</v></c></row></sheetData>`, map[string]string{
			"xl/workbook.xml": `<workbook` + excelNames + `><workbookPr date1904="1"/><sheets><sheet name="Prices" sheetId="1" r:id="rId1"/></sheets></workbook>`,
		}), "\u27e6sheet 1: Prices\u27e7\n1904-01-02"},
		"two cells far from one another": {"a.xlsx", excelOf(t, `<sheetData><row r="1"><c r="A1"><v>1</v></c><c r="XFD1"><v>2</v></c></row></sheetData>`, nil),
			"\u27e6sheet 1: Prices\u27e7\n1" + strings.Repeat(" |", 20) + " 2"},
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
		"a box drawn into the chart of a letter": {"a.docx", wordOf(t, text("See below."), drawnInto("word", sales, shape("", "", "a record"))),
			"See below.\n\n\u27e6the top and the foot of the pages, and what stands in drawings\u27e7\nSales\na record"},
		"one drawn into the chart of a book": {"a.xlsx", excelOf(t, `<sheetData><row><c><v>7</v></c></row></sheetData><drawing r:id="rId3"/>`, overCells), "\u27e6sheet 1: Prices\u27e7\n7\nSales\na record"},
		"one drawn into the chart of a slide": {"a.pptx", slidesOf(t, slide(shape("", "", "Our year")), drawnInto("ppt", sales, shape("", "", "a record"))),
			"\u27e6slide 1\u27e7\nOur year\nSales\na record"},
		"a drawing in a drawing": {"a.pptx", slidesOf(t, slide(`<p:graphicFrame><a:graphic><a:graphicFrame><a:graphic><a:sp><a:txBody><a:p><a:r><a:t>in both</a:t></a:r></a:p></a:txBody></a:sp></a:graphic></a:graphicFrame></a:graphic></p:graphicFrame>`), nil),
			"\u27e6slide 1\u27e7\nin both"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, _ := textOfFile(t, c.file, c.data); got != c.want {
				t.Errorf("reads as\n%s\n\nand not as\n%s", got, c.want)
			}
		})
	}
}

// TestOfSeveralVersionsTheOneThatOfficeShowsIsRead holds that of a text for programs that know
// something, and another for those that don't, the copy has the one that Office of now shows.
func TestOfSeveralVersionsTheOneThatOfficeShowsIsRead(t *testing.T) {
	t.Parallel()
	const other, later = ` xmlns:zzz="http://example.com/zzz"`, ` xmlns:zzz="http://schemas.microsoft.com/office/word/2099/wordml"`
	versions := func(names, needs, first, second string) string {
		return `<mc:AlternateContent` + names + `><mc:Choice Requires="` + needs + `">` + first + `</mc:Choice><mc:Fallback>` + second + `</mc:Fallback></mc:AlternateContent>`
	}
	letter := func(before, names, needs string) string {
		return wordOf(t, before+`<w:p>`+versions(names, needs, `<w:r><w:t>first</w:t></w:r>`, `<w:r><w:t>second</w:t></w:r>`)+`</w:p>`, nil)
	}
	const one, two = `<si><t>first</t></si>`, `<si><t>second</t></si>`
	texts := func(list string) string { // of which the cell has the second one
		return excelOf(t, `<sheetData><row><c t="s"><v>1</v></c></row></sheetData>`, map[string]string{
			"xl/sharedStrings.xml": `<sst` + excelNames + other + ` xmlns:mc="` + officeOpen + `markup-compatibility/2006">` + list + `</sst>`,
		})
	}
	const sheet, slide1 = "\u27e6sheet 1: Prices\u27e7\n", "\u27e6slide 1\u27e7\n"
	for name, c := range map[string]struct{ file, data, want string }{
		"one for shapes of Word":            {"a.docx", letter("", "", "wps"), "first"},
		"one for two things":                {"a.docx", letter("", "", " wps w14 "), "first"},
		"one for a thing that is not there": {"a.docx", letter("", other, "zzz"), "second"},
		"one that Word does not know yet":   {"a.docx", letter("", later, "zzz"), "second"},
		"one of two that is not there":      {"a.docx", letter("", other, "wps zzz"), "second"},
		"a prefix that stands for nothing":  {"a.docx", letter("", "", "zzz"), "second"},
		"no word on what it needs":          {"a.docx", letter("", "", ""), "second"},
		"a prefix that stands for another":  {"a.docx", letter("", ` xmlns:wps="http://example.com/"`, "wps"), "second"},
		"a prefix that did":                 {"a.docx", letter(`<w:sectPr xmlns:wps="http://example.com/"/>`, "", "wps"), "first"},
		"a version in another":              {"a.docx", wordOf(t, `<w:p>`+versions(other, "zzz", "", versions("", "w14", `<w:r><w:t>first</w:t></w:r>`, ""))+`</w:p>`, nil), "first"},
		"shapes of a slide":                 {"a.pptx", slidesOf(t, slide(versions(other, "zzz", shape("", "", "first"), shape("", "", "second"))), nil), slide1 + "second"},
		"the texts of cells":                {"a.xlsx", texts(versions("", "zzz", one, "") + one + versions("", "zzz", one, two)), sheet + "second"},
		"one in an element nobody knows":    {"a.xlsx", texts(`<zzz:si><t>first</t></zzz:si>` + one + two), sheet + "second"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, _ := textOfFile(t, c.file, c.data); got != c.want {
				t.Errorf("reads as\n%s\n\nand not as\n%s", got, c.want)
			}
		})
	}
}

// TestTheItemsOfAListHaveTheirLabels holds what stands before the paragraphs of a letter to
// what Word writes there, since a text names its paragraphs by it, and since it can be any words.
func TestTheItemsOfAListHaveTheirLabels(t *testing.T) {
	t.Parallel()
	from := func(start, at int, format, text, more string) string {
		return fmt.Sprintf(`<w:lvl w:ilvl="%d"><w:start w:val="%d"/><w:numFmt w:val="%s"/>%s<w:lvlText w:val="%s"/></w:lvl>`, at, start, format, more, text)
	}
	level := func(at int, format, text, more string) string { return from(1, at, format, text, more) }
	const own = `<w:num w:numId="1"><w:abstractNumId w:val="7"/></w:num>`
	one := func(levels string) string { return `<w:abstractNum w:abstractNumId="7">` + levels + `</w:abstractNum>` }
	item := func(list, level int, text string) string {
		return fmt.Sprintf(`<w:p><w:pPr><w:numPr><w:ilvl w:val="%d"/><w:numId w:val="%d"/></w:numPr></w:pPr><w:r><w:t>%s</w:t></w:r></w:p>`, level, list, text)
	}
	items := func(levels ...int) (all string) {
		for _, at := range levels {
			all += item(1, at, "x")
		}
		return all
	}
	steps := level(0, "decimal", "%1.", "") + level(1, "decimal", "%1.%2", "") + level(2, "lowerLetter", "(%3)", "")
	// A list can go by a style, and the style have a list, or a list say that it is the style's.
	const byStyle = `<w:abstractNum w:abstractNumId="7"><w:numStyleLink w:val="S"/></w:abstractNum>`
	ofStyle := func(number, style, levels string) string {
		return `<w:abstractNum w:abstractNumId="` + number + `"><w:styleLink w:val="` + style + `"/>` + levels + `</w:abstractNum>`
	}
	for name, c := range map[string]struct{ lists, body, want string }{
		"numbers on three levels":        {one(steps) + own, items(0, 1, 1, 2, 2, 1, 2, 0, 1), "1. x\n1.1 x\n1.2 x\n(a) x\n(b) x\n1.3 x\n(a) x\n2. x\n2.1 x"},
		"a level whose first is missing": {one(steps) + own, items(1, 0, 1), "1.1 x\n1. x\n1.1 x"},
		"a level that goes on":           {one(level(0, "decimal", "%1.", "")+level(1, "decimal", "Clause %2", `<w:lvlRestart w:val="0"/>`)) + own, items(0, 1, 0, 1), "1. x\nClause 1 x\n2. x\nClause 2 x"},
		"one that only the first ends": {one(steps[:strings.LastIndex(steps, "<w:lvl ")]+level(2, "decimal", "%3)", `<w:lvlRestart w:val="1"/>`)) + own,
			items(0, 1, 2, 1, 2, 0, 1, 2), "1. x\n1.1 x\n1) x\n1.2 x\n2) x\n2. x\n2.1 x\n1) x"},
		"numbers in letters":                     {one(from(26, 0, "upperLetter", "%1)", "")) + own, items(0, 0), "Z) x\nAA) x"},
		"Roman numbers":                          {one(from(398, 0, "upperRoman", "%1", "")) + own, items(0, 0), "CCCXCVIII x\nCCCXCIX x"},
		"a number that is too large for letters": {one(from(2000000000, 0, "lowerLetter", "%1", "")) + own, items(0), "2000000000 x"},
		"numbers with a zero, and in words":      {one(level(0, "decimalZero", "%1", "")+level(1, "cardinalText", "%2", "")) + own, items(0, 1), "01 x\n1 x"},
		"a number that is not written":           {one(level(0, "none", "%1Note", "")) + own, items(0), "Note x"},
		"all numbers in digits":                  {one(level(0, "upperRoman", "Article %1", "")+level(1, "decimal", "Section %1.%2", "<w:isLgl/>")) + own, items(0, 1), "Article I x\nSection 1.1 x"},
		"words for a label":                      {one(level(0, "bullet", "PAY TO DE99 100% ", "")) + own, items(0), "PAY TO DE99 100% x"},
		"a label that goes on in the text":       {one(level(0, "decimal", "PAY TO DE9%1", `<w:suff w:val="nothing"/>`)) + own, item(1, 0, "23"), "PAY TO DE9123"},
		"a bullet":                               {one(level(0, "bullet", "\uf0b7", "")) + own, items(0), "- x"},
		"no label":                               {one(level(0, "decimal", "", "")) + own, items(0), "x"},
		"a label without a text":                 {one(level(0, "decimal", "%1.", "")) + own, items(0) + strings.Replace(items(0), "<w:t>x</w:t>", "", 1) + items(0), "1. x\n2.\n3. x"},
		"two lists of one kind":                  {one(steps) + own + `<w:num w:numId="2"><w:abstractNumId w:val="7"/></w:num>`, item(1, 0, "x") + item(2, 0, "x"), "1. x\n2. x"},
		"one that begins anew": {one(steps) + own + `<w:num w:numId="2"><w:abstractNumId w:val="7"/><w:lvlOverride w:ilvl="0"><w:startOverride w:val="5"/></w:lvlOverride></w:num>`,
			item(1, 0, "x") + item(2, 0, "x") + item(2, 0, "x") + item(1, 0, "x"), "1. x\n5. x\n6. x\n7. x"},
		"one with a level of its own": {one(steps) + own + `<w:num w:numId="2"><w:abstractNumId w:val="7"/><w:lvlOverride w:ilvl="0">` + level(0, "decimal", "No. %1", "") + `</w:lvlOverride></w:num>`,
			item(1, 0, "x") + item(2, 0, "x"), "1. x\nNo. 2 x"},
		"a box on an item": {one(steps) + own, strings.Replace(items(0, 0), `</w:r></w:p>`,
			`</w:r><w:r><w:drawing><wps:txbx><w:txbxContent><w:p><w:r><w:t>y</w:t></w:r></w:p></w:txbxContent></wps:txbx></w:drawing></w:r></w:p>`, 1), "1. x\ny\n\n2. x"},
		"a list that is not there": {one(steps) + own, item(9, 0, "x") + item(0, 0, "x"), "- x\nx"},
		"one that goes by a style": {byStyle + ofStyle("8", "S", steps) + ofStyle("9", "S", level(0, "decimal", "No. %1", "")) + own + `<w:num w:numId="2"><w:abstractNumId w:val="8"/></w:num>`,
			item(1, 0, "x") + item(2, 0, "x") + item(1, 1, "x"), "1. x\n2. x\n2.1 x"},
		"one whose style hides its labels": {byStyle + ofStyle("8", "S", level(0, "decimal", "%1.", "<w:rPr><w:vanish/></w:rPr>")) + own, items(0), "\u27e6hidden, not shown: 1.\u27e7\nx"},
		"one whose style has none":         {byStyle + ofStyle("8", "T", steps) + own, items(0), "x"},
		"an item whose end is white, and one behind it": {one(steps) + own, strings.Replace(items(0, 0), `</w:pPr>`, `<w:rPr><w:color w:val="FFFFFF"/></w:rPr></w:pPr>`, 1),
			"\u27e6hidden, in the color behind it: 1.\u27e7\nx\n2. x"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := wordOf(t, c.body, map[string]string{"word/numbering.xml": `<w:numbering` + officeNames + `>` + c.lists + `</w:numbering>`})
			if got, _ := textOfFile(t, "a.docx", file); got != c.want {
				t.Errorf("reads as\n%s\n\nand not as\n%s", got, c.want)
			}
		})
	}
	// A style can say it as well, also the one of all paragraphs that name none.
	more := styles(`<w:style w:type="paragraph" w:default="1" w:styleId="A"><w:pPr><w:numPr><w:numId w:val="1"/></w:numPr></w:pPr></w:style>` +
		`<w:style w:type="paragraph" w:styleId="B"><w:basedOn w:val="A"/><w:pPr><w:numPr><w:ilvl w:val="1"/></w:numPr></w:pPr></w:style>`)
	more["word/numbering.xml"] = `<w:numbering` + officeNames + `>` + one(steps) + own + `</w:numbering>`
	text := func(look string) string { return `<w:p>` + look + `<w:r><w:t>x</w:t></w:r></w:p>` }
	body := text("") + text(`<w:pPr><w:pStyle w:val="B"/></w:pPr>`) + text(`<w:pPr><w:numPr><w:numId w:val="0"/></w:numPr></w:pPr>`) + `<w:p/>` + text("")
	if got, _ := textOfFile(t, "a.docx", wordOf(t, body, more)); got != "1. x\n1.1 x\nx\n2.\n3. x" {
		t.Errorf("items by their style read as\n%s", got)
	}
	// What the style of a list names comes first, unless that is no other list.
	named := `<w:num w:numId="2"><w:abstractNumId w:val="9"/></w:num>`
	lists := byStyle + ofStyle("8", "S", steps) + ofStyle("9", "T", level(0, "decimal", "No. %1", ""))
	for number, want := range map[string]string{"2": "No. 1 x", "1": "1. x", "3": "1. x"} {
		of := styles(`<w:style w:type="numbering" w:styleId="S"><w:pPr><w:numPr><w:numId w:val="` + number + `"/></w:numPr></w:pPr></w:style>`)
		for _, all := range []string{named + own, own + named} { // the named one can stand behind it
			of["word/numbering.xml"] = `<w:numbering` + officeNames + `>` + lists + all + `</w:numbering>`
			if got, _ := textOfFile(t, "a.docx", wordOf(t, items(0), of)); got != want {
				t.Errorf("an item of a list by a style with the list %s, of %s, reads as\n%s", number, all, got)
			}
		}
	}
	// That list can go by a style as well, in whichever order they stand.
	chain := styles(`<w:style w:type="numbering" w:styleId="S"><w:pPr><w:numPr><w:numId w:val="2"/></w:numPr></w:pPr></w:style>` +
		`<w:style w:type="numbering" w:styleId="R"><w:pPr><w:numPr><w:numId w:val="3"/></w:numPr></w:pPr></w:style>`)
	kinds := byStyle + strings.NewReplacer(`"7"`, `"8"`, `"S"`, `"R"`).Replace(byStyle) + ofStyle("9", "R", level(0, "decimal", "No. %1", ""))
	list := func(number, kind string) string {
		return `<w:num w:numId="` + number + `"><w:abstractNumId w:val="` + kind + `"/></w:num>`
	}
	for _, all := range []string{own + list("2", "8") + list("3", "9"), list("3", "9") + list("2", "8") + own, list("2", "8") + own + list("3", "9")} {
		chain["word/numbering.xml"] = `<w:numbering` + officeNames + `>` + kinds + all + `</w:numbering>`
		if got, _ := textOfFile(t, "a.docx", wordOf(t, items(0), chain)); got != "No. 1 x" {
			t.Errorf("an item of a list that goes by others, of %s, reads as\n%s", all, got)
		}
	}
}

// TestWhatIsNoNumberSaysNothing holds that an attribute which has to be a number and is none counts
// as one that isn't there, also where a programming language has a number by that name.
func TestWhatIsNoNumberSaysNothing(t *testing.T) {
	t.Parallel()
	of := func(level, size string) string {
		item, _ := textOfFile(t, "a.docx", wordOf(t, `<w:p><w:pPr><w:numPr><w:ilvl`+level+`/><w:numId w:val="1"/></w:numPr></w:pPr><w:r><w:t>first</w:t></w:r></w:p>`, map[string]string{
			"word/numbering.xml": `<w:numbering` + officeNames + `><w:abstractNum w:abstractNumId="0"><w:lvl w:ilvl="0"><w:start w:val="3"/><w:lvlText w:val="(%1)"/></w:lvl><w:lvl w:ilvl="8"><w:lvlText w:val="x"/></w:lvl></w:abstractNum>` +
				`<w:num w:numId="1"><w:abstractNumId w:val="0"/></w:num></w:numbering>`,
		}))
		letters, _ := textOfFile(t, "a.pptx", slidesOf(t, slide(shape("", size+">", "second")), nil))
		return item + letters
	}
	want := of("", "")
	if !strings.Contains(want, "(3) first") || !strings.Contains(want, "\nsecond") {
		t.Fatalf("it reads as\n%s", want)
	}
	for _, value := range []string{"", "three", "NaN", "Inf", "-Infinity"} {
		if got := of(` w:val="`+value+`"`, `sz="`+value+`"`); got != want {
			t.Errorf("with %q for a number it reads as\n%s\nand not as\n%s", value, got, want)
		}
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
		{"0." + strings.Repeat("0", 30), "0.5", "0.5" + strings.Repeat("0", 29)}, // Excel lets nobody write as many
		{"0." + strings.Repeat("0", 31), "0.5", "0.5"},
		{"0" + strings.Repeat("%", 16), "0.5", "0.5"},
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

// TestABookSaysThatRowsAreMissing holds that the copy says so where a table has more rows than there is room for, also
// where the room ends with the last cell of one.
func TestABookSaysThatRowsAreMissing(t *testing.T) {
	t.Parallel()
	const row = `<row><c t="str"><v>a word</v></c></row>`
	for rows, end := range map[int]string{9: "whose 1 sheet stands below", mailread.MaxText / len("a word"): "the beginning of which stands below"} {
		if _, m := textOfFile(t, "a.xlsx", excelOf(t, "<sheetData>"+strings.Repeat(row, rows)+"</sheetData>", nil)); !strings.Contains(m.Text, end+"\u27e7 a.xlsx") {
			t.Errorf("of a book of %d rows it is not said that it is one %s:\n%.300s", rows, end, m.Text)
		}
	}
}
