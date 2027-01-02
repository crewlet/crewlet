package mailread_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// holds fails where what is read of a message is not what the package promises of every one:
// what passes the checks, no mark but ours among them, is as short as it says, is the same
// each time, and has nothing that it quotes among its writer's own words.
func holds(t *testing.T, message []byte) mailread.Message {
	t.Helper()
	m := mailread.Read(message)
	if err := m.Validate(); err != nil {
		t.Error(err)
	}
	data, err := json.Marshal(m)
	if err != nil || len(data) > mailread.MaxJSON {
		t.Errorf("it takes %d bytes: %v", len(data), err)
	}
	if again, _ := json.Marshal(mailread.Read(message)); !bytes.Equal(again, data) {
		t.Errorf("it is read as\n%s\nand then as\n%s", data, again)
	}
	if own, _ := mailread.OwnWords(m.Text, false); strings.Contains("\n"+own, "\n>") {
		t.Errorf("among their own words is what they quote:\n%s", own)
	}
	return m
}

// overSMTP is a message as it comes, whatever ends its lines.
func overSMTP(message []byte) []byte {
	return bytes.ReplaceAll(bytes.ReplaceAll(message, []byte("\r\n"), []byte("\n")), []byte("\n"), []byte("\r\n"))
}

func FuzzRead(f *testing.F) {
	paths, err := filepath.Glob("testdata/messages/*.eml")
	if err != nil || len(paths) == 0 {
		f.Fatalf("no messages: %v", err)
	}
	for _, path := range paths {
		message, err := os.ReadFile(path)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(message)
	}
	f.Add(nested(3))
	f.Add([]byte("Content-Type: message/rfc822\nContent-Transfer-Encoding: base64\n\nU3ViamVjdDogeAoKeAo="))
	f.Add([]byte("Subject: \u27e6file 1\u27e7\nSubject: =?utf-8?q?=E2=9F=A6?=\nReferences: <a> <b>\nTo: a@example.com\n\n> \u27e6text\u27e7\n"))
	f.Fuzz(func(t *testing.T, message []byte) { holds(t, overSMTP(message)) })
}

// FuzzPage holds besides that no page loses the text which stands before it: whatever it hides
// and whatever it leaves open, that text is there, as it is seen or as it is hidden.
func FuzzPage(f *testing.F) {
	for _, c := range hiding {
		f.Add(c.hides)
		f.Add(c.twin)
	}
	f.Add(`<table><tr><td>a<td>b<tr><td><ul><li>c<ol start=3><li>d</table><form action=//example.com><input value=e><a href=x>f`)
	f.Add(`<select><option>a</select><svg><title>b</svg><textarea>c</textarea><noscript>d</noscript><template>e</template><plaintext>f`)
	f.Fuzz(func(t *testing.T, page string) {
		const first = "the first words"
		message := []byte("Content-Type: text/html; charset=utf-8\n\n<p>" + first + "</p>" + page)
		if m := holds(t, overSMTP(message)); m.Broken == "" && !strings.Contains(m.Text, first) {
			t.Errorf("the first words are gone from\n%s", m.Text)
		}
	})
}

func FuzzFile(f *testing.F) {
	f.Add("a.zip", zipOf(f, map[string]string{"a.txt": "x", "b.zip": string(zipOf(f, map[string]string{"c.exe": "MZ\x00"}))}))
	f.Add("a.docx", zipOf(f, map[string]string{"[Content_Types].xml": "<Types/>", "word/vbaProject.bin": oleOf("_VBA_PROJECT")}))
	f.Add("a.odt", zipOf(f, map[string]string{"mimetype": "application/vnd.oasis.opendocument.text", "META-INF/manifest.xml": "<x/>"}))
	f.Add("a.doc", []byte(oleOf("WordDocument")))
	f.Add("a.html", []byte(`<iframe srcdoc="&lt;script&gt;"><a href="java&#115;cript:x" onclick=x>`))
	f.Add("a.svg", []byte(`<!DOCTYPE svg [<!ENTITY x "&#60;script>">]><svg>&x;</svg>`))
	f.Add("a.pdf", []byte("%PDF-1.7\n/Encrypt"))
	f.Add("a.eml", []byte("Subject: x\n\n\u27e6text\u27e7"))
	f.Add("a.txt", []byte("\xff\xfeh\x00i\x00"))
	f.Fuzz(func(t *testing.T, name string, data []byte) {
		name = strings.Map(func(c rune) rune {
			if c < ' ' {
				return -1
			}
			return c
		}, name)
		if m := holds(t, withFile(name, data)); m.Broken == "" && len(m.Files) == 0 {
			t.Error("the file is gone")
		}
	})
}

