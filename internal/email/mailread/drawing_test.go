package mailread_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// The beginnings of pictures: of a photo, of a PNG in colors, and of one whose dots can let
// through what is behind them.
const (
	photo   = "\xff\xd8\xff\xe0\x00\x10JFIF\x00\x01\x01\x01\x00\x48\x00\x48\x00\x00\xff\xdb\x00\x43 and so on"
	colored = "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02"
	seal    = "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06"
)

// TestATextBehindSomethingIsMarked holds that a text on a slide, and one in a cell, is marked
// where a picture or a filled box lies over it, and nowhere else.
func TestATextBehindSomethingIsMarked(t *testing.T) {
	t.Parallel()
	const over, off = mailread.SignCovered, mailread.SignOffPage
	place := func(x, y, wide, high int) string {
		return fmt.Sprintf(`<a:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></a:xfrm>`, x, y, wide, high)
	}
	filled := func(alpha string) string {
		return `<a:solidFill><a:srgbClr val="FFFFFF">` + alpha + `</a:srgbClr></a:solidFill>`
	}
	const rectangle, all = `<a:prstGeom prst="roundRect"/>`, `<a:solidFill><a:srgbClr val="FFFFFF"/></a:solidFill>`
	secret := shape(place(900_000, 900_000, 3_000_000, 500_000), "", "SECRET")
	cover := func(own string) string { return shape(place(800_000, 800_000, 4_000_000, 800_000)+own, "", "") }
	picture := func(about string) string {
		return `<p:pic><p:nvPicPr><p:cNvPr id="3" name="y"/></p:nvPicPr><p:blipFill><a:blip r:embed="rId5">` + about + `</a:blip></p:blipFill><p:spPr>` +
			place(0, 0, 9_144_000, 5_143_500) + `<a:prstGeom prst="rect"/><a:noFill/></p:spPr></p:pic>`
	}
	with := func(image, shapes string) string {
		return slidesOf(t, slide(shapes), map[string]string{"ppt/media/image1.jpg": image})
	}
	slides := func(shapes ...string) string { return with(photo, strings.Join(shapes, "")) }
	styled := func(number string) string {
		return strings.Replace(cover(rectangle), "</p:spPr>", `</p:spPr><p:style><a:lnRef idx="1"/><a:fillRef idx="`+number+`"/></p:style>`, 1)
	}
	shades := func(alpha string) string {
		return `<a:gradFill><a:gsLst><a:gs pos="0"><a:srgbClr val="FFFFFF"/></a:gs><a:gs pos="100000"><a:srgbClr val="FFFFFF">` + alpha + `</a:srgbClr></a:gs></a:gsLst><a:lin ang="0"/></a:gradFill>`
	}
	lines := func(alpha string) string {
		return `<a:pattFill prst="ltHorz"><a:fgClr><a:srgbClr val="FF0000"/></a:fgClr><a:bgClr><a:srgbClr val="FFFFFF">` + alpha + `</a:srgbClr></a:bgClr></a:pattFill>`
	}
	// group moves what stands in a place of a million by a million.
	group := func(x, y, wide, high int, inside string) string {
		return `<p:grpSp><p:nvGrpSpPr><p:cNvPr id="8" name="z"/></p:nvGrpSpPr><p:grpSpPr>` +
			strings.Replace(place(x, y, wide, high), "</a:xfrm>", `<a:chOff x="0" y="0"/><a:chExt cx="1000000" cy="1000000"/></a:xfrm>`, 1) + `</p:grpSpPr>` + inside + `</p:grpSp>`
	}
	small := shape(place(0, 0, 1_000_000, 1_000_000)+rectangle+all, "", "")
	table := `<p:graphicFrame><p:nvGraphicFramePr/><p:xfrm><a:off x="900000" y="900000"/><a:ext cx="900" cy="900"/></p:xfrm><a:graphic><a:graphicData><a:tbl><a:tr><a:tc><a:txBody>` +
		`<a:p><a:r><a:t>SECRET</a:t></a:r></a:p></a:txBody></a:tc></a:tr></a:tbl></a:graphicData></a:graphic></p:graphicFrame>`
	moving := strings.Replace(slide(secret+cover(rectangle+all)), "</p:cSld>", `</p:cSld><p:timing><p:spTgt spid="2"/></p:timing>`, 1)

	// book has a word in its first cell, and a thing from one place to another. A cell is 609,600
	// parts wide and 190,500 high.
	book := func(from, to [4]int, thing string) string {
		corner := func(at [4]int) string {
			return fmt.Sprintf(`<xdr:col>%d</xdr:col><xdr:colOff>%d</xdr:colOff><xdr:row>%d</xdr:row><xdr:rowOff>%d</xdr:rowOff>`, at[0], at[1], at[2], at[3])
		}
		return excelOf(t, `<sheetData><row><c t="str"><v>SECRET</v></c><c><v>1</v></c></row></sheetData>`, map[string]string{
			"xl/drawings/drawing1.xml":            `<xdr:wsDr` + officeNames + `><xdr:twoCellAnchor><xdr:from>` + corner(from) + `</xdr:from><xdr:to>` + corner(to) + `</xdr:to>` + thing + `</xdr:twoCellAnchor></xdr:wsDr>`,
			"xl/drawings/_rels/drawing1.xml.rels": usedBy("rId5", "image", "../media/image1.jpg"), "xl/media/image1.jpg": photo,
		})
	}
	box := strings.ReplaceAll(cover(rectangle+all), "p:", "xdr:")
	first, second := [4]int{}, [4]int{1, 0, 1, 0}

	for name, c := range map[string]struct {
		file         string
		hides, shows string
		way          mailread.SignKind
	}{
		"below a picture":                         {"a.pptx", slides(secret, picture("")), slides(picture(""), secret), over},
		"below a picture in colors":               {"a.pptx", with(colored, secret+picture("")), with(seal, secret+picture("")), over},
		"below a picture in grays":                {"a.pptx", with(strings.Replace(colored, "\x08\x02", "\x08\x00", 1), secret+picture("")), with(strings.Replace(colored, "\x08\x02", "\x08\x04", 1), secret+picture("")), over},
		"below a picture in another form":         {"a.pptx", slides(secret, picture("")), with("GIF89a"+strings.Repeat("\x00", 90), secret+picture("")), over},
		"below one that stands elsewhere":         {"a.pptx", slides(secret, picture("")), slidesOf(t, slide(secret+picture("")), map[string]string{"ppt/slides/_rels/slide1.xml.rels": usedBy("rId5", "image", "!https://example.com/a.jpg")}), over},
		"below the frame of one that names none":  {"a.pptx", slides(secret, strings.Replace(cover(rectangle+all), "p:sp>", "p:pic>", 2)), slides(secret, strings.Replace(cover(rectangle), "p:sp>", "p:pic>", 2)), over},
		"below a picture that is not in the file": {"a.pptx", slides(secret, picture("")), slidesOf(t, slide(secret+picture("")), nil), over},
		"below a picture that is so in percent":   {"a.pptx", slides(secret, picture(`<a:alphaModFix amt="99%"/>`)), slides(secret, picture(`<a:alphaModFix amt="20%"/>`)), over},
		"below a clear picture on a fill":         {"a.pptx", with(seal, secret+strings.Replace(picture(""), `<a:noFill/>`, all, 1)), with(seal, secret+picture("")), over},
		"below the frame of one that is not":      {"a.pptx", slidesOf(t, slide(secret+strings.Replace(picture(""), `<a:noFill/>`, all, 1)), nil), slidesOf(t, slide(secret+picture("")), nil), over},
		"below a faint picture":                   {"a.pptx", slides(secret, picture(`<a:alphaModFix amt="99000"/>`)), slides(secret, picture(`<a:alphaModFix amt="20000"/>`)), over},
		"below a box":                             {"a.pptx", slides(secret, cover(rectangle+all)), slides(secret, cover(rectangle+`<a:noFill/>`)), over},
		"below a box of glass":                    {"a.pptx", slides(secret, cover(rectangle+filled(`<a:alpha val="95000"/>`))), slides(secret, cover(rectangle+filled(`<a:alpha val="50000"/>`))), over},
		"below a box of many colors":              {"a.pptx", slides(secret, cover(rectangle+shades(""))), slides(secret, cover(rectangle+shades(`<a:alpha val="0"/>`))), over},
		"below a box with lines":                  {"a.pptx", slides(secret, cover(rectangle+lines(""))), slides(secret, cover(rectangle+lines(`<a:alpha val="0"/>`))), over},
		"below one that says none":                {"a.pptx", slides(secret, cover(rectangle+lines(""))), slides(secret, cover(rectangle+`<a:pattFill/>`)), over},
		"below a box with a picture":              {"a.pptx", slides(secret, cover(rectangle+`<a:blipFill><a:blip r:embed="rId5"/></a:blipFill>`)), slides(secret, cover(rectangle+`<a:blipFill><a:blip r:embed="rId9"/></a:blipFill>`)), over},
		"below a box filled by its style":         {"a.pptx", slides(secret, styled("1")), slides(secret, styled("0")), over},
		"below a box and in a frame":              {"a.pptx", slides(secret, cover(`<a:prstGeom prst="rect"/>`+all)), slides(secret, cover(`<a:prstGeom prst="frame"/>`+all)), over},
		"below a box and a form of its own":       {"a.pptx", slides(secret, cover(rectangle+all)), slides(secret, cover(`<a:custGeom/>`+all)), over},
		"below a box that is drawn":               {"a.pptx", slides(secret, cover(drawnThrough("0,0 1000,0 1000,1000 0,1000")+all)), slides(secret, cover(drawnThrough("0,0 1000,0 0,1000")+all)), over},
		"below a box that nobody sees":            {"a.pptx", slides(secret, cover(rectangle+all)), slides(secret, strings.Replace(cover(rectangle+all), `name="x"`, `name="x" hidden="1"`, 1)), over},
		"below a box that comes later":            {"a.pptx", slides(secret, cover(rectangle+all)), slidesOf(t, moving, nil), over},
		"below a box that is too small":           {"a.pptx", slides(secret, cover(rectangle+all)), slides(shape(place(900_000, 900_000, 5_000_000, 500_000), "", "SECRET"), cover(rectangle+all)), over},
		"below a box, over the edge":              {"a.pptx", slides(shape(place(900_000, 900_000, 90_000_000, 500_000), "", "SECRET"), picture("")), slides(shape(place(900_000, 900_000, 90_000_000, 500_000), "", "SECRET"), cover(rectangle+all)), over},
		"without a place, below a picture":        {"a.pptx", slides(shape("", "", "SECRET"), picture("")), slides(shape("", "", "SECRET"), cover(rectangle+all)), over},
		"below a picture without a place":         {"a.pptx", slides(shape("", "", "SECRET"), picture("")), slides(shape("", "", "SECRET"), strings.Replace(picture(""), "<a:off ", "<a:rot ", 1)), over},
		"in a table below a picture":              {"a.pptx", slides(table, picture("")), slides(picture(""), table), over},
		"below a box in a group":                  {"a.pptx", slides(secret, group(800_000, 800_000, 4_000_000, 4_000_000, small)), slides(secret, group(800_000, 2_000_000, 4_000_000, 4_000_000, small)), over},
		"below one in two groups":                 {"a.pptx", slides(secret, group(0, 0, 9_000_000, 9_000_000, group(0, 0, 500_000, 500_000, small))), slides(secret, group(0, 0, 9_000_000, 9_000_000, group(500_000, 0, 500_000, 500_000, small))), over},
		"beside the slide in a group":             {"a.pptx", slides(group(9_200_000, 0, 1_000_000, 1_000_000, shape(place(9, 9, 900, 900), "", "SECRET"))), slides(group(0, 0, 9, 9, shape(place(9_200_000, 0, 900, 900), "", "SECRET"))), off},
		"behind a group beside the slide":         {"a.pptx", slides(group(9_200_000, 0, 1_000_000, 1_000_000, small), shape(place(9_200_000, 0, 900, 900), "", "SECRET")), slides(group(9_200_000, 0, 1_000_000, 1_000_000, small), secret), off},

		"in a cell below a box":             {"a.xlsx", book(first, second, box), book(second, [4]int{2, 0, 2, 0}, box), over},
		"in a cell below a picture":         {"a.xlsx", book(first, second, strings.ReplaceAll(picture(""), "p:", "xdr:")), book(first, second, strings.ReplaceAll(picture(`<a:alphaModFix amt="9000"/>`), "p:", "xdr:")), over},
		"in a cell of which most is below":  {"a.xlsx", book([4]int{0, 100_000, 0, 40_000}, [4]int{0, 500_000, 0, 150_000}, box), book([4]int{0, 200_000, 0, 40_000}, [4]int{0, 500_000, 0, 150_000}, box), over},
		"in a cell of which the end is not": {"a.xlsx", book(first, [4]int{0, 500_000, 0, 150_000}, box), book(first, [4]int{0, 400_000, 0, 150_000}, box), over},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkMarked(t, c.file, c.hides, c.shows, c.way)
		})
	}
}
