package mailread_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// Fills of a drawing of today, in one color and in several.
func inColors(colors ...string) string {
	if len(colors) == 1 {
		return `<a:solidFill>` + colorOf(colors[0]) + `</a:solidFill>`
	}
	var stops strings.Builder
	for _, color := range colors {
		stops.WriteString(`<a:gs pos="0">` + colorOf(color) + `</a:gs>`)
	}
	return `<a:gradFill><a:gsLst>` + stops.String() + `</a:gsLst></a:gradFill>`
}

// colorOf is a color by its digits, and behind a blank by how much it covers.
func colorOf(said string) string {
	digits, covers, isGlass := strings.Cut(said, " ")
	if isGlass {
		covers = `<a:alpha val="` + covers + `"/>`
	}
	return `<a:srgbClr val="` + digits + `">` + covers + `</a:srgbClr>`
}

// drawnThrough is an outline of its own that counts to 1,000 across and down, by the points of each of its lines. A * before
// one is what its path says besides.
func drawnThrough(paths ...string) string {
	var all strings.Builder
	for _, path := range paths {
		about, points, isAbout := strings.Cut(path, "*")
		if !isAbout {
			about, points = `w="1000" h="1000"`, path
		}
		all.WriteString(`<a:path ` + about + `>`)
		step := "moveTo"
		for at := range strings.FieldsSeq(points) {
			if x, y, isPoint := strings.Cut(at, ","); isPoint {
				all.WriteString(`<a:` + step + `><a:pt x="` + x + `" y="` + y + `"/></a:` + step + `>`)
				step = "lnTo"
				continue
			}
			all.WriteString(at) // another element
			if at == "<a:close/>" {
				step = "lnTo"
			}
		}
		all.WriteString(`</a:path>`)
	}
	return `<a:custGeom><a:avLst/><a:gdLst><a:gd name="pt" fmla="val 9"/></a:gdLst><a:pathLst>` + all.String() + `</a:pathLst></a:custGeom>`
}

