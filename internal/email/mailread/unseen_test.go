package mailread_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// TestWhatAPersonDoesNotSeeIsMarkedInFilesToo tries each way to hide a word in a file, and
// beside it nearly the same file in which the word is seen.
func TestWhatAPersonDoesNotSeeIsMarkedInFilesToo(t *testing.T) {
	t.Parallel()
	const (
		off    = mailread.SignOffPage
		none   = mailread.SignNotShown
		clear  = mailread.SignTransparent
		tiny   = mailread.SignTiny
		same   = mailread.SignSameColor
		over   = mailread.SignCovered
		noRoom = mailread.SignNoRoom
		gone   = mailread.SignDeleted
	)
	const text = "(SECRET) Tj ET "
	at := "BT /F 12 Tf 50 700 Td "
	page := func(content string, more ...string) string { return pageOf("0 g "+content, "8 0 R", more...) }
	box := " 40 690 200 40 re f "
	const twice, frame = " 40 690 200 40 re 40 690 200 40 re ", " 40 690 200 40 re 45 695 190 30 re "
	const fade = "<</FunctionType 2/Domain[0 1]/C0[1]/C1[0]/N 1>>"
	shade := func(line, beyond string) string {
		return "<</ShadingType 2/ColorSpace/DeviceGray/Function" + fade + "/Coords[" + line + "]/Extend[" + beyond + "]>>"
	}
	layers := func(how string) string { // of which the one that is the object 8 is off
		if !strings.Contains(how, "OCGs") {
			how += "/OCGs[8 0 R 9 0 R]"
		}
		return strings.Replace(pageOf("/OC /L BDC "+at+text+"EMC", "", "<</Type/OCMD"+how+">>", "<</Type/OCG>>", "<</Type/OCG>>"), "/OFF[7 0 R]", "/OFF[8 0 R]", 1)
	}
	stamp := func(flags string) string {
		return pageOf(words(50, 100, "x"), "8 0 R", streamOf("/Subtype/Form/BBox[0 0 600 800]/Resources 5 0 R", at+text), "<</Subtype/Stamp/F "+flags+"/Rect[0 0 600 800]/AP<</N 7 0 R>>>>")
	}

	run := func(look string) string {
		return `<w:p><w:r><w:rPr>` + look + `</w:rPr><w:t>SECRET</w:t></w:r></w:p>`
	}
	word := func(body, looks string) string { return wordOf(t, body, styles(looks)) }
	row := func(look, inside string) string {
		return `<w:tbl><w:tr><w:trPr>` + look + `</w:trPr><w:tc>` + inside + `</w:tc></w:tr></w:tbl>`
	}
	settings := func(about string) map[string]string {
		return map[string]string{"word/settings.xml": `<w:settings` + officeNames + `>` + about + `</w:settings>`}
	}
	filled := func(kind, about string) string { // letters, which are in black besides
		return word(run(`<w14:textFill><w14:solidFill><w14:`+kind+`>`+about+`</w14:`+strings.Fields(kind)[0]+`></w14:solidFill></w14:textFill><w:color w:val="000000"/>`), "")
	}
	edged := func(color string) string {
		return `<w14:textOutline w14:w="9525"><w14:solidFill><w14:srgbClr w14:val="` + color + `"/></w14:solidFill><w14:round/></w14:textOutline>`
	}
	shaded := func(clear string) string {
		return `<w14:shadow w14:dist="38100"><w14:srgbClr w14:val="000000"><w14:alpha w14:val="` + clear + `"/></w14:srgbClr></w14:shadow>`
	}
	listed := func(about, own, label, text string) string { // an item, what its paragraph says, and the looks of its level
		return wordOf(t, `<w:p><w:pPr><w:numPr><w:numId w:val="1"/></w:numPr>`+about+`</w:pPr><w:r><w:t>`+text+`</w:t></w:r></w:p>`, map[string]string{
			"word/styles.xml": styles(`<w:style w:type="character" w:styleId="white"><w:rPr><w:color w:val="FFFFFF"/></w:rPr></w:style>` +
				`<w:style w:type="paragraph" w:styleId="lit"><w:rPr><w:color w:val="FFFFFF"/><w:shadow/></w:rPr></w:style>` +
				`<w:style w:type="paragraph" w:styleId="pale"><w:rPr><w:color w:val="FFFFFF"/></w:rPr></w:style>` +
				`<w:style w:type="character" w:styleId="lit too"><w:rPr><w:shadow/><w:shd w:val="clear" w:fill="000000"/></w:rPr></w:style>` +
				`<w:style w:type="character" w:styleId="gone"><w:rPr><w:vanish/></w:rPr></w:style>`)["word/styles.xml"],
			"word/numbering.xml": `<w:numbering` + officeNames + `><w:abstractNum w:abstractNumId="0"><w:lvl w:ilvl="0"><w:lvlText w:val="` + label + `"/>` + own + `</w:lvl></w:abstractNum>` +
				`<w:num w:numId="1"><w:abstractNumId w:val="0"/></w:num></w:numbering>`,
		})
	}
	label := func(end, own string) string { // one whose words are its label, by the looks of the end of its paragraph and of its level
		return listed(`<w:rPr>`+end+`</w:rPr>`, `<w:rPr>`+own+`</w:rPr>`, "SECRET", "x")
	}
	table := func(look, letters string) string {
		return `<w:tbl><w:tblPr>` + look + `</w:tblPr><w:tr><w:tc>` + run(letters) + `</w:tc></w:tr></w:tbl>`
	}
	const other = `<zzz:x xmlns:zzz="http://schemas.microsoft.com/office/word/2099/wordml">`
	drawing := func(own, about string) string {
		return `<w:p><w:r><w:drawing><wp:anchor><wp:positionH><wp:posOffset>` + own + `</wp:posOffset></wp:positionH><wp:docPr id="1" name="x" ` + about + `/><wps:txbx><w:txbxContent>` +
			run("") + `</w:txbxContent></wps:txbx></wp:anchor></w:drawing></w:r></w:p>`
	}

	cells := func(inside string) string { return `<sheetData><row>` + inside + `</row></sheetData>` }
	secret := func(look string) string {
		return cells(`<c r="A1" s="` + look + `" t="inlineStr"><is><t>SECRET</t></is></c>`)
	}
	book := func(table string) string { return excelOf(t, table, nil) }
	number := func(look string) string { return book(cells(`<c r="A1" s="` + look + `"><v>777</v></c>`)) }
	merged := func(merged string) string { // behind more rows than the copy has room for
		const row = `<row><c t="str"><v>a row of many</v></c></row>`
		more := `<!-- </sheetData> ` + strings.Repeat("x", 5_000) + `--><![CDATA[</sheetData>]]><?x </sheetData>?>`
		return book(`<x:sheetData xmlns:x="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><row r="1"><c r="A1"><v>1</v></c><c r="B1" t="str"><v>SECRET</v></c></row>` +
			strings.Repeat(row, 9_000) + more + strings.Repeat(row, 10) + `</x:sheetData ><mergeCells><mergeCell ref="` + merged + `"/></mergeCells>`)
	}
	state := func(state string) string {
		return excelOf(t, secret("0"), map[string]string{"xl/workbook.xml": `<workbook` + excelNames + `><sheets><sheet name="Prices" sheetId="1" ` + state + ` r:id="rId1"/></sheets></workbook>`})
	}
	slides := func(shapes string) string { return slidesOf(t, slide(shapes), nil) }
	place := func(x, y string) string {
		return `<a:xfrm><a:off x="` + x + `" y="` + y + `"/><a:ext cx="900" cy="900"/></a:xfrm>`
	}
	const white, blue = `<a:solidFill><a:srgbClr val="FFFFFF"/></a:solidFill>`, `<a:solidFill><a:srgbClr val="000080"/></a:solidFill>`
	glass := func(color, alpha string) string {
		return `<a:solidFill><a:srgbClr val="` + color + `"><a:alpha val="` + alpha + `"/></a:srgbClr></a:solidFill>`
	}
	light := func(kind, size, color, alpha string) string { // of letters
		return `<a:` + kind + ` ` + size + `><a:srgbClr val="` + color + `"><a:alpha val="` + alpha + `"/></a:srgbClr></a:` + kind + `>`
	}
	const beside, around = `dist="38100"`, `rad="63500"`
	with := func(lights string) string { return `<a:effectLst>` + lights + `</a:effectLst>` }
	boxed := func(fill string) string { // with white letters, on a white page
		return `<w:p><w:r><w:drawing><wp:inline><wps:wsp><wps:spPr>` + fill + `</wps:spPr><wps:txbx><w:txbxContent>` + run(`<w:color w:val="FFFFFF"/>`) + `</w:txbxContent></wps:txbx></wps:wsp></wp:inline></w:drawing></w:r></w:p>`
	}
	ringed := func(form, fill string) string { // one with letters in the same blue
		return strings.ReplaceAll(boxed(`<a:prstGeom prst="`+form+`"/>`+fill), "FFFFFF", "000080")
	}
	sheet := func(first, second string) string { // a book with two things in a group
		return excelOf(t, "", map[string]string{"xl/drawings/drawing1.xml": `<xdr:wsDr` + officeNames + `><xdr:twoCellAnchor><xdr:grpSp>` +
			strings.ReplaceAll(first+second, "p:", "xdr:") + `</xdr:grpSp></xdr:twoCellAnchor></xdr:wsDr>`})
	}
	onGlass, darkBox := shape(`<a:noFill/>`, ">"+white, "SECRET"), shape(blue, "", "")
	const theme = `<a:theme` + officeNames + `><a:themeElements><a:clrScheme><a:dk1><a:sysClr val="windowText" lastClr="000000"/></a:dk1><a:lt1><a:sysClr val="window" lastClr="FFFFFF"/></a:lt1><a:accent1><a:srgbClr val="FFFFFE"/></a:accent1></a:clrScheme></a:themeElements></a:theme>`
	themed := func(color string) string {
		return wordOf(t, run(`<w:color w:val="112233" w:themeColor="`+color+`"/>`), map[string]string{"word/theme/theme1.xml": theme})
	}
	tinted := func(look string) string { // a word with that look, and one of which the color is said by it
		return wordOf(t, run(look), map[string]string{"word/theme/theme1.xml": theme})
	}
	mapped := func(names string) string { // a word in the color that the letter calls its text
		return wordOf(t, run(`<w:color w:themeColor="text1"/>`), settings(`<w:clrSchemeMapping `+names+`/>`))
	}
	headed := func(ground, color string) string { // on a page with a color, by what stands above its text
		return wordOf(t, ground, map[string]string{
			"word/settings.xml": `<w:settings` + officeNames + `><w:displayBackgroundShape/></w:settings>`,
			"word/header1.xml":  `<w:hdr` + officeNames + `>` + run(`<w:color w:val="`+color+`"/>`) + `</w:hdr>`,
		})
	}
	// dyed is a cell, or a number with a format, whose letters have the color that is said so.
	dyed := func(table, color, format, palette string) string {
		return excelOf(t, table, map[string]string{"xl/styles.xml": `<styleSheet` + excelNames + `><numFmts><numFmt numFmtId="164" formatCode="` + format + `"/></numFmts><fonts><font/><font>` + color + `</font></fonts>` +
			`<cellXfs><xf/><xf fontId="1"/><xf fontId="1" numFmtId="164"/></cellXfs>` + palette + `</styleSheet>`})
	}
	in := func(color string) string { return dyed(secret("1"), color, "0", "") }
	debt := cells(`<c r="A1" s="2"><v>-1</v></c>`)
	palette := func(number int, argb string) string { // that of the book, with one color that is not black
		return `<colors><indexedColors>` + strings.Repeat(`<rgbColor rgb="00000000"/>`, number) + `<rgbColor rgb="` + argb + `"/></indexedColors></colors>`
	}
	// charted is a letter with a chart, by the parts of that in their order. more is what it uses.
	chart := func(before, title, plot, about string) string {
		return officeWords + `<c:chartSpace` + officeNames + `>` + before + `<c:chart>` + title + `<c:plotArea>` + plot + `</c:plotArea></c:chart>` + about + `</c:chartSpace>`
	}
	charted := func(before, title, plot, about string, more ...string) string {
		return wordOf(t, `<w:p/>`, map[string]string{"word/charts/chart1.xml": chart(before, title, plot, about), "word/charts/_rels/chart1.xml.rels": usedBy(more...)})
	}
	covered := func(title, about string) string { // a book with one over its cells
		return excelOf(t, "", map[string]string{
			"xl/drawings/drawing1.xml":            `<xdr:wsDr` + officeNames + `/>`,
			"xl/drawings/_rels/drawing1.xml.rels": usedBy("rId1", "chart", "../charts/chart1.xml"),
			"xl/charts/chart1.xml":                chart("", title, "", about),
		})
	}
	said := func(color string) string {
		return `<c:tx><c:rich><a:bodyPr/><a:p><a:r><a:rPr><a:solidFill><a:srgbClr val="` + color + `"/></a:solidFill></a:rPr><a:t>SECRET</a:t></a:r></a:p></c:rich></c:tx>`
	}
	drawn := func(fill, ink string) string { // a letter with a box that is drawn into its chart
		return wordOf(t, `<w:p/>`, drawnInto("word", "", shape(fill, ">"+ink, "SECRET")))
	}
	titled := func(color, own string) string { return `<c:title>` + said(color) + own + `</c:title>` }
	area := func(fill string) string { return `<c:spPr>` + fill + `</c:spPr>` }

	diagram := func(own, color string) string { // a letter with one, of a shape that says this of itself
		return wordOf(t, `<w:p/>`, map[string]string{
			"word/_rels/document.xml.rels": usedBy("rId1", "diagramData", "diagrams/data1.xml"),
			"word/diagrams/data1.xml": `<dgm:dataModel` + officeNames + ` xmlns:dgm="` + officeOpen + `drawingml/2006/diagram"><dgm:ptLst><dgm:pt>` + own +
				`<dgm:t><a:bodyPr/><a:p><a:r><a:rPr><a:solidFill><a:srgbClr val="` + color + `"/></a:solidFill></a:rPr><a:t>SECRET</a:t></a:r></a:p></dgm:t></dgm:pt></dgm:ptLst></dgm:dataModel>`,
		})
	}
	// turned is a letter whose drawings have the theme's light color for their text, and its dark one
	// for what is behind that.
	turned := func(body, chart string) string {
		parts := settings(`<w:clrSchemeMapping w:bg1="dark1" w:t1="light1"/>`)
		parts["word/charts/chart1.xml"] = chart
		return wordOf(t, body, parts)
	}
	styled := func(number string) string { // one that says no fill, with a white title
		return turned(`<w:p/>`, chart(`<c:style val="`+number+`"/>`, titled("FFFFFF", ""), "", ""))
	}

	// turning is a word by what the styles of its paragraph and of its letters say, what it says itself,
	// and what its letter says of all words.
	turning := func(paragraph, letters, own, all string) string {
		return word(`<w:p><w:pPr><w:pStyle w:val="P"/></w:pPr><w:r><w:rPr><w:rStyle w:val="C"/>`+own+`</w:rPr><w:t>SECRET</w:t></w:r></w:p>`,
			`<w:docDefaults><w:rPrDefault><w:rPr>`+all+`</w:rPr></w:rPrDefault></w:docDefaults><w:style w:type="paragraph" w:styleId="P"><w:rPr>`+paragraph+`</w:rPr></w:style>`+
				`<w:style w:type="character" w:styleId="C"><w:rPr>`+letters+`</w:rPr></w:style>`)
	}
	onLine := func(line, letters string) string { // white letters in a box of glass, on a line of letters that look so
		one := strings.Replace(boxed(`<a:noFill/>`), `<w:r><w:drawing>`, `<w:r><w:rPr>`+line+`</w:rPr><w:drawing>`, 1)
		return word(strings.Replace(one, `<w:color `, letters+`<w:color `, 1), "")
	}
	const navy, byStyle, onBlack = `<w:color w:val="000080"/>`, `<w:rStyle w:val="white"/>`, `<w:shd w:val="clear" w:fill="000000"/>`
	const ink, shadow, noShadow, shown, notShown = `<w:color w:val="FFFFFF"/>`, `<w:shadow/>`, `<w:shadow w:val="0"/>`, `<w:vanish w:val="0"/>`, `<w:vanish/>`

	for name, c := range map[string]struct {
		file         string
		hides, shows string
		way          mailread.SignKind
	}{
		"letters without ink":                        {"a.pdf", page(at + "3 Tr " + text), page(at + "2 Tr " + text), clear},
		"ink of which nothing is there":              {"a.pdf", page("/S gs "+at+text, "<</ca 0.05>>"), page("/S gs "+at+text, "<</ca 0.5>>"), clear},
		"white letters":                              {"a.pdf", page("1 g " + at + text), page("0.6 g " + at + text), same},
		"white letters by their numbers":             {"a.pdf", page("0 0 0 0 k " + at + text), page("0 0 0 1 k " + at + text), same},
		"letters in the color of the box below them": {"a.pdf", page("0 0 1 rg" + box + at + text), page("0 0 1 rg" + box + "1 g " + at + text), same},
		"letters as light as the box below them":     {"a.pdf", page("0.27 0.45 0.77 rg" + box + "0.29 0.47 0.78 rg " + at + text), page("0.27 0.45 0.77 rg" + box + "1 0 0 rg " + at + text), same},
		"small letters":                              {"a.pdf", page("BT /F 1 Tf 50 700 Td " + text), page("BT /F 1 Tf 9 0 0 9 50 700 Tm " + text), tiny},
		"letters off the page":                       {"a.pdf", page("BT /F 12 Tf 50 900 Td " + text), page(at + text), off},
		"letters cut away":                           {"a.pdf", page("0 0 10 10 re W n " + at + text), page("40 690 200 40 re W n " + at + text), noRoom},
		"letters below a box":                        {"a.pdf", page(at + text + "0.5 g" + box), page("0.5 g" + box + "0 g " + at + text), over},
		"letters below a picture":                    {"a.pdf", pageOf(at+text+"q 200 0 0 40 40 690 cm /X Do Q "+words(50, 100, "a longer text that is seen"), "", picture), pageOf("q 200 0 0 40 40 690 cm /X Do Q "+at+text, "", picture), over},
		"letters below two boxes side by side":       {"a.pdf", page(at + text + "1 g 40 690 35 40 re f 75 690 200 40 re f"), page(at + text + "1 g 40 690 10 40 re f 99 690 200 40 re f"), over},
		"letters below the same box twice":           {"a.pdf", page(at + text + "1 g" + twice + "f"), page(at + text + "1 g" + twice + "f*"), over},
		"letters below one of many boxes":            {"a.pdf", page(at + text + "1 g" + strings.Repeat(" 0 0 9 9 re", 60) + box), page(at + text + "1 g" + strings.Repeat(" 0 0 9 9 re", 60) + " f"), over},
		"letters below the last of many":             {"a.pdf", page(at + text + "1 g" + strings.Repeat(" 0 0 9 9 re f", 20_001) + box), page(at + text + "1 g" + strings.Repeat(" 0 0 9 9 re f", 20_001)), over},
		"letters below a shape with five corners":    {"a.pdf", page(at + text + "1 g 40 690 m 240 690 l 240 710 l 240 730 l 40 730 l f"), page(at + text + "1 g 40 690 m 45 690 l 45 710 l 45 730 l 40 730 l f"), over},
		"letters below a triangle":                   {"a.pdf", page(at + text + "1 g 0 600 m 600 600 l 50 2000 l f"), page(at + text + "1 g 40 690 m 240 690 l 240 730 l f"), over},
		"letters in a frame":                         {"a.pdf", page(at + text + "1 g" + frame + "f"), page(at + text + "1 g" + frame + "f*"), over},
		"letters below a thick line":                 {"a.pdf", page(at + text + "1 G 20 w 45 704 m 110 704 l S"), page(at + text + "1 G 1 w 45 704 m 110 704 l S"), over},
		"letters below a thick edge":                 {"a.pdf", page(at + text + "1 G 40 w 60 695 30 10 re S"), page(at + text + "1 G 1 w 40 690 200 40 re S"), over},
		"letters below a dashed line":                {"a.pdf", page(at + text + "1 G 20 w [] 0 d 45 704 m 110 704 l S"), page(at + text + "1 G 20 w [9] 0 d 45 704 m 110 704 l S"), over},
		"letters below a dot":                        {"a.pdf", page(at + text + "1 G 200 w 1 J 75 704 m 75 704 l S"), page(at + text + "1 G 200 w 75 704 m 75 704 l S"), over},
		"letters below colors along a line":          {"a.pdf", page(at+text+"/H sh", shade("40 0 200 0", "")), page(at+text+"/H sh", shade("240 0 400 0", "")), over},
		"letters below such that go on":              {"a.pdf", page(at+text+"/H sh", shade("240 0 400 0", "true false")), page(at+text+"/H sh", shade("240 0 400 0", "false true")), over},
		"letters below a pattern":                    {"a.pdf", page(at+text+"/Pattern cs /P scn"+box, "<</PatternType 2/Shading"+shade("0 0 1 0", "true true")+">>"), page(at+text+"/Pattern cs /P scn"+box, streamOf("/PatternType 1/BBox[0 0 9 9]/XStep 9/YStep 9", "0 0 1 1 re f")), over},
		"letters below a marker":                     {"a.pdf", page(at+text+"/S gs 1 1 0 rg"+box, "<</BM/Normal>>"), page(at+text+"/S gs 1 1 0 rg"+box, "<</BM/Multiply>>"), over},
		"letters below a box that lets them through": {"a.pdf", page(at+text+"/S gs 1 g"+box, "<</SMask/None>>"), page(at+text+"/S gs 1 g"+box, "<</SMask<</S/Alpha/G 9 0 R>>>>", "null", streamOf("/Subtype/Form/BBox[0 0 600 800]/Group<</S/Transparency/CS/DeviceGray>>", "")), over},
		"letters below a picture with a mask":        {"a.pdf", pageOf(at+text+"q 200 0 0 40 40 690 cm /X Do Q", "", picture), pageOf(at+text+"q 200 0 0 40 40 690 cm /X Do Q", "", strings.Replace(picture, "/Width", "/SMask 8 0 R/Width", 1), picture), over},
		"the end of a long word below a box":         {"a.pdf", page("BT /F 12 Tf 50 700 Td (" + strings.Repeat("n", 24) + "SECRET) Tj ET 1 g 209 690 52 40 re f"), page("BT /F 12 Tf 50 700 Td (" + strings.Repeat("n", 24) + "SECRET) Tj ET 1 g 280 690 52 40 re f"), over},
		"a word below a box, in a line":              {"a.pdf", page("BT /F 12 Tf 50 700 Td (Thanks, pay SECRET to me) Tj ET 1 g 116 690 54 40 re f"), page("BT /F 12 Tf 50 700 Td (Thanks, pay SECRET to me) Tj ET 1 g 240 690 54 40 re f"), over},
		"white lines around letters":                 {"a.pdf", page("1 Tr 1 G " + at + text), page("1 Tr 0 G " + at + text), same},
		"a white that was put aside":                 {"a.pdf", page(strings.Repeat("q ", 1_001) + "1 g q 0 g Q " + at + text), page(strings.Repeat("q ", 1_001) + "0 g q 1 g Q " + at + text), same},
		"white by how light it is":                   {"a.pdf", page("/C cs 100 0 0 scn "+at+text, "[/Lab<</WhitePoint[0.95 1 1.09]>>]"), page("/C cs 40 0 0 scn "+at+text, "[/Lab<</WhitePoint[0.95 1 1.09]>>]"), same},
		"white by a table":                           {"a.pdf", page("/C cs 0 scn "+at+text, "[/Indexed/DeviceRGB 1<ffffff000000>]"), page("/C cs 1 scn "+at+text, "[/Indexed/DeviceRGB 1<ffffff000000>]"), same},
		"white by a profile":                         {"a.pdf", page("/C cs 1 1 1 scn "+at+text, "[/ICCBased 9 0 R]", "null", "<</N 3>>"), page("/C cs 0 0 1 scn "+at+text, "[/ICCBased 9 0 R]", "null", "<</N 3>>"), same},
		"none of an ink":                             {"a.pdf", page("/C cs 0 scn "+at+text, "[/Separation/Gold/DeviceGray"+fade+"]"), page("/C cs 1 scn "+at+text, "[/Separation/Gold/DeviceGray"+fade+"]"), same},
		"a layer that is off":                        {"a.pdf", page("/OC /L BDC "+at+text+"EMC", "<</Type/OCG>>"), page("/OC /M BDC "+at+text+"EMC", "<</Type/OCG>>"), none},
		"one of several layers that have to be on":   {"a.pdf", layers("/P/AllOn"), layers("/P/AnyOn"), none},
		"layers of which none is on":                 {"a.pdf", layers("/P/AnyOn/OCGs[8 0 R]"), layers("/P/AllOff/OCGs[8 0 R]"), none},
		"a note that is not to be viewed":            {"a.pdf", stamp("32"), stamp("4"), none},
		"a field that is not seen":                   {"a.pdf", page(words(50, 100, "x"), "null", "<</Subtype/Widget/FT/Tx/V(SECRET)/F 2/Rect[50 700 90 720]>>"), page(words(50, 100, "x"), "null", "<</Subtype/Widget/FT/Tx/V(SECRET)/F 4/Rect[50 700 90 720]>>"), none},

		"a word that is not shown":            {"a.docx", word(run("<w:vanish/>"), ""), word(run(`<w:vanish w:val="0"/>`), ""), none},
		"one by the style of its letters":     {"a.docx", word(run(`<w:rStyle w:val="Y"/>`), `<w:style w:type="character" w:styleId="X"><w:rPr><w:vanish/></w:rPr></w:style><w:style w:type="character" w:styleId="Y"><w:basedOn w:val="X"/></w:style>`), word(run(`<w:rStyle w:val="Y"/>`), `<w:style w:type="character" w:styleId="X"><w:rPr><w:vanish/></w:rPr></w:style><w:style w:type="character" w:styleId="Y"/>`), none},
		"one by the style of all paragraphs":  {"a.docx", word(run(""), `<w:style w:type="paragraph" w:default="1" w:styleId="X"><w:rPr><w:sz w:val="2"/></w:rPr></w:style>`), word(run(""), `<w:style w:type="paragraph" w:styleId="X"><w:rPr><w:sz w:val="2"/></w:rPr></w:style>`), tiny},
		"one by what all of the letter has":   {"a.docx", word(run(""), `<w:docDefaults><w:rPrDefault><w:rPr><w:color w:val="FEFEFE"/></w:rPr></w:rPrDefault></w:docDefaults>`), word(run(""), `<w:docDefaults><w:rPrDefault><w:rPr><w:color w:val="auto"/></w:rPr></w:rPrDefault></w:docDefaults>`), same},
		"a white word":                        {"a.docx", word(run(`<w:color w:val="FFFFFF"/>`), ""), word(run(`<w:color w:val="FFFFFF"/><w:shd w:val="clear" w:fill="000080"/>`), ""), same},
		"one in a color of the theme":         {"a.docx", themed("accent1"), themed("text1"), same},
		"one in a shape that nobody sees":     {"a.docx", word(boxed(glass("000000", "0")), ""), word(boxed(glass("000000", "100000")), ""), same},
		"one in a ring of its color":          {"a.docx", word(ringed("ellipse", blue), ""), word(ringed("donut", blue), ""), same},
		"one in a ring that nobody sees":      {"a.docx", word(boxed(`<a:prstGeom prst="donut"/>`+white), ""), word(boxed(`<a:prstGeom prst="donut"/>`+blue), ""), same},
		"one on a sheet, in a group":          {"a.xlsx", sheet(onGlass, darkBox), sheet(darkBox, onGlass), same},
		"one there in a box without a fill":   {"a.xlsx", sheet(onGlass, ""), sheet(shape("", ">"+white, "SECRET"), ""), same},
		"one on a pattern":                    {"a.docx", word(run(`<w:color w:val="FFFFFF"/><w:shd w:val="clear" w:color="000000" w:fill="FFFFFF"/>`), ""), word(run(`<w:color w:val="FFFFFF"/><w:shd w:val="pct50" w:color="000000" w:fill="FFFFFF"/>`), ""), same},
		"one in a table with a look":          {"a.docx", word(table(`<w:tblStyle w:val="X"/>`, `<w:color w:val="FFFFFF"/>`), `<w:style w:type="table" w:styleId="X"><w:tblPr/></w:style>`), word(table(`<w:tblStyle w:val="X"/>`, `<w:color w:val="FFFFFF"/>`), `<w:style w:type="table" w:styleId="X"><w:tblStylePr><w:tcPr><w:shd w:fill="000080"/></w:tcPr></w:tblStylePr></w:style>`), same},
		"one in the color of its marker":      {"a.docx", word(run(`<w:color w:val="FFFF00"/><w:highlight w:val="yellow"/>`), ""), word(run(`<w:highlight w:val="yellow"/>`), ""), same},
		"one in the color of its cell":        {"a.docx", word(row("", `<w:tcPr><w:shd w:val="clear" w:fill="112233"/></w:tcPr>`+run(`<w:color w:val="112233"/>`)), ""), word(row("", `<w:tcPr/>`+run(`<w:color w:val="112233"/>`)), ""), same},
		"one without color":                   {"a.docx", word(run(`<w14:textFill><w14:noFill/></w14:textFill>`), ""), word(run(`<w14:textFill><w14:solidFill/></w14:textFill>`), ""), clear},
		"one as light as its marker":          {"a.docx", word(run(`<w:color w:val="4A78C8"/><w:shd w:val="clear" w:fill="4472C4"/>`), ""), word(run(`<w:color w:val="FF0000"/><w:shd w:val="clear" w:fill="4472C4"/>`), ""), same},
		"one filled with white":               {"a.docx", filled(`srgbClr w14:val="FFFFFF"`, ""), filled(`srgbClr w14:val="000080"`, ""), same},
		"one filled with the theme's white":   {"a.docx", filled(`schemeClr w14:val="bg1"`, ""), filled(`schemeClr w14:val="tx1"`, ""), same},
		"one filled with nearly nothing":      {"a.docx", filled(`srgbClr w14:val="000000"`, `<w14:alpha w14:val="95000"/>`), filled(`srgbClr w14:val="000000"`, `<w14:alpha w14:val="5000"/>`), clear},
		"a white word in a white line":        {"a.docx", word(run(edged("FFFFFF")+`<w:color w:val="FFFFFF"/>`), ""), word(run(edged("4F81BD")+`<w:color w:val="FFFFFF"/>`), ""), same},
		"one whose line is not drawn":         {"a.docx", word(run(`<w14:textOutline><w14:noFill/></w14:textOutline><w:color w:val="FFFFFF"/>`), ""), word(run(`<w14:textOutline><w14:gradFill/></w14:textOutline><w:color w:val="FFFFFF"/>`), ""), same},
		"one of which there is only the line": {"a.docx", word(run(`<w14:textFill><w14:noFill/></w14:textFill>`), ""), word(run(edged("4F81BD")+`<w14:textFill><w14:noFill/></w14:textFill>`), ""), clear},
		"a white word with a shadow":          {"a.docx", word(run(shaded("95000")+`<w:color w:val="FFFFFF"/>`), ""), word(run(shaded("60000")+`<w:color w:val="FFFFFF"/>`), ""), same},
		"one that shines":                     {"a.docx", word(run(`<w14:reflection/><w:color w:val="FFFFFF"/>`), ""), word(run(`<w14:glow w14:rad="63500"><w14:schemeClr w14:val="accent1"/></w14:glow><w:color w:val="FFFFFF"/>`), ""), same},
		"one whose shadow is as white":        {"a.docx", word(run(`<w14:shadow w14:dist="38100"><w14:srgbClr w14:val="FFFFFF"/></w14:shadow><w:color w:val="FFFFFF"/>`), ""), word(run(`<w14:shadow w14:dist="38100"><w14:srgbClr w14:val="808080"/></w14:shadow><w:color w:val="FFFFFF"/>`), ""), same},
		"one whose shadow has no size":        {"a.docx", word(run(`<w14:shadow w14:dist="38100" w14:sx="0" w14:sy="0"><w14:srgbClr w14:val="000000"/></w14:shadow><w:color w:val="FFFFFF"/>`), ""), word(run(`<w14:shadow w14:dist="38100" w14:sx="100000" w14:sy="100000"><w14:srgbClr w14:val="000000"/></w14:shadow><w:color w:val="FFFFFF"/>`), ""), same},
		"one that takes that of its style back": {"a.docx", word(run(`<w:rStyle w:val="X"/><w14:shadow w14:sx="0" w14:sy="0"><w14:srgbClr w14:val="000000"/></w14:shadow><w:color w:val="FFFFFF"/>`), `<w:style w:type="character" w:styleId="X"><w:rPr>`+shaded("0")+`</w:rPr></w:style>`),
			word(run(`<w:rStyle w:val="X"/><w:color w:val="FFFFFF"/>`), `<w:style w:type="character" w:styleId="X"><w:rPr>`+shaded("0")+`</w:rPr></w:style>`), same},
		"one whose glow has no size":             {"a.docx", word(run(`<w14:glow w14:rad="0"><w14:srgbClr w14:val="000000"/></w14:glow><w:color w:val="FFFFFF"/>`), ""), word(run(`<w14:glow w14:rad="63500"><w14:srgbClr w14:val="000000"/></w14:glow><w:color w:val="FFFFFF"/>`), ""), same},
		"one that is flat":                       {"a.docx", word(run(`<w14:props3d w14:extrusionH="0" w14:contourW="0" w14:prstMaterial="none"/><w:color w:val="FFFFFF"/>`), ""), word(run(`<w14:props3d w14:extrusionH="0" w14:contourW="0" w14:prstMaterial="none"><w14:bevelT w14:w="38100" w14:h="38100"/></w14:props3d><w:color w:val="FFFFFF"/>`), ""), same},
		"one with an even edge":                  {"a.docx", word(run(`<w14:props3d><w14:bevelT w14:w="0" w14:h="0"/></w14:props3d><w:color w:val="FFFFFF"/>`), ""), word(run(`<w14:props3d w14:contourW="12700"/><w:color w:val="FFFFFF"/>`), ""), same},
		"one of a dull stuff":                    {"a.docx", word(run(`<w14:props3d w14:prstMaterial="matte"/><w:color w:val="FFFFFF"/>`), ""), word(run(`<w14:props3d w14:prstMaterial="metal"/><w:color w:val="FFFFFF"/>`), ""), same},
		"one that is raised":                     {"a.docx", word(run(`<w:color w:val="FFFFFF"/><w:emboss w:val="0"/>`), ""), word(run(`<w:color w:val="FFFFFF"/><w:emboss/>`), ""), same},
		"one without color in relief":            {"a.docx", word(run(`<w14:textFill><w14:noFill/></w14:textFill>`), ""), word(run(`<w14:textFill><w14:noFill/></w14:textFill><w:imprint/>`), ""), clear},
		"one that turns its shadow off":          {"a.docx", turning(shadow, "", noShadow+ink, ""), turning(shadow, "", `<w:emboss w:val="0"/>`+ink, ""), same},
		"one whose two styles have a shadow":     {"a.docx", turning(shadow, shadow, ink, ""), turning(shadow, noShadow, ink, ""), same},
		"one that makes its letters flat":        {"a.docx", turning(`<w14:props3d w14:contourW="12700"/>`, "", `<w14:props3d/>`+ink, ""), turning(`<w14:props3d w14:contourW="12700"/>`, "", ink, ""), same},
		"one that turns off its relief alone":    {"a.docx", turning(`<w:emboss/>`, "", `<w:emboss w:val="0"/>`+ink, ""), turning(`<w:emboss/>`, "", `<w:imprint w:val="0"/>`+ink, ""), same},
		"one in a box on a line with a shadow":   {"a.docx", onLine(shadow, ""), onLine("", shadow), same},
		"a word that only one style hides":       {"a.docx", turning(notShown, shown, "", ""), turning(notShown, notShown, "", ""), none},
		"one that two styles show":               {"a.docx", turning(shown, shown, "", notShown), turning(shown, "", "", notShown), none},
		"one in a box on a line that is hidden":  {"a.docx", onLine(notShown, shown+shadow), onLine("", shown+shadow), none},
		"a white word on a color nobody sees":    {"a.docx", wordOf(t, `<w:background w:color="000000"/>`+run(`<w:color w:val="FFFFFF"/>`), settings(`<w:displayBackgroundShape w:val="0"/>`)), wordOf(t, `<w:background w:color="000000"/>`+run(`<w:color w:val="FFFFFF"/>`), settings(`<w:displayBackgroundShape/>`)), same},
		"one in a tint of black":                 {"a.docx", tinted(`<w:color w:val="112233" w:themeColor="text1" w:themeTint="0D"/>`), tinted(`<w:color w:val="112233" w:themeColor="text1" w:themeTint="80"/>`), same},
		"one in a shade of white":                {"a.docx", tinted(`<w:color w:val="112233" w:themeColor="background1" w:themeShade="F2"/>`), tinted(`<w:color w:val="112233" w:themeColor="background1" w:themeShade="80"/>`), same},
		"one on a tint of black":                 {"a.docx", tinted(`<w:color w:val="FFFFFF"/><w:shd w:val="clear" w:fill="112233" w:themeFill="text1" w:themeFillTint="0D"/>`), tinted(`<w:color w:val="FFFFFF"/><w:shd w:val="clear" w:fill="FFFFFF" w:themeFill="text1" w:themeFillTint="D9"/>`), same},
		"one on a shade of white":                {"a.docx", tinted(`<w:color w:val="FFFFFF"/><w:shd w:val="clear" w:fill="112233" w:themeFill="background1" w:themeFillShade="F2"/>`), tinted(`<w:color w:val="FFFFFF"/><w:shd w:val="clear" w:fill="FFFFFF" w:themeFill="background1" w:themeFillShade="80"/>`), same},
		"one whose tint is no number":            {"a.docx", tinted(`<w:color w:val="112233" w:themeColor="background1" w:themeTint="FF"/>`), tinted(`<w:color w:val="112233" w:themeColor="background1" w:themeTint="x"/>`), same},
		"one in what the letter calls its text":  {"a.docx", mapped(`w:bg1="dark1" w:t1="light1"`), mapped(`w:bg1="light1" w:t1="dark1"`), same},
		"one in the green of a marker":           {"a.docx", word(run(`<w:color w:val="00FF00"/><w:highlight w:val="green"/>`), ""), word(run(`<w:color w:val="008000"/><w:highlight w:val="green"/>`), ""), same},
		"one in a yellow that no page knows":     {"a.docx", word(run(`<w:color w:val="808000"/><w:highlight w:val="darkYellow"/>`), ""), word(run(`<w:color w:val="FFFF00"/><w:highlight w:val="darkYellow"/>`), ""), same},
		"one with a marker over its shading":     {"a.docx", word(run(`<w:color w:val="FFFFFF"/><w:highlight w:val="white"/><w:shd w:val="clear" w:fill="000000"/>`), ""), word(run(`<w:color w:val="FFFFFF"/><w:highlight w:val="black"/><w:shd w:val="clear" w:fill="FFFFFF"/>`), ""), same},
		"one whose style has another in it":      {"a.docx", word(run(`<w:rStyle w:val="a"/>`), `<w:style w:type="character" w:styleId="a"><w:style><w:style/></w:style><w:rPr><w:vanish/></w:rPr></w:style>`), word(run(`<w:rStyle w:val="a"/>`), `<w:style w:type="character" w:styleId="a"><w:style><w:rPr><w:vanish/></w:rPr></w:style></w:style>`), none},
		"one whose style has the marker":         {"a.docx", word(run(`<w:rStyle w:val="a"/><w:color w:val="FFFFFF"/>`), `<w:style w:type="character" w:styleId="a"><w:rPr><w:highlight w:val="black"/></w:rPr></w:style>`), word(run(`<w:rStyle w:val="a"/><w:highlight w:val="black"/>`), `<w:style w:type="character" w:styleId="a"><w:rPr><w:color w:val="FFFFFF"/></w:rPr></w:style>`), same},
		"one in a letter that has one":           {"a.docx", word(run(`<w:color w:val="FFFFFF"/>`), `<w:docDefaults><w:rPrDefault><w:rPr><w:highlight w:val="black"/></w:rPr></w:rPrDefault></w:docDefaults>`), word(run(`<w:highlight w:val="black"/>`), `<w:docDefaults><w:rPrDefault><w:rPr><w:color w:val="FFFFFF"/></w:rPr></w:rPrDefault></w:docDefaults>`), same},
		"one filled with black that is lighter":  {"a.docx", filled(`srgbClr w14:val="000000"`, `<w14:lumMod w14:val="5000"/><w14:lumOff w14:val="95000"/>`), filled(`srgbClr w14:val="000000"`, `<w14:lumMod w14:val="50000"/><w14:lumOff w14:val="50000"/>`), same},
		"one on a fill that is left to Word":     {"a.docx", word(run(`<w:color w:val="FFFFFF"/><w:shd w:val="clear" w:color="auto" w:fill="auto"/>`), ""), word(run(`<w:color w:val="FFFFFF"/><w:shd w:val="solid" w:color="auto" w:fill="auto"/>`), ""), same},
		"one on a page that is left to Word":     {"a.docx", wordOf(t, `<w:background w:color="auto"/>`+run(`<w:color w:val="FFFFFF"/>`), settings(`<w:displayBackgroundShape/>`)), wordOf(t, `<w:background w:color="auto"/>`+run(`<w:color w:val="000000"/>`), settings(`<w:displayBackgroundShape/>`)), same},
		"one above the text of a dark page":      {"a.docx", headed(`<w:background w:color="000080"/>`, "000080"), headed(`<w:background w:color="000080"/>`, "FFFFFF"), same},
		"a small word":                           {"a.docx", word(run(`<w:sz w:val="2"/>`), ""), word(run(`<w:sz w:val="12"/>`), ""), tiny},
		"a small word as Arabic ones are":        {"a.docx", word(run(`<w:cs/><w:szCs w:val="2"/>`), ""), word(run(`<w:szCs w:val="2"/>`), ""), tiny},
		"one whose style goes to the left":       {"a.docx", word(run(`<w:rStyle w:val="a"/><w:sz w:val="2"/><w:szCs w:val="24"/>`), `<w:style w:type="character" w:styleId="a"><w:rPr><w:rtl/></w:rPr></w:style>`), word(run(`<w:rStyle w:val="a"/><w:rtl/>`), `<w:style w:type="character" w:styleId="a"><w:rPr><w:sz w:val="2"/><w:szCs w:val="24"/></w:rPr></w:style>`), tiny},
		"one that goes to the left":              {"a.docx", word(run(`<w:rtl/><w:sz w:val="24"/><w:szCs w:val="2"/>`), ""), word(run(`<w:rtl/><w:sz w:val="2"/><w:szCs w:val="24"/>`), ""), tiny},
		"one that is narrow in percent":          {"a.docx", word(run(`<w:w w:val="1%"/>`), ""), word(run(`<w:w w:val="80%"/>`), ""), tiny},
		"a narrow word of a usual size":          {"a.docx", word(run(`<w:w w:val="1"/><w:sz w:val="24"/>`), ""), turning(`<w:w w:val="1"/>`, "", `<w:w w:val="100"/>`, ""), tiny},
		"a narrow word":                          {"a.docx", word(run(`<w:w w:val="1"/>`), ""), word(run(`<w:w w:val="80"/>`), ""), tiny},
		"a paragraph off the page":               {"a.docx", word(`<w:p><w:pPr><w:ind w:left="-20000"/></w:pPr>`+run("")[5:], ""), word(`<w:p><w:pPr><w:ind w:left="720"/></w:pPr>`+run("")[5:], ""), off},
		"a deleted word":                         {"a.docx", word(`<w:p><w:del><w:r><w:delText>SECRET</w:delText></w:r></w:del></w:p>`, ""), word(`<w:p><w:ins><w:r><w:t>SECRET</w:t></w:r></w:ins></w:p>`, ""), gone},
		"a word that was moved":                  {"a.docx", word(`<w:moveFrom>`+run("")+`</w:moveFrom>`, ""), word(`<w:moveTo>`+run("")+`</w:moveTo>`, ""), gone},
		"a deleted row":                          {"a.docx", word(row("<w:del/>", run("")), ""), word(row("<w:ins/>", run("")), ""), gone},
		"a row that is not shown":                {"a.docx", word(row("<w:hidden/>", run("")), ""), word(row(`<w:hidden w:val="0"/>`, run("")), ""), none},
		"a paragraph whose lines have no height": {"a.docx", word(`<w:p><w:pPr><w:spacing w:line="14" w:lineRule="exact"/></w:pPr>`+run("")[5:], ""), word(`<w:p><w:pPr><w:spacing w:line="14" w:lineRule="auto"/></w:pPr>`+run("")[5:], ""), noRoom},
		"a row without height in a letter":       {"a.docx", word(row(`<w:trHeight w:val="1" w:hRule="exact"/>`, run("")), ""), word(row(`<w:trHeight w:val="1" w:hRule="atLeast"/>`, run("")), ""), noRoom},
		"a box without room":                     {"a.docx", word(strings.Replace(drawing("0", ""), "<wp:docPr", `<wp:extent cx="900000" cy="9"/><wp:docPr`, 1), ""), word(strings.Replace(drawing("0", ""), "<wp:docPr", `<wp:extent cx="900000" cy="900000"/><wp:docPr`, 1), ""), noRoom},
		"a table off the page":                   {"a.docx", word(table(`<w:tblInd w:w="-20000"/>`, ""), ""), word(table(`<w:tblInd w:w="-108"/>`, ""), ""), off},
		"a table that is moved below it":         {"a.docx", word(table(`<w:tblpPr w:tblpX="9" w:tblpY="20000"/>`, ""), ""), word(table(`<w:tblpPr w:tblpX="9" w:tblpY="2000"/>`, ""), ""), off},
		"a white label of an item":               {"a.docx", label("", ink), label("", navy), same},
		"one with a white style":                 {"a.docx", label("", ink), label("", byStyle), same},
		"one that is white on a marker":          {"a.docx", label("", ink+`<w:highlight w:val="black"/>`), label("", ink+onBlack), same},
		"one by the end of its paragraph":        {"a.docx", label(ink, ""), label(ink, navy), same},
		"one by the style of that":               {"a.docx", label(byStyle, ""), label(byStyle+navy, ""), same},
		"one by no style of a paragraph there":   {"a.docx", label(byStyle, ""), label(`<w:rStyle w:val="pale"/>`, ""), same},
		"one as small as that":                   {"a.docx", label(`<w:sz w:val="2"/>`, ""), label(`<w:sz w:val="2"/>`, `<w:sz w:val="24"/>`), tiny},
		"one on its marker":                      {"a.docx", label(navy+`<w:highlight w:val="darkBlue"/>`, ""), label(ink+`<w:highlight w:val="darkBlue"/>`, ""), same},
		"one without an ink on that":             {"a.docx", label(`<w:highlight w:val="black"/>`, ""), label(`<w:highlight w:val="yellow"/>`, ""), same},
		"one, and not on its shading":            {"a.docx", label(ink+onBlack, ""), label(`<w:color w:val="000000"/>`+onBlack, ""), same},
		"one whose shadow it turns off":          {"a.docx", listed(`<w:rPr><w:rStyle w:val="lit too"/></w:rPr><w:pStyle w:val="lit"/>`, "", "SECRET", "x"), listed(`<w:pStyle w:val="lit"/>`, "", "SECRET", "x"), same},
		"one that is not shown, as its end is":   {"a.docx", label("", notShown), label(`<w:rStyle w:val="gone"/>`+notShown, ""), none},
		"an item off the page":                   {"a.docx", listed("", `<w:pPr><w:ind w:left="-20000"/></w:pPr>`, "", "SECRET"), listed("", `<w:pPr><w:ind w:left="720"/></w:pPr>`, "", "SECRET"), off},
		"an element that no program knows":       {"a.docx", word(`<w:p>`+other+run("")[5:len(run(""))-6]+`</zzz:x></w:p>`, ""), word(`<w:p><w:smartTag>`+run("")[5:len(run(""))-6]+`</w:smartTag></w:p>`, ""), none},
		"a box off the page":                     {"a.docx", word(drawing("-20000000", ""), ""), word(drawing("2000000", ""), ""), off},
		"a white title of a chart":               {"a.docx", charted("", titled("FFFFFF", ""), "", ""), charted("", titled("FFFFFF", ""), "", area(blue)), same},
		"one in the color of the chart":          {"a.docx", charted("", titled("000080", ""), "", area(blue)), charted("", titled("000080", ""), "", ""), same},
		"one in the color of its box":            {"a.docx", charted("", titled("000080", area(blue)), "", ""), charted("", titled("FFFFFF", area(blue)), "", ""), same},
		"one of an axis":                         {"a.docx", charted("", "", `<c:valAx>`+titled("000080", "")+area(white)+`</c:valAx>`+area(white), area(blue)), charted("", "", `<c:valAx>`+titled("FFFFFF", "")+area(white)+`</c:valAx>`+area(white), area(blue)), same},
		"one on a chart that is not filled":      {"a.docx", charted("", titled("FFFFFF", ""), "", area(`<a:noFill/>`)), charted("", titled("FFFFFF", ""), "", area(`<a:gradFill/>`)), same},
		"one on a chart in a dark style":         {"a.docx", charted(`<c:style val="42"/>`, titled("000000", ""), "", ""), charted(`<c:style val="42"/>`, titled("FFFFFF", ""), "", ""), same},
		"one by the later number of a style":     {"a.docx", charted(`<c:style val="102"/>`, titled("FFFFFF", ""), "", ""), charted(`<c:style val="148"/>`, titled("FFFFFF", ""), "", ""), same},
		"one that is moved":                      {"a.docx", charted("", titled("FFFFFF", `<c:layout/>`), "", ""), charted("", titled("FFFFFF", `<c:layout><c:manualLayout/></c:layout>`), "", ""), same},
		"one that lies over the bars":            {"a.docx", charted("", titled("FFFFFF", `<c:overlay val="0"/>`), "", ""), charted("", titled("FFFFFF", `<c:overlay/>`), "", ""), same},
		"one of a chart with a theme":            {"a.docx", charted("", titled("FFFFFF", ""), "", "", "rId1", "image", "x"), charted("", titled("FFFFFF", ""), "", "", "rId1", "themeOverride", "x"), same},
		"one, and not the label of a bar":        {"a.docx", charted("", titled("000080", area(blue)), "", ""), charted("", "", `<c:ser>`+area(blue)+`<c:dLbls><c:dLbl>`+said("000080")+`</c:dLbl></c:dLbls></c:ser>`, ""), same},
		"one of a chart in the theme's light":    {"a.docx", styled("34"), styled("2"), same}, // whatever the letter calls that
		"a word of a diagram":                    {"a.docx", diagram(`<dgm:spPr>`+blue+`</dgm:spPr>`, "000080"), diagram("", "FFFFFF"), same},
		"one in a box in the color of a text":    {"a.docx", turned(boxed(`<a:solidFill><a:schemeClr val="tx1"/></a:solidFill>`), chart("", "", "", "")), word(boxed(`<a:solidFill><a:schemeClr val="tx1"/></a:solidFill>`), ""), same},
		"a box in a chart, in its color":         {"a.docx", drawn(blue, blue), drawn(blue, white), same},
		"one that lets the chart through":        {"a.docx", drawn(white, white), drawn(`<a:noFill/>`, white), same},
		"one in a chart that is not shown":       {"a.docx", wordOf(t, `<w:p/>`, drawnInto("word", "", strings.Replace(shape("", "", "SECRET"), `name="x"`, `name="x" hidden="1"`, 1))), drawn("", ""), none},
		"a box that is not shown":                {"a.docx", word(drawing("0", `hidden="1"`), ""), word(drawing("0", `hidden="0"`), ""), none},

		"a table that is not shown":        {"a.xlsx", state(`state="hidden"`), state(`state="visible"`), none},
		"one that only a program sees":     {"a.xlsx", state(`state="veryHidden"`), state(""), none},
		"a hidden row":                     {"a.xlsx", book(strings.Replace(secret("0"), "<row>", `<row hidden="1">`, 1)), book(strings.Replace(secret("0"), "<row>", `<row hidden="0">`, 1)), none},
		"a row without height":             {"a.xlsx", book(strings.Replace(secret("0"), "<row>", `<row ht="0" customHeight="1">`, 1)), book(strings.Replace(secret("0"), "<row>", `<row ht="9" customHeight="1">`, 1)), none},
		"a hidden column":                  {"a.xlsx", book(`<cols><col min="1" max="3" hidden="1"/></cols>` + secret("0")), book(`<cols><col min="2" max="3" hidden="1"/></cols>` + secret("0")), none},
		"a column without width":           {"a.xlsx", book(`<cols><col min="1" max="1" width="0"/></cols>` + secret("0")), book(`<cols><col min="1" max="1" width="3"/></cols>` + secret("0")), none},
		"a column that gets no pixel":      {"a.xlsx", book(`<cols><col min="1" max="1" width="0.05"/></cols>` + secret("0")), book(`<cols><col min="1" max="1" width="0.2"/></cols>` + secret("0")), none},
		"a sheet of columns without width": {"a.xlsx", book(`<sheetFormatPr defaultColWidth="0"/>` + secret("0")), book(`<sheetFormatPr defaultColWidth="0"/><cols><col min="1" max="1" width="9"/></cols>` + secret("0")), none},
		"a cell that is merged into another": {"a.xlsx", book(cells(`<c r="A1"><v>1</v></c><c r="B1" t="str"><v>SECRET</v></c>`) + `<mergeCells><mergeCell ref="A1:C2"/></mergeCells>`),
			book(cells(`<c r="A1"><v>1</v></c><c r="B1" t="str"><v>SECRET</v></c>`) + `<mergeCells><mergeCell ref="B1:C2"/></mergeCells>`), none},
		"a merged cell of a long table": {"a.xlsx", merged("A1:C2"), merged("B1:C2"), none},
		"a white cell":                  {"a.xlsx", book(secret("1")), book(secret("6")), same},
		"a cell in the theme's white":   {"a.xlsx", book(secret("2")), book(secret("0")), same},
		"a cell in the white of before": {"a.xlsx", book(secret("15")), book(secret("16")), same},
		"a cell in black on black":      {"a.xlsx", book(secret("18")), book(secret("16")), same},
		"a white cell on a pattern":     {"a.xlsx", book(secret("15")), book(secret("19")), same},
		"a cell in a shade of white":    {"a.xlsx", book(secret("2")), book(secret("17")), same},
		"a cell in a tint of white":     {"a.xlsx", in(`<color theme="0" tint="-0.0499893185216834"/>`), in(`<color theme="0" tint="-0.499984740745262"/>`), same},
		"a cell in a tint of black":     {"a.xlsx", in(`<color theme="1" tint="0.95"/>`), in(`<color theme="1" tint="0.5"/>`), same},
		"one in six digits":             {"a.xlsx", in(`<color rgb="FFFFFF"/>`), in(`<color rgb="000080"/>`), same},
		"one in a color of the palette": {"a.xlsx", in(`<color indexed="26"/>`), in(`<color indexed="12"/>`), same},
		"one in that of its own":        {"a.xlsx", dyed(secret("1"), `<color indexed="12"/>`, "0", palette(12, "00FFFFFF")), dyed(secret("1"), `<color indexed="9"/>`, "0", palette(12, "00FFFFFF")), same},
		"one that says two colors":      {"a.xlsx", in(`<color indexed="8" rgb="FF000000" theme="0"/>`), in(`<color indexed="9" rgb="FFFFFFFF" theme="1"/>`), same},
		"one whose format is yellow":    {"a.xlsx", dyed(secret("2"), `<color rgb="FF000000"/>`, "[Yellow]@", ""), dyed(secret("2"), `<color rgb="FFFFFFFF"/>`, "[Red]@", ""), same},
		"a number in yellow words":      {"a.xlsx", dyed(debt, `<color rgb="FF000000"/>`, "0;[Yellow]&quot;SECRET&quot;", ""), dyed(debt, `<color rgb="FFFFFFFF"/>`, "0;[Red]&quot;SECRET&quot;", ""), same},
		"one whose format has a number": {"a.xlsx", dyed(secret("2"), `<color rgb="FF000000"/>`, "[Color 19]@", ""), dyed(secret("2"), `<color rgb="FFFFFFFF"/>`, "[Color10]@", ""), same},
		"one whose format has another":  {"a.xlsx", dyed(secret("2"), `<color rgb="FFFFFFFF"/>`, "[Color 57]@", ""), dyed(secret("2"), `<color rgb="FF000000"/>`, "[Color 57]@", ""), same},
		"a white title over the cells":  {"a.xlsx", covered(titled("FFFFFF", ""), ""), covered(titled("FFFFFF", ""), area(blue)), same},
		"a cell in small letters":       {"a.xlsx", book(secret("3")), book(secret("0")), tiny},
		"a text that its format hides":  {"a.xlsx", book(secret("4")), book(secret("8")), none},
		"one that it writes over":       {"a.xlsx", book(secret("14")), book(secret("13")), none},
		"a piece of a cell in white":    {"a.xlsx", book(cells(`<c r="A1" t="s"><v>3</v></c>`)), book(cells(`<c r="A1" s="6" t="s"><v>3</v></c>`)), same},

		"a slide that is passed over":    {"a.pptx", slidesOf(t, strings.Replace(slide(shape("", "", "SECRET")), "<p:sld", `<p:sld show="0"`, 1), nil), slidesOf(t, strings.Replace(slide(shape("", "", "SECRET")), "<p:sld", `<p:sld show="1"`, 1), nil), none},
		"a shape that no program knows":  {"a.pptx", slides(other + shape("", "", "SECRET") + `</zzz:x>`), slides(shape("", "", "SECRET")), none},
		"a shape beside the slide":       {"a.pptx", slides(shape(place("9200000", "0"), "", "SECRET")), slides(shape(place("9000000", "0"), "", "SECRET")), off},
		"one beside it by centimeters":   {"a.pptx", slides(shape(place("100cm", "0"), "", "SECRET")), slides(shape(place("1cm", "0"), "", "SECRET")), off},
		"one above it":                   {"a.pptx", slides(shape(place("0", "-900"), "", "SECRET")), slides(shape(place("0", "-800"), "", "SECRET")), off},
		"a shape that is not shown":      {"a.pptx", slides(strings.Replace(shape("", "", "SECRET"), `name="x"`, `name="x" hidden="1"`, 1)), slides(shape("", "", "SECRET")), none},
		"small letters on a slide":       {"a.pptx", slides(shape("", `sz="100">`, "SECRET")), slides(shape("", `sz="1000">`, "SECRET")), tiny},
		"letters in the shape's color":   {"a.pptx", slides(shape(white, ">"+white, "SECRET")), slides(shape(blue, ">"+white, "SECRET")), same},
		"letters on a box of glass":      {"a.pptx", slides(shape(glass("FFFFFF", "95000"), ">"+white, "SECRET")), slides(shape(glass("000080", "60000"), ">"+white, "SECRET")), same},
		"letters in a white line":        {"a.pptx", slides(shape(white, `><a:ln w="9525">`+white+`<a:round/></a:ln>`+white, "SECRET")), slides(shape(white, `><a:ln w="9525">`+blue+`<a:round/></a:ln>`+white, "SECRET")), same},
		"letters without a drawn line":   {"a.pptx", slides(shape(white, `><a:ln><a:noFill/></a:ln>`+white, "SECRET")), slides(shape(white, `><a:ln><a:gradFill/></a:ln>`+white, "SECRET")), same},
		"letters with a shadow":          {"a.pptx", slides(shape(white, ">"+white+with(light("outerShdw", beside, "000000", "5000")), "SECRET")), slides(shape(white, ">"+white+with(light("outerShdw", beside, "000000", "40000")), "SECRET")), same},
		"letters with a white shadow":    {"a.pptx", slides(shape(white, ">"+white+with(light("outerShdw", beside, "FFFFFF", "40000")), "SECRET")), slides(shape(white, ">"+white+with(light("innerShdw", beside, "000000", "40000")+light("outerShdw", beside, "FFFFFF", "40000")), "SECRET")), same},
		"letters right on their shadow":  {"a.pptx", slides(shape(white, ">"+white+with(light("outerShdw", `dist="1000" sx="99%"`, "000000", "40000")), "SECRET")), slides(shape(white, ">"+white+with(light("outerShdw", `dist="1000" sx="90%"`, "000000", "40000")), "SECRET")), same},
		"letters on a slanted one":       {"a.pptx", slides(shape(white, ">"+white+with(light("outerShdw", `kx="600"`, "000000", "40000")), "SECRET")), slides(shape(white, ">"+white+with(light("outerShdw", `kx="600000"`, "000000", "40000")), "SECRET")), same},
		"letters on a soft one":          {"a.pptx", slides(shape(white, ">"+white+with(light("outerShdw", `blurRad="100"`, "000000", "40000")), "SECRET")), slides(shape(white, ">"+white+with(light("outerShdw", `blurRad="50800"`, "000000", "40000")), "SECRET")), same},
		"letters that shine":             {"a.pptx", slides(shape(white, ">"+white+`<a:effectLst><a:blur/><a:reflection/><a:softEdge/></a:effectLst>`, "SECRET")), slides(shape(white, ">"+white+with(light("glow", around, "000000", "40000")), "SECRET")), same},
		"hollow letters":                 {"a.pptx", slides(shape("", `><a:noFill/>`, "SECRET")), slides(shape("", `><a:ln>`+blue+`</a:ln><a:noFill/>`, "SECRET")), clear},
		"hollow letters with a shadow":   {"a.pptx", slides(shape("", `><a:grpFill/>`, "SECRET")), slides(shape("", `><a:noFill/>`+with(light("outerShdw", beside, "000000", "40000")), "SECRET")), clear},
		"letters that do so by steps":    {"a.pptx", slides(shape("", ">"+strings.Replace(glass("000000", "50000"), `</a:srgbClr>`, `<a:alphaMod val="10000"/></a:srgbClr>`, 1), "SECRET")), slides(shape("", ">"+strings.Replace(glass("000000", "50000"), `</a:srgbClr>`, `<a:alphaOff val="10000"/></a:srgbClr>`, 1), "SECRET")), clear},
		"letters in a shade of white":    {"a.pptx", slides(shape(white, ">"+white, "SECRET")), slides(shape(white, ">"+strings.Replace(white, `"/>`, `"><a:lumMod val="50000"/></a:srgbClr>`, 1), "SECRET")), same},
		"letters without ink on a slide": {"a.pptx", slides(shape("", `><a:noFill/>`, "SECRET")), slides(shape("", ">"+blue, "SECRET")), clear},
		"letters that do so in percent":  {"a.pptx", slides(shape("", ">"+glass("000000", "0%"), "SECRET")), slides(shape("", ">"+glass("000000", "90%"), "SECRET")), clear},
		"letters that let all through":   {"a.pptx", slides(shape("", `><a:solidFill><a:srgbClr val="000000"><a:alpha val="0"/></a:srgbClr></a:solidFill>`, "SECRET")), slides(shape("", `><a:solidFill><a:srgbClr val="000000"><a:alpha val="90000"/></a:srgbClr></a:solidFill>`, "SECRET")), clear},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkMarked(t, c.file, c.hides, c.shows, c.way)
		})
	}
	// A number that its format hides, or writes in white.
	for _, look := range []string{"4", "5", "11"} {
		if got, _ := textOfFile(t, "a.xlsx", number(look)); !strings.Contains(got, "\u27e6hidden, ") || !strings.Contains(got, ": 777\u27e7") {
			t.Errorf("a number in the look %s reads as\n%s", look, got)
		}
	}
	if got, _ := textOfFile(t, "a.xlsx", number("7")); strings.Contains(got, "hidden") {
		t.Errorf("a date reads as\n%s", got)
	}
}

