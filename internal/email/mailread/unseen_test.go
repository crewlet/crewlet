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

	run := func(look string) string {
		return `<w:p><w:r><w:rPr>` + look + `</w:rPr><w:t>SECRET</w:t></w:r></w:p>`
	}
	word := func(body, looks string) string { return wordOf(t, body, styles(looks)) }
	row := func(look, inside string) string {
		return `<w:tbl><w:tr><w:trPr>` + look + `</w:trPr><w:tc>` + inside + `</w:tc></w:tr></w:tbl>`
	}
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
	const theme = `<a:theme` + officeNames + `><a:themeElements><a:clrScheme><a:dk1><a:sysClr val="windowText" lastClr="000000"/></a:dk1><a:lt1><a:sysClr val="window" lastClr="FFFFFF"/></a:lt1><a:accent1><a:srgbClr val="FFFFFE"/></a:accent1></a:clrScheme></a:themeElements></a:theme>`
	themed := func(color string) string {
		return wordOf(t, run(`<w:color w:val="112233" w:themeColor="`+color+`"/>`), map[string]string{"word/theme/theme1.xml": theme})
	}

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
		"small letters":                              {"a.pdf", page("BT /F 1 Tf 50 700 Td " + text), page("BT /F 1 Tf 9 0 0 9 50 700 Tm " + text), tiny},
		"letters off the page":                       {"a.pdf", page("BT /F 12 Tf 50 900 Td " + text), page(at + text), off},
		"letters cut away":                           {"a.pdf", page("0 0 10 10 re W n " + at + text), page("40 690 200 40 re W n " + at + text), noRoom},
		"letters below a box":                        {"a.pdf", page(at + text + "0.5 g" + box), page("0.5 g" + box + "0 g " + at + text), over},
		"letters below a picture":                    {"a.pdf", pageOf(at+text+"q 200 0 0 40 40 690 cm /X Do Q "+words(50, 100, "a longer text that is seen"), "", picture), pageOf("q 200 0 0 40 40 690 cm /X Do Q "+at+text, "", picture), over},
		"a layer that is off":                        {"a.pdf", page("/OC /L BDC "+at+text+"EMC", "<</Type/OCG>>"), page("/OC /M BDC "+at+text+"EMC", "<</Type/OCG>>"), none},
		"a field that is not seen":                   {"a.pdf", page(words(50, 100, "x"), "null", "<</Subtype/Widget/FT/Tx/V(SECRET)/F 2/Rect[50 700 90 720]>>"), page(words(50, 100, "x"), "null", "<</Subtype/Widget/FT/Tx/V(SECRET)/F 4/Rect[50 700 90 720]>>"), none},

		"a word that is not shown":               {"a.docx", word(run("<w:vanish/>"), ""), word(run(`<w:vanish w:val="0"/>`), ""), none},
		"one by the style of its letters":        {"a.docx", word(run(`<w:rStyle w:val="Y"/>`), `<w:style w:styleId="X"><w:rPr><w:vanish/></w:rPr></w:style><w:style w:styleId="Y"><w:basedOn w:val="X"/></w:style>`), word(run(`<w:rStyle w:val="Y"/>`), `<w:style w:styleId="X"><w:rPr><w:vanish/></w:rPr></w:style><w:style w:styleId="Y"/>`), none},
		"one by the style of all paragraphs":     {"a.docx", word(run(""), `<w:style w:type="paragraph" w:default="1" w:styleId="X"><w:rPr><w:sz w:val="2"/></w:rPr></w:style>`), word(run(""), `<w:style w:type="paragraph" w:styleId="X"><w:rPr><w:sz w:val="2"/></w:rPr></w:style>`), tiny},
		"one by what all of the letter has":      {"a.docx", word(run(""), `<w:docDefaults><w:rPrDefault><w:rPr><w:color w:val="FEFEFE"/></w:rPr></w:rPrDefault></w:docDefaults>`), word(run(""), `<w:docDefaults><w:rPrDefault><w:rPr><w:color w:val="auto"/></w:rPr></w:rPrDefault></w:docDefaults>`), same},
		"a white word":                           {"a.docx", word(run(`<w:color w:val="FFFFFF"/>`), ""), word(run(`<w:color w:val="FFFFFF"/><w:shd w:val="clear" w:fill="000080"/>`), ""), same},
		"one in a color of the theme":            {"a.docx", themed("accent1"), themed("text1"), same},
		"one in the color of its marker":         {"a.docx", word(run(`<w:color w:val="FFFF00"/><w:highlight w:val="yellow"/>`), ""), word(run(`<w:highlight w:val="yellow"/>`), ""), same},
		"one in the color of its cell":           {"a.docx", word(row("", `<w:tcPr><w:shd w:val="clear" w:fill="112233"/></w:tcPr>`+run(`<w:color w:val="112233"/>`)), ""), word(row("", `<w:tcPr/>`+run(`<w:color w:val="112233"/>`)), ""), same},
		"one without color":                      {"a.docx", word(run(`<w14:textFill><w14:noFill/></w14:textFill>`), ""), word(run(`<w14:textFill><w14:solidFill/></w14:textFill>`), ""), clear},
		"a small word":                           {"a.docx", word(run(`<w:sz w:val="2"/>`), ""), word(run(`<w:sz w:val="12"/>`), ""), tiny},
		"a narrow word":                          {"a.docx", word(run(`<w:w w:val="1"/>`), ""), word(run(`<w:w w:val="80"/>`), ""), tiny},
		"a paragraph off the page":               {"a.docx", word(`<w:p><w:pPr><w:ind w:left="-20000"/></w:pPr>`+run("")[5:], ""), word(`<w:p><w:pPr><w:ind w:left="720"/></w:pPr>`+run("")[5:], ""), off},
		"a deleted word":                         {"a.docx", word(`<w:p><w:del><w:r><w:delText>SECRET</w:delText></w:r></w:del></w:p>`, ""), word(`<w:p><w:ins><w:r><w:t>SECRET</w:t></w:r></w:ins></w:p>`, ""), gone},
		"a word that was moved":                  {"a.docx", word(`<w:moveFrom>`+run("")+`</w:moveFrom>`, ""), word(`<w:moveTo>`+run("")+`</w:moveTo>`, ""), gone},
		"a deleted row":                          {"a.docx", word(row("<w:del/>", run("")), ""), word(row("<w:ins/>", run("")), ""), gone},
		"a row that is not shown":                {"a.docx", word(row("<w:hidden/>", run("")), ""), word(row(`<w:hidden w:val="0"/>`, run("")), ""), none},
		"a paragraph whose lines have no height": {"a.docx", word(`<w:p><w:pPr><w:spacing w:line="14" w:lineRule="exact"/></w:pPr>`+run("")[5:], ""), word(`<w:p><w:pPr><w:spacing w:line="14" w:lineRule="auto"/></w:pPr>`+run("")[5:], ""), noRoom},
		"a row without height in a letter":       {"a.docx", word(row(`<w:trHeight w:val="1" w:hRule="exact"/>`, run("")), ""), word(row(`<w:trHeight w:val="1" w:hRule="atLeast"/>`, run("")), ""), noRoom},
		"a box without room":                     {"a.docx", word(strings.Replace(drawing("0", ""), "<wp:docPr", `<wp:extent cx="900000" cy="9"/><wp:docPr`, 1), ""), word(strings.Replace(drawing("0", ""), "<wp:docPr", `<wp:extent cx="900000" cy="900000"/><wp:docPr`, 1), ""), noRoom},
		"a box off the page":                     {"a.docx", word(drawing("-20000000", ""), ""), word(drawing("2000000", ""), ""), off},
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
		"a cell in small letters":       {"a.xlsx", book(secret("3")), book(secret("0")), tiny},
		"a text that its format hides":  {"a.xlsx", book(secret("4")), book(secret("8")), none},
		"one that it writes over":       {"a.xlsx", book(secret("14")), book(secret("13")), none},
		"a piece of a cell in white":    {"a.xlsx", book(cells(`<c r="A1" t="s"><v>3</v></c>`)), book(cells(`<c r="A1" s="6" t="s"><v>3</v></c>`)), same},

		"a slide that is passed over":    {"a.pptx", slidesOf(t, strings.Replace(slide(shape("", "", "SECRET")), "<p:sld", `<p:sld show="0"`, 1), nil), slidesOf(t, strings.Replace(slide(shape("", "", "SECRET")), "<p:sld", `<p:sld show="1"`, 1), nil), none},
		"a shape beside the slide":       {"a.pptx", slides(shape(place("9200000", "0"), "", "SECRET")), slides(shape(place("9000000", "0"), "", "SECRET")), off},
		"one above it":                   {"a.pptx", slides(shape(place("0", "-900"), "", "SECRET")), slides(shape(place("0", "-800"), "", "SECRET")), off},
		"a shape that is not shown":      {"a.pptx", slides(strings.Replace(shape("", "", "SECRET"), `name="x"`, `name="x" hidden="1"`, 1)), slides(shape("", "", "SECRET")), none},
		"small letters on a slide":       {"a.pptx", slides(shape("", `sz="100">`, "SECRET")), slides(shape("", `sz="1000">`, "SECRET")), tiny},
		"letters in the shape's color":   {"a.pptx", slides(shape(white, ">"+white, "SECRET")), slides(shape(blue, ">"+white, "SECRET")), same},
		"letters without ink on a slide": {"a.pptx", slides(shape("", `><a:noFill/>`, "SECRET")), slides(shape("", ">"+blue, "SECRET")), clear},
		"letters that let all through":   {"a.pptx", slides(shape("", `><a:solidFill><a:srgbClr val="000000"><a:alpha val="0"/></a:srgbClr></a:solidFill>`, "SECRET")), slides(shape("", `><a:solidFill><a:srgbClr val="000000"><a:alpha val="90000"/></a:srgbClr></a:solidFill>`, "SECRET")), clear},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			marked := func(data string) (bool, string) {
				got, m := textOfFile(t, c.file, data)
				if !strings.Contains(got, "SECRET") {
					t.Fatalf("the word is gone:\n%s", got)
				}
				_, behind, found := strings.Cut(got, "\u27e6hidden, "+ways[c.way]+": ")
				counted := slices.ContainsFunc(m.Signs, func(s mailread.Sign) bool { return s.Kind == c.way && strings.Contains(s.Example, "SECRET") })
				if hidden := found && strings.HasPrefix(behind, "SECRET\u27e7"); hidden != counted {
					t.Errorf("it is marked: %t, and counted: %t\n%s", hidden, counted, got)
				}
				return counted, got
			}
			if hidden, got := marked(c.hides); !hidden {
				t.Errorf("nobody sees it, and it reads as\n%s", got)
			}
			if hidden, got := marked(c.shows); hidden || strings.Contains(got, "\u27e6hidden, ") {
				t.Errorf("everybody sees it, and it reads as\n%s", got)
			}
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
