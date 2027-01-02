package mailread_test

import (
	"maps"
	"strings"
	"testing"
)

// What the drawings of before 2010 (VML) in these tests stand on and are filled with, each in the digits of a color.
// Nobody knows where it is none of them.
const (
	behindIt = "00B050"
	white    = "FFFFFF"
	black    = "000000"
	blue     = "0000FF"
	unknown  = ""
)

// A picture that a part has as rId1, and one of which it says so and that is not in the file.
var drawnParts = map[string]string{"word/media/image1.png": "\x89PNG\r\n\x1a\n", "word/_rels/document.xml.rels": usedBy("rId1", "image", "media/image1.png",
	"rId2", "image", "media/image2.png", "rId3", "header", "header1.xml", "rId4", "settings", "settings.xml")}

// oldDrawing is one with a word in a box, in a paragraph that is filled. It is known by its name, what it says of itself, and
// what stands in it before and behind that box.
func oldDrawing(name, about, before, behind string) string {
	return `<v:` + name + ` ` + about + `>` + before + `<v:textbox><w:txbxContent><w:p><w:r><w:rPr><w:color w:val="INK"/></w:rPr><w:t>SECRET</w:t></w:r></w:p></w:txbxContent></v:textbox>` +
		behind + `</v:` + name + `>`
}

// inLetter is the body of a letter with such drawings, and the forms before them.
func inLetter(drawings string) string {
	return `<w:p><w:pPr><w:shd w:val="clear" w:fill="` + behindIt + `"/></w:pPr><w:r><w:pict>` + drawings + `</w:pict></w:r></w:p>`
}

// checkStandsOn is that nobody sees a word of a letter in the color that it stands on, and everybody one in another.
func checkStandsOn(t *testing.T, on, body string, parts map[string]string) {
	t.Helper()
	parts = maps.Clone(parts)
	for _, ink := range []string{behindIt, white, black, blue} {
		inked := map[string]string{}
		for name, text := range parts {
			inked[name] = strings.ReplaceAll(text, "INK", ink)
		}
		got, _ := textOfFile(t, "a.docx", wordOf(t, strings.ReplaceAll(body, "INK", ink), inked))
		if hidden := strings.Contains(got, "\u27e6hidden, in the color behind it: SECRET\u27e7"); hidden != (ink == on) || !strings.Contains(got, "SECRET") {
			t.Errorf("a word in %s, which stands on %q, is read as\n%s", ink, on, got)
		}
	}
}

