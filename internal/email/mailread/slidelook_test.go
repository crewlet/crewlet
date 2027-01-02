package mailread_test

import (
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// deck is what a slide follows, each as what stands in it. What is left out says nothing.
type deck struct {
	of     string // what the presentation says beside its slides
	slide  string // what the slide says before its shapes, which is its ground
	names  string // and behind them: the names that it has for colors, and what moves on it
	shapes string
	layout string
	master string
	theme  string
	alone  string // the part that does not show what lies on those that it follows
	more   map[string]string
}

// file is the deck as a presentation with one slide.
func (d deck) file(t testing.TB) string {
	t.Helper()
	part := func(name, inside string) string {
		shows := ""
		if name == d.alone {
			shows = ` showMasterSp="0"`
		}
		return officeWords + `<` + name + officeNames + shows + `>` + inside + `</` + name + `>`
	}
	parts := map[string]string{
		"ppt/presentation.xml": part("p:presentation", `<p:sldIdLst><p:sldId id="256" r:id="rId2"/></p:sldIdLst><p:sldSz cx="9144000" cy="5143500"/>`+d.of),
		"ppt/slides/_rels/slide1.xml.rels": usedBy("rId1", "slideLayout", "../slideLayouts/slideLayout7.xml", "rId2", "hyperlink", "!https://example.com/more",
			"rId5", "image", "../media/image1.jpg"),
		"ppt/slideLayouts/slideLayout7.xml":            part("p:sldLayout", d.layout),
		"ppt/slideLayouts/_rels/slideLayout7.xml.rels": usedBy("rId1", "slideMaster", "../slideMasters/slideMaster1.xml", "rId5", "image", "../media/image1.jpg"),
		"ppt/slideMasters/slideMaster1.xml":            part("p:sldMaster", d.master),
		"ppt/slideMasters/_rels/slideMaster1.xml.rels": usedBy("rId1", "slideLayout", "../slideLayouts/slideLayout7.xml", "rId12", "theme", "../theme/theme1.xml"),
		"ppt/theme/theme1.xml":                         officeWords + `<a:theme` + officeNames + `>` + d.theme + `</a:theme>`,
		"ppt/media/image1.jpg":                         photo,
	}
	maps.Copy(parts, d.more)
	return slidesOf(t, part("p:sld", `<p:cSld>`+d.slide+`<p:spTree>`+d.shapes+`</p:spTree></p:cSld>`+d.names), parts)
}

// The pieces of a deck as programs write them.
const (
	usualNames = `<p:clrMap bg1="lt1" tx1="dk1" bg2="lt2" tx2="dk2" accent1="accent1" accent2="accent2" accent3="accent3" accent4="accent4" accent5="accent5" accent6="accent6" hlink="hlink" folHlink="folHlink"/>`
	darkNames  = `<p:clrMap bg1="dk1" tx1="lt1" bg2="dk2" tx2="lt2" accent1="accent1" accent2="accent2" accent3="accent3" accent4="accent4" accent5="accent5" accent6="accent6" hlink="hlink" folHlink="folHlink"/>`
	// The theme of PowerPoint, with accents that are easy to tell apart.
	usualColors = `<a:clrScheme name="Office"><a:dk1><a:sysClr val="windowText" lastClr="000000"/></a:dk1><a:lt1><a:sysClr val="window" lastClr="FFFFFF"/></a:lt1>` +
		`<a:dk2><a:srgbClr val="1F497D"/></a:dk2><a:lt2><a:srgbClr val="EEECE1"/></a:lt2><a:accent1><a:srgbClr val="4F81BD"/></a:accent1><a:accent2><a:srgbClr val="C0504D"/></a:accent2>` +
		`<a:hlink><a:srgbClr val="0000FF"/></a:hlink><a:folHlink><a:srgbClr val="800080"/></a:folHlink></a:clrScheme>`
	usualFills = `<a:fmtScheme name="Office"><a:fillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:gradFill><a:gsLst><a:gs pos="0"><a:schemeClr val="phClr"/></a:gs></a:gsLst></a:gradFill>` +
		`<a:solidFill><a:schemeClr val="phClr"><a:shade val="50000"/></a:schemeClr></a:solidFill></a:fillStyleLst><a:lnStyleLst/><a:effectStyleLst/>` +
		`<a:bgFillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:blipFill/></a:bgFillStyleLst></a:fmtScheme>`
	usualTheme = `<a:themeElements>` + usualColors + usualFills + `</a:themeElements>`
)

// inks is what a run or a list says of the color of its letters.
func inks(color string) string {
	kind := "schemeClr"
	if len(color) == 6 {
		kind = "srgbClr"
	}
	return `<a:solidFill><a:` + kind + ` val="` + color + `"/></a:solidFill>`
}

// shade is what one says of a color that is changed: its kind and what stands in its tag, and the
// steps behind it.
func shade(color, steps string) string {
	return `<a:solidFill><a:` + color + `>` + steps + `</a:` + strings.Fields(color)[0] + `></a:solidFill>`
}

// ground is what a slide, a layout or a master says that it is filled with.
func ground(fill string) string { return `<p:bg><p:bgPr>` + fill + `<a:effectLst/></p:bgPr></p:bg>` }

// lists is a list of looks for letters in one color on a level.
func lists(name string, level int, look string) string {
	return fmt.Sprintf(`<%s><a:lvl%dpPr><a:defRPr>%s</a:defRPr></a:lvl%[2]dpPr></%[1]s>`, name, level, look)
}

// box is a shape on a slide: which placeholder it is, how it looks, and what stands in its text.
func box(holder, own, text string) string {
	return `<p:sp><p:nvSpPr><p:cNvPr id="2" name="x"/><p:nvPr>` + holder + `</p:nvPr></p:nvSpPr><p:spPr>` + own + `</p:spPr><p:txBody><a:bodyPr/>` + text + `</p:txBody></p:sp>`
}

// at is where a shape lies, in a tenth of the width and the height of a slide.
func at(x, y, wide, high int) string {
	return fmt.Sprintf(`<a:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></a:xfrm>`, x*914_400, y*514_350, wide*914_400, high*514_350)
}

// TestLettersInTheColorOfWhatIsBehindThemOnASlide holds that letters are marked that have the color
// of what fills their shape or their slide, whoever says it: the slide, its layout, its master or
// the theme. Beside each stands nearly the same deck in which they are seen, or in which nobody
// can say it without drawing the slide.
func TestLettersInTheColorOfWhatIsBehindThemOnASlide(t *testing.T) {
	t.Parallel()
	const same, clear, off = mailread.SignSameColor, mailread.SignTransparent, mailread.SignOffPage
	const navy, white, form = "000080", "FFFFFF", `<a:prstGeom prst="rect"/>`
	run := func(look string) string { return `<a:p><a:r><a:rPr>` + look + `</a:rPr><a:t>SECRET</a:t></a:r></a:p>` }
	level := func(n int, look string) string {
		return fmt.Sprintf(`<a:p><a:pPr lvl="%d"/><a:r><a:rPr>%s</a:rPr><a:t>SECRET</a:t></a:r></a:p>`, n-1, look)
	}
	secret := func(color string) string { return box("", at(1, 1, 4, 2)+form, run(inks(color))) }
	shaded := func(color, steps string) string { return box("", at(1, 1, 4, 2)+form, run(shade(color, steps))) }
	other := func(place, own string) string { return box("", place+own, `<a:p/>`) }
	styled := func(shape, style string) string {
		return strings.Replace(shape, `</p:spPr>`, `</p:spPr><p:style>`+style+`</p:style>`, 1)
	}
	fillOf := func(number, color string) string {
		return `<a:fillRef idx="` + number + `"><a:schemeClr val="` + color + `"/></a:fillRef>`
	}
	groundOf := func(number, color string) string {
		return `<p:bg><p:bgRef idx="` + number + `"><a:schemeClr val="` + color + `"/></p:bgRef></p:bg>`
	}
	tree := func(ground, shapes string) string {
		return `<p:cSld>` + ground + `<p:spTree>` + shapes + `</p:spTree></p:cSld>`
	}
	names := func(names string) string {
		return `<p:clrMapOvr>` + strings.Replace(names, "p:clrMap", "a:overrideClrMapping", 1) + `</p:clrMapOvr>`
	}
	group := func(turned, shapes string) string {
		return `<p:grpSp><p:nvGrpSpPr/><p:grpSpPr>` + strings.Replace(at(0, 0, 9, 9), `<a:xfrm>`, `<a:xfrm `+turned+`>`, 1) + `</p:grpSpPr>` + shapes + `</p:grpSp>`
	}
	groupIn := func(fill, shapes string) string {
		return `<p:grpSp><p:nvGrpSpPr/><p:grpSpPr>` + fill + `</p:grpSpPr>` + shapes + `</p:grpSp>`
	}
	asGroup := func(ink string) string { return box("", at(1, 1, 4, 2)+form+`<a:grpFill/>`, run(inks(ink))) }
	thickFrame := func(wide string) string {
		return `<a:prstGeom prst="frame"><a:avLst><a:gd name="adj1" fmla="val ` + wide + `"/></a:avLst></a:prstGeom>`
	}
	named := func(names ...string) string { // a run of colors by their names, and behind a blank by how light each is
		var all strings.Builder
		for _, name := range names {
			name, light, _ := strings.Cut(name+" 100000", " ")
			all.WriteString(`<a:gs><a:schemeClr val="` + name + `"><a:lumMod val="` + strings.Fields(light)[0] + `"/></a:schemeClr></a:gs>`)
		}
		return `<a:gradFill><a:gsLst>` + all.String() + `</a:gsLst></a:gradFill>`
	}
	picture := func(place string) string {
		return `<p:pic><p:nvPicPr/><p:blipFill><a:blip r:embed="rId5"/></p:blipFill><p:spPr>` + place + form + `</p:spPr></p:pic>`
	}
	// usual is a deck as PowerPoint begins one, whose slide is white and has letters in black.
	usual := func(shapes string) deck {
		return deck{
			of: lists("p:defaultTextStyle", 1, inks("tx1")), shapes: shapes, layout: tree("", ""), theme: usualTheme,
			master: tree(groundOf("1001", "bg1"), "") + usualNames + `<p:txStyles>` + lists("p:titleStyle", 1, inks("tx1")) + lists("p:bodyStyle", 1, inks("tx1")) + lists("p:otherStyle", 1, inks("tx1")) + `</p:txStyles>`,
		}
	}
	with := func(d deck, change func(d *deck)) string { change(&d); return d.file(t) }
	on := func(slide, shapes string) string { return with(usual(shapes), func(d *deck) { d.slide = slide }) }
	plain := func(shapes string) string { return usual(shapes).file(t) }
	themed := func(shapes, kind string) string { // on the second accent, whose theme is not that of the presentation
		return with(usual(shapes), func(d *deck) {
			d.slide = ground(inks("accent2"))
			d.more = map[string]string{
				"ppt/_rels/presentation.xml.rels":              usedBy("rId1", "theme", "theme/theme2.xml", "rId2", "slide", "slides/slide1.xml"),
				"ppt/slideMasters/_rels/slideMaster1.xml.rels": usedBy("rId12", kind, "../theme/theme1.xml"),
				"ppt/theme/theme2.xml":                         officeWords + `<a:theme` + officeNames + `>` + strings.Replace(usualTheme, "C0504D", "00B050", 1) + `</a:theme>`,
			}
		})
	}
	slides := func(shapes string) string { return deck{shapes: shapes}.file(t) } // which say nothing else

	title, body := `<p:ph type="title"/>`, `<p:ph idx="1"/>`
	held := func(holder, own, look string) string { // in a placeholder, which its layout and its master have too
		return with(usual(box(holder, own, run(look))), func(d *deck) {
			d.layout = tree("", box(title, at(1, 1, 4, 2)+form, "")+box(`<p:ph type="body" idx="1"/>`, at(1, 1, 4, 2)+form+inks(navy), ""))
			d.master = strings.Replace(d.master, `</p:spTree>`, box(title, at(1, 1, 4, 2)+inks("accent2"), "")+box(`<p:ph type="body" idx="7"/>`, at(1, 1, 4, 2)+inks(white), "")+`</p:spTree>`, 1)
		})
	}
	const ring = `<a:prstGeom prst="donut"/>`
	formIn := func(form, own string) string { // a placeholder in navy with letters in that, whose form its layout says
		return with(usual(box(body, own, run(inks(navy)))), func(d *deck) {
			d.layout = tree("", box(`<p:ph type="body" idx="1"/>`, at(1, 1, 4, 4)+form+inks(navy), ""))
		})
	}
	// listed has letters that don't say their color, on a slide in navy. The lists of others say it.
	listed := func(holder, own string, change func(d *deck)) string {
		d := usual(box(holder, at(1, 1, 4, 2), own+run("")))
		d.slide, d.layout = ground(inks(navy)), tree("", box(title, "", "")+box(body, "", "")+box(`<p:ph type="ftr" idx="11"/>`, "", ""))
		return with(d, change)
	}
	replace := func(old, with string) func(d *deck) {
		return func(d *deck) { d.master = strings.Replace(d.master, old, with, 1) }
	}
	inMaster := func(list string) func(d *deck) {
		return replace(lists(list, 1, inks("tx1")), lists(list, 1, inks(navy)))
	}
	line := func(color string) string { return `<a:ln w="9525">` + inks(color) + `</a:ln>` }
	apart := func(d *deck) { // gives the slide a theme of its own
		d.more = map[string]string{"ppt/slides/_rels/slide1.xml.rels": usedBy("rId1", "slideLayout", "../slideLayouts/slideLayout7.xml", "rId2", "themeOverride", "../theme/themeOverride1.xml")}
	}
	filledIn := func(color string) string { // the plain fill of the theme, in a color that is not one of its own
		return `<p:bg><p:bgRef idx="1001"><a:srgbClr val="` + color + `"/></p:bgRef></p:bg>`
	}
	lightIs := func(element string) func(d *deck) { // the light color of the theme
		return func(d *deck) {
			d.theme = strings.Replace(usualTheme, `<a:sysClr val="window" lastClr="FFFFFF"/>`, element, 1)
		}
	}
	shadow := func(color string) string {
		return `<a:effectLst>` + strings.ReplaceAll(strings.Replace(inks(color), `solidFill>`, `outerShdw dist="38100">`, 1), `solidFill>`, `outerShdw>`) + `</a:effectLst>`
	}

	for name, c := range map[string]struct {
		hides, shows string
		way          mailread.SignKind
	}{
		// What the slide is filled with:
		"on a slide that says nothing":           {slides(secret(white)), slides(secret(navy)), same},
		"on one as light as they are":            {on(ground(inks("0F9ED5")), secret("0F9ED0")), on(ground(inks("0F9ED5")), secret("E97132")), same},
		"nearly in its color":                    {slides(secret("EEEEEE")), slides(secret("DDDDDD")), same},
		"on its own ground":                      {on(ground(inks(navy)), secret(navy)), on(ground(inks(navy)), secret(white)), same},
		"on one that the theme names":            {on(ground(inks("accent2")), secret("C0504D")), on(ground(inks("accent2")), secret(white)), same},
		"on that of the master":                  {plain(secret(white)), plain(secret("000000")), same},
		"on that of the layout":                  {with(usual(secret(navy)), func(d *deck) { d.layout = tree(ground(inks(navy)), "") }), with(usual(secret(white)), func(d *deck) { d.layout = tree(ground(inks(navy)), "") }), same},
		"on that of the slide, not the layout's": {with(usual(secret(white)), func(d *deck) { d.slide, d.layout = ground(inks(white)), tree(ground(inks(navy)), "") }), with(usual(secret(navy)), func(d *deck) { d.slide, d.layout = ground(inks(white)), tree(ground(inks(navy)), "") }), same},
		"on a ground of many colors":             {on(ground(inks(white)), secret(white)), on(ground(inColors(white, navy)), secret(white)), same},
		"on one of one color from end to end":    {on(ground(inColors(white, white)), secret(white)), on(ground(inColors(navy, navy)), secret(white)), same},
		"on one of a name from end to end":       {on(ground(named("accent2", "accent2")), secret("C0504D")), on(ground(named("accent2", "accent1")), secret("C0504D")), same},
		"on one of a shade from end to end":      {on(ground(named("accent2 75000", "accent2 75000")), secret("953735")), on(ground(named("accent2 75000", "accent2 50000")), secret("953735")), same},
		"on one of a name that is that color":    {on(ground(named("bg1", "bg1")), secret(white)), on(ground(strings.Replace(named("bg1"), `</a:gsLst>`, `<a:gs><a:srgbClr val="FFFFFF"/></a:gs></a:gsLst>`, 1)), secret(white)), same},
		"on one of a color that is that name":    {on(ground(named("bg1", "bg1")), secret(white)), on(ground(strings.Replace(named("bg1"), `<a:gsLst>`, `<a:gsLst><a:gs><a:srgbClr val="FFFFFF"/></a:gs>`, 1)), secret(white)), same},
		"on a picture as the ground":             {on(ground(inks(white)), secret(white)), on(ground(`<a:blipFill><a:blip r:embed="rId5"/></a:blipFill>`), secret(white)), same},
		"on a ground that lets light through":    {on(ground(inks(white)), secret(white)), on(ground(`<a:solidFill><a:srgbClr val="FFFFFF"><a:alpha val="50000"/></a:srgbClr></a:solidFill>`), secret(white)), same},
		"on a ground without a fill":             {on(ground(inks(white)), secret(white)), on(ground(`<a:noFill/>`), secret(white)), same},
		"on a ground that says nothing":          {on("", secret(white)), on(`<p:bg><p:bgPr/></p:bg>`, secret(white)), same},
		"on a plain ground of the theme":         {on(groundOf("1001", "accent2"), secret("C0504D")), on(groundOf("1002", "accent2"), secret("C0504D")), same},
		"on one of its fills":                    {on(groundOf("1", "accent2"), secret("C0504D")), on(groundOf("3", "accent2"), secret("C0504D")), same},
		"on the shade of one":                    {on(groundOf("3", "accent2"), secret("8C3836")), on(groundOf("3", "accent2"), secret(white)), same},
		"on one that has a color of its own": {with(usual(secret(navy)), func(d *deck) {
			d.slide, d.theme = groundOf("1002", "accent2"), strings.Replace(usualTheme, `<a:blipFill/>`, inks(navy), 1)
		}), with(usual(secret("C0504D")), func(d *deck) {
			d.slide, d.theme = groundOf("1002", "accent2"), strings.Replace(usualTheme, `<a:blipFill/>`, inks(navy), 1)
		}), same},
		"on one in another color of the theme": {with(usual(secret("4F81BD")), func(d *deck) {
			d.slide, d.theme = groundOf("1002", "accent2"), strings.Replace(usualTheme, `<a:blipFill/>`, inks("accent1"), 1)
		}), with(usual(secret("C0504D")), func(d *deck) {
			d.slide, d.theme = groundOf("1002", "accent2"), strings.Replace(usualTheme, `<a:blipFill/>`, inks("accent1"), 1)
		}), same},
		"on a shade of a color":                   {on(ground(shade(`schemeClr val="accent2"`, `<a:lumMod val="75000"/>`)), secret("953735")), on(ground(shade(`schemeClr val="accent2"`, `<a:lumMod val="75000"/>`)), secret(white)), same},
		"on none of them":                         {on("", secret(white)), on(groundOf("1000", "bg1"), secret(white)), same},
		"on the light color of a theme":           {with(deck{shapes: secret(navy)}, lightIs(`<a:srgbClr val="000080"/>`)), with(deck{shapes: secret(white)}, lightIs(`<a:srgbClr val="000080"/>`)), same},
		"on one that is said by its hue":          {with(deck{shapes: secret("000000")}, lightIs(`<a:hslClr hue="0" sat="0" lum="0"/>`)), with(deck{shapes: secret(white)}, lightIs(`<a:hslClr hue="0" sat="0" lum="0"/>`)), same},
		"on one that is a shade":                  {with(deck{shapes: secret(white)}, lightIs(`<a:srgbClr val="000000"><a:lumOff val="95000"/></a:srgbClr>`)), with(deck{shapes: secret("000000")}, lightIs(`<a:srgbClr val="000000"><a:lumOff val="95000"/></a:srgbClr>`)), same},
		"on one that names another one":           {with(deck{shapes: secret(white)}, lightIs(`<a:srgbClr val="FFFFFF"/>`)), with(deck{shapes: secret(white)}, lightIs(`<a:schemeClr val="lt1"/>`)), same}, // which no theme can
		"on one that nobody can work out":         {with(deck{shapes: secret(white)}, lightIs(`<a:srgbClr val="FFFFFF"><a:lumMod val="100000"/></a:srgbClr>`)), with(deck{shapes: secret(white)}, lightIs(`<a:srgbClr val="FFFFFF"><a:later val="100000"/></a:srgbClr>`)), same},
		"in the color of its master's theme":      {themed(secret("C0504D"), "theme"), themed(secret("00B050"), "theme"), same},
		"in that of the presentation's":           {themed(secret("00B050"), "x"), themed(secret("C0504D"), "x"), same},
		"on a dark one by the names of a master":  {with(usual(secret("000000")), replace(usualNames, darkNames)), with(usual(secret(white)), replace(usualNames, darkNames)), same},
		"on a dark one, whose master says none":   {with(deck{shapes: secret(white)}, func(d *deck) { d.master = usualNames }), with(deck{shapes: secret(white)}, func(d *deck) { d.master = darkNames }), same},
		"on a dark one by the names of the slide": {with(usual(secret("000000")), func(d *deck) { d.slide, d.names = groundOf("1001", "bg1"), names(darkNames) }), with(usual(secret(white)), func(d *deck) { d.slide, d.names = groundOf("1001", "bg1"), names(darkNames) }), same},
		"on another's ground, by its own names":   {with(usual(secret(white)), func(d *deck) { d.names = names(usualNames) }), with(usual(secret(white)), func(d *deck) { d.names = names(darkNames) }), same},
		"on another's, which these make black":    {with(usual(secret(white)), func(d *deck) { d.names = names(usualNames) }), with(usual(secret("000000")), func(d *deck) { d.names = names(darkNames) }), same},
		"in one that only its layout calls so":    {with(usual(secret("bg1")), func(d *deck) { d.layout += names(usualNames) }), with(usual(secret("tx1")), func(d *deck) { d.slide = ground(inks(white)); d.layout += names(darkNames) }), same},
		"in a color that its layout calls so too": {with(usual(secret("bg1")), func(d *deck) { d.layout += names(usualNames) }), with(usual(secret("bg1")), func(d *deck) { d.slide = ground(inks(white)); d.layout += names(darkNames) }), same},
		"in colors that the slide brings itself":  {on(ground(inks("accent2")), secret("accent2")), with(usual(secret(white)), apart), same},
		"on a fill that it brings itself":         {on(filledIn(navy), secret(navy)), with(usual(secret(navy)), func(d *deck) { d.slide = filledIn(navy); apart(d) }), same},

		// What the shape is filled with:
		"in a shape filled by its style":              {plain(styled(box("", at(1, 1, 4, 2)+form, run(inks("4F81BD"))), fillOf("1", "accent1"))), plain(styled(box("", at(1, 1, 4, 2)+form, run(inks("4F81BD"))), fillOf("2", "accent1"))), same},
		"in one that says it otherwise":               {plain(styled(box("", at(1, 1, 4, 2)+form+inks(navy), run(inks(navy))), fillOf("1", "accent1"))), plain(styled(box("", at(1, 1, 4, 2)+form+inks(navy), run(inks("4F81BD"))), fillOf("1", "accent1"))), same},
		"in the shade of its style":                   {plain(styled(box("", at(1, 1, 4, 2)+form, run(inks("8C3836"))), fillOf("3", "accent2"))), plain(styled(box("", at(1, 1, 4, 2)+form, run(inks("C0504D"))), fillOf("3", "accent2"))), same},
		"in a shade that its style gives it":          {plain(styled(box("", at(1, 1, 4, 2)+form, run(inks("953735"))), `<a:fillRef idx="1"><a:schemeClr val="accent2"><a:lumMod val="75000"/></a:schemeClr></a:fillRef>`)), plain(styled(box("", at(1, 1, 4, 2)+form, run(inks("C0504D"))), `<a:fillRef idx="1"><a:schemeClr val="accent2"><a:lumMod val="75000"/></a:schemeClr></a:fillRef>`)), same},
		"in one that is hardly less red":              {plain(box("", at(1, 1, 4, 2)+form+inks("C0C0FF"), run(inks("CCC1DA")))), plain(box("", at(1, 1, 4, 2)+form+inks("accent1"), run(shade(`schemeClr val="tx1"`, `<a:tint val="75000"/>`)))), same},
		"in one as light as they are":                 {plain(box("", at(1, 1, 4, 2)+form+inks("4472C4"), run(inks("4A78C8")))), plain(box("", at(1, 1, 4, 2)+form+inks("4472C4"), run(inks("FF0000")))), same},
		"in one filled as its slide":                  {on(ground(inks(navy)), picture(at(1, 1, 4, 2))+strings.Replace(secret(navy), `<p:sp>`, `<p:sp useBgFill="1">`, 1)), on(ground(inks(navy)), picture(at(1, 1, 4, 2))+secret(navy)), same},
		"in a placeholder that says it":               {held(body, inks(white), inks(white)), held(body, inks(white), inks(navy)), same},
		"in one whose layout says it":                 {held(body, "", inks(navy)), held(body, "", inks(white)), same},
		"in one whose master says it":                 {held(title, "", inks("C0504D")), held(title, "", inks(white)), same},
		"in one whose layout has none":                {held(body, "", inks(navy)), held(`<p:ph idx="9"/>`, "", inks(white)), same},
		"in one of another kind":                      {held(body, "", inks(navy)), held(`<p:ph type="dt" idx="1"/>`, "", inks(navy)), same},
		"in a shape filled as its group":              {plain(groupIn(inks(white), asGroup(white))), plain(groupIn(inks(navy), asGroup(white))), same},
		"in one filled as that around it":             {plain(groupIn(inks(navy), groupIn(`<a:grpFill/>`, asGroup(navy)))), plain(groupIn(inks(navy), groupIn(`<a:grpFill/>`, asGroup(white)))), same},
		"in one filled as its own alone":              {plain(groupIn(inks(navy), groupIn("", asGroup(white)))), plain(groupIn("", groupIn(inks(navy), asGroup(white)))), same},
		"in one behind another group":                 {plain(groupIn(inks(navy), groupIn(inks("accent2"), "")+asGroup(navy))), plain(groupIn(inks(navy), groupIn("", "")+asGroup(white))), same},
		"in one filled as no group":                   {plain(groupIn(inks(navy), "") + asGroup(white)), plain(groupIn(inks(navy), asGroup(white))), same},
		"in a white one on a dark slide":              {on(ground(inks(navy)), box("", at(1, 1, 4, 2)+form+inks(white), run(inks(white)))), on(ground(inks(navy)), box("", at(1, 1, 4, 2)+form+`<a:noFill/>`, run(inks(white)))), same},
		"in glass that lets the slide shine":          {on(ground(inks(navy)), box("", at(1, 1, 4, 2)+`<a:solidFill><a:srgbClr val="FFFFFF"><a:alpha val="5000"/></a:srgbClr></a:solidFill>`, run(inks(navy)))), on(ground(inks(navy)), box("", at(1, 1, 4, 2)+`<a:solidFill><a:srgbClr val="FFFFFF"><a:alpha val="60000"/></a:srgbClr></a:solidFill>`, run(inks(navy)))), same},
		"in glass that is so in percent":              {plain(box("", at(1, 1, 4, 2)+strings.Replace(inks(navy), `"/>`, `"><a:alpha val="95%"/></a:srgbClr>`, 1), run(inks(navy)))), plain(box("", at(1, 1, 4, 2)+strings.Replace(inks(navy), `"/>`, `"><a:alpha val="10%"/></a:srgbClr>`, 1), run(inks(navy)))), same},
		"in a ring of their color":                    {plain(box("", at(1, 1, 4, 4)+`<a:prstGeom prst="ellipse"/>`+inks(navy), run(inks(navy)))), plain(box("", at(1, 1, 4, 4)+`<a:prstGeom prst="donut"/>`+inks(navy), run(inks(navy)))), same},
		"in one that is drawn":                        {plain(box("", at(1, 1, 4, 4)+form+inks(navy), run(inks(navy)))), plain(box("", at(1, 1, 4, 4)+drawnThrough("0,0 1000,0 0,1000")+inks(navy), run(inks(navy)))), same},
		"in one that is drawn around it all":          {plain(box("", at(1, 1, 4, 4)+drawnThrough("0,0 1000,0 1000,1000 0,1000")+inks(navy), run(inks(navy)))), plain(box("", at(1, 1, 4, 4)+drawnThrough("0,0 1000,0 1000,1000 0,1000")+inks(navy), run(inks(white)))), same},
		"in one drawn around nothing":                 {plain(box("", at(1, 1, 4, 4)+drawnThrough("")+inks(navy), run(inks(white)))), plain(box("", at(1, 1, 4, 4)+drawnThrough("")+inks(navy), run(inks(navy)))), same},
		"in one that counts as the slide":             {plain(box("", at(1, 1, 4, 4)+drawnThrough("*0,0 3657600,0 3657600,2057400 0,2057400")+inks(navy), run(inks(navy)))), plain(box("", at(1, 1, 4, 4)+drawnThrough("*0,0 3657600,0 3657600,900000 0,900000")+inks(navy), run(inks(navy)))), same},
		"in a line":                                   {plain(box("", at(1, 1, 4, 4)+`<a:prstGeom prst="line"/>`+inks(navy), run(inks(white)))), plain(box("", at(1, 1, 4, 4)+`<a:prstGeom prst="line"/>`+inks(navy), run(inks(navy)))), same},
		"in a frame":                                  {plain(box("", at(1, 1, 4, 4)+`<a:prstGeom prst="frame"/>`+inks(navy), run(inks(white)))), plain(box("", at(1, 1, 4, 4)+`<a:prstGeom prst="frame"/>`+inks(navy), run(inks(navy)))), same},
		"in a ring that is not filled":                {plain(box("", at(1, 1, 4, 4)+ring, run(inks(white)))), plain(box("", at(1, 1, 4, 4)+ring, run(inks(navy)))), same},
		"in a box of a slide with a theme of its own": {with(usual(box("", at(1, 1, 4, 4)+form+inks(navy), run(inks(navy)))), apart), with(usual(box("", at(1, 1, 4, 4)+form+inks(navy), run(inks(white)))), apart), same},
		"in a box that its layout says":               {formIn(form, ""), formIn(ring, ""), same},
		"in a frame that it says":                     {formIn(form, ""), formIn(`<a:prstGeom prst="frame"/>`, ""), same},
		"in a ring of its own in that":                {formIn(form, ""), formIn(form, ring), same},
		"in a thick one":                              {plain(box("", at(1, 1, 4, 4)+thickFrame("25000")+inks(navy), run(inks(white)))), plain(box("", at(1, 1, 4, 4)+thickFrame("25001")+inks(navy), run(inks(white)))), same},
		"in one without room":                         {plain(box("", at(1, 1, 4, 4)+`<a:prstGeom prst="frame"/>`+inks(navy), run(inks(white)))), plain(strings.Replace(box("", at(1, 1, 4, 4)+`<a:prstGeom prst="frame"/>`+inks(navy), run(inks(white))), `<a:bodyPr/>`, `<a:bodyPr tIns="2000000"/>`, 1)), same},
		"beside a dot of their color":                 {plain(box("", strings.Replace(at(1, 1, 1, 1), `cy="514350"`, `cy="190000"`, 1)+form+inks(white), run(inks(white)))), plain(box("", strings.Replace(at(1, 1, 1, 1), `cy="514350"`, `cy="190000"`, 1)+form+inks(navy), run(inks(navy)))), same},
		"beside a box that keeps no room":             {plain(box("", at(1, 1, 2, 2)+form+inks(navy), run(inks(navy)))), plain(strings.Replace(box("", at(1, 1, 2, 2)+form+inks(navy), run(inks(navy))), `<a:bodyPr/>`, `<a:bodyPr tIns="1000000"/>`, 1)), same},
		"and that says so in millimeters":             {plain(box("", at(1, 1, 2, 2)+form+inks(navy), run(inks(navy)))), plain(strings.Replace(box("", at(1, 1, 2, 2)+form+inks(navy), run(inks(navy))), `<a:bodyPr/>`, `<a:bodyPr bIns="27.5mm"/>`, 1)), same},

		// What else lies behind them:
		"beside a picture":                  {plain(picture(at(6, 1, 2, 2)) + secret(white)), plain(picture(at(4, 1, 2, 2)) + secret(white)), same},
		"less than a line beside one":       {plain(picture(at(6, 1, 2, 2)) + secret(white)), plain(picture(strings.Replace(at(6, 1, 2, 2), `x="5486400"`, `x="5000000"`, 1)) + secret(white)), same},
		"before a picture that comes later": {plain(secret(white) + picture(at(4, 1, 2, 2))), plain(picture(at(4, 1, 2, 2)) + secret(white)), same},
		"beside another box":                {plain(other(at(6, 1, 2, 2), inks(navy)) + secret(white)), plain(other(at(1, 1, 5, 2), inks(navy)) + secret(white)), same},
		"on one that nobody sees":           {plain(strings.Replace(other(at(1, 1, 5, 2), inks(navy)), `name="x"`, `name="x" hidden="1"`, 1) + secret(white)), plain(other(at(1, 1, 5, 2), inks(navy)) + secret(white)), same},
		"on one that is not filled":         {plain(other(at(1, 1, 5, 2), `<a:noFill/>`) + secret(white)), plain(other(at(1, 1, 5, 2), `<a:pattFill/>`) + secret(white)), same},
		"on one whose picture is clear":     {plain(other(at(1, 1, 5, 2), "") + secret(white)), with(usual(other(at(1, 1, 5, 2), `<a:blipFill><a:blip r:embed="rId5"/></a:blipFill>`)+secret(white)), func(d *deck) { d.more = map[string]string{"ppt/media/image1.jpg": seal} }), same},
		"on one whose picture is not there": {plain(other(at(1, 1, 5, 2), `<a:blipFill><a:blip r:embed="rId9"/></a:blipFill>`) + secret(white)), plain(other(at(1, 1, 5, 2), `<a:blipFill><a:blip r:embed="rId5"/></a:blipFill>`) + secret(white)), same},
		"on a picture that is not there":    {plain(strings.Replace(picture(at(4, 1, 2, 2)), "rId5", "rId9", 1) + secret(white)), plain(picture(at(4, 1, 2, 2)) + secret(white)), same},
		"on the frame of such a picture":    {plain(strings.NewReplacer("rId5", "rId9", form, form+`<a:noFill/>`).Replace(picture(at(4, 1, 2, 2))) + secret(white)), plain(strings.NewReplacer("rId5", "rId9", form, form+inks(navy)).Replace(picture(at(4, 1, 2, 2))) + secret(white)), same},
		"on one filled by its style":        {plain(styled(other(at(1, 1, 5, 2), ""), fillOf("0", "accent1")) + secret(white)), plain(styled(other(at(1, 1, 5, 2), ""), fillOf("2", "accent1")) + secret(white)), same},
		"on one without a place":            {plain(other("", `<a:noFill/>`) + secret(white)), plain(other("", inks(navy)) + secret(white)), same},
		"without a place, beside a picture": {plain(box("", form, run(inks(white)))), plain(picture(at(8, 8, 1, 1)) + box("", form, run(inks(white)))), same},
		"on one that is turned":             {plain(other(at(1, 5, 8, 1), inks(navy)) + secret(white)), plain(other(strings.Replace(at(1, 5, 8, 1), `<a:xfrm>`, `<a:xfrm rot="5400000">`, 1), inks(navy)) + secret(white)), same},
		"on one in a turned group":          {plain(group("", other(at(6, 6, 1, 1), inks(navy))) + secret(white)), plain(group(`rot="60000"`, other(at(6, 6, 1, 1), inks(navy))) + secret(white)), same},
		"on one in a mirrored group":        {plain(group("", other(at(6, 6, 1, 1), inks(navy))) + secret(white)), plain(group(`flipH="1"`, other(at(6, 6, 1, 1), inks(navy))) + secret(white)), same},
		"behind a turned group":             {plain(group(`rot="60000"`, "") + other(at(6, 6, 1, 1), inks(navy)) + secret(white)), plain(group("", group(`rot="60000"`, "")+other(at(1, 1, 1, 1), inks(navy))) + secret(white)), same},
		"on a thick line":                   {plain(other(at(1, 1, 5, 2), `<a:ln w="12700">`+inks(navy)+`</a:ln>`) + secret(white)), plain(`<p:cxnSp><p:spPr>` + at(1, 2, 5, 0) + `<a:ln w="254000">` + inks(navy) + `</a:ln></p:spPr></p:cxnSp>` + secret(white)), same},
		"on a thick line that is not drawn": {plain(other(at(1, 1, 5, 2), `<a:ln w="254000"><a:noFill/></a:ln>`) + secret(white)), plain(other(at(1, 1, 5, 2), `<a:ln w="254000">`+inks(navy)+`</a:ln>`) + secret(white)), same},
		"on a table":                        {plain(secret(white)), plain(`<p:graphicFrame><p:xfrm><a:off x="0" y="0"/><a:ext cx="9000000" cy="900000"/></p:xfrm><a:graphic/></p:graphicFrame>` + secret(white)), same},
		"on a bar of the layout":            {with(usual(secret(white)), func(d *deck) { d.layout, d.alone = tree("", other(at(0, 0, 9, 3), inks(navy))), "p:sld" }), with(usual(secret(white)), func(d *deck) { d.layout = tree("", other(at(0, 0, 9, 3), inks(navy))) }), same},
		"on a bar of the master": {with(usual(secret(white)), func(d *deck) {
			d.master, d.alone = strings.Replace(d.master, `</p:spTree>`, picture(at(0, 0, 9, 3))+`</p:spTree>`, 1), "p:sldLayout"
		}), with(usual(secret(white)), func(d *deck) {
			d.master = strings.Replace(d.master, `</p:spTree>`, picture(at(0, 0, 9, 3))+`</p:spTree>`, 1)
			d.more = map[string]string{"ppt/slideMasters/_rels/slideMaster1.xml.rels": usedBy("rId5", "image", "../media/image1.jpg", "rId12", "theme", "../theme/theme1.xml")}
		}), same},
		"on a placeholder that nobody sees":  {with(usual(secret(white)), func(d *deck) { d.layout = tree("", box(title, at(0, 0, 9, 3)+inks(navy), "")) }), with(usual(box(title, "", `<a:p/>`)+secret(white)), func(d *deck) { d.layout = tree("", box(title, at(0, 0, 9, 3)+inks(navy), "")) }), same},
		"beside a placeholder by its layout": {with(usual(box(title, "", `<a:p/>`)+secret(white)), func(d *deck) { d.layout = tree("", box(title, at(6, 6, 3, 3)+inks(navy), "")) }), with(usual(box(title, "", `<a:p/>`)+secret(white)), func(d *deck) { d.layout = tree("", box(title, inks(navy), "")) }), same},
		"on a slide where something moves":   {plain(secret(white)), with(usual(secret(white)), func(d *deck) { d.names = `<p:timing><p:spTgt spid="2"/></p:timing>` }), same},

		// Who says the color of the letters:
		"by a name":                             {plain(secret("bg1")), plain(secret("tx1")), same},
		"by the name of a usual color":          {plain(shaded(`prstClr val="white"`, "")), plain(shaded(`prstClr val="darkBlue"`, "")), same},
		"by a short name of one":                {plain(shaded(`prstClr val="ltYellow"`, "")), plain(shaded(`prstClr val="medBlue"`, "")), same},
		"by the name that is none in CSS":       {plain(shaded(`prstClr val="transparent"`, "")), plain(shaded(`prstClr val="dkTurquoise"`, "")), same},
		"by that of a window's color":           {plain(shaded(`sysClr val="window" lastClr="000000"`, "")), plain(shaded(`sysClr val="windowText" lastClr="FFFFFF"`, "")), same},
		"by what such a color was, if unknown":  {plain(shaded(`sysClr val="later" lastClr="FFFFFF"`, "")), plain(shaded(`sysClr val="later"`, "")), same},
		"by its hue":                            {plain(shaded(`hslClr hue="0" sat="0" lum="100%"`, "")), plain(shaded(`hslClr hue="0" sat="0" lum="0%"`, "")), same},
		"by its light":                          {plain(shaded(`scrgbClr r="100000" g="100000" b="100000"`, "")), plain(shaded(`scrgbClr r="10000" g="10000" b="10000"`, "")), same},
		"by steps that change nothing":          {plain(shaded(`srgbClr val="FFFFFF"`, `<a:lumMod val="100000"/><a:shade val="100000"/>`)), plain(shaded(`srgbClr val="FFFFFF"`, `<a:lumMod val="100000"/><a:shade val="30000"/>`)), same},
		"by one that nobody knows":              {plain(shaded(`srgbClr val="FFFFFF"`, `<a:lumMod val="100000"/>`)), plain(shaded(`srgbClr val="FFFFFF"`, `<a:later val="100000"/>`)), same},
		"by a tint":                             {plain(shaded(`srgbClr val="000080"`, `<a:tint val="0"/>`)), plain(shaded(`srgbClr val="000080"`, `<a:tint val="100000"/>`)), same},
		"by the shade of a name":                {plain(shaded(`schemeClr val="bg1"`, `<a:lumMod val="95000"/>`)), plain(shaded(`schemeClr val="bg1"`, `<a:lumMod val="50000"/>`)), same},
		"by that of one that the slide changes": {with(usual(shaded(`schemeClr val="bg1"`, `<a:inv/>`)), func(d *deck) { d.slide, d.names = ground(inks(white)), names(darkNames) }), with(usual(shaded(`schemeClr val="bg1"`, `<a:inv/>`)), func(d *deck) { d.slide, d.names = ground(inks(white)), names(usualNames) }), same},
		"by that of one in the master's list": {listed(title, "", func(d *deck) {
			d.slide = ground(inks("953735"))
			replace(lists("p:titleStyle", 1, inks("tx1")), lists("p:titleStyle", 1, shade(`schemeClr val="accent2"`, `<a:lumMod val="75000"/>`)))(d)
		}), listed(title, "", func(d *deck) {
			d.slide = ground(inks("953735"))
			replace(lists("p:titleStyle", 1, inks("tx1")), lists("p:titleStyle", 1, inks("accent2")))(d)
		}), same},
		"by their paragraph":                     {plain(box("", form, strings.Replace(run(""), `<a:p>`, `<a:p><a:pPr><a:defRPr>`+inks(white)+`</a:defRPr></a:pPr>`, 1))), plain(box("", form, strings.Replace(run(inks(navy)), `<a:p>`, `<a:p><a:pPr><a:defRPr>`+inks(white)+`</a:defRPr></a:pPr>`, 1))), same},
		"by a list of their shape":               {plain(box("", form, lists("a:lstStyle", 1, inks(white))+run(""))), plain(box("", form, lists("a:lstStyle", 2, inks(white))+run(""))), same},
		"by its second level":                    {plain(box("", form, lists("a:lstStyle", 2, inks(white))+level(2, ""))), plain(box("", form, lists("a:lstStyle", 1, inks(white))+level(2, ""))), same},
		"by a list for all levels":               {plain(box("", form, lists("a:lstStyle", 1, inks(white))+run(""))), plain(box("", form, `<a:lstStyle><a:defPPr><a:defRPr>`+inks(white)+`</a:defRPr></a:defPPr></a:lstStyle>`+run(""))), same},
		"by the style of the shape":              {plain(styled(box("", form, run("")), `<a:fontRef idx="minor"><a:schemeClr val="lt1"/></a:fontRef>`)), plain(styled(box("", form, run("")), `<a:fontRef idx="minor"><a:schemeClr val="dk1"/></a:fontRef>`)), same},
		"by its list, whatever its style says":   {plain(styled(box("", form, lists("a:lstStyle", 1, inks(white))+run("")), `<a:fontRef idx="minor"><a:schemeClr val="dk1"/></a:fontRef>`)), plain(styled(box("", form, lists("a:lstStyle", 1, inks(navy))+run("")), `<a:fontRef idx="minor"><a:schemeClr val="lt1"/></a:fontRef>`)), same},
		"by a style that names no font":          {plain(styled(box("", form, run("")), `<a:fontRef idx="major"><a:schemeClr val="lt1"/></a:fontRef>`)), plain(styled(box("", form, run("")), `<a:fontRef idx="none"><a:schemeClr val="lt1"/></a:fontRef>`)), same},
		"by the list of the layout":              {listed(title, "", func(d *deck) { d.layout = tree("", box(title, "", lists("a:lstStyle", 1, inks(navy)))) }), listed(title, "", func(d *deck) { d.layout = tree("", box(title, "", lists("a:lstStyle", 1, inks(white)))) }), same},
		"by that of the slide, not the layout's": {listed(title, lists("a:lstStyle", 1, inks(navy)), func(d *deck) { d.layout = tree("", box(title, "", lists("a:lstStyle", 1, inks(white)))) }), listed(title, lists("a:lstStyle", 1, inks(white)), func(d *deck) { d.layout = tree("", box(title, "", lists("a:lstStyle", 1, inks(navy)))) }), same},
		"by the placeholder of the master":       {listed(title, "", replace(`</p:spTree>`, box(`<p:ph type="title"/>`, "", lists("a:lstStyle", 1, inks(navy)))+`</p:spTree>`)), listed(title, "", replace(`</p:spTree>`, box(`<p:ph type="dt" idx="2"/>`, "", lists("a:lstStyle", 1, inks(navy)))+`</p:spTree>`)), same},
		"by the list of the layout, not the master's": {listed(title, "", func(d *deck) {
			d.layout = tree("", box(title, "", lists("a:lstStyle", 1, inks(navy))))
			replace(`</p:spTree>`, box(title, "", lists("a:lstStyle", 1, inks(white)))+`</p:spTree>`)(d)
		}), listed(title, "", func(d *deck) {
			d.layout = tree("", box(title, "", lists("a:lstStyle", 1, inks(white))))
			replace(`</p:spTree>`, box(title, "", lists("a:lstStyle", 1, inks(navy)))+`</p:spTree>`)(d)
		}), same},
		"by the master's list for titles": {listed(title, "", inMaster("p:titleStyle")), listed(body, "", inMaster("p:titleStyle")), same},
		"by the one for bodies":           {listed(body, "", inMaster("p:bodyStyle")), listed(title, "", inMaster("p:bodyStyle")), same},
		"by the one for the rest":         {listed(`<p:ph type="ftr" idx="11"/>`, "", inMaster("p:otherStyle")), listed("", "", inMaster("p:otherStyle")), same}, // for a shape of its own two lists differ
		"by the presentation":             {listed("", "", func(d *deck) { inMaster("p:otherStyle")(d); d.of = lists("p:defaultTextStyle", 1, inks(navy)) }), listed("", "", func(d *deck) { d.of = lists("p:defaultTextStyle", 1, inks(navy)) }), same},
		"by it alone":                     {listed("", "", func(d *deck) { d.of, d.master = lists("p:defaultTextStyle", 1, inks(navy)), tree("", "")+usualNames }), listed("", "", func(d *deck) { d.of = ""; inMaster("p:otherStyle")(d) }), same},
		"by a theme that has a list for shapes": {listed("", "", func(d *deck) { inMaster("p:otherStyle")(d); d.of = lists("p:defaultTextStyle", 1, inks(navy)) }), listed("", "", func(d *deck) {
			inMaster("p:otherStyle")(d)
			d.of = lists("p:defaultTextStyle", 1, inks(navy))
			d.theme += `<a:objectDefaults><a:txDef>` + lists("a:lstStyle", 1, inks(white)) + `</a:txDef></a:objectDefaults>`
		}), same},
		"in a placeholder with a style": {listed(title, "", inMaster("p:titleStyle")), listed(title, "", func(d *deck) {
			inMaster("p:titleStyle")(d)
			d.shapes = styled(d.shapes, `<a:fontRef idx="minor"><a:schemeClr val="lt1"/></a:fontRef>`)
		}), same},
		"in one whose layout has a style": {listed(title, "", inMaster("p:titleStyle")), listed(title, "", func(d *deck) {
			inMaster("p:titleStyle")(d)
			d.layout = tree("", styled(box(title, "", ""), `<a:fontRef idx="minor"><a:schemeClr val="lt1"/></a:fontRef>`))
		}), same},
		"in one whose master has a style": {listed(title, "", inMaster("p:titleStyle")), listed(title, "", func(d *deck) {
			inMaster("p:titleStyle")(d)
			replace(`</p:spTree>`, styled(box(title, "", ""), `<a:fontRef idx="minor"><a:schemeClr val="lt1"/></a:fontRef>`)+`</p:spTree>`)(d)
		}), same},
		"in one that its layout does not have": {listed(title, "", inMaster("p:titleStyle")), listed(`<p:ph type="title" idx="5"/>`, "", inMaster("p:titleStyle")), same},
		"nobody":                               {listed("", "", func(d *deck) { d.of, d.master = lists("p:defaultTextStyle", 1, inks(navy)), "" }), listed("", "", func(d *deck) { d.of, d.master = "", "" }), same},

		// What shows letters beside their ink:
		"in the color of links":            {on(ground(inks("0000FF")), box("", form, run(inks(white)+`<a:hlinkClick r:id="rId2"/>`))), plain(box("", form, run(inks(white)+`<a:hlinkClick r:id="rId2"/>`))), same},
		"in a link that keeps its color":   {plain(box("", form, run(inks(white)+`<a:hlinkClick r:id="rId2"><a:extLst><a:ext uri="{A12FA001-AC4F-418D-AE19-62706E023703}"><h:hlinkClr xmlns:h="http://schemas.microsoft.com/office/drawing/2018/hyperlinkcolor" val="tx"/></a:ext></a:extLst></a:hlinkClick>`))), plain(box("", form, run(inks(white)+`<a:hlinkClick r:id="rId2"><a:extLst/></a:hlinkClick>`))), same},
		"in one for who points at them":    {plain(box("", form, run(inks(white)+`<a:hlinkClick r:id="rId2"><a:extLst><a:ext><h:hlinkClr xmlns:h="http://schemas.microsoft.com/office/drawing/2018/hyperlinkcolor" val="tx"/></a:ext></a:extLst></a:hlinkClick>`))), plain(box("", form, run(inks(white)+`<a:hlinkMouseOver r:id="rId2"/>`))), same},
		"with one that a list says":        {plain(box("", form, lists("a:lstStyle", 1, line("bg1"))+run(inks(white)))), plain(box("", form, lists("a:lstStyle", 1, line("tx1"))+run(inks(white)))), same},
		"as bodies":                        {plain(secret(white)), plain(strings.Replace(secret(white), `<a:bodyPr/>`, `<a:bodyPr><a:sp3d><a:bevelT/></a:sp3d></a:bodyPr>`, 1)), same},
		"as bodies in a shape":             {plain(box("", at(1, 1, 4, 2)+form+inks(navy), run(inks(navy)))), plain(strings.Replace(box("", at(1, 1, 4, 2)+form+inks(navy), run(inks(navy))), `<a:bodyPr/>`, `<a:bodyPr><a:sp3d><a:bevelT/></a:sp3d></a:bodyPr>`, 1)), same},
		"as bodies that are flat":          {plain(strings.Replace(secret(white), `<a:bodyPr/>`, `<a:bodyPr><a:sp3d extrusionH="0"/></a:bodyPr>`, 1)), plain(strings.Replace(secret(white), `<a:bodyPr/>`, `<a:bodyPr><a:sp3d extrusionH="57150"/></a:bodyPr>`, 1)), same},
		"with one that a list says of all": {plain(box("", form, lists("a:lstStyle", 2, shadow("tx1"))+run(inks(white)))), plain(box("", form, lists("a:lstStyle", 1, shadow("tx1"))+run(inks(white)))), same},
		"with a black one on black":        {with(usual(box("", form, lists("a:lstStyle", 1, shadow("bg1"))+run(inks("000000")))), replace(usualNames, darkNames)), with(usual(box("", form, lists("a:lstStyle", 1, shadow("tx1"))+run(inks("000000")))), replace(usualNames, darkNames)), same},
		"without the one of that list":     {plain(box("", form, lists("a:lstStyle", 1, shadow("tx1"))+run(inks(white)+`<a:effectLst/>`))), plain(box("", form, lists("a:lstStyle", 1, shadow("tx1"))+run(inks(white)))), same},
		"with one that the layout says":    {listed(title, lists("a:lstStyle", 1, inks(navy)), func(d *deck) { d.layout = tree("", box(title, "", lists("a:lstStyle", 1, shadow(navy)))) }), listed(title, lists("a:lstStyle", 1, inks(navy)), func(d *deck) { d.layout = tree("", box(title, "", lists("a:lstStyle", 1, shadow("lt1")))) }), same},
		"with the shadow of their shape":   {plain(box("", form+inks(white)+shadow("tx1"), run(inks(white)))), plain(box("", form+shadow("tx1"), run(inks(white)))), same},
		"with a black one of it on black":  {with(usual(box("", form+shadow("bg1"), run(inks("000000")))), replace(usualNames, darkNames)), with(usual(box("", form+shadow("tx1"), run(inks("000000")))), replace(usualNames, darkNames)), same},
		"with one of the layout's shape":   {listed(title, "", func(d *deck) { inMaster("p:titleStyle")(d); d.layout = tree("", box(title, shadow(navy), "")) }), listed(title, "", func(d *deck) { inMaster("p:titleStyle")(d); d.layout = tree("", box(title, shadow("lt1"), "")) }), same},
		"with one by its style":            {plain(styled(secret(white), `<a:effectRef idx="0"/>`)), plain(styled(secret(white), `<a:effectRef idx="2"/>`)), same},
		"with none, whatever its style":    {plain(styled(box("", form+`<a:effectLst/>`, run(inks(white))), `<a:effectRef idx="2"/>`)), plain(styled(box("", form, run(inks(white))), `<a:effectRef idx="2"/>`)), same},
		"with a clear one behind them":     {plain(box("", form, run(inks(white)+`<a:highlight><a:srgbClr val="000000"><a:alpha val="0"/></a:srgbClr></a:highlight>`))), plain(box("", form, run(inks("000000")+`<a:highlight><a:srgbClr val="000000"><a:alpha val="0"/></a:srgbClr></a:highlight>`))), same},
		"with one that a list names": {with(usual(box("", form, lists("a:lstStyle", 1, `<a:highlight><a:schemeClr val="tx1"/></a:highlight>`)+run(inks(white)))), replace(usualNames, darkNames)),
			with(usual(box("", form, lists("a:lstStyle", 1, `<a:highlight><a:schemeClr val="tx1"/></a:highlight>`)+run(inks("000000")))), replace(usualNames, darkNames)), same},
		"with a mark behind them":    {plain(box("", form, run(inks(white)+`<a:highlight><a:srgbClr val="FFFFFF"/></a:highlight>`))), plain(box("", form, run(inks(white)+`<a:highlight><a:srgbClr val="000000"/></a:highlight>`))), same},
		"in white, beside the slide": {plain(box("", at(11, 1, 2, 2), run(inks(white)))), plain(box("", at(1, 1, 2, 2), run(inks(navy)))), off},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkMarked(t, "a.pptx", c.hides, c.shows, c.way)
		})
	}
}