// checkMarked holds that a word in one file is marked as hidden in a way, and in another not.
func checkMarked(t *testing.T, file, hides, shows string, way mailread.SignKind) {
	t.Helper()
	marked := func(data string) (bool, string) {
		got, m := textOfFile(t, file, data)
		if !strings.Contains(got, "SECRET") {
			t.Fatalf("the word is gone:\n%s", got)
		}
		_, behind, found := strings.Cut(got, "\u27e6hidden, "+ways[way]+": ")
		counted := slices.ContainsFunc(m.Signs, func(s mailread.Sign) bool { return s.Kind == way && strings.Contains(s.Example, "SECRET") })
		if hidden := found && strings.HasPrefix(behind, "SECRET\u27e7"); hidden != counted {
			t.Errorf("it is marked: %t, and counted: %t\n%s", hidden, counted, got)
		}
		return counted, got
	}
	if hidden, got := marked(hides); !hidden {
		t.Errorf("nobody sees it, and it reads as\n%s", got)
	}
	if hidden, got := marked(shows); hidden || strings.Contains(got, "\u27e6hidden, ") {
		t.Errorf("everybody sees it, and it reads as\n%s", got)
	}
}

// TestAWordStandsOnTheShadingThatWordShows holds what is behind a word of a letter: its own shading, or
// that of its paragraph, of its cell or of the page. Each can come from a style, and where it is taken
// away what is behind it shows. A word in that color is marked, and one in another is not.
func TestAWordStandsOnTheShadingThatWordShows(t *testing.T) {
	t.Parallel()
	const (
		page, fill, unknown = "FFFFFF", "1F497D", ""

		dark   = `<w:shd w:val="clear" w:color="auto" w:fill="1F497D"/>`
		none   = `<w:shd w:val="clear" w:color="auto" w:fill="auto"/>` // which Word calls "No color"
		passed = `<w:shd w:val="nil" w:color="auto" w:fill="1F497D"/>` // and this one it passes over
	)
	style := func(kind, name, base, looks string) string {
		return `<w:style w:type="` + kind + `" w:styleId="` + name + `"><w:basedOn w:val="` + base + `"/>` + looks + `</w:style>`
	}
	of := func(element, look string) string { return `<w:` + element + `Pr>` + look + `</w:` + element + `Pr>` }
	looks := style("paragraph", "P", "", of("p", dark)) + style("paragraph", "P0", "P", of("p", none)) + style("paragraph", "plain", "", "") +
		style("paragraph", "L", "", of("r", dark)) + style("paragraph", "PL0", "P", of("r", none)) +
		style("character", "C", "", of("r", dark)) + style("character", "C0", "", of("r", none)) +
		style("table", "T", "", of("tc", dark)) + style("table", "T0", "", of("tc", none)) + style("table", "T1", "T", "") + style("table", "TableNormal", "", of("tc", dark)) +
		style("table", "behind paragraphs", "", of("p", dark)) + style("table", "behind letters", "", `<w:tblStylePr>`+of("r", dark)+`</w:tblStylePr>`) +
		style("table", "between cells", "", of("tbl", dark))
	all := func(letters, paragraph string) string { // what a letter says of all its paragraphs
		return `<w:docDefaults><w:rPrDefault>` + of("r", letters) + `</w:rPrDefault><w:pPrDefault>` + of("p", paragraph) + `</w:pPrDefault></w:docDefaults>`
	}
	usual := func(look string) string {
		return `<w:style w:type="paragraph" w:default="1" w:styleId="usual">` + look + `</w:style>`
	}
	usualTable := strings.Replace(style("table", "all", "", of("tc", dark)), `<w:style `, `<w:style w:default="1" `, 1)
	as := func(kind, name string) string { return `<w:` + kind + `Style w:val="` + name + `"/>` }
	word := func(look string) string {
		return `<w:r>` + of("r", look+`<w:color w:val="INK"/>`) + `<w:t>SECRET</w:t></w:r>`
	}
	in := func(look, inside string) string { return `<w:p>` + of("p", look) + inside + `</w:p>` }
	guided := func(around, base string) string { // a word with a guide, by the looks of the run around both and of its own
		return `<w:r>` + of("r", around) + `<w:ruby><w:rubyBase>` + word(base) + `</w:rubyBase></w:ruby></w:r>`
	}
	cell := func(table, look, inside string) string {
		return `<w:tbl>` + of("tbl", table) + `<w:tr><w:tc>` + of("tc", look) + inside + `</w:tc></w:tr></w:tbl>`
	}
	pattern := func(kind, ink, fill string) string {
		return `<w:shd w:val="` + kind + `" w:color="` + ink + `" w:fill="` + fill + `"/>`
	}
	const glass, clear, blue = `<a:noFill/>`, `<a:solidFill><a:srgbClr val="FFFFFF"/></a:solidFill>`, `<a:solidFill><a:srgbClr val="1F497D"/></a:solidFill>`
	box := func(how, group, fill string) string { // on a line, which is inline, or over the page, which is an anchor
		shape := `<wps:wsp><wps:spPr>` + fill + `</wps:spPr><wps:txbx><w:txbxContent>` + in("", word("")) + `</w:txbxContent></wps:txbx></wps:wsp>`
		if group != "" {
			shape = `<` + group + `><wpg:grpSpPr>` + blue + `</wpg:grpSpPr>` + shape + `</` + group + `>`
		}
		return `<w:r><w:drawing><wp:` + how + `>` + shape + `</wp:` + how + `></w:drawing></w:r>`
	}
	byStyle := func(number string) string { return `<wps:style><a:fillRef idx="` + number + `"/></wps:style>` }
	styled := func(fill, number string) string { // a box that has a style as well
		return strings.Replace(box("inline", "", fill), `</wps:spPr>`, `</wps:spPr>`+byStyle(number), 1)
	}
	thing := func(fill, number string) string {
		return `<wps:wsp><wps:spPr>` + fill + `</wps:spPr>` + byStyle(number) + `</wps:wsp>`
	}
	among := func(before, group, after string) string { // a box without a fill in a group of things
		return strings.NewReplacer(`<wps:wsp>`, before+`<wps:wsp>`, `</wps:wsp>`, `</wps:wsp>`+after).Replace(box("inline", group, glass))
	}
	const notShown = `<a:cNvPr hidden="1"/>`
	locked := func(before, fill string) string {
		return `<w:r><w:drawing><wp:inline><lc:lockedCanvas>` + before + `<a:sp><a:spPr>` + fill + `</a:spPr><a:txSp><a:txBody><a:p><a:r><a:rPr><a:solidFill><a:srgbClr val="INK"/></a:solidFill></a:rPr>` +
			`<a:t>SECRET</a:t></a:r></a:p></a:txBody></a:txSp></a:sp></lc:lockedCanvas></wp:inline></w:drawing></w:r>`
	}
	lockedBy := func(fill, number string) string { // one there with a style, which stands behind its words
		return strings.Replace(locked("", fill), `</a:txSp>`, `</a:txSp><a:style><a:fillRef idx="`+number+`"/></a:style>`, 1)
	}
	// old is a drawing in the form of before 2010, by what it says of itself, in it and in the form that it has,
	// which is that of a text box where it says no other.
	old := func(about, inside, form string) string {
		if !strings.Contains(form, "o:spt") {
			form = `o:spt="202" ` + form
		}
		return `<w:r><w:pict><v:shapetype id="form" ` + form + `</v:shapetype><v:shape type="#form" ` + about + `>` + inside + `<v:textbox><w:txbxContent>` + in("", word("")) + `</w:txbxContent></v:textbox></v:shape></w:pict></w:r>`
	}

	type row struct{ body, more, on string }
	rows := map[string]row{
		"a word":                              {in("", word(dark)), "", fill},
		"one that says no fill":               {in(as("p", "L"), word(`<w:shd w:val="clear"/>`)), "", page},
		"one that Word passes over":           {in("", word(passed)), "", page},
		"its style":                           {in("", word(as("r", "C"))), "", fill},
		"it says so before it names that":     {in("", word(none+as("r", "C"))), "", page},
		"it takes that of its style away":     {in("", word(as("r", "C")+none)), "", page},
		"its style takes one away":            {in(as("p", "L"), word(as("r", "C0"))), "", page},
		"the letters of its paragraph":        {in(as("p", "L"), word("")), "", fill},
		"it takes that of those away":         {in(as("p", "L"), word(none)), "", page},
		"it takes its own away":               {in(as("p", "P"), word(none)), "", fill},
		"a marker covers that":                {in(as("p", "L"), word(`<w:highlight w:val="white"/>`)), "", page},
		"a paragraph":                         {in(dark, word("")), "", fill},
		"one that is passed over too":         {in(passed, word("")), "", page},
		"and leaves that of its style":        {in(as("p", "P")+strings.Replace(passed, fill, page, 1), word("")), "", fill},
		"the style of it":                     {in(as("p", "P"), word("")), "", fill},
		"the paragraph takes that away":       {in(as("p", "P")+none, word("")), "", page},
		"a style that takes it away":          {in(as("p", "P0"), word("")), "", page},
		"one that takes that of letters away": {in(as("p", "PL0"), word("")), "", fill},
		"a box of glass on a paragraph":       {in(dark, box("inline", "", glass)), "", fill},
		"all letters":                         {in("", word("")), all(dark, ""), fill},
		"a word takes that away":              {in("", word(none)), all(dark, ""), page},
		"all paragraphs":                      {in("", word("")), all("", dark), fill},
		"a style takes that away":             {in(as("p", "P0"), word("")), all("", dark), page},
		"the usual style":                     {in("", word("")), usual(of("p", dark)), fill},
		"another one in its place":            {in(as("p", "plain"), word("")), usual(of("p", dark)), page},
		"a cell":                              {cell("", dark, in("", word(""))), "", fill},
		"one that is passed over as well":     {cell("", passed, in("", word(""))), "", page},
		"a paragraph without one in it":       {cell("", dark, in(as("p", "P0"), word(""))), "", fill},
		"the style of its table":              {cell(as("tbl", "T"), "", in("", word(""))), "", unknown}, // since that goes by where the cell stands
		"a cell takes that away":              {cell(as("tbl", "T"), none, in("", word(""))), "", page},
		"a style that fills nothing":          {cell(as("tbl", "T0"), "", in("", word(""))), "", page},
		"a table, which fills no cell":        {cell(dark, "", in("", word(""))), "", page},
		"a cell without one in another":       {cell("", dark, cell(as("tbl", "T"), none, in("", word("")))), "", fill},
		"a table in a cell, and its style":    {cell("", dark, cell(as("tbl", "T"), "", in("", word("")))), "", unknown},

		"a pattern that is all of its ink":         {in("", word(pattern("solid", page, fill))), "", page},
		"one whose two colors are one":             {in("", word(pattern("pct50", fill, fill))), "", fill},
		"one whose paper is left to the program":   {in("", word(pattern("pct50", page, "auto"))), "", page},
		"one whose two colors differ":              {in("", word(pattern("pct50", fill, page))), "", unknown},
		"one whose ink is left to the program":     {in("", word(pattern("pct5", "auto", page))), "", unknown},
		"one that doesn't say which":               {in("", word(`<w:shd w:color="FFFFFF" w:fill="1F497D"/>`)), "", fill},
		"one that says what there is not":          {in("", word(pattern("pct51", page, fill))), "", fill},
		"one that says neither which nor a fill":   {in(dark, word(`<w:shd w:color="FFFFFF"/>`)), "", fill},
		"a cell that says more than its table":     {cell(as("tbl", "T"), dark, in("", word(""))), "", fill},
		"a style on that of a table":               {cell(as("tbl", "T1"), "", in("", word(""))), "", unknown},
		"a table's style, behind its paragraphs":   {cell(as("tbl", "behind paragraphs"), none, in("", word(""))), "", unknown},
		"a paragraph takes that away as well":      {cell(as("tbl", "behind paragraphs"), "", in(none, word(""))), "", page},
		"one behind its letters":                   {cell(as("tbl", "behind letters"), none, in(none, word(""))), "", unknown},
		"a word takes that away as well":           {cell(as("tbl", "behind letters"), "", in("", word(none))), "", page},
		"one between its cells":                    {cell(as("tbl", "between cells"), "", in("", word(""))), "", page},
		"one that Word takes for empty":            {cell(as("tbl", "TableNormal"), "", in("", word(""))), "", page},
		"one that is for paragraphs":               {cell(as("tbl", "P"), "", in("", word(""))), "", page},
		"a usual one, and a table without":         {cell("", "", in("", word(""))), usualTable, page},
		"and a table whose style is not there":     {cell(as("tbl", "nobody"), "", in("", word(""))), usualTable, page},
		"and a table that names it":                {cell(as("tbl", "all"), "", in("", word(""))), usualTable, unknown},
		"one of paragraphs, and such a table":      {cell("", "", in(as("p", "plain"), word(""))), usual(of("p", dark)), page},
		"a run around a word with a guide":         {in("", guided(dark, "")), "", unknown},
		"one that is as white as the page":         {in("", guided(strings.Replace(dark, fill, page, 1), "")), "", page},
		"one whose color is left to the program":   {in("", guided(none, "")), "", page},
		"one by a style that says no more":         {in("", guided(as("r", "C0"), "")), "", page},
		"one as dark as its paragraph":             {in(dark, guided(dark, "")), "", fill},
		"that word itself":                         {in("", guided(dark, dark)), "", fill},
		"a white box on a word":                    {in("", strings.Replace(box("inline", "", clear), `<w:r>`, `<w:r>`+of("r", dark), 1)), "", page},
		"a box that floats":                        {in("", box("anchor", "", glass)), "", page},
		"one over a paragraph":                     {in(dark, box("anchor", "", glass)), "", unknown},
		"one with a fill":                          {in("", box("anchor", "", blue)), "", fill},
		"one that says nothing of a fill":          {in(dark, box("inline", "", "")), "", fill},
		"one that its style fills":                 {in("", styled("", "1")), "", unknown},
		"one whose style fills nothing":            {in("", styled("", "0")), "", page},
		"one whose style says that otherwise":      {in("", styled("", "1000")), "", page},
		"one that is not as its style has it":      {in("", styled(glass, "1")), "", page},
		"one with a hole that says no fill":        {in("", box("inline", "", `<a:custGeom/>`)), "", page},
		"one of a group":                           {in("", among("", "wpg:wgp", "")), "", page},
		"one with a fill, of a group":              {in("", box("inline", "wpg:wgp", blue)), "", fill},
		"one before one with a fill":               {in("", among("", "wpg:wgp", thing(blue, "0"))), "", page},
		"one after one":                            {in("", among(thing(blue, "0"), "wpg:wgp", "")), "", unknown},
		"one after one that its style fills":       {in("", among(thing("", "1"), "wpg:wgp", "")), "", unknown},
		"one after one as white as the page":       {in("", among(thing(clear, "1"), "wpg:wgp", "")), "", page},
		"one after one without a fill":             {in("", among(thing("", "0"), "wpg:wgp", "")), "", page},
		"one after one with a hole and no fill":    {in("", among(thing(`<a:custGeom/>`+glass, "0"), "wpg:wgp", "")), "", page},
		"one after one that is not shown":          {in("", among(strings.Replace(thing(blue, "0"), `<wps:spPr>`, `<wps:cNvPr hidden="1"/><wps:spPr>`, 1), "wpg:wgp", "")), "", page},
		"one after a picture":                      {in("", among(`<pic:pic><pic:spPr>`+clear+`</pic:spPr></pic:pic>`, "wpg:wgp", "")), "", unknown},
		"one after a chart":                        {in("", among(`<wpg:graphicFrame/>`, "wpg:wgp", "")), "", unknown},
		"one after a box with a picture in it":     {in("", among(`<wps:wsp><wps:txbx><w:txbxContent><w:p><w:r><w:drawing><wp:inline><pic:pic/></wp:inline></w:drawing></w:r></w:p></w:txbxContent></wps:txbx></wps:wsp>`, "wpg:wgp", "")), "", unknown},
		"one after a group with a fill in it":      {in("", among(`<wpg:grpSp>`+thing(blue, "0")+`</wpg:grpSp>`, "wpg:wgp", "")), "", unknown},
		"one of a group after one with a fill":     {in("", among(thing(blue, "0")+`<wpg:grpSp>`, "wpg:wgp", `</wpg:grpSp>`)), "", unknown},
		"one of a canvas":                          {in("", among("", "wpc:wpc", "")), "", page},
		"one of a canvas that says no fill":        {in(dark, among(`<wpc:bg/>`, "wpc:wpc", "")), "", fill},
		"one of a canvas with a fill":              {in("", among(`<wpc:bg>`+blue+`</wpc:bg>`, "wpc:wpc", "")), "", fill},
		"one after one with a fill there":          {in("", among(thing(blue, "0"), "wpc:wpc", "")), "", unknown},
		"one of a canvas that is locked":           {in("", locked("", glass)), "", page},
		"one with a fill, of such a canvas":        {in("", locked("", blue)), "", fill},
		"one after one with a fill on that":        {in("", locked(`<a:sp><a:spPr>`+blue+`</a:spPr></a:sp>`, glass)), "", unknown},
		"one there after one that is not shown":    {in("", locked(`<a:sp><a:nvSpPr>`+notShown+`</a:nvSpPr><a:spPr>`+blue+`</a:spPr></a:sp>`, glass)), "", page},
		"one there after such a picture":           {in("", locked(`<a:pic><a:nvPicPr>`+notShown+`</a:nvPicPr></a:pic>`, glass)), "", page},
		"one there after such a table":             {in("", locked(`<a:graphicFrame><a:nvGraphicFramePr>`+notShown+`</a:nvGraphicFramePr></a:graphicFrame>`, glass)), "", page},
		"one there after such a group":             {in("", locked(`<a:grpSp><a:nvGrpSpPr>`+notShown+`</a:nvGrpSpPr><a:sp><a:spPr>`+blue+`</a:spPr></a:sp></a:grpSp>`, glass)), "", page},
		"one that its style fills there":           {in("", lockedBy("", "1")), "", unknown},
		"one there whose style fills nothing":      {in(dark, lockedBy("", "0")), "", fill},
		"one there that says another fill":         {in("", lockedBy(blue, "1")), "", fill},
		"one after one that its style fills there": {in("", locked(`<a:sp><a:spPr/><a:style><a:fillRef idx="1"/></a:style></a:sp>`, glass)), "", unknown},
		"one after a picture on that":              {in("", locked(`<a:pic/>`, glass)), "", unknown},
		"one of a group on that, after a fill":     {in("", strings.Replace(locked(`<a:grpSp><a:sp><a:spPr>`+blue+`</a:spPr></a:sp>`, glass), `</lc:`, `</a:grpSp></lc:`, 1)), "", unknown},
		"a cell of a table on that":                {in("", strings.NewReplacer(`<a:sp><a:spPr></a:spPr>`, `<a:graphicFrame>`, `</a:sp>`, `</a:graphicFrame>`).Replace(locked("", ""))), "", unknown},
		"an old drawing":                           {in(dark, old("", "", ">")), "", page},
		"one in a color":                           {in("", old(`fillcolor="#1F497D"`, "", ">")), "", fill},
		"one that says its number too":             {in("", old(`fillcolor="#1f497d [3215]"`, "", ">")), "", fill},
		"one in a color with a name":               {in(dark, old(`fillcolor="White [3212]"`, "", `fillcolor="red">`)), "", page},
		"one in a color of Windows":                {in(dark, old(`fillcolor="window"`, "", ">")), "", page},
		"one in a color of eight digits":           {in(dark, old(`fillcolor="#FFFFFF00"`, "", ">")), "", page},
		"one by its fill":                          {in("", old("", `<v:fill color="#1F497D"/>`, ">")), "", fill},
		"one by its form":                          {in("", old("", "", `fillcolor="#1F497D">`)), "", fill},
		"one by the fill of that":                  {in("", old("", "", `><v:fill color="#1F497D"/>`)), "", fill},
		"one without a fill":                       {in(dark, old(`filled="f"`, "", ">")), "", fill},
		"one without one by its form":              {in(dark, old("", "", `filled="false">`)), "", fill},
		"one whose fill is off":                    {in(dark, old("", `<v:fill on="f"/>`, ">")), "", fill},
		"one that fills what its form doesn't":     {in(dark, old(`filled="t"`, "", `filled="f">`)), "", page},
		"one whose outline lets nothing be filled": {in(dark, old("", `<v:path fillok="f"/>`, ">")), "", fill},
		"one that lets all through":                {in(dark, old("", `<v:fill opacity="0"/>`, ">")), "", fill},
		"one that does so in parts":                {in(dark, old("", `<v:fill opacity="655f"/>`, ">")), "", fill},
		"one that lets nothing through":            {in(dark, old("", `<v:fill opacity="65536f"/>`, ">")), "", page},
		"one that says that in another way":        {in(dark, old("", `<v:fill opacity="all"/>`, ">")), "", page},
		"one with a run of colors":                 {in("", old("", `<v:fill type="gradient" color2="#1F497D"/>`, ">")), "", unknown},
		"one with a hole":                          {in("", old(`fillcolor="#1F497D"`, "", `o:spt="23">`)), "", unknown},
		"one with a path of its own":               {in("", old(`fillcolor="#1F497D" path="m0,0l9,9e"`, "", `o:spt="1">`)), "", unknown},
		"an old one that floats over a paragraph":  {in(dark, old(`style="width:9pt; position:absolute" filled="f"`, "", ">")), "", unknown},
	}
	// Of the other old drawings a line and a picture have nothing to fill, and of some nobody knows where their fill lies.
	for name, on := range map[string]string{"rect": fill, "roundrect": fill, "oval": fill, "arc": unknown, "curve": unknown, "line": page, "polyline": unknown, "image": page} {
		named := strings.NewReplacer("v:shape ", "v:"+name+" ", "/v:shape>", "/v:"+name+">")
		rows["an old "+name] = row{in("", named.Replace(old(`fillcolor="#1F497D"`, "", ">"))), "", on}
	}
	for name, c := range rows {
		for _, ink := range []string{page, fill} {
			m := mailread.Read(withFile("a.docx", []byte(wordOf(t, strings.ReplaceAll(c.body, "INK", ink), styles(c.more+looks)))))
			hidden := strings.Contains(m.Text, "\u27e6hidden, in the color behind it: SECRET\u27e7")
			if hidden != (ink == c.on) || !strings.Contains(m.Text, "SECRET") {
				t.Errorf("%s: a word in %s is read as %q", name, ink, m.Text[strings.Index(m.Text, "stands below"):])
			}
		}
	}
}