// TestAnOldDrawingIsFilledAsItSays holds what the words in a drawing of before 2010 stand on: by what it says of
// itself, by the form that it names, and by what the format says of one that says nothing.
func TestAnOldDrawingIsFilledAsItSays(t *testing.T) {
	t.Parallel()
	const inBlue = `fillcolor="blue" `
	rect := func(about string) string { return oldDrawing("rect", about, "", "") }
	in := func(inside string) string { return oldDrawing("rect", inBlue, inside, "") }
	behind := func(inside string) string { return oldDrawing("rect", inBlue, "", inside) }
	shape := func(about string) string { return oldDrawing("shape", inBlue+about, "", "") }
	form := func(about, inside string) string {
		return `<v:shapetype id="form" ` + about + `>` + inside + `</v:shapetype>`
	}
	formed := func(about, inside string) string {
		return form(about, inside) + oldDrawing("shape", `type="#form"`, "", "")
	}

	type row struct{ on, drawing string }
	rows := map[string]row{
		"one that says nothing":           {white, rect("")},
		"one in a color":                  {blue, rect(inBlue)},
		"one that is filled":              {blue, rect(inBlue + `filled="true"`)},
		"one that is not":                 {behindIt, rect(inBlue + `filled="false"`)},
		"one by a number":                 {behindIt, rect(inBlue + `filled="0"`)},
		"one by a word that is none":      {behindIt, rect(inBlue + `filled="True"`)},
		"one by no word":                  {behindIt, rect(inBlue + `filled=""`)},
		"one with a word for pages":       {blue, rect(inBlue + `fill="f"`)},
		"one with words of somebody else": {blue, rect(inBlue + `w:filled="f" o:filled="f" o:fillcolor="white"`)},
		"one whose fill is off":           {behindIt, in(`<v:fill on="f"/>`)},
		"one whose fill is neither":       {behindIt, in(`<v:fill on="no"/>`)},
		"one whose fill is on":            {blue, oldDrawing("rect", inBlue+`filled="f"`, `<v:fill on="t"/>`, "")},
		"one whose fill has a color":      {blue, oldDrawing("rect", `fillcolor="black"`, `<v:fill color="blue"/>`, "")},
		"one whose outline can't be":      {behindIt, in(`<v:path fillok="f"/>`)},
		"one whose outline can":           {blue, in(`<v:path fillok="t"/>`)},
		"one in two colors with one name": {white, rect(`fillcolor="line" strokecolor="fill"`)},
		"one in the color of its line":    {blue, rect(`fillcolor="line" strokecolor="blue"`)},
		"one in that of the line in it":   {blue, oldDrawing("rect", `fillcolor="line"`, `<v:stroke color="blue"/>`, "")},
		"one in the second color of that": {blue, oldDrawing("rect", `fillcolor="lineBack"`, `<v:stroke color2="blue"/>`, "")},
		"one in its own second color":     {blue, oldDrawing("rect", `fillcolor="fillBack"`, `<v:fill color2="blue"/>`, "")},
		"one in the usual one of that":    {black, rect(`fillcolor="shadow subtract(130)"`)},
		"one in the color of its shadow":  {blue, oldDrawing("rect", `fillcolor="shadow"`, `<v:shadow color="blue"/>`, "")},
		"one in that of its line, if any": {blue, rect(`fillcolor="lineOrFill" strokecolor="blue"`)},
		"one in that, which has none":     {white, rect(`fillcolor="lineOrFill" strokecolor="blue" stroked="f"`)},
		"one in that of its fill, if any": {white, rect(`fillcolor="fillThenLine" strokecolor="blue"`)},
		"one in that, changed":            {black, rect(`fillcolor="line darken(0)" strokecolor="blue"`)},

		// A fill of more than one color.
		"a tile with a picture":           {unknown, in(`<v:fill type="tile" r:id="rId1"/>`)},
		"a pattern with one":              {unknown, in(`<v:fill type="pattern" r:id="rId1"/>`)},
		"a frame with one":                {unknown, in(`<v:fill type="frame" r:id="rId1"/>`)},
		"one that is not in the file":     {blue, in(`<v:fill type="frame" r:id="rId2"/>`)},
		"one by a name of somebody else":  {blue, in(`<v:fill type="frame" o:id="rId1" id="rId1"/>`)},
		"one that its line has":           {blue, in(`<v:fill type="tile"/><v:stroke r:id="rId1"/>`)},
		"one in a plain fill":             {blue, in(`<v:fill type="solid" r:id="rId1"/>`)},
		"one in a fill that nobody knows": {blue, in(`<v:fill type="Tile" r:id="rId1"/>`)},
		"a run of colors":                 {unknown, in(`<v:fill type="gradient" color2="black"/>`)},
		"a run to white, which is usual":  {unknown, in(`<v:fill type="gradient"/>`)},
		"a run from a middle":             {unknown, in(`<v:fill type="gradientRadial" color2="black"/>`)},
		"a run of one color":              {blue, in(`<v:fill type="gradient" color2="#0000fe"/>`)},
		"a run to that of its fill":       {blue, in(`<v:fill type="gradient" color2="fill darken(256)"/>`)},
		"a run with another one between":  {unknown, in(`<v:fill type="gradient" color2="blue" colors="0 blue;.5 black;1 blue"/>`)},
		"a run with the same one between": {blue, in(`<v:fill type="gradient" color2="blue" colors="0 blue; 32768f #00f;1 blue;"/>`)},
		"a run that lets all through":     {behindIt, in(`<v:fill type="gradient" color2="blue" colors="0 blue;1 blue" opacity="0" o:opacity2="0"/>`)},
		"a run that lets more through":    {unknown, in(`<v:fill type="gradient" color2="blue" o:opacity2="0"/>`)},
		"a run to nothing, by a word":     {blue, in(`<v:fill type="gradient" color2="blue" opacity2="0"/>`)},
		"two colors without a run":        {blue, in(`<v:fill color2="black"/>`)},

		// What stands behind its words says how they look too.
		"one whose color stands behind":        {black, behind(`<v:fill color="black"/>`)},
		"one whose fill is off behind":         {behindIt, behind(`<v:fill on="f"/>`)},
		"one whose outline can't be behind":    {behindIt, behind(`<v:path fillok="f"/>`)},
		"one with a picture":                   {unknown, in(`<v:imagedata r:id="rId1"/>`)},
		"one with a picture behind its words":  {unknown, behind(`<v:imagedata r:id="rId1"/>`)},
		"one with one that is not in the file": {blue, in(`<v:imagedata r:id="rId2"/>`)},
		"one with what only old files have":    {blue, in(`<v:imagedata r:pict="rId1" src="image1.png"/>`)},
		"one with a drawing in it":             {blue, in(`<v:rect filled="f"><v:fill color="black"/><v:path fillok="f"/></v:rect>`)},

		// How much of what its words stand on is its fill.
		"one with round corners":        {blue, oldDrawing("roundrect", inBlue, "", "")},
		"an oval":                       {blue, oldDrawing("oval", inBlue, "", "")},
		"one that says it is a line":    {blue, rect(inBlue + `o:spt="20" path="m0,0l9,9e"`)},
		"a line":                        {behindIt, oldDrawing("line", inBlue, "", "")},
		"a picture":                     {behindIt, oldDrawing("image", inBlue, "", "")},
		"an arc":                        {unknown, oldDrawing("arc", inBlue, "", "")},
		"an arc that is not filled":     {behindIt, oldDrawing("arc", inBlue+`filled="f"`, "", "")},
		"an arc in the color behind it": {behindIt, oldDrawing("arc", `fillcolor="#00B050"`, "", "")},
		"a shape that says no outline":  {behindIt, shape("")},
		"a number of somebody else":     {behindIt, shape(`spt="202"`)},
		"an outline of its own":         {unknown, shape(`path="m0,0l9,9e"`)},
		"one that says none":            {behindIt, shape(`path=""`)},
		"one in an element":             {unknown, oldDrawing("shape", inBlue, `<v:path v="m0,0l9,9e"/>`, "")},
		"one that is not filled":        {behindIt, shape(`path="m0,0l9,9e" filled="f"`)},

		// What one has from a form.
		"the color of its form":              {blue, formed(inBlue+`o:spt="1"`, "")},
		"what stands in that":                {blue, formed(`o:spt="1"`, `<v:fill color="blue"/>`)},
		"one that says another":              {black, form(inBlue+`o:spt="1"`, "") + oldDrawing("shape", `type="#form" fillcolor="black"`, "", "")},
		"one that says only that it is on":   {blue, form(inBlue+`o:spt="1" filled="f"`, "") + oldDrawing("shape", `type="#form" filled="t"`, "", "")},
		"a box that names one":               {blue, form(inBlue, "") + oldDrawing("rect", `type="#form"`, "", "")},
		"the number of its form":             {behindIt, form(`o:spt="20"`, "") + shape(`type="#form" o:spt="1"`)},
		"its own, where its form has none":   {blue, form("", "") + shape(`type="#form" o:spt="1"`)},
		"not where its form says so":         {behindIt, form(`o:spt="0"`, "") + shape(`type="#form" o:spt="1"`)},
		"nor where that says no number":      {behindIt, form(`o:spt=""`, "") + shape(`type="#form" o:spt="1"`)},
		"the outline of its form":            {unknown, formed(inBlue+`path="m0,0l9,9e"`, "")},
		"a number before that outline":       {blue, formed(inBlue+`path="m0,0l9,9e" o:spt="1"`, "")},
		"an outline before that number":      {unknown, form(`o:spt="1"`, "") + shape(`type="#form" path="m0,0l9,9e"`)},
		"a form that names another":          {white, form(inBlue+`o:spt="1"`, "") + `<v:shapetype id="next" o:spt="1" type="#form"/>` + oldDrawing("shape", `type="#next"`, "", "")},
		"a form that is not there":           {behindIt, shape(`type="#form"`)},
		"one known by its number":            {blue, shape(`type="#_x0000_t202"`)},
		"one known by it in another program": {blue, shape(`type="#shapetype_1" o:spt="20"`)},
		"a line that is known by it":         {behindIt, shape(`type="#_x0000_t32"`)},
		"the second of two with one name":    {black, form(inBlue+`o:spt="1"`, "") + formed(`fillcolor="black" o:spt="1"`, "")},
		"one of a group":                     {unknown, `<v:group>` + rect(`filled="f"`) + `</v:group>`},

		// What is behind one that floats is not its paragraph. Of each thing that a style says the last counts.
		"one that floats":                   {unknown, rect(`filled="f" style="width:9pt; position : absolute"`)},
		"one that floats, and then doesn't": {behindIt, rect(`filled="f" style="position:absolute;position:static"`)},
		"one that doesn't, and then floats": {unknown, rect(`filled="f" style="position:static;position:absolute"`)},
		"one that floats, and then nothing": {unknown, rect(`filled="f" style="position:absolute;position:;width:9pt"`)},
	}
	// By the number of its form, with the first and the last of each row of them: one that is filled, one with a hole, and
	// one that is a line, a picture, WordArt or nothing.
	for on, numbers := range map[string]string{blue: "1 2 13 15 21 41 74 76 135 176 200 202", unknown: "19 23 57 125", behindIt: "20 32 40 75 24 31 136 175 0 14 100 129 201 203 box"} {
		for number := range strings.FieldsSeq(numbers) {
			rows["number "+number] = row{on, shape(`o:spt="` + number + `"`)}
		}
	}
	for name, c := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkStandsOn(t, c.on, inLetter(c.drawing), drawnParts)
		})
	}
}