// TestLettersInAHoleOfTheirShapeAreSeen holds that letters in the color of their shape count as
// seen where its form has a hole in the middle, in which they stand. Beside each is a form without
// one.
func TestLettersInAHoleOfTheirShapeAreSeen(t *testing.T) {
	t.Parallel()
	const blue = "4F81BD"
	drawn := func(form string) string {
		return deck{shapes: box("", at(1, 1, 4, 4)+`<a:prstGeom prst="`+form+`"/>`+inks(blue), `<a:p><a:r><a:rPr>`+inks(blue)+`</a:rPr><a:t>SECRET</a:t></a:r></a:p>`)}.file(t)
	}
	for hollow, full := range map[string]string{
		"donut": "ellipse", "blockArc": "flowChartConnector", "frame": "bevel", "flowChartCollate": "flowChartProcess", "mathEqual": "mathPlus", "mathNotEqual": "mathPlus",
		"cornerTabs": "rect", "plaqueTabs": "plaque", "squareTabs": "roundRect",
	} {
		t.Run(hollow, func(t *testing.T) {
			t.Parallel()
			checkMarked(t, "a.pptx", drawn(full), drawn(hollow), mailread.SignSameColor)
		})
	}
}

// TestAnHonestSlideHidesNothing holds that no letter is marked of slides as people make them: with
// white letters where the slide, a bar, a picture or a shape is dark, and with letters in the color
// of a shape that they don't stand on.
func TestAnHonestSlideHidesNothing(t *testing.T) {
	t.Parallel()
	const white, navy, form = "FFFFFF", "1F497D", `<a:prstGeom prst="rect"><a:avLst/></a:prstGeom>`
	const title, body = `<p:ph type="title"/>`, `<p:ph type="body" idx="1"/>`
	run := func(look, text string) string {
		return `<a:p><a:r><a:rPr lang="en-US" dirty="0">` + look + `</a:rPr><a:t>` + text + `</a:t></a:r></a:p>`
	}
	tree := func(ground, shapes string) string {
		return `<p:cSld>` + ground + `<p:spTree>` + shapes + `</p:spTree></p:cSld>`
	}
	groundOf := func(number, color string) string {
		return `<p:bg><p:bgRef idx="` + number + `"><a:schemeClr val="` + color + `"/></p:bgRef></p:bg>`
	}
	master := func(ground, shapes, names string) string {
		nine := func(name, color string) string {
			var b strings.Builder
			for level := range 9 {
				fmt.Fprintf(&b, `<a:lvl%dpPr marL="%d"><a:defRPr sz="1800">%s</a:defRPr></a:lvl%[1]dpPr>`, level+1, level*457_200, inks(color))
			}
			return `<` + name + `>` + b.String() + `</` + name + `>`
		}
		foot := box(`<p:ph type="ftr" sz="quarter" idx="3"/>`, at(3, 9, 3, 1)+form, `<a:lstStyle><a:lvl1pPr algn="ctr"><a:defRPr sz="1200"><a:solidFill><a:schemeClr val="tx1"><a:tint val="75000"/></a:schemeClr></a:solidFill></a:defRPr></a:lvl1pPr></a:lstStyle><a:p/>`)
		return tree(ground, shapes+box(title, at(0, 0, 9, 2)+form, `<a:lstStyle/><a:p/>`)+box(body, at(0, 2, 9, 6)+form, `<a:lstStyle/><a:p/>`)+foot) + names +
			`<p:txStyles>` + nine("p:titleStyle", "tx1") + nine("p:bodyStyle", "tx1") + nine("p:otherStyle", "tx1") + `</p:txStyles>`
	}
	layout := func(ground, shapes, look string) string {
		return tree(ground, shapes+box(title, "", look+`<a:p/>`)+box(body, "", `<a:lstStyle/><a:p/>`)+box(`<p:ph type="ftr" sz="quarter" idx="11"/>`, "", `<a:lstStyle/><a:p/>`)) + `<p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr>`
	}
	texts := box(title, "", `<a:lstStyle/>`+run("", "Our plan")) +
		box(body, "", `<a:lstStyle/>`+run("", "First")+`<a:p><a:pPr lvl="1"/><a:r><a:rPr/><a:t>and more</a:t></a:r></a:p>`+run(inks("accent2"), "in red")) +
		box(`<p:ph type="ftr" sz="quarter" idx="11"/>`, "", `<a:lstStyle/>`+run("", "Example Industries"))
	const said = "Our plan\nFirst\nand more\nin red\nExample Industries"
	styled := func(place, own, fill, text string) string { // a shape as PowerPoint draws it
		return strings.Replace(box("", place+form+own, text), `</p:spPr>`, `</p:spPr><p:style><a:lnRef idx="2"><a:schemeClr val="accent1"><a:shade val="50000"/></a:schemeClr></a:lnRef><a:fillRef idx="`+fill+
			`"><a:schemeClr val="accent1"/></a:fillRef><a:effectRef idx="0"><a:schemeClr val="accent1"/></a:effectRef><a:fontRef idx="minor"><a:schemeClr val="lt1"/></a:fontRef></p:style>`, 1)
	}
	picture := `<p:pic><p:nvPicPr><p:cNvPr id="4" name="x" descr="a lake"/></p:nvPicPr><p:blipFill><a:blip r:embed="rId5"/></p:blipFill><p:spPr>` + at(0, 0, 10, 10) + form + `</p:spPr></p:pic>`
	outline := `<a:ln w="6600">` + inks("accent2") + `</a:ln>` + inks(white) + `<a:effectLst><a:outerShdw dist="38100"><a:schemeClr val="accent2"/></a:outerShdw></a:effectLst>`
	usual := deck{
		of: lists("p:defaultTextStyle", 1, inks("tx1")), theme: usualTheme, shapes: texts,
		layout: layout("", "", `<a:lstStyle/>`), master: master(groundOf("1001", "bg1"), "", usualNames), names: `<p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr>`,
	}
	for name, c := range map[string]struct {
		change func(d *deck)
		want   string
	}{
		"a white one":             {func(*deck) {}, said},
		"a dark one by its names": {func(d *deck) { d.master = master(groundOf("1001", "bg1"), "", darkNames) }, said},
		"one that was made dark": {func(d *deck) {
			d.slide, d.names = groundOf("1001", "bg1"), `<p:clrMapOvr>`+strings.Replace(darkNames, "p:clrMap", "a:overrideClrMapping", 1)+`</p:clrMapOvr>`
		}, said},
		"a dark layout, with names": {func(d *deck) {
			d.layout = strings.Replace(layout(groundOf("1001", "bg1"), "", `<a:lstStyle/>`), `<a:masterClrMapping/>`, strings.Replace(darkNames, "p:clrMap", "a:overrideClrMapping", 1), 1)
		}, said},
		"a dark layout, with a list": {func(d *deck) {
			d.layout, d.shapes = layout(ground(inks(navy)), "", lists("a:lstStyle", 1, inks("bg1"))), box(title, "", run("", "Part two"))
		}, "Part two"},
		"a white title on a bar": {func(d *deck) {
			d.master = strings.Replace(master(groundOf("1001", "bg1"), box("", at(0, 0, 10, 2)+form+inks("accent1"), ""), usualNames), inks("tx1"), inks("bg1"), 1)
		}, said},
		"a title in a colored holder": {func(d *deck) {
			d.layout, d.shapes = strings.Replace(layout("", "", lists("a:lstStyle", 1, inks("bg1"))), `<p:spPr></p:spPr>`, `<p:spPr>`+inks("accent2")+`</p:spPr>`, 1), box(title, "", run("", "Part two"))
		}, "Part two"},
		"a layout with a picture": {func(d *deck) {
			d.layout, d.shapes = layout("", picture, lists("a:lstStyle", 1, inks("bg1"))), box(title, "", run("", "Part two"))
		}, "Part two"},
		"words on a picture": {func(d *deck) {
			d.shapes = picture + box("", at(2, 7, 4, 1)+form+`<a:noFill/>`, run(inks("bg1"), "At the lake"))
		}, "\u27e6picture: a lake\u27e7\nAt the lake"},
		"a shape as it is drawn": {func(d *deck) {
			d.shapes = styled(at(1, 1, 3, 2), "", "1", run("", "one")) + styled(at(5, 1, 3, 2), "", "2", run("", "two")) + styled(at(1, 5, 3, 2), inks(navy), "1", run("", "three"))
		}, "one\ntwo\nthree"},
		"a group of shapes": {func(d *deck) {
			d.shapes = `<p:grpSp><p:nvGrpSpPr/><p:grpSpPr>` + at(0, 0, 9, 9) + inks(navy) + `</p:grpSpPr>` + box("", at(1, 1, 3, 2)+form+`<a:grpFill/>`, run(inks("bg1"), "one")) + `</p:grpSp>`
		}, "one"},
		"letters with an outline": {func(d *deck) { d.shapes = box("", at(1, 1, 8, 2)+form+`<a:noFill/>`, run(outline, "Welcome")) }, "Welcome"},
		"a number in a ring of its color": {func(d *deck) {
			d.shapes = box("", at(1, 1, 2, 4)+`<a:prstGeom prst="blockArc"/>`+inks("accent1"), run(inks("accent1"), "75%"))
		}, "75%"},
		"a label beside its dot": {func(d *deck) {
			d.shapes = strings.Replace(box("", `<a:xfrm><a:off x="900000" y="900000"/><a:ext cx="182880" cy="182880"/></a:xfrm><a:prstGeom prst="ellipse"/>`+inks("accent1"), run(inks("accent1"), "in May")), `<a:bodyPr/>`, `<a:bodyPr wrap="none" lIns="228600"/>`, 1)
		}, "in May"},
		"white cells of a table": {func(d *deck) {
			d.shapes = `<p:graphicFrame><p:nvGraphicFramePr/><p:xfrm><a:off x="0" y="0"/><a:ext cx="9000000" cy="900000"/></p:xfrm><a:graphic><a:graphicData><a:tbl><a:tblPr firstRow="1"><a:tableStyleId>{5C22544A-7EE6-4342-B048-85BDC9FD1C3A}</a:tableStyleId></a:tblPr><a:tr h="1"><a:tc><a:txBody><a:bodyPr/><a:lstStyle/>` + run(inks("bg1"), "Item") + `</a:txBody><a:tcPr/></a:tc></a:tr></a:tbl></a:graphicData></a:graphic></p:graphicFrame>`
		}, "Item"},
		"a label in the color of its bar": {func(d *deck) {
			d.shapes, d.more = "", map[string]string{
				"ppt/slides/_rels/slide1.xml.rels": usedBy("rId1", "slideLayout", "../slideLayouts/slideLayout7.xml", "rId3", "chart", "../charts/chart1.xml"),
				"ppt/charts/chart1.xml": `<c:chartSpace` + officeNames + `><c:chart><c:plotArea><c:ser><c:spPr>` + inks(navy) + `</c:spPr><c:dLbls><c:dLbl><c:tx><c:rich>` + run(inks(navy), "12 more") +
					`</c:rich></c:tx></c:dLbl></c:dLbls></c:ser></c:plotArea></c:chart></c:chartSpace>`,
			}
		}, "12 more"},
		"a link in white": {func(d *deck) {
			d.shapes = box("", at(1, 1, 8, 2)+form, run(inks("bg1")+`<a:hlinkClick r:id="rId2"/>`, "our offer"))
		}, "our offer \u27e6link 1: https://example.com/more\u27e7"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := usual
			c.change(&d)
			if got, _ := textOfFile(t, "a.pptx", d.file(t)); strings.TrimSpace(strings.TrimPrefix(got, "\u27e6slide 1\u27e7\n")) != c.want {
				t.Errorf("it reads as\n%s\nand not as\n%s", got, c.want)
			}
		})
	}
}