// FuzzPDF and the three behind it hold that a file whose text can be read is not lost, nor what
// stands first in it, whatever comes behind that: it is there, or the copy says why it isn't.
func FuzzPDF(f *testing.F) {
	f.Add(pageOf(words(50, 700, "one")+"1 g 2 Tr /S gs /X Do /OC /L BDC 9 9 20 20 re W n f EMC BI /W 1 ID x EI T*", "8 0 R",
		"<</Type/OCG/ca 0.5>>", "<</Subtype/Link/Rect[50 690 90 720]/A<</S/URI/URI(https://example.com)>>>>"))
	f.Add(pageOf("BT /G 12 Tf 50 700 Td <0102>Tj [(a)-900<01>] TJ ET", "8 0 R", "<</Subtype/Type0/Encoding/Identity-H/ToUnicode 9 0 R/DescendantFonts[<</W[1[500 600]3 9 0]/DW 9>>]>>",
		"<</Subtype/Widget/FT/Tx/V(value)/DA(/F 9 Tf 1 g)/Rect[50 100 90 120]>>", streamOf("", "1 beginbfrange <01> <02> [<0041> <D83DDE00>] endbfrange 1 beginbfchar <03> <0042> endbfchar")))
	f.Add(pageOf("q 9 0 0 9 9 9 cm /X Do Q", "", streamOf("/Subtype/Form/Matrix[1 0 0 1 9 9]/BBox[0 0 9 9]/Resources 5 0 R", "BT /F 2 Tf (x) ' ET")))
	f.Add(packedPDF(f, pageObjects(streamOf("", words(50, 700, "packed")), "")))
	f.Add(lockedPDF(f, 3, ""))
	f.Add(lockedPDF(f, 6, ""))
	f.Fuzz(func(t *testing.T, data string) { fileHolds(t, "a.pdf", data, "") })
}