// TestABoxOfALetterIsFilledAsItSays holds what the words in a box of today stand on: by the fill that it says, by that of
// its group, by its style and by the theme, and by how much of it its outline encloses.
func TestABoxOfALetterIsFilledAsItSays(t *testing.T) {
	t.Parallel()
	const word = `<w:p><w:r><w:rPr><w:color w:val="INK"/></w:rPr><w:t>SECRET</w:t></w:r></w:p>`
	boxed := func(own, style, words string) string {
		return `<wps:wsp><wps:spPr>` + own + `</wps:spPr><wps:style>` + style + `</wps:style><wps:txbx><w:txbxContent>` + words + `</w:txbxContent></wps:txbx></wps:wsp>`
	}
	one := func(own string) string { return boxed(own, "", word) }
	styled := func(own, number, color string) string {
		return boxed(own, `<a:fillRef `+number+`>`+colorOf(color)+`</a:fillRef>`, word)
	}
	group := func(own string, things ...string) string {
		return `<wpg:wgp><wpg:grpSpPr>` + own + `</wpg:grpSpPr>` + strings.Join(things, "") + `</wpg:wgp>`
	}
	inner := func(own string, things ...string) string {
		return strings.ReplaceAll(group(own, things...), "wpg:wgp", "wpg:grpSp")
	}
	after := func(thing string) string { return group("", thing, one("")) } // a box without a fill behind a thing
	thing := func(own string) string { return `<wps:wsp><wps:spPr>` + own + `</wps:spPr></wps:wsp>` }
	picture := func(shown, own string) string {
		return `<pic:pic><pic:nvPicPr/><pic:blipFill>` + shown + `</pic:blipFill><pic:spPr>` + own + `</pic:spPr></pic:pic>`
	}
	frame := func(shown string) string {
		return `<wpg:graphicFrame><a:graphic><a:graphicData>` + shown + `</a:graphicData></a:graphic></wpg:graphicFrame>`
	}
	inLine := func(drawing string) string { return `<w:drawing><wp:inline>` + drawing + `</wp:inline></w:drawing>` }
	inOld := func(drawing string) string { // whose words are read ahead
		return `<wps:wsp><wps:txbx><w:txbxContent><w:p><w:r><w:pict><v:rect filled="f"><v:textbox><w:txbxContent><w:p><w:r>` + inLine(drawing) +
			`</w:r></w:p></w:txbxContent></v:textbox></v:rect></w:pict></w:r></w:p></w:txbxContent></wps:txbx></wps:wsp>`
	}
	// locked is a box on a canvas that is locked, by what the group around it and it say.
	locked := func(around, before, own, style string) string {
		return `<lc:lockedCanvas><a:grpSpPr>` + around + `</a:grpSpPr>` + before + `<a:sp><a:spPr>` + own + `</a:spPr><a:txSp><a:txBody><a:p><a:r><a:rPr>` + inColors("INK") +
			`</a:rPr><a:t>SECRET</a:t></a:r></a:p></a:txBody></a:txSp><a:style>` + style + `</a:style></a:sp></lc:lockedCanvas>`
	}
	lockedPicture := func(about string) string {
		return `<a:pic><a:nvPicPr>` + about + `</a:nvPicPr><a:blipFill><a:blip r:embed="rId1"/></a:blipFill><a:spPr/></a:pic>`
	}
	lockedTable := func(about, shown string) string {
		return `<a:graphicFrame><a:nvGraphicFramePr>` + about + `</a:nvGraphicFramePr><a:graphic><a:graphicData>` + shown + `</a:graphicData></a:graphic></a:graphicFrame>`
	}
	form := func(name, guides string) string {
		return `<a:prstGeom prst="` + name + `"><a:avLst>` + guides + `</a:avLst></a:prstGeom>`
	}
	wide := func(guide string) string { return `<a:gd name="adj1" fmla="` + guide + `"/>` }
	embedded := func(id string) string { return `<a:blip r:embed="` + id + `"/>` }
	shows := func(blip string) string { return `<a:blipFill>` + blip + `</a:blipFill>` }
	line := func(width, own string) string { return `<a:ln w="` + width + `">` + own + `</a:ln>` }
	inBlue, inBlack, as := inColors(blue), inColors(black), `<a:grpFill/>`
	const none, all, half = `<a:noFill/>`, "0,0 1000,0 1000,1000 0,1000 <a:close/>", "0,0 1000,0 0,1000 <a:close/>"
	size := func(wide, high string) string {
		return `<a:xfrm><a:off x="5000" y="5000"/><a:ext cx="` + wide + `" cy="` + high + `"/></a:xfrm>`
	}
	blanks := strings.Repeat(" ", 200)

	parts := map[string]string{
		"word/media/image1.png": seal, "word/media/image3.png": "no picture", "word/media/image4.svg": `<?xml version="1.0"?><svg/>`,
		"word/charts/chart1.xml": `<c:chartSpace` + officeNames + `/>`, "word/diagrams/data1.xml": `<dgm:dataModel` + officeNames + `/>`,
		"word/_rels/document.xml.rels": usedBy("rId1", "image", "media/image1.png", "rId2", "image", "media/image2.png", "rId3", "image", "media/image3.png",
			"rId4", "image", "media/image4.svg", "rId5", "image", "!https://example.com/a.png", "rId6", "fontTable", "media/image1.png", "rId7", "theme", "theme/theme1.xml",
			"rId8", "chart", "charts/chart1.xml", "rId9", "chart", "charts/chart2.xml", "rId10", "diagramData", "diagrams/data1.xml",
			"rId11", "image", "media/image5.png", "rId12", "image", "media/image6.pdf", "rId13", "image", "media/image7.eps", "rId14", "chart", "!word/charts/chart1.xml"),
		"word/media/image5.png": "", "word/media/image6.pdf": "%PDF-1.7\n1 0 obj\n", "word/media/image7.eps": "%!PS-Adobe-3.0 EPSF-3.0\n",
		"word/theme/theme1.xml": officeWords + `<a:theme` + officeNames + `><a:themeElements><a:fmtScheme><a:fillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill>` +
			inColors(blue, black) + `<a:solidFill><a:schemeClr val="phClr"><a:lumMod val="0"/></a:schemeClr></a:solidFill></a:fillStyleLst><a:bgFillStyleLst>` + inBlue +
			`</a:bgFillStyleLst></a:fmtScheme></a:themeElements></a:theme>`,
	}
	for name, c := range map[string]struct{ on, drawing string }{
		"one that says nothing":  {behindIt, one("")},
		"one in a color":         {blue, one(inBlue)},
		"one without a fill":     {behindIt, one(none)},
		"one that lets it shine": {unknown, one(inColors("0000FF 50000"))},

		// A fill of more than one color.
		"a run of colors":                {unknown, one(inColors(blue, blue, black))},
		"a run of one color":             {blue, one(inColors(blue, "0000FE", blue))},
		"a run that lets more through":   {unknown, one(inColors(blue, "0000FF 0"))},
		"a run that lets all through":    {behindIt, one(inColors("0000FF 0", "000000 0"))},
		"a run that says no color":       {unknown, one(`<a:gradFill><a:gsLst/></a:gradFill>`)},
		"a run back to its first color":  {unknown, one(inColors(blue, black, blue))},
		"a run of a single color":        {blue, one(strings.Replace(inColors(blue, blue), `<a:gs pos="0">`+colorOf(blue)+`</a:gs>`, "", 1))},
		"a run of black to nothing":      {unknown, one(inColors(black, "000000 0"))},
		"a run of a name and its color":  {black, one(strings.Replace(inColors(blue, black), colorOf(blue), `<a:schemeClr val="dk1"/>`, 1))},
		"a pattern":                      {unknown, one(`<a:pattFill prst="pct50"><a:fgClr>` + colorOf(blue) + `</a:fgClr><a:bgClr>` + colorOf(black) + `</a:bgClr></a:pattFill>`)},
		"a pattern of one color":         {blue, one(`<a:pattFill prst="pct50"><a:fgClr>` + colorOf(blue) + `</a:fgClr><a:bgClr>` + colorOf(blue) + `</a:bgClr></a:pattFill>`)},
		"a pattern that says one":        {unknown, one(`<a:pattFill prst="pct50"><a:fgClr>` + colorOf(blue) + `</a:fgClr></a:pattFill>`)},
		"a picture":                      {unknown, one(shows(embedded("rId1")))},
		"a picture in words":             {unknown, one(shows(embedded("rId4")))},
		"one that is not in the file":    {behindIt, one(shows(embedded("rId2")))},
		"one that nobody knows":          {behindIt, one(shows(embedded("rId99")))},
		"one that is a text":             {behindIt, one(shows(embedded("rId3")))},
		"one without a byte":             {behindIt, one(shows(embedded("rId11")))},
		"one that is a page":             {unknown, one(shows(embedded("rId12")))},
		"one that is a program":          {unknown, one(shows(embedded("rId13")))},
		"one that stands elsewhere":      {unknown, one(shows(`<a:blip r:link="rId5"/>`))},
		"one that is said to be fonts":   {behindIt, one(shows(embedded("rId6")))},
		"one by a name of somebody else": {behindIt, one(shows(`<a:blip embed="rId1" r:cstate="rId1"/>`))},
		"one that says no picture":       {behindIt, one(shows(""))},
		"one that lets all through":      {behindIt, one(shows(`<a:blip r:embed="rId1"><a:alphaModFix amt="5000"/></a:blip>`))},

		// That of its group.
		"filled as its group":              {blue, group(inBlue, one(as))},
		"as one that is not filled":        {behindIt, group(none, one(as))},
		"as one that says nothing":         {behindIt, group("", one(as))},
		"as one that says nothing in that": {behindIt, group(inBlue, inner("", one(as)))},
		"as one that is filled as that":    {blue, group(inBlue, inner(as, one(as)))},
		"as its own, and not as that":      {black, group(inBlue, inner(inBlack, one(as)))},
		"as that, behind another group":    {blue, group(inBlue, inner(inBlack), one(as))},
		"as no group":                      {behindIt, one(as)},
		"as no group, in a box of one":     {black, group(inBlue, boxed(inBlack, "", `<w:p><w:r>`+inLine(one(as))+`</w:r></w:p>`))},
		"as that, behind such a box":       {blue, group(inBlue, boxed("", "", `<w:p><w:r>`+inLine(group(inBlack))+`</w:r></w:p>`), one(as))},
		"as a canvas that is locked":       {blue, locked(inBlue, "", as, "")},

		// That of its style.
		"by its style":                      {blue, styled("", `idx="1"`, blue)},
		"by a step of its theme":            {black, styled("", `idx="3"`, blue)},
		"in the color of its theme":         {blue, styled("", `idx="1001"`, black)},
		"by a run of colors there":          {unknown, styled("", `idx="2"`, blue)},
		"by a number that is not there":     {unknown, styled("", `idx="9"`, blue)},
		"by no number":                      {unknown, styled("", "", blue)},
		"by none":                           {behindIt, styled("", `idx="0"`, blue)},
		"by its own, and not by its style":  {black, styled(inBlack, `idx="1"`, blue)},
		"by none, and not by its style":     {behindIt, styled(none, `idx="1"`, blue)},
		"by its style, which stands behind": {blue, locked("", "", "", `<a:fillRef idx="1">`+colorOf(blue)+`</a:fillRef>`)},

		// How much of what its words stand on is its fill.
		"in a form":                          {blue, one(form("ellipse", "") + inBlue)},
		"in a line":                          {behindIt, one(form("line", "") + inBlue)},
		"in a line between two things":       {behindIt, one(form("bentConnector3", "") + inBlue)},
		"in a ring":                          {unknown, one(form("donut", "") + inBlue)},
		"in a ring that is not filled":       {behindIt, one(form("donut", "") + none)},
		"in a ring in the color behind it":   {behindIt, one(form("donut", "") + inColors(behindIt))},
		"in a frame":                         {behindIt, one(form("frame", "") + inBlue)},
		"in a thin one":                      {behindIt, one(form("frame", wide("val 25000")) + inBlue)},
		"in a thick one":                     {unknown, one(form("frame", wide("val 25001")) + inBlue)},
		"in a frame whose style fills it":    {behindIt, styled(form("frame", ""), `idx="1"`, blue)},
		"in an outline of its own":           {unknown, one(drawnThrough(half) + inBlue)},
		"in one around all of it":            {blue, one(drawnThrough(all) + inBlue)},
		"in that the other way round":        {blue, one(drawnThrough("0,0 0,1000 1000,1000 1000,0") + inBlue)},
		"in that back to the first point":    {blue, one(drawnThrough("0,0 1000,0 1000,1000 0,1000 0,0") + inBlue)},
		"in that and back to another":        {unknown, one(drawnThrough("0,0 1000,0 1000,1000 0,1000 500,500") + inBlue)},
		"in one that goes on from its end":   {unknown, one(drawnThrough("0,0 0,1000 1000,1000 <a:close/> 1000,0") + inBlue)},
		"in one that begins anew":            {unknown, one(drawnThrough(all+" <a:moveTo><a:pt/></a:moveTo>") + inBlue)},
		"in one of two lines":                {unknown, one(drawnThrough(`w="1000" h="1000"*0,0 1000,0 <a:moveTo/> 1000,1000 0,1000`) + inBlue)},
		"in one that is a cross":             {unknown, one(drawnThrough("0,0 1000,1000 1000,0 0,1000") + inBlue)},
		"in one around nothing":              {behindIt, one(`<a:custGeom/>` + inBlue)},
		"in one that says no points":         {behindIt, one(drawnThrough("") + inBlue)},
		"in one around next to nothing":      {behindIt, one(drawnThrough("0,0 9,0 9,1000 0,1000") + inBlue)},
		"in one around a little more":        {unknown, one(drawnThrough("0,0 20,0 20,1000 0,1000") + inBlue)},
		"in one around what is beside it":    {behindIt, one(drawnThrough("2000,0 3000,0 3000,1000 2000,1000") + inBlue)},
		"in one with a far point behind":     {unknown, one(drawnThrough("0,0 1,0 1,1 0,1 0,0 1,1 0,1 1000,1000") + inBlue)},
		"in one that is bent":                {unknown, one(drawnThrough("0,0 1000,0 1000,1000 0,1000 <a:cubicBezTo/>") + inBlue)},
		"in one that is bent otherwise":      {unknown, one(drawnThrough("0,0 1000,0 1000,1000 0,1000 <a:quadBezTo/>") + inBlue)},
		"in one with an arc":                 {unknown, one(drawnThrough("0,0 <a:arcTo/>") + inBlue)},
		"in one with a point by its name":    {unknown, one(drawnThrough("l,t 9,9") + inBlue)},
		"in one that nothing fills":          {behindIt, one(drawnThrough(`w="1000" h="1000" fill="none"*`+all) + inBlue)},
		"in one that says it is filled":      {blue, one(drawnThrough(`w="1000" h="1000" fill="norm"*`+all) + inBlue)},
		"in one in a shade":                  {unknown, one(drawnThrough(`w="1000" h="1000" fill="darken"*`+all) + inBlue)},
		"in one in a shade around nothing":   {behindIt, one(drawnThrough(`w="1000" h="1000" fill="darken"*`) + inBlue)},
		"in one that is filled behind that":  {blue, one(drawnThrough(`w="1000" h="1000" fill="none"*`+half, all) + inBlue)},
		"in one with a line over it":         {blue, one(drawnThrough(all, `w="1000" h="1000" fill="none"*`+half) + inBlue)},
		"in one with a small part as well":   {blue, one(drawnThrough(all, "0,0 9,9") + inBlue)},
		"in one with a shade over it":        {unknown, one(drawnThrough(all, `w="1000" h="1000" fill="lighten"*`+half) + inBlue)},
		"in one that counts otherwise":       {blue, one(drawnThrough(`w="10" h="1000"*0,0 10,0 10,1000 0,1000`) + inBlue)},
		"in one that counts as the box does": {blue, one(size("1000", "1000") + drawnThrough("*"+all) + inBlue)},
		"in one that says half of that":      {unknown, one(size("1000", "1000") + drawnThrough(`w="1000"*`+all) + inBlue)},
		"in one that says the other half":    {unknown, one(size("1000", "1000") + drawnThrough(`h="1000"*`+all) + inBlue)},
		"in one as large as a page":          {behindIt, one(drawnThrough("*"+all) + inBlue)},
		"in one in a box without a size":     {unknown, one(size("0", "0") + drawnThrough("*"+all) + inBlue)},
		"in one in a long tag":               {blue, one(drawnThrough(`w="1000" `+blanks+` h="1000"*`+all) + inBlue)},
		"in one in a tag that is too long":   {unknown, one(drawnThrough(`w="1000" `+strings.Repeat(blanks, 30)+` h="1000"*0,0 9,9`) + inBlue)},
		"in one on a canvas that is locked":  {blue, locked("", "", drawnThrough(all)+inBlue, "")},
		"in one around nothing there":        {behindIt, locked("", "", drawnThrough("0,0 9,9")+inBlue, "")},
		"in one in an old drawing":           {blue, inOld(one(drawnThrough(all) + inBlue))},
		"in one around nothing in that":      {behindIt, inOld(one(drawnThrough("0,0 9,9") + inBlue))},
		"in one in part of that":             {unknown, inOld(one(drawnThrough(half) + inBlue))},

		// Behind a thing in its group that can be seen nobody knows what it stands on.
		"behind a box":                          {unknown, after(thing(inBlue))},
		"behind one that is not filled":         {behindIt, after(thing(none))},
		"behind one in the color behind it":     {behindIt, after(thing(inColors(behindIt)))},
		"behind a line that could be filled":    {behindIt, after(thing(form("line", "") + inBlue))},
		"behind a frame":                        {unknown, after(thing(form("frame", "") + inBlue))},
		"behind one with a thin line":           {behindIt, after(thing(none + line("76199", inBlack)))},
		"behind one with a thick line":          {unknown, after(thing(none + line("76200", inBlack)))},
		"behind one with that by its style":     {unknown, after(thing(none + line("76200", "")))},
		"behind one with a thick, clear line":   {behindIt, after(thing(none + line("76200", none)))},
		"behind a picture":                      {unknown, after(picture(embedded("rId1"), ""))},
		"behind one that is not there":          {behindIt, after(picture(embedded("rId2"), ""))},
		"behind the frame of that, in a color":  {unknown, after(picture(embedded("rId2"), inBlue))},
		"behind a chart":                        {unknown, after(frame(`<c:chart r:id="rId8"/>`))},
		"behind a chart that is not there":      {behindIt, after(frame(`<c:chart r:id="rId9"/>`))},
		"behind a picture for a chart":          {behindIt, after(frame(`<c:chart r:id="rId1"/>`))},
		"behind a chart that stands elsewhere":  {behindIt, after(frame(`<c:chart r:id="rId14"/>`))},
		"behind one that nobody knows":          {behindIt, after(frame(`<c:chart r:id="rId99"/>`))},
		"behind one by a name of somebody else": {behindIt, after(frame(`<c:chart id="rId8"/>`))},
		"behind a diagram":                      {unknown, after(frame(`<dgm:relIds xmlns:dgm="http://schemas.openxmlformats.org/drawingml/2006/diagram" r:dm="rId10" r:lo="rId99"/>`))},
		"behind a box with a picture in it":     {unknown, after(boxed("", "", `<w:p><w:r>`+inLine(picture(embedded("rId1"), ""))+`</w:r></w:p>`))},
		"behind a group with a picture":         {unknown, after(inner("", picture(embedded("rId1"), "")))},
		"behind a picture on a locked canvas":   {unknown, locked("", lockedPicture(""), "", "")},
		"behind one there that is not shown":    {behindIt, locked("", lockedPicture(`<a:cNvPr hidden="1"/>`), "", "")},
		"behind a table there":                  {unknown, locked("", lockedTable("", `<a:tbl/>`), "", "")},
		"behind a table that is not shown":      {behindIt, locked("", lockedTable(`<a:cNvPr hidden="1"/>`, `<a:tbl/>`), "", "")},
		"behind a frame around nothing":         {behindIt, locked("", lockedTable("", ""), "", "")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := `<w:p><w:pPr><w:shd w:val="clear" w:fill="` + behindIt + `"/></w:pPr><w:r>` + inLine(c.drawing) + `</w:r></w:p>`
			checkStandsOn(t, c.on, body, parts)
		})
	}
}

