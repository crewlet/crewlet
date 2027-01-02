package mailread

import (
	"bufio"
	"encoding/xml"
	"fmt"
	"math"
	"strings"
	"testing"
)

// colorful is an office file of which there is only its theme, with two of the accents that Office
// had until 2012.
func colorful() *officeFile {
	accent := func(digits string) color { c, _ := hexColor(digits); return c }
	return &officeFile{r: newReader(), theme: &officeTheme{colors: map[string]color{
		"lt1": white, "dk1": black, "accent1": accent("4F81BD"), "accent2": accent("C0504D"),
	}}}
}

// drawnColor is the color that an element of a drawing says.
func drawnColor(o *officeFile, element string) (c color) {
	x := &officeXML{r: o.r, in: bufio.NewReader(strings.NewReader(`<a:solidFill xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">` + element + `</a:solidFill>`))}
	x.xml = xml.NewDecoder(x)
	x.each(func(*officeTag) { x.each(func(e *officeTag) { c = o.changed(o.readColor(x, e)) }) })
	return c
}

// inDigits is a color as a file writes it, or a word for one that nobody knows.
func inDigits(c color) string {
	if c.any {
		return "unknown"
	}
	return fmt.Sprintf("%02X%02X%02X", int(math.Round(c.r*255)), int(math.Round(c.g*255)), int(math.Round(c.b*255)))
}

// isNear is whether no part of a color is more than so many of 255 from the digits that are wanted.
func isNear(c color, want string, by float64) bool {
	got, known := hexColor(inDigits(c))
	wanted, isWanted := hexColor(want)
	off := max(math.Abs(got.r-wanted.r), math.Abs(got.g-wanted.g), math.Abs(got.b-wanted.b)) * 255
	return known == isWanted && math.Round(off) <= by
}