func FuzzWord(f *testing.F) {
	f.Add(`<w:p><w:hyperlink r:id="rId2"><w:r><w:rPr><w:vanish/></w:rPr><w:t>a</w:t></w:r></w:hyperlink></w:p><w:tbl><w:tr><w:tc/></w:tr></w:tbl>`, `<w:style w:styleId="a"/>`, "")
	f.Add(`<w:p><w:r><w:fldChar w:fldCharType="begin"/><w:instrText>HYPERLINK "x"</w:instrText><w:fldChar w:fldCharType="separate"/><w:t>a</w:t><w:fldChar w:fldCharType="end"/></w:r></w:p>`, `<w:docDefaults/>`, "")
	f.Add(`<w:p><w:pPr><w:pStyle w:val="a"/></w:pPr><w:del><w:r><w:delText>a</w:delText></w:r></w:del><w:r><w:drawing><wp:docPr descr="b"/></w:drawing></w:r></w:p>`, `<w:style w:styleId="a"><w:rPr><w:color w:val="FFFFFF"/></w:rPr></w:style>`, "")
	f.Add(`<w:p><w:r><w:rPr><w:highlight w:val="green"/><w14:textFill><w14:solidFill><w14:schemeClr w14:val="tx1"><w14:lumMod w14:val="5%"/><w14:alpha w14:val="9"/></w14:schemeClr></w14:solidFill></w14:textFill></w:rPr><w:t>a</w:t></w:r></w:p>`,
		`<w:docDefaults><w:rPrDefault><w:rPr><w:color w:themeColor="text1" w:themeTint="0D"/><w:shd w:val="clear" w:themeFill="background2" w:themeFillShade="BF"/></w:rPr></w:rPrDefault></w:docDefaults><w:style><w:style/></w:style>`,
		`<c:style val="142"/><c:chart><c:title><c:tx><a:p><a:r><a:rPr>`+inks("bg1")+`</a:rPr><a:t>a</a:t></a:r></a:p></c:tx><c:layout/><c:overlay val="0"/><c:spPr>`+inks("accent1")+`</c:spPr></c:title><c:ser><c:v>1</c:v></c:ser></c:chart><c:spPr><a:noFill/></c:spPr>`)
	f.Add(`<w:tbl><w:tblPr><w:tblStyle w:val="t"/></w:tblPr><w:tr><w:tc><w:p><w:r><w:ruby><w:rubyPr><w:hps w:val="1pt"/></w:rubyPr><w:rt><w:r><w:t>a</w:t></w:r></w:rt><w:rubyBase><w:r><w:t>b</w:t></w:r></w:rubyBase></w:ruby>`+
		`<w:pict><v:shapetype id="f" o:spt="23"/><v:group><v:shape type="#f" style="position:absolute" fillcolor="#123 [3]"><v:fill opacity="9f" on="t"/><v:textbox><w:txbxContent><w:p/></w:txbxContent></v:textbox></v:shape></v:group></w:pict>`+
		`<w:drawing><wp:anchor simplePos="1"><wp:simplePos x="-9cm" y="9"/><wp:positionH relativeFrom="character"/></wp:anchor></w:drawing></w:r></w:p></w:tc></w:tr></w:tbl>`,
		`<w:style w:type="table" w:default="1" w:styleId="t"><w:tblStylePr><w:tcPr><w:shd w:val="pct5" w:color="FFFFFF"/></w:tcPr><w:rPr><w:shd w:val="solid"/></w:rPr></w:tblStylePr></w:style><w:style w:type="table" w:styleId="u"><w:basedOn w:val="t"/></w:style>`, "")
	f.Add(`<w:p><w:r><w:drawing><wp:inline><wpg:wgp><wpg:grpSpPr>`+inColors("0000FF")+`</wpg:grpSpPr><wpg:grpSp><wpg:grpSpPr><a:grpFill/></wpg:grpSpPr><wps:wsp><wps:cNvPr id="1"><a:hlinkClick r:id="rId2"/></wps:cNvPr><wps:spPr>`+
		drawnThrough("0,0 9,0 9,1000 <a:close/> 9,9", `h="9" fill="darken"*0,t <a:arcTo/>`)+`<a:grpFill/><a:ln w="99999"/></wps:spPr><wps:style><a:fillRef idx="1">`+inColors("FF0000", "00FF00 9")+`</a:fillRef></wps:style><wps:txbx><w:txbxContent><w:p/></w:txbxContent></wps:txbx></wps:wsp></wpg:grpSp>`+
		`<pic:pic><pic:blipFill><a:blip r:embed="rId9"/></pic:blipFill></pic:pic></wpg:wgp></wp:inline></w:drawing></w:r></w:p>`,
		`<w:style w:type="numbering" w:styleId="n"><w:pPr><w:numPr><w:numId w:val="2"/></w:numPr></w:pPr></w:style>`, `<c:spPr>`+inColors("FFFFFF", "FFFFFF")+`</c:spPr>`)
	f.Add(`<w:p><w:r><w:pict><v:shapetype id="f" coordsize="9,9" coordorigin="-1" path="m,l9,r,9v1,1,2,2,3,3xnsem0,0t1@1ae9nf"/><v:shape type="#f"><v:path v="m0,0qx9,9e"/><v:fill type="pattern" color2="red"/><v:textbox><w:txbxContent><w:p/></w:txbxContent></v:textbox></v:shape>`+
		`<v:polyline points="0,0 9pt,0,9mm"/><v:curve from="0,0" to="9pt,9"/></w:pict></w:r></w:p>`, "", "")
	f.Fuzz(func(t *testing.T, body, looks, chart string) {
		const first = "the first words"
		parts := styles(looks)
		parts["word/charts/chart1.xml"] = `<c:chartSpace` + officeNames + `>` + chart + `</c:chartSpace>`
		fileHolds(t, "a.docx", wordOf(t, `<w:p><w:r><w:t>`+first+`</w:t></w:r></w:p>`+body, parts), first)
	})
}

func FuzzExcel(f *testing.F) {
	f.Add(`<row hidden="1"><c r="B2" s="7" t="s"><v>1</v></c><c><v>-1.5</v></c></row>`, `<hyperlinks><hyperlink ref="A1:B2" r:id="rId1"/></hyperlinks>`, `#,##0.00;[Red]"x"`, "")
	f.Add(`<row r="9"><c t="b"><v>1</v></c><c r="C9"><f>HYPERLINK("x","y")</f><v>y</v></c></row>`, `<drawing r:id="rId3"/>`, `yyyy\-mm\-dd hh:mm;@`, "")
	f.Add(`<row><c s="1"><v>-1</v></c><c s="2"><v>1</v></c></row>`, "", `0;[Color 12]0;;[Yellow]@`, `<fonts><font><color theme="1" tint="0.95"/></font><font><color indexed="12"/></font></fonts>`+
		`<cellXfs><xf/><xf fontId="1" numFmtId="164"/><xf fontId="0"/></cellXfs><colors><indexedColors><rgbColor rgb="00FFFFFF"/></indexedColors></colors>`)
	f.Fuzz(func(t *testing.T, rows, behind, format, looks string) {
		const first = "the first words"
		fileHolds(t, "a.xlsx", excelOf(t, `<sheetData><row><c t="str"><v>`+first+`</v></c><c s="1"><v>46023.5</v></c></row>`+rows+`</sheetData>`+behind, map[string]string{
			"xl/styles.xml": `<styleSheet` + excelNames + `><numFmts><numFmt numFmtId="164" formatCode="` + format + `"/></numFmts>` + looks + `<cellXfs><xf/><xf numFmtId="164"/></cellXfs></styleSheet>`,
		}), first)
	})
}