// TestALongOutlineIsNotReadToItsEnd holds that an outline costs next to nothing once it is known to enclose a part of its
// drawing, however many points it has.
func TestALongOutlineIsNotReadToItsEnd(t *testing.T) {
	t.Parallel()
	slides := func(points string) []byte {
		return withFile("a.pptx", []byte(slidesOf(t, slide(shape(drawnThrough(points), "", "a")), nil)))
	}
	const work, times = 100_000_000, 20_000
	_, short := mailread.ReadWith(slides(strings.Repeat("0,0 900,900 ", 3)), work)
	_, long := mailread.ReadWith(slides(strings.Repeat("0,0 900,900 ", times)), work)
	_, near := mailread.ReadWith(slides(strings.Repeat("0,0 1,1 ", times)), work)
	if size := 2 * times * len(`<a:lnTo><a:pt x="900" y="900"/></a:lnTo>`); long-short > 4*size || near-short < 6*size {
		t.Errorf("an outline of %d bytes takes %d, and %d where all of its points are near to each other", size, long-short, near-short)
	}
}

// TestALinkOnWhatIsDrawnIsTold holds that whoever reads the copy learns where a click on a drawing leads, also where that has
// no words, and stands in a group. One that leads nowhere is told as before.
func TestALinkOnWhatIsDrawnIsTold(t *testing.T) {
	t.Parallel()
	const to, inFile, gone = `<a:hlinkClick r:id="rId2"/>`, `<a:hlinkClick r:id="rId1"/>`, `<a:hlinkClick r:id="rId3"/>`
	const told = " \u27e6link 1: https://example.com/a\u27e7"
	uses := usedBy("rId1", "slide", "slide2.xml", "rId2", "hyperlink", "!https://example.com/a", "rId3", "hyperlink", "!")
	about := func(alt, link string) string { return `cNvPr id="7" descr="` + alt + `">` + link + `</` }
	word := func(text string) string { return `<w:p><w:r><w:t>` + text + `</w:t></w:r></w:p>` }
	letter := func(link, drawing string) string {
		return wordOf(t, `<w:p><w:r><w:drawing><wp:inline><wp:docPr descr="a drawing">`+link+`</wp:docPr>`+drawing+`</wp:inline></w:drawing></w:r></w:p>`,
			map[string]string{"word/_rels/document.xml.rels": uses})
	}
	box := func(link, words string) string {
		return `<wps:wsp><wps:` + about("a box", link) + `wps:cNvPr><wps:txbx><w:txbxContent>` + words + `</w:txbxContent></wps:txbx></wps:wsp>`
	}
	picture := func(link string) string {
		return `<pic:pic><pic:nvPicPr><pic:` + about("a sale", link) + `pic:cNvPr></pic:nvPicPr></pic:pic>`
	}
	group := func(things ...string) string { return `<wpg:wgp>` + strings.Join(things, "") + `</wpg:wgp>` }
	locked := func(name, inside string) string {
		return `<lc:lockedCanvas><a:` + name + `><a:nvPr/>` + inside + `</a:` + name + `></lc:lockedCanvas>`
	}
	// drawn is a thing of a kind on a slide, or on a sheet.
	drawn := func(kind, about, words string) string {
		return `<p:` + kind + `><p:nv` + strings.ToUpper(kind[:1]) + kind[1:] + `Pr><p:` + about + `p:cNvPr></p:nv` + strings.ToUpper(kind[:1]) + kind[1:] + `Pr>` + words + `</p:` + kind + `>`
	}
	text := `<p:txBody><a:p><a:r><a:t>Pay here</a:t></a:r></a:p></p:txBody>`
	deck := func(shapes string) string {
		return slidesOf(t, slide(shapes), map[string]string{"ppt/slides/_rels/slide1.xml.rels": uses})
	}
	sheet := func(shapes string) string {
		return excelOf(t, `<drawing r:id="rId3"/>`, map[string]string{"xl/drawings/_rels/drawing1.xml.rels": uses, "xl/drawings/drawing1.xml": `<xdr:wsDr` + officeNames + `><xdr:twoCellAnchor>` +
			strings.ReplaceAll(shapes, "p:", "xdr:") + `</xdr:twoCellAnchor></xdr:wsDr>`})
	}
	for name, c := range map[string]struct {
		file, data, text string
	}{
		"a box":                         {"a.docx", letter(to, box("", word("Pay here"))), "Pay here" + told},
		"a picture":                     {"a.docx", letter(to, picture(to)), "\u27e6picture: a drawing\u27e7" + told},
		"a box in a group":              {"a.docx", letter("", group(box(to, word("Pay here")), box("", word("or there")))), "Pay here" + told + "\nor there"},
		"one without words":             {"a.docx", letter("", group(box(to, ""), box("", word("or there")))), "\u27e6picture: a box\u27e7" + told + "\nor there"},
		"a picture in one":              {"a.docx", letter("", group(picture(to), box("", word("or there")))), "\u27e6picture: a sale\u27e7" + told + "\nor there"},
		"one alone in one":              {"a.docx", letter("", group(picture(to))), "\u27e6picture: a sale\u27e7" + told},
		"one there that leads nowhere":  {"a.docx", letter("", group(picture(gone), box("", word("or there")))), "or there"},
		"a box without words or a link": {"a.docx", letter("", group(box("", ""), box("", word("or there")))), "or there"},
		"a group of these":              {"a.docx", letter("", group(`<wpg:grpSp>`+box("", "")+`</wpg:grpSp>`, box("", word("or there")))), "or there"},
		"one there that is hidden": {"a.docx", letter("", group(strings.Replace(picture(to), `id="7"`, `hidden="1"`, 1), box("", word("or there")))),
			"\u27e6hidden, not shown: a sale\u27e7\nor there"},
		"a group":                       {"a.docx", letter(to, group(picture(""), box("", word("Pay here")))), "Pay here" + told},
		"a group in one":                {"a.docx", letter("", group(`<wpg:grpSp><wpg:`+about("both", to)+`wpg:cNvPr>`+picture("")+`</wpg:grpSp>`)), "\u27e6picture: both\u27e7" + told},
		"a line on a canvas":            {"a.docx", letter("", locked("cxnSp", `<a:nvCxnSpPr><a:`+about("a line", to)+`a:cNvPr></a:nvCxnSpPr>`)), "\u27e6picture: a line\u27e7" + told},
		"a picture on a canvas":         {"a.docx", letter("", locked("pic", `<a:nvPicPr><a:`+about("a sale", to)+`a:cNvPr></a:nvPicPr>`)), "\u27e6picture: a sale\u27e7" + told},
		"a box of a slide":              {"a.pptx", deck(drawn("sp", about("a box", to), text)), "Pay here" + told},
		"one of it without words":       {"a.pptx", deck(drawn("sp", about("a box", to), "")), "\u27e6picture: a box\u27e7" + told},
		"one that leads to another":     {"a.pptx", deck(drawn("sp", about("a box", inFile), "") + drawn("sp", about("", ""), text)), "Pay here"},
		"a picture of a slide":          {"a.pptx", deck(drawn("pic", about("a sale", to), "")), "\u27e6picture: a sale\u27e7" + told},
		"a frame of a slide":            {"a.pptx", deck(drawn("graphicFrame", about("a chart", ""), "")), "\u27e6picture: a chart\u27e7"},
		"a line of a slide":             {"a.pptx", deck(drawn("cxnSp", about("", to), "")), "\u27e6picture\u27e7" + told},
		"a group of a slide":            {"a.pptx", deck(drawn("grpSp", about("both", to), drawn("sp", about("", ""), text))), "Pay here" + told},
		"one without words on a sheet":  {"a.xlsx", sheet(drawn("sp", about("a box", to), "")), "\u27e6picture: a box\u27e7" + told},
		"a line of a sheet":             {"a.xlsx", sheet(drawn("cxnSp", about("a line", to), "")), "\u27e6picture: a line\u27e7" + told},
		"a box without a link of these": {"a.xlsx", sheet(drawn("sp", about("a box", ""), "") + drawn("sp", about("", ""), text)), "Pay here"},
	} {
		got, _ := textOfFile(t, c.file, c.data)
		if got = strings.TrimPrefix(strings.TrimPrefix(got, "\u27e6slide 1\u27e7\n"), "\u27e6sheet 1: Prices\u27e7\n"); got != c.text {
			t.Errorf("%s: it reads as\n%s\nnot as\n%s", name, got, c.text)
		}
	}

	// What stands before a drawing in the words of a link are words of that link still.
	_, m := textOfFile(t, "a.docx", wordOf(t, `<w:p><w:hyperlink r:id="rId2"><w:r><w:t>www.example.org</w:t></w:r><w:r><w:drawing><wp:inline><wp:docPr>`+to+
		`</wp:docPr></wp:inline></w:drawing></w:r></w:hyperlink></w:p>`, map[string]string{"word/_rels/document.xml.rels": uses}))
	if !slices.ContainsFunc(m.Signs, func(s mailread.Sign) bool { return s.Kind == mailread.SignLinkElsewhere }) {
		t.Errorf("a link whose words name another host is not counted:\n%s", m.Text)
	}
}