// TestAnOldDrawingSaysItsColorInManyWays holds each way in which one names a color, and how much that covers.
func TestAnOldDrawingSaysItsColorInManyWays(t *testing.T) {
	t.Parallel()
	for value, on := range map[string]string{
		"#0000ff": blue, "#0000FF": blue, "#00f": blue, "Blue": blue, "blue [12]": blue, "rgb(0,0,255)": blue, "rgb( 0, 0, 255 )": blue,
		"windowText": black, "WindowText [64]": black, "btnText": black, "ButtonText": black, "wincolor(1)": black, "captionText": black, "window": white,

		// These name no color, and the usual one is white.
		"": white, "none": white, "none [64]": white, " blue": white, "[12]": white, "blue[12]": white, "blues": white, "0000ff": white, "#": white, "#0000f": white, "#00ff": white,
		"#0000ff00": white, "#0000gg": white, "rgb(0,0,256)": white, "rgb(0,0)": white, "wincolor(99)": white,

		// How one is changed.
		"white darken(0)": black, "white darken(256)": white, "black lighten(0)": white, "black lighten(256)": black, "black add(255)": white,
		"white subtract(255)": black, "white reverseSubtract(255)": black, "#808080 blackWhite(129)": black, "#808080 blackWhite(128)": white,
		"black invert": white, "white invert": black, "#808080 invert128": black, "blue grayScale": black, "blue nothing(9)": blue, "black add(900)": white, "white lighten(256)": white,
		"white darken(128)": unknown, "black lighten(128)": unknown, "black invert128": unknown, // for they are gray
	} {
		t.Run("fillcolor "+value, func(t *testing.T) {
			t.Parallel()
			checkStandsOn(t, on, inLetter(oldDrawing("rect", `fillcolor="`+value+`"`, "", "")), nil)
		})
	}
	for value, on := range map[string]string{
		"0": behindIt, "0%": behindIt, "0f": behindIt, "xf": behindIt, "-1": behindIt, "1": blue, "100%": blue, "65536f": blue, "2": blue, "": blue, "all": blue, "x%": blue,
		".5": unknown, "50%": unknown, "32768f": unknown,
	} {
		t.Run("opacity "+value, func(t *testing.T) {
			t.Parallel()
			checkStandsOn(t, on, inLetter(oldDrawing("rect", `fillcolor="blue"`, `<v:fill opacity="`+value+`"/>`, "")), nil)
		})
	}
}