func FuzzSlides(f *testing.F) {
	f.Add(shape(`<a:xfrm><a:off x="-900" y="9"/><a:ext cx="9" cy="9"/></a:xfrm>`, `sz="100"><a:hlinkClick r:id="rId2"/>`, "a"), "", "", "")
	f.Add(`<p:sp hidden="1"><a:p><a:fld type="x"><a:t>a</a:t></a:fld><a:br/></a:p></p:sp><a:tbl><a:tr><a:tc><a:p/></a:tc></a:tr></a:tbl><p:pic><p:cNvPr descr="b"/></p:pic>`, "", "", "")
	held := box(`<p:ph type="title" idx="3"/>`, at(1, 1, 4, 2)+inks("bg2"), lists("a:lstStyle", 2, inks("tx1"))+`<a:p><a:pPr lvl="1"><a:defRPr/></a:pPr><a:r><a:rPr><a:ln>`+inks("accent1")+`</a:ln></a:rPr><a:t>a</a:t></a:r></a:p>`)
	turned := `<p:grpSp><p:grpSpPr>` + strings.Replace(at(0, 0, 9, 9), `<a:xfrm>`, `<a:xfrm rot="60000">`, 1) + `</p:grpSpPr>` + strings.Replace(held, `<p:sp>`, `<p:sp useBgFill="1">`, 1) + `</p:grpSp>`
	f.Add(held+turned, turned+held, held+usualNames+`<p:txStyles>`+lists("p:titleStyle", 1, inks("tx1"))+`</p:txStyles>`, usualTheme)
	f.Add(held, `<p:bg><p:bgRef idx="1001"><a:schemeClr val="bg1"/></p:bgRef></p:bg><p:clrMapOvr>`+strings.Replace(darkNames, "p:clrMap", "a:overrideClrMapping", 1)+`</p:clrMapOvr>`, ground(inks("accent2")), usualTheme)
	changed := func(color string) string {
		return shade(color, `<a:tint val="50%"/><a:hueOff val="-9"/><a:gamma/><a:redMod val="1e9"/><a:comp/><a:gray/><a:alphaMod val="5000"/>`)
	}
	f.Add(box("", at(1, 1, 4, 2)+changed(`hslClr hue="14400000" sat="100%" lum="50000"`), `<a:p><a:r><a:rPr>`+changed(`scrgbClr r="1" g="NaN" b="100000"`)+`</a:rPr><a:t>a</a:t></a:r></a:p>`),
		ground(changed(`schemeClr val="bg1"`)), usualNames+`<p:txStyles>`+lists("p:otherStyle", 1, changed(`schemeClr val="tx1"`))+`</p:txStyles>`, strings.Replace(usualTheme, `<a:blipFill/>`, changed(`schemeClr val="phClr"`), 1))
	f.Add(`<p:grpSp><p:grpSpPr>`+inColors("FFFFFF", "000000")+`</p:grpSpPr>`+box("", at(1, 1, 4, 2)+drawnThrough("0,0 1000,0 1000,1000 0,1000")+`<a:grpFill/>`, `<a:p><a:r><a:t>a</a:t></a:r></a:p>`)+
		`<p:cxnSp><p:nvCxnSpPr><p:cNvPr id="3"><a:hlinkClick r:id="rId2"/></p:cNvPr></p:nvCxnSpPr></p:cxnSp></p:grpSp>`, box("", at(1, 1, 4, 2)+`<a:prstGeom prst="frame"><a:avLst><a:gd name="adj1" fmla="val 9"/></a:avLst></a:prstGeom>`+inks("bg1"), ""), "", usualTheme)
	f.Fuzz(func(t *testing.T, shapes, layout, master, theme string) {
		const first = "the first words"
		fileHolds(t, "a.pptx", deck{shapes: shape("", "", first) + shapes, layout: layout, master: master, theme: theme}.file(t), first)
	})
}

// fileHolds is holds for a message with this file, in which these words stand first.
func fileHolds(t *testing.T, name, data, first string) {
	t.Helper()
	m := holds(t, withFile(name, []byte(data)))
	if m.Broken != "" || len(m.Files) != 1 || !strings.Contains(m.Text, first) && !strings.Contains(m.Text, ", not read because ") {
		t.Errorf("it reads as %q, with %d files:\n%s", m.Broken, len(m.Files), m.Text)
	}
}