// TestAColorChangesAsOfficeShowsIt holds what the steps behind a color make of it to what is known
// to come out.
func TestAColorChangesAsOfficeShowsIt(t *testing.T) {
	t.Parallel()
	step := func(name string, value any) string { return fmt.Sprintf(`<a:%s val="%v"/>`, name, value) }
	srgb := func(digits string, steps ...string) string {
		return `<a:srgbClr val="` + digits + `">` + strings.Join(steps, "") + `</a:srgbClr>`
	}
	hsl := func(hue, sat, lum any, steps ...string) string {
		return fmt.Sprintf(`<a:hslClr hue="%v" sat="%v" lum="%v">%s</a:hslClr>`, hue, sat, lum, strings.Join(steps, ""))
	}
	const exact, photo = 1, 6 // a picture of a slide is a small JPEG
	for name, c := range map[string]struct {
		element, want string
		by            float64
	}{
		// What the format itself says (ECMA-376, part 1, section 20.1.2.3).
		"half of all light":           {`<a:scrgbClr r="50000" g="50000" b="50000"/>`, "BCBCBC", exact},
		"half of it in percent":       {`<a:scrgbClr r="50%" g="50%" b="50%"/>`, "BCBCBC", exact},
		"the complement of red":       {srgb("FF0000", `<a:comp/>`), "00FFFF", exact},
		"the inverse of red":          {srgb("FF0000", `<a:inv/>`), "00FFFF", exact},
		"blue by its hue":             {hsl(14_400_000, "100%", "50%"), "0000FF", exact},
		"blue by a hue set later":     {hsl(0, "100%", "50%", step("hue", 14_400_000)), "0000FF", exact},
		"blue by its saturation":      {hsl(14_400_000, 0, 50_000, step("sat", 100_000)), "0000FF", exact},
		"blue by its lightness":       {hsl(14_400_000, "100%", "0%", step("lum", "50%")), "0000FF", exact},
		"10% on a saturation of 20%":  {hsl(0, 20_000, 50_000, step("satOff", 10_000)), "A65959", exact},
		"half of the lightness":       {hsl(0, 100_000, 50_000, step("lumMod", 50_000)), "800000", exact},
		"the gamma shift and back":    {srgb("4F81BD", `<a:gamma/>`, `<a:invGamma/>`), "4F81BD", exact},
		"all around the hues":         {srgb("4F81BD", step("hueOff", 21_600_000)), "4F81BD", exact},
		"what its lightness would be": {srgb("4F81BD", step("lumMod", 100_000), step("lumOff", 0)), "4F81BD", exact},

		// What PowerPoint drew: the ends of a gradient or the fill of a shape on the picture of its first
		// slide that a presentation has in docProps/thumbnail.jpeg. These are public, from the tests of Apache
		// POI (45545_Comment), LibreOffice (tdf..., Bar_List, smartart...) and the Open XML SDK (the rest).
		"45545_Comment":                    {srgb("0066CC", `<a:gamma/>`, step("shade", 61_961), `<a:invGamma/>`), "003E7F", photo},
		"45545_Comment, in red":            {srgb("FF3300", `<a:gamma/>`, step("shade", 46_275), `<a:invGamma/>`), "7A1800", photo},
		"backgrounds":                      {srgb("EEECE1", step("lumMod", 90_000)), "DEDAC3", photo},
		"tdf128213":                        {srgb("4472C4", step("lumMod", 20_000), step("lumOff", 80_000)), "DAE3F4", photo},
		"tdf149803":                        {srgb("70AD47", step("lumMod", 60_000), step("lumOff", 40_000)), "A8D18D", photo},
		"tdf152186":                        {srgb("5B9BD5", step("lumMod", 110_000), step("satMod", 105_000), step("tint", 67_000)), "B0CBE8", photo},
		"tdf152335":                        {srgb("5B9BD5", step("lumMod", 99_000), step("satMod", 120_000), step("shade", 78_000)), "448BC9", photo},
		"ReportProg_TP10167107":            {srgb("30356E", step("shade", 48_000), step("satMod", 230_000)), "030B6C", photo},
		"2007MoCalHuman_TP10220215":        {srgb("F7EEDD", step("tint", 87_000), step("shade", 40_000), step("satMod", 500_000)), "C3A978", photo},
		"PyramidDiagram_TP10174330":        {srgb("666666", step("tint", 85_000), step("satMod", 400_000)), "909090", photo},
		"Bar_List":                         {srgb("E97132", step("hueOff", 6_443_614), step("satOff", -18_493), step("lumOff", -29_609)), "196B24", photo},
		"smartart-shared-shape-paragraphs": {srgb("E97132", step("hueOff", 3_221_807), step("satOff", -9_246), step("lumOff", -14_805)), "8EB21E", photo},
		"tdf132302_SmartArt_rightArrow":    {srgb("FFC000", step("hueOff", 9_800_891), step("satOff", -40_777), step("lumOff", 9_608)), "5B9BD5", photo},

		// What no public file has is as LibreOffice works it out (oox/source/drawingml/color.cxx).
		"a gray":                      {srgb("FF0000", `<a:gray/>`), "383838", exact},
		"the complement of an accent": {`<a:schemeClr val="accent1"><a:comp/></a:schemeClr>`, "BD8B4F", exact},
		"its inverse":                 {`<a:schemeClr val="accent1"><a:inv/></a:schemeClr>`, "F6E4BA", exact},
		"half of a red":               {srgb("FF00FF", step("redMod", 50_000)), "BC00FF", exact},
		"half of all green on black":  {srgb("000000", step("greenOff", 50_000)), "00BC00", exact},
		"its blue taken away":         {srgb("FFFFFF", step("blue", 0)), "FFFF00", exact},
	} {
		if got := drawnColor(colorful(), c.element); !isNear(got, c.want, c.by) {
			t.Errorf("%s: it is %s and not %s", name, inDigits(got), c.want)
		}
	}
}