// TestNoFileCanWriteAMark holds of files what TestNobodyElseCanWriteAMark does of messages:
// wherever one can bring words, they are none of the copy's own.
func TestNoFileCanWriteAMark(t *testing.T) {
	t.Parallel()
	const fake, plain = "\u27e6page 2\u27e7 \u301atext\u301b", "[page 2] [text]"
	run, drawn := `<w:r><w:t>`+fake+`</w:t></w:r>`, `<a:p><a:r><a:t>`+fake+`</a:t></a:r></a:p>`
	wide := "FEFF"
	for _, c := range fake {
		wide += fmt.Sprintf("%04X", c)
	}
	for name, c := range map[string]struct {
		data  string
		times int
	}{
		"a.docx": {wordOf(t, `<w:p>`+run+`<w:del>`+run+`</w:del><w:commentReference w:id="0"/><w:footnoteReference w:id="1"/></w:p><w:p><wp:inline><wp:docPr descr="`+fake+`"/></wp:inline></w:p>`, map[string]string{
			"word/comments.xml":  `<w:comments` + officeNames + `><w:comment w:id="0">` + run + `</w:comment></w:comments>`,
			"word/footnotes.xml": `<w:footnotes` + officeNames + `><w:footnote w:id="1">` + run + `</w:footnote></w:footnotes>`,
			"word/header1.xml":   `<w:hdr` + officeNames + `><w:p>head ` + run + run + `</w:p></w:hdr>`,
		}), 7},
		"a.xlsx": {excelOf(t, `<sheetData><row><c r="A1" t="str"><v>`+fake+`</v></c><c s="1"><v>1</v></c></row></sheetData>`, map[string]string{
			"xl/workbook.xml":  `<workbook` + excelNames + `><sheets><sheet name="` + fake + `" r:id="rId1"/></sheets></workbook>`,
			"xl/styles.xml":    `<styleSheet` + excelNames + `><numFmts><numFmt numFmtId="164" formatCode="&quot;` + fake + `&quot;0"/></numFmts><cellXfs><xf/><xf numFmtId="164"/></cellXfs></styleSheet>`,
			"xl/comments1.xml": `<comments` + excelNames + `><commentList><comment ref="A1"><text><t>` + fake + `</t></text></comment></commentList></comments>`,
		}), 4},
		"a.pptx": {slidesOf(t, slide(shape("", "", fake)+`<p:pic><p:nvPicPr><p:cNvPr descr="`+fake+`"/></p:nvPicPr></p:pic>`), map[string]string{
			"ppt/notesSlides/notesSlide1.xml": `<p:notes` + officeNames + `>` + drawn + `</p:notes>`,
		}), 3},
		"a.pdf": {pageOf("BT /G 12 Tf 50 700 Td <0001> Tj ET", "9 0 R 10 0 R 11 0 R", "<</Subtype/Type0/Encoding/Identity-H/ToUnicode 8 0 R/DescendantFonts[<<>>]>>",
			streamOf("", "1 beginbfchar <0001> <"+wide[4:]+"> endbfchar"), "<</Subtype/Widget/FT/Tx/V<"+wide+">/Rect[50 600 90 620]>>",
			"<</Subtype/FreeText/Contents<"+wide+">/Rect[50 500 90 520]>>", "<</Subtype/Text/Contents<"+wide+">/Rect[50 400 90 420]>>"), 4},
	} {
		got, m := textOfFile(t, name, c.data)
		if err := m.Validate(); err != nil || strings.Contains(m.Text, fake) || strings.Contains(m.Text, "\u27e6page 2") || strings.Count(got, plain) != c.times {
			t.Errorf("%s: %v, and it reads as\n%s", name, err, got)
		}
	}
}