// TestAnOldDrawingHasItsFormFromItsPart holds that a form is one for the part of a letter that it stands in.
func TestAnOldDrawingHasItsFormFromItsPart(t *testing.T) {
	t.Parallel()
	const form = `<v:shapetype id="form" o:spt="1" fillcolor="blue"/>`
	drawn := oldDrawing("shape", `type="#form"`, "", "")
	with := func(header string) map[string]string {
		parts := maps.Clone(drawnParts)
		parts["word/header1.xml"] = `<w:hdr` + officeNames + `>` + header + `</w:hdr>`
		return parts
	}
	t.Run("in the letter alone", func(t *testing.T) {
		t.Parallel()
		checkStandsOn(t, behindIt, inLetter(form), with(inLetter(drawn)))
	})
	t.Run("in its header as well", func(t *testing.T) {
		t.Parallel()
		checkStandsOn(t, blue, inLetter(form), with(inLetter(form+drawn)))
	})
}

// TestAnOldDrawingFillsAPageThatHasAColor holds what lies behind a word on a page that says a color, and that one
// is drawn over it.
func TestAnOldDrawingFillsAPageThatHasAColor(t *testing.T) {
	t.Parallel()
	const secret = `<w:p><w:r><w:rPr><w:color w:val="INK"/></w:rPr><w:t>SECRET</w:t></w:r></w:p>`
	for name, c := range map[string]struct{ on, color, fill string }{
		"a page in a color":              {behindIt, `w:color="00B050"`, ""},
		"one that is drawn over":         {blue, `w:color="00B050"`, `fillcolor="blue"`},
		"one that leaves it to Word":     {blue, `w:color="auto"`, `fillcolor="blue"`},
		"one that names one of a theme":  {blue, `w:themeColor="accent1"`, `fillcolor="blue"`},
		"one that names none":            {white, `w:themeColor="none"`, `fillcolor="blue"`},
		"one that says nothing":          {white, "", `fillcolor="blue"`},
		"one of somebody else":           {white, `color="00B050" o:color="00B050"`, `fillcolor="blue"`},
		"one that is not filled":         {behindIt, `w:color="00B050"`, `fillcolor="blue" filled="f"`},
		"one that is not, for Office":    {behindIt, `w:color="00B050"`, `fillcolor="blue" fill="f"`},
		"one that is for others alone":   {behindIt, `w:color="00B050"`, `fillcolor="blue" fill="f" filled="t"`},
		"one that is for Office":         {blue, `w:color="00B050"`, `fillcolor="blue" filled="f" fill="t"`},
		"one that is and says no color":  {white, `w:color="00B050"`, `fill="t"`},
		"one that is only to be seen so": {behindIt, `w:color="00B050"`, `fillcolor="blue" style="visibility:hidden" filled="f"`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fill := ""
			if c.fill != "" {
				fill = `<v:background ` + c.fill + `/>`
			}
			checkStandsOn(t, c.on, `<w:background `+c.color+`>`+fill+`</w:background>`+secret, map[string]string{
				"word/settings.xml": `<w:settings` + officeNames + `><w:displayBackgroundShape/></w:settings>`})
		})
	}
}