// TestATintIsWhatWordAndExcelMakeOfIt holds the tints and shades that a letter and a book name to
// the examples that their formats give.
func TestATintIsWhatWordAndExcelMakeOfIt(t *testing.T) {
	t.Parallel()
	tag := func(attrs ...string) *officeTag {
		e := &officeTag{name: "w:color"}
		for i := 0; i < len(attrs); i += 2 {
			e.attrs = append(e.attrs, xml.Attr{Name: xml.Name{Local: attrs[i]}, Value: attrs[i+1]})
		}
		return e
	}
	word := func(attrs ...string) *color { return colorful().inked(tag(attrs...), "val", "themeColor") }
	book := func(attrs ...string) *color { return (&excelBook{o: colorful()}).color(tag(attrs...)) }
	for name, c := range map[string]struct {
		got  *color
		want string
	}{
		// Microsoft's notes on section 17.3.2.6 of the format.
		"a shade of an accent":    {word("themeColor", "accent2", "themeShade", "BF"), "943634"},
		"a tint of one":           {word("themeColor", "accent1", "themeTint", "99"), "95B3D7"},
		"where both are said":     {word("themeColor", "accent1", "themeTint", "99", "themeShade", "BF"), "95B3D7"},
		"whatever the digits":     {word("themeColor", "accent1", "themeTint", "99", "val", "FFFFFF"), "95B3D7"},
		"in digits":               {word("themeColor", "none", "val", "95B3D7"), "95B3D7"},
		"one that says no number": {word("themeColor", "accent1", "themeTint", "x"), "unknown"},
		"one with blanks around":  {word("themeColor", "accent1", "themeTint", " 99 "), "95B3D7"},
		"digits with them":        {word("val", " 4F81BD\n"), "4F81BD"},

		// Section 18.3.1.15, whose lightnesses of 200, 100 and 255 are grays here.
		"darker by half":             {book("rgb", "FFC8C8C8", "tint", "-0.5"), "646464"},
		"darker by all":              {book("rgb", "FFC8C8C8", "tint", "-1.0"), "000000"},
		"lighter by three quarters":  {book("rgb", "FF646464", "tint", "0.75"), "D8D8D8"},
		"lighter by all":             {book("rgb", "FF646464", "tint", "1.0"), "FFFFFF"},
		"the theme's before its own": {book("rgb", "FF646464", "theme", "4"), "4F81BD"}, // notes on section 18.8.19
		"one that no theme has":      {book("theme", "12"), "unknown"},
		"by a word":                  {book("rgb", "FFC8C8C8", "tint", "x"), "unknown"},
		"by what is no number":       {book("rgb", "FFC8C8C8", "tint", "NaN"), "unknown"},

		// Section 18.18.86: eight digits, or six as in the other formats, and never three.
		"by its six digits":            {book("rgb", "C8C8C8"), "C8C8C8"},
		"by three, as a page has them": {book("rgb", "CCC"), "unknown"},
		"in a letter":                  {word("val", "CCC"), "unknown"},
	} {
		if !isNear(*c.got, c.want, 1) {
			t.Errorf("%s: it is %s and not %s", name, inDigits(*c.got), c.want)
		}
	}
	if left := word("val", "auto"); left != nil {
		t.Errorf("one that is left to Word is %s", inDigits(*left))
	}
}

// TestAColorThatNobodyCanWorkOutIsUnknown holds that no color is guessed, since a mark by one that
// is wrong costs more than one that is missing.
func TestAColorThatNobodyCanWorkOutIsUnknown(t *testing.T) {
	t.Parallel()
	for _, element := range []string{
		`<a:srgbClr val="FFFFFF"><a:later val="100000"/></a:srgbClr>`,
		`<a:srgbClr val="FFFFFF"><a:lumMod val="100000"/><a:later/><a:lumMod val="100000"/></a:srgbClr>`,
		`<a:srgbClr val="FFFFFF"><a:lumMod/></a:srgbClr>`,
		`<a:srgbClr val="FFFFFF"><a:lumMod val="all"/></a:srgbClr>`,
		`<a:srgbClr val="FFFFFF"><a:lumMod val="NaN"/></a:srgbClr>`,
		`<a:srgbClr val="FFFFFF"><a:lumMod val="Inf"/></a:srgbClr>`,
		`<a:srgbClr val="FFFFFF"><a:lumOff val="1e300"/></a:srgbClr>`,
		`<a:srgbClr val="FFFFFF"><a:hueOff val="-1e300"/></a:srgbClr>`,
		`<a:srgbClr val="GGGGGG"/>`,
		`<a:srgbClr/>`,
		`<a:scrgbClr r="100000" g="100000"/>`,
		`<a:hslClr hue="0" lum="100000"/>`,
		`<a:sysClr val="later"/>`,
		`<a:prstClr val="later"/>`,
		`<a:schemeClr val="phClr"/>`,
		`<a:schemeClr val="accent6"/>`, // which this theme doesn't say
		`<a:laterClr val="FFFFFF"/>`,
	} {
		if c := drawnColor(colorful(), element); !c.any {
			t.Errorf("%s is %s", element, inDigits(c))
		}
	}
}

// TestNoStepLeavesTheColors holds that two steps in any order, with any numbers, make a color of a
// color.
func TestNoStepLeavesTheColors(t *testing.T) {
	t.Parallel()
	isPart := func(v float64) bool { return 0 <= v && v <= 1 }
	numbers := []float64{math.MinInt32 / 60_000, -360, -1, 0, 0.5, 1, 360, math.MaxInt32 / 60_000}
	var steps []colorStep
	for _, how := range colorSteps {
		for _, by := range numbers {
			steps = append(steps, colorStep{how, by})
		}
	}
	accent, _ := hexColor("4F81BD")
	for _, c := range []color{white, black, accent} {
		for _, first := range steps {
			for _, second := range steps {
				got := c.changed([]colorStep{first, second})
				if got.any || !isPart(got.r) || !isPart(got.g) || !isPart(got.b) || !isPart(got.a) {
					t.Fatalf("%s is %+v after %v and %v", inDigits(c), got, first, second)
				}
			}
		}
	}
}