// TestAnOldDrawingIsReadOnceMoreBehindALookAhead holds that no words are lost or said twice because all that stands in
// a drawing is looked at before its words are read, also where another one stands in it, and whatever is passed over there.
func TestAnOldDrawingIsReadOnceMoreBehindALookAhead(t *testing.T) {
	t.Parallel()
	const behind = `<w:r><w:t>behind it</w:t></w:r>`
	long := `<v:fill color="` + strings.Repeat("a", 2<<20) + `"/>` // which ends the reading of a file
	drawn := `<w:r><w:drawing><wp:inline><wps:wsp><wps:spPr><a:custGeom><a:pathLst/></a:custGeom></wps:spPr><wps:txbx><w:txbxContent>` +
		`<w:p><w:r><w:t>drawn</w:t></w:r></w:p></w:txbxContent></wps:txbx></wps:wsp></wp:inline></w:drawing></w:r>`
	boxed := func(name, inside string) string {
		return `<v:rect><v:textbox><w:txbxContent><w:p><w:r><w:t>` + name + `</w:t></w:r>` + inside + `</w:p></w:txbxContent></v:textbox></v:rect>`
	}
	inRun := func(drawing string) string { return `<w:r><w:pict>` + drawing + `</w:pict></w:r>` }
	for name, c := range map[string]struct{ drawing, text string }{
		"one in another":                 {boxed("one", inRun(boxed("two", inRun(boxed("three", ""))))), "one\ntwo\nthree\n\nbehind it"},
		"a new one in it":                {boxed("one", drawn), "one\ndrawn\n\nbehind it"},
		"a word in it that is too long":  {strings.TrimSuffix(boxed("one", ""), `</v:rect>`) + long + `</v:rect>`, "one"},
		"one that is too long behind it": {boxed("one", "") + long, "one"},
	} {
		got, _ := textOfFile(t, "a.docx", wordOf(t, `<w:p>`+inRun(c.drawing)+behind+`</w:p>`, nil))
		if got, _, _ = strings.Cut(got, "\n\u27e6"); got != c.text {
			t.Errorf("%s: it reads as\n%s\nnot as\n%s", name, got, c.text)
		}
	}
}
