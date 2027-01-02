package mailread_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// TestALetterLooksAsWordWorksItOut holds by which rules Word knows how a word of a letter looks. Of each
// row nobody sees the word in the first letter, and everybody does in the second, which is nearly the same.
func TestALetterLooksAsWordWorksItOut(t *testing.T) {
	t.Parallel()
	const (
		off    = mailread.SignOffPage
		none   = mailread.SignNotShown
		tiny   = mailread.SignTiny
		same   = mailread.SignSameColor
		noRoom = mailread.SignNoRoom

		vanish, white, lit = `<w:vanish/>`, `<w:color w:val="FFFFFF"/>`, `<w:shadow/>`
		left               = `<w:ind w:left="-20000"/>`
		flat               = `<w:spacing w:line="14" w:lineRule="exact"/>` // a line without height
	)
	run := func(look, inside string) string { return `<w:r><w:rPr>` + look + `</w:rPr>` + inside + `</w:r>` }
	word := func(look string) string { return run(look, `<w:t>SECRET</w:t>`) }
	in := func(look, inside string) string { return `<w:p><w:pPr>` + look + `</w:pPr>` + inside + `</w:p>` }
	by := func(kind, name string) string { return `<w:` + kind + `Style w:val="` + name + `"/>` }
	style := func(about, name, looks string) string {
		return `<w:style ` + about + ` w:styleId="` + name + `">` + looks + `</w:style>`
	}
	letters := func(look string) string { return `<w:rPr>` + look + `</w:rPr>` }
	const letter, paragraph, usual = `w:type="character"`, `w:type="paragraph"`, `w:type="paragraph" w:default="1"`
	of := func(body, looks string) string { return wordOf(t, body, styles(looks)) }
	secret := in("", word(""))

	// listed is an item of a list whose level says this of its paragraphs. It has no label.
	listed := func(level, inside string) string {
		return wordOf(t, in(`<w:numPr><w:numId w:val="1"/></w:numPr>`, inside), map[string]string{"word/numbering.xml": `<w:numbering` + officeNames + `>` +
			`<w:abstractNum w:abstractNumId="0"><w:lvl w:ilvl="0"><w:pPr>` + level + `</w:pPr></w:lvl></w:abstractNum><w:num w:numId="1"><w:abstractNumId w:val="0"/></w:num></w:numbering>`})
	}
	// guided is a word with a guide above it, by the look of the run around both and by those of theirs.
	ruby := func(size, guide, base string) string {
		return `<w:ruby><w:rubyPr><w:hps w:val="` + size + `"/><w:hpsRaise w:val="2"/></w:rubyPr><w:rt>` + guide + `</w:rt><w:rubyBase>` + base + `</w:rubyBase></w:ruby>`
	}
	guided := func(around, base string) string { return in("", run(around, ruby("12", "", word(base)))) }
	backward := func(base string) string { // two in one run, of which the first has its guide last
		one := strings.Replace(ruby("2", `<w:r/>`, `<w:r/>`), `<w:rt><w:r/></w:rt><w:rubyBase><w:r/></w:rubyBase>`, `<w:rubyBase><w:r/></w:rubyBase><w:rt><w:r/></w:rt>`, 1)
		return in("", run("", one+ruby("12", "", word(base))))
	}
	behind := func(base string) string { // one behind a box whose paragraph is white
		return in("", run("", `<w:drawing><wp:inline><w:txbxContent>`+in(by("p", "S"), `<w:r/>`)+`</w:txbxContent></wp:inline></w:drawing>`+ruby("12", "", word(base))))
	}
	// boxed is a drawing with the word in it. how is whether it stands on its line, as one that is inline, or
	// floats over the page, as an anchor does, with what that says of itself.
	boxed := func(how, place, fill, text string) string {
		name, _, _ := strings.Cut(how, " ")
		return `<w:drawing><wp:` + how + `>` + place + `<wps:wsp><wps:spPr>` + fill + `</wps:spPr><wps:txbx><w:txbxContent>` + in("", word(text)) + `</w:txbxContent></wps:txbx></wps:wsp></wp:` + name + `></w:drawing>`
	}
	box := func(how, place string) string { return boxed(how, place, "", "") }
	at := func(x, y string) string { return `<wp:simplePos x="` + x + `" y="` + y + `"/>` }
	from := func(where, place string) string {
		return `<wp:positionH relativeFrom="` + where + `"><wp:posOffset>` + place + `</wp:posOffset></wp:positionH>`
	}
	down := func(where string) string { return strings.ReplaceAll(from(where, "0"), "positionH", "positionV") }
	framed := func(frame, drawing string) string { return of(in(`<w:framePr `+frame+`/>`, run("", drawing)), "") }
	const beside, below = `w:x="-20000"`, `w:y="20000"`
	table := func(place, row, inside string) string {
		return `<w:tbl><w:tblPr>` + place + `</w:tblPr><w:tr><w:trPr>` + row + `</w:trPr><w:tc>` + inside + `</w:tc></w:tr></w:tbl>`
	}
	// rows is a table with a place of its own. A row can say another one for the whole table.
	rows := func(place string, all ...string) string {
		return `<w:tbl><w:tblPr>` + place + `</w:tblPr>` + strings.Join(all, "") + `</w:tbl>`
	}
	row := func(place, inside string) string {
		return `<w:tr><w:tblPrEx>` + place + `</w:tblPrEx><w:tc>` + inside + `<w:p/></w:tc></w:tr>`
	}
	const far, near = `<w:tblInd w:w="-20000"/>`, `<w:tblInd w:w="720"/>`
	// old is a drawing in the form of before 2010.
	old := func(name, about string) string {
		return `<w:pict><v:` + name + ` ` + about + `><v:textbox><w:txbxContent>` + secret + `</w:txbxContent></v:textbox></v:` + name + `></w:pict>`
	}
	onLocked := func(about string) string {
		return `<w:drawing><wp:inline><lc:lockedCanvas><a:sp><a:nvSpPr><a:cNvPr ` + about + `/></a:nvSpPr><a:txSp><a:txBody><a:p><a:r><a:t>SECRET</a:t></a:r></a:p></a:txBody></a:txSp></a:sp></lc:lockedCanvas></wp:inline></w:drawing>`
	}
	lockedIn := func(ink string) string { // one in white, whose style has this ink
		return strings.NewReplacer(`<a:txSp>`, `<a:spPr><a:solidFill><a:srgbClr val="FFFFFF"/></a:solidFill></a:spPr><a:txSp>`,
			`</a:txSp>`, `</a:txSp><a:style><a:fontRef idx="minor"><a:srgbClr val="`+ink+`"/></a:fontRef></a:style>`).Replace(onLocked(""))
	}
	picture := func(place string) string {
		return `<w:drawing><wp:anchor>` + place + `<wp:docPr id="1" name="x" descr="SECRET"/></wp:anchor></w:drawing>`
	}
	const besideText = `mso-position-horizontal-relative:text`
	floats := func(by string) string { return old("rect", `style="position:absolute;`+by+`"`) } // and this one floats
	// art is WordArt in that form, which shows the word itself.
	art := func(style string) string {
		return `<w:pict><v:shape o:spt="136" style="` + style + `"><v:textpath string="SECRET"/></v:shape></w:pict>`
	}
	// second is a drawing on one line with another, whose own paragraph has a frame.
	second := func(frame, drawing string) string {
		first := strings.Replace(floats(`mso-position-horizontal-relative:page`), secret, in(`<w:framePr `+frame+`/>`, `<w:r/>`), 1)
		return strings.TrimSuffix(first, `</w:pict>`) + strings.TrimPrefix(drawing, `<w:pict>`)
	}
	grouped := func(about, drawing string) string {
		return strings.NewReplacer(`<w:pict>`, `<w:pict><v:group `+about+`>`, `</w:pict>`, `</v:group></w:pict>`).Replace(drawing)
	}
	// paged is a letter on a page with a color, and with a drawing that fills it.
	paged := func(isShown, color, fill, body string) string {
		return wordOf(t, `<w:background w:color="`+color+`">`+fill+`</w:background>`+body, map[string]string{
			"word/settings.xml": `<w:settings` + officeNames + `><w:displayBackgroundShape w:val="` + isShown + `"/></w:settings>`})
	}
	const plain, navy = `<a:solidFill><a:srgbClr val="FFFFFF"/></a:solidFill>`, `<a:solidFill><a:srgbClr val="000080"/></a:solidFill>`
	const navyPage, whitePage = `<v:background fillcolor="#000080"/>`, `<v:background fillcolor="white [3212]"/>`
	shaded := func(fill string) string { return `<w:shd w:val="clear" w:fill="` + fill + `"/>` }
	marked := func(name string) string { return `<w:highlight w:val="` + name + `"/>` }
	// canvas is one with this behind all of it, and on that a box with a word.
	canvas := func(behind, fill, look string) string {
		return in("", run("", strings.NewReplacer(`<wps:wsp>`, `<wpc:wpc><wpc:bg>`+behind+`</wpc:bg><wps:wsp>`, `</wps:wsp>`, `</wps:wsp></wpc:wpc>`).Replace(boxed("inline", "", fill, look))))
	}
	// among is a box without a fill among letters that look so, and with a word in it.
	among := func(around, look string) string {
		return in("", run(around, boxed("inline", "", `<a:noFill/>`, look)))
	}
	// oldAmong is a drawing of before 2010 among letters on black, and with a word in it.
	oldAmong := func(name, about, look string) string {
		return in("", run(shaded("000000"), strings.Replace(old(name, about), secret, in("", word(look)), 1)))
	}
	// inked is a paragraph with a white box, whose style has this ink for the words in it, or none.
	inked := func(ink, inside string) string {
		if ink != "" {
			ink = `<a:srgbClr val="` + ink + `"/>`
		}
		return in("", run("", `<w:drawing><wp:inline><wps:wsp><wps:spPr>`+plain+`</wps:spPr><wps:style><a:fontRef idx="minor">`+ink+
			`</a:fontRef></wps:style><wps:txbx><w:txbxContent>`+inside+`</w:txbxContent></wps:txbx></wps:wsp></wp:inline></w:drawing>`))
	}
	// byStyle is a box whose style has that fill of the theme, in blue, and this ink, or none.
	byStyle := func(fill, ink, look string) string {
		box := strings.NewReplacer(plain, "", `<a:fontRef`, `<a:fillRef idx="`+fill+`"><a:srgbClr val="000080"/></a:fillRef><a:fontRef`).Replace(inked(ink, in("", word(look))))
		return wordOf(t, box, map[string]string{"word/theme/theme1.xml": `<a:theme` + officeNames + `><a:themeElements><a:fmtScheme><a:fillStyleLst>` +
			`<a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:fillStyleLst></a:fmtScheme></a:themeElements></a:theme>`})
	}

	for name, c := range map[string]struct {
		hides, shows string
		way          mailread.SignKind
	}{
		// Styles go by their kind and their name.
		"letters by a style for paragraphs":        {of(in("", word(by("r", "S"))), style(letter, "S", letters(vanish))), of(in("", word(by("r", "S"))), style(paragraph, "S", letters(vanish))), none},
		"a paragraph by a style for letters":       {of(in(by("p", "S"), word("")), style(paragraph, "S", letters(vanish))), of(in(by("p", "S"), word("")), style(letter, "S", letters(vanish))), none},
		"a style that doesn't say its kind":        {of(in(by("p", "S"), word("")), style("", "S", letters(vanish))), of(in("", word(by("r", "S"))), style("", "S", letters(vanish))), none},
		"one that says a kind nobody knows":        {of(in(by("p", "S"), word("")), style(`w:type="other"`, "S", letters(vanish))), of(in("", word(by("r", "S"))), style(`w:type="other"`, "S", letters(vanish))), none},
		"a style on one of another kind":           {of(in("", word(by("r", "S"))), style(letter, "S", `<w:basedOn w:val="B"/>`)+style(letter, "B", letters(vanish))), of(in("", word(by("r", "S"))), style(letter, "S", `<w:basedOn w:val="B"/>`)+style(paragraph, "B", letters(vanish))), none},
		"a style on one that is not there":         {of(in("", word(by("r", "S"))), style(letter, "S", `<w:basedOn w:val="B"/>`)+style(letter, "B", letters(vanish))), of(in("", word(by("r", "S"))), style(letter, "S", `<w:basedOn w:val="B"/>`)), none},
		"the second of two with one name":          {of(in("", word(by("r", "S"))), style(letter, "S", letters(vanish))+style(letter, "S", "")), of(in("", word(by("r", "S"))), style(letter, "S", "")+style(letter, "S", letters(vanish))), none},
		"one whose name another kind has":          {of(in("", word(by("r", "S"))), style(letter, "S", letters(vanish))+style(paragraph, "S", "")), of(in("", word(by("r", "S"))), style(paragraph, "S", "")+style(letter, "S", letters(vanish))), none},
		"one that Word takes for empty":            {of(in("", word(by("r", "S"))), style(letter, "S", letters(vanish))), of(in("", word(by("r", "DefaultParagraphFont"))), style(letter, "DefaultParagraphFont", letters(vanish))), none},
		"one whose name is two of those":           {of(in(by("p", "TableNormal NoList"), word("")), style(paragraph, "TableNormal NoList", letters(vanish))), of(in(by("p", "TableNormal"), word("")), style(paragraph, "TableNormal", letters(vanish))), none},
		"one whose kind is two words":              {of(in(by("p", "S"), word("")), style(`w:type="character table"`, "S", letters(vanish))), of(in(by("p", "S"), word("")), style(`w:type="table"`, "S", letters(vanish))), none},
		"the usual one of letters":                 {of(secret, style(usual, "S", letters(white))), of(secret, style(letter+` w:default="1"`, "S", letters(white))), same},
		"a usual one that doesn't say its kind":    {of(secret, style(`w:default="1"`, "S", letters(vanish))), of(secret, style(`w:default="0"`, "S", letters(vanish))), none},
		"the first of two usual ones":              {of(secret, style(usual, "A", "")+style(usual, "B", letters(vanish))), of(secret, style(usual, "A", letters(vanish))+style(usual, "B", "")), none},
		"a style that is not there":                {of(in(by("p", "nobody"), word("")), style(usual, "S", letters(vanish))), of(in(by("p", "plain"), word("")), style(usual, "S", letters(vanish))+style(paragraph, "plain", "")), none},
		"what one for letters says of paragraphs":  {of(in(by("p", "S"), word("")), style(paragraph, "S", `<w:pPr>`+left+`</w:pPr>`)), of(in("", word(by("r", "S"))), style(letter, "S", `<w:pPr>`+left+`</w:pPr>`)), off},
		"a style that a style names":               {of(in(by("p", "S"), word("")), style(paragraph, "H", letters(vanish))+style(paragraph, "S", `<w:basedOn w:val="H"/>`)), of(in(by("p", "S"), word("")), style(paragraph, "H", letters(vanish))+style(paragraph, "S", `<w:pPr>`+by("p", "H")+`</w:pPr>`)), none},
		"what only a word can say of itself":       {of(in(by("p", "S")+white, word("")), style(paragraph, "S", letters(vanish))), of(in(vanish, word("")), ""), none},
		"a style that a word can't name":           {of(in(by("p", "S"), word(by("p", "plain"))), style(paragraph, "S", letters(vanish))+style(paragraph, "plain", "")), of(in("", word(by("p", "S")+by("tbl", "S"))), style(paragraph, "S", letters(vanish))), none},
		"what a list says of the height of a line": {of(in(flat, word("")), ""), listed(flat, word("")), noRoom},
		"where a list puts a frame":                {of(in(`<w:framePr w:x="-20000"/>`, word("")), ""), listed(`<w:framePr w:x="-20000"/>`, word("")), off},

		// A shading that leaves its colors to Word.
		"a black word on all of an ink": {of(in("", word(`<w:color w:val="000000"/><w:shd w:val="solid" w:color="auto" w:fill="FFFFFF"/>`)), ""), of(in("", word(white+`<w:shd w:val="solid" w:color="auto" w:fill="FFFFFF"/>`)), ""), same},

		// Sizes.
		"one that is not complex, nor to the left": {of(in("", word(`<w:rtl/><w:cs w:val="0"/><w:szCs w:val="2"/>`)), ""), of(in("", word(`<w:rtl w:val="0"/><w:cs w:val="0"/><w:szCs w:val="2"/>`)), ""), tiny},
		"one of no width, which is the usual":      {of(in("", word(by("r", "S"))), style(letter, "S", letters(`<w:w w:val="1"/>`))), of(in("", word(by("r", "S")+`<w:w w:val="0"/>`)), style(letter, "S", letters(`<w:w w:val="1"/>`))), tiny},
		"a word that is switched twice":            {of(in("", word(`<w:vanish w:val="0"/><w:vanish/>`)), ""), of(in("", word(`<w:vanish/><w:vanish w:val="0"/>`)), ""), none},
		"lines of a height below 0":                {of(in(`<w:spacing w:line="-14" w:lineRule="auto"/>`, word("")), ""), of(in(`<w:spacing w:line="-14" w:lineRule="exact"/>`, word("")), ""), noRoom},
		"a size in points":                         {of(in("", word(`<w:sz w:val="1pt"/>`)), ""), of(in("", word(`<w:sz w:val="12pt"/>`)), ""), tiny},
		"one in millimeters":                       {of(in("", word(`<w:rtl/><w:szCs w:val="0.3mm"/>`)), ""), of(in("", word(`<w:rtl/><w:szCs w:val="3.5mm"/>`)), ""), tiny},
		"lines in points":                          {of(in(`<w:spacing w:line="0.70pt" w:lineRule="exact"/>`, word("")), ""), of(in(`<w:spacing w:line="13.80pt" w:lineRule="exact"/>`, word("")), ""), noRoom},
		"a row in centimeters":                     {of(table("", `<w:trHeight w:val="0.01cm" w:hRule="exact"/>`, secret), ""), of(table("", `<w:trHeight w:val="1cm" w:hRule="exact"/>`, secret), ""), noRoom},
		"a paragraph that is moved by inches":      {of(in(`<w:ind w:start="-20in"/>`, word("")), ""), of(in(`<w:ind w:start="0.5in"/>`, word("")), ""), off},
		"one that is moved by picas":               {of(in(`<w:ind w:start="-120pc"/>`, word("")), ""), of(in(`<w:ind w:start="3pi"/>`, word("")), ""), off},
		"one that is moved by two words for one":   {of(in(`<w:ind w:left="-20000" w:start="9"/>`, word("")), ""), of(in(`<w:ind w:left="9" w:start="9"/>`, word("")), ""), off},
		"one that is moved by letters":             {of(in(`<w:ind w:left="0" w:leftChars="-20000"/>`, word("")), ""), of(in(`<w:ind w:left="480" w:leftChars="200"/>`, word("")), ""), off},
		"a size with blanks around it":             {of(in("", word(`<w:sz w:val=" 2 "/>`)), ""), of(in("", word(`<w:sz w:val=" 24 "/>`)), ""), tiny},
		"a switch with blanks around it":           {of(in("", word(`<w:vanish w:val=" 1 "/>`)), ""), of(in("", word(`<w:vanish w:val=" 0 "/>`)), ""), none},

		// A frame can cut off what is higher, and of what is said of a place or a height the nearest counts.
		"a frame without height":                   {of(in(`<w:framePr w:h="20" w:hRule="exact"/>`, word("")), ""), of(in(`<w:framePr w:h="0" w:hRule="exact"/>`, word("")), ""), noRoom},
		"one that can't grow with its words":       {of(in(`<w:framePr w:h="1pt" w:hRule="exact"/>`, word("")), ""), of(in(`<w:framePr w:h="1pt" w:hRule="atLeast"/>`, word("")), ""), noRoom},
		"one whose height a style says":            {of(in(by("p", "S")+`<w:framePr w:y="9"/><w:spacing w:line="240"/>`, word("")), style(paragraph, "S", `<w:pPr><w:framePr w:h="20" w:hRule="exact"/></w:pPr>`)), of(in(by("p", "S")+`<w:framePr w:h="400"/>`, word("")), style(paragraph, "S", `<w:pPr><w:framePr w:h="20" w:hRule="exact"/></w:pPr>`)), noRoom},
		"one that a style puts at a side":          {of(in(by("p", "S")+`<w:framePr w:y="9"/>`, word("")), style(paragraph, "S", `<w:pPr><w:framePr w:x="-20000"/></w:pPr>`)), of(in(by("p", "S")+`<w:framePr w:x="9"/>`, word("")), style(paragraph, "S", `<w:pPr><w:framePr w:x="-20000"/></w:pPr>`)), off},
		"one that a style puts at the top":         {of(in(by("p", "S")+`<w:framePr w:x="9"/>`, word("")), style(paragraph, "S", `<w:pPr><w:framePr w:y="-20000"/></w:pPr>`)), of(in(by("p", "S")+`<w:framePr w:y="9"/>`, word("")), style(paragraph, "S", `<w:pPr><w:framePr w:y="-20000"/></w:pPr>`)), off},
		"lines whose height a style says":          {of(in(by("p", "S")+`<w:spacing w:after="0"/>`, word("")), style(paragraph, "S", `<w:pPr>`+flat+`</w:pPr>`)), of(in(by("p", "S")+`<w:spacing w:line="240"/>`, word("")), style(paragraph, "S", `<w:pPr>`+flat+`</w:pPr>`)), noRoom},
		"lines of a height without a rule":         {of(in(by("p", "S")+flat, word("")), style(paragraph, "S", `<w:pPr>`+flat+`</w:pPr>`)), of(in(by("p", "S")+`<w:spacing w:line="14"/>`, word("")), style(paragraph, "S", `<w:pPr>`+flat+`</w:pPr>`)), noRoom},
		"lines whose height nobody can read":       {of(in(by("p", "S")+`<w:spacing w:line="high"/>`, word("")), style(paragraph, "S", `<w:pPr>`+flat+`</w:pPr>`)), of(in(by("p", "S")+`<w:spacing w:line="12pt"/>`, word("")), style(paragraph, "S", `<w:pPr>`+flat+`</w:pPr>`)), noRoom},
		"a side that a style says":                 {of(in(by("p", "S")+`<w:ind w:firstLine="9"/>`, word("")), style(paragraph, "S", `<w:pPr>`+left+`</w:pPr>`)), of(in(by("p", "S")+`<w:ind w:start="9"/>`, word("")), style(paragraph, "S", `<w:pPr>`+left+`</w:pPr>`)), off},
		"a first line whose place a style says":    {of(in(by("p", "S")+`<w:ind w:left="9"/>`, word("")), style(paragraph, "S", `<w:pPr><w:ind w:hanging="20000"/></w:pPr>`)), of(in(by("p", "S")+`<w:ind w:firstLine="9"/>`, word("")), style(paragraph, "S", `<w:pPr><w:ind w:hanging="20000"/></w:pPr>`)), off},
		"a side that a style says in letters":      {of(in(by("p", "S")+`<w:ind w:left="9"/>`, word("")), style(paragraph, "S", `<w:pPr><w:ind w:leftChars="-20000"/></w:pPr>`)), of(in(by("p", "S")+`<w:ind w:startChars="0"/>`, word("")), style(paragraph, "S", `<w:pPr><w:ind w:leftChars="-20000"/></w:pPr>`)), off},
		"a first line that it puts there so":       {of(in(by("p", "S")+`<w:ind w:leftChars="0"/>`, word("")), style(paragraph, "S", `<w:pPr><w:ind w:hangingChars="20000"/></w:pPr>`)), of(in(by("p", "S")+`<w:ind w:firstLineChars="0"/>`, word("")), style(paragraph, "S", `<w:pPr><w:ind w:hangingChars="20000"/></w:pPr>`)), off},
		"a table that its first row moves":         {of(rows("", row(far, ""), row("", secret)), ""), of(rows("", row("", ""), row(far, secret)), ""), off},
		"one that it moves back":                   {of(rows(far, row("", ""), row(near, secret)), ""), of(rows(far, row(near, ""), row("", secret)), ""), off},
		"one whose first row stands in a field":    {of(rows("", `<w:sdt><w:sdtContent>`+row(far, "")+`</w:sdtContent></w:sdt>`, row("", secret)), ""), of(rows("", `<w:sdt><w:sdtContent>`+row("", "")+`</w:sdtContent></w:sdt>`, row(far, secret)), ""), off},
		"one in a cell of such a table":            {of(rows("", row(far, ""), row("", rows("", row(near, secret)))), ""), of(rows("", row("", rows("", row(far, ""))), row("", secret)), ""), off},
		"one whose place is in percent":            {of(rows(far, row("", secret)), ""), of(rows(`<w:tblInd w:w="-20000" w:type="pct"/>`, row("", secret)), ""), off},
		"one that has no place":                    {of(rows(far, row("", secret)), ""), of(rows(`<w:tblInd w:w="-20000" w:type="nil"/>`, row("", secret)), ""), off},
		"one that its first row leaves as it is":   {of(rows(far, row(`<w:tblInd w:w="0" w:type="auto"/>`, secret)), ""), of(rows(far, row(`<w:tblInd w:w="0" w:type="dxa"/>`, secret)), ""), off},
		"what a row says that is in no table":      {of(rows("", row(far, secret)), ""), of(`<w:tblPrEx>`+far+`</w:tblPrEx>`+secret, ""), off},
		"an indent that is not of a table":         {of(in(`<w:ind w:left="-20000" w:type="pct"/>`, word("")), ""), of(in(`<w:ind w:left="720" w:type="pct"/>`, word("")), ""), off},
		"a table that floats beside the page":      {of(table(`<w:tblpPr w:tblpX="-20000"/>`, "", secret), ""), of(table(`<w:tblpPr w:tblpX="720"/>`, "", secret), ""), off},
		"a paragraph in a table that is not there": {of(table(`<w:tblInd w:w="-20000"/>`, "", in(`<w:ind w:left="9"/>`, word(""))), ""), of(table(`<w:tblInd w:w="-108"/>`, "", in(`<w:ind w:left="9"/>`, word(""))), ""), off},

		// A guide above a word, and that word, begin with the look of their paragraph.
		"a word with a guide":                                {of(guided("", white), ""), of(guided(white, ""), ""), same},
		"one in a style that both runs name":                 {of(guided(by("r", "S"), white), style(letter, "S", letters(lit))), of(guided(by("r", "S"), by("r", "S")+white), style(letter, "S", letters(lit))), same},
		"one in a run that is not shown":                     {of(guided(vanish, `<w:vanish w:val="0"/>`), ""), of(guided(`<w:vanish w:val="0"/>`, ""), ""), none},
		"one in an element that nobody knows":                {of(`<x:new xmlns:x="urn:new">`+guided("", "")+`</x:new>`, ""), of(guided("", ""), ""), none},
		"a guide, which has a size of its own":               {of(in("", run("", ruby("1pt", word(`<w:sz w:val="24"/>`), ""))), ""), of(in("", run("", ruby("12", word(`<w:sz w:val="2"/>`), ""))), ""), tiny},
		"the word below it, which has not that":              {of(in("", run("", ruby("12", "", word(`<w:sz w:val="2"/>`)))), ""), of(in("", run("", ruby("2", "", word("")))), ""), tiny},
		"a guide without one, which has that of its letters": {of(in("", run("", ruby("0", word(`<w:sz w:val="2"/>`), ""))), ""), of(in("", run("", ruby("0", word(""), ""))), ""), tiny},
		"the second word with one in a run":                  {of(backward(white), ""), of(backward(""), ""), same},
		"one behind a box in that run":                       {of(behind(white), style(paragraph, "S", letters(white))), of(behind(""), style(paragraph, "S", letters(white))), same},

		// A drawing that floats has nothing of where its line stands, but goes with the frame of its paragraph.
		"a box on a line without height":         {of(in(flat, run("", box("inline", ""))), ""), of(in(flat, run("", box("anchor", ""))), ""), noRoom},
		"a box on a line off the page":           {of(in(left, run("", box("inline", ""))), ""), of(in(left, run("", box("anchor", ""))), ""), off},
		"one that floats beside a letter there":  {of(in(left, run("", box("anchor", from("character", "0")))), ""), of(in(left, run("", box("anchor", from("column", "0")))), ""), off},
		"one that floats by a hidden word":       {of(in("", run(vanish, box("anchor", ""))), ""), of(in("", run("", box("anchor", ""))), ""), none},
		"one that floats by one on such a line":  {of(in(flat, run(vanish, box("anchor", ""))), ""), of(in(flat, run("", box("anchor", ""))), ""), none},
		"and by one on a line off the page":      {of(in(left, run(vanish, box("anchor", ""))), ""), of(in(left, run("", box("anchor", ""))), ""), none},
		"and by one that a list puts there":      {listed(left, run(vanish, box("anchor", ""))), listed(left, run("", box("anchor", ""))), none},
		"one that floats beside such a letter":   {listed(left, run("", box("anchor", from("character", "0")))), listed("", run("", box("anchor", from("character", "0")))), off},
		"one that goes with a frame":             {framed(below, box("anchor", "")), framed(`w:y="9"`, box("anchor", "")), off},
		"one that goes by a paragraph in that":   {framed(below, box("anchor", down("paragraph"))), framed(below, box("anchor", down("page"))), off},
		"one that goes by a line in it":          {framed(below, box("anchor", down("line"))), framed(below, box("anchor", down("margin"))), off},
		"one that goes by a column in it":        {framed(beside, box("anchor", from("column", "0"))), framed(beside, box("anchor", from("page", "0"))), off},
		"one that goes by a letter in it":        {framed(beside, box("anchor", from("character", "0"))), framed(beside, box("anchor", from("margin", "0"))), off},
		"one in it that only says how far down":  {framed(beside, box("anchor", down("page"))), framed(beside, box("anchor", down("page")+from("page", "0"))), off},
		"one in it that only says at which side": {framed(below, box("anchor", from("page", "0"))), framed(below, box("anchor", from("page", "0")+down("page"))), off},
		"one in it that is placed in both ways":  {framed(below, box(`anchor simplePos="0"`, at("0", "0")+down("line"))), framed(below, box(`anchor simplePos="1"`, at("0", "0")+down("line"))), off},
		"a picture in it":                        {framed(beside, picture("")), framed(beside, picture(from("page", "0"))), off},
		"an old drawing in it":                   {framed(beside, old("rect", `style="position:absolute"`)), framed(`w:x="9"`, old("rect", `style="position:absolute"`)), off},
		"one that goes by the text there":        {framed(beside, floats(besideText)), framed(beside, floats(`mso-position-horizontal-relative:page`)), off},
		"one that says that in no word for it":   {framed(beside, floats(`mso-position-horizontal-relative:left`)), framed(beside, floats(`mso-position-horizontal-relative:left-margin-area`)), off},
		"one that says the edge above for it":    {framed(beside, floats(`mso-position-horizontal-relative:top-margin-area`)), framed(beside, floats(`mso-position-horizontal-relative:inner-margin-area`)), off},
		"one that says what is no area":          {framed(beside, floats(`mso-position-horizontal-relative:page-area`)), framed(beside, floats(`mso-position-horizontal-relative:left-margin`)), off},
		"one that says two, of which one counts": {framed(beside, floats(`mso-position-horizontal-relative:margin;`+besideText)), framed(beside, floats(besideText+`;mso-position-horizontal-relative:margin`)), off},
		"one that goes by a letter there":        {framed(beside, floats(`mso-position-horizontal-relative:char`)), framed(beside, floats(`mso-position-horizontal-relative:right-margin`)), off},
		"one that goes by one off the page":      {of(in(left, run("", floats(`mso-position-horizontal-relative:char`))), ""), of(in(left, run("", floats(besideText))), ""), off},
		"one that goes by a line there":          {framed(below, floats(`mso-position-vertical-relative:line`)), framed(below, floats(`mso-position-vertical-relative:page`)), off},
		"one behind another in such a frame":     {framed(beside, second(`w:x="9"`, floats(besideText))), framed(`w:x="9"`, second(beside, floats(besideText))), off},
		"one there that says one at its side":    {framed(below, floats(`mso-position-vertical-relative:left-margin-area`)), framed(below, floats(`mso-position-vertical-relative:outer-margin-area`)), off},
		"one there that only says its side":      {framed(below, floats(`mso-position-horizontal-relative:page`)), framed(below, floats(`mso-position-horizontal-relative:page;mso-position-vertical-relative:bottom-margin-area`)), off},
		"old WordArt in it":                      {framed(below, art("position:absolute")), framed(`w:y="9"`, art("position:absolute")), off},
		"that of a group in it":                  {framed(below, grouped(`style="position:absolute"`, art("position:absolute"))), framed(`w:y="9"`, grouped(`style="position:absolute"`, art("position:absolute"))), off},
		"one that floats in a table":             {of(table(`<w:tblInd w:w="-20000"/>`, "", in("", run("", box("anchor", "")))), ""), of(table(`<w:tblInd w:w="-108"/>`, "", in("", run("", box("anchor", "")))), ""), off},
		"one that is placed in the simple way":   {of(in("", run("", box(`anchor simplePos="1"`, at("-20000000", "0")))), ""), of(in("", run("", box(`anchor simplePos="0"`, at("-20000000", "0")))), ""), off},
		"one that is not, and in the other":      {of(in("", run("", box(`anchor simplePos="0"`, at("0", "0")+from("page", "-20000000")))), ""), of(in("", run("", box(`anchor simplePos="1"`, at("0", "0")+from("page", "-20000000")))), ""), off},
		"one that is placed by centimeters":      {of(in("", run("", box(`anchor simplePos="1"`, at("0", "-1000cm")))), ""), of(in("", run("", box(`anchor simplePos="1"`, at("0", "10cm")))), ""), off},
		"an old drawing on a line off the page":  {of(in(left, run("", old("rect", `style="width:9pt;height:9pt"`))), ""), of(in(left, run("", old("rect", `style="position:absolute;width:9pt;height:9pt"`))), ""), off},
		"one of a group of them there":           {of(in(left, run("", grouped(`style="width:9pt"`, old("rect", `style="position:absolute"`)))), ""), of(in(left, run("", grouped(`style="position:absolute"`, old("rect", `style="position:absolute"`)))), ""), off},
		"an old drawing that is not shown":       {of(in("", run("", old("shape", `style="visibility:hidden"`))), ""), of(in("", run("", old("shape", `style="visibility:visible"`))), ""), none},
		"a shape on a locked canvas":             {of(in("", run("", onLocked(`hidden="1"`))), ""), of(in("", run("", onLocked(`hidden="0"`))), ""), none},
		"the form of old drawings, which is not": {of(in("", run("", old("shapetype", `id="a"`))), ""), of(in("", run("", old("shape", `id="a"`))), ""), none},

		// What fills the page.
		"a page that an old drawing fills": {paged("1", "000080", whitePage, in("", word(white))), paged("1", "FFFFFF", navyPage, in("", word(white))), same},
		"one that shows no color":          {paged("0", "FFFFFF", navyPage, in("", word(white))), paged("1", "FFFFFF", navyPage, in("", word(white))), same},
		"a box that floats on a dark page": {paged("1", "FFFFFF", navyPage, in("", run("", boxed("anchor", "", `<a:noFill/>`, `<w:color w:val="000080"/>`)))), paged("1", "FFFFFF", navyPage, in("", run("", boxed("anchor", "", `<a:noFill/>`, white)))), same},
		"a drawing of today on the page":   {paged("0", "FFFFFF", boxed("anchor", "", plain, white), ""), paged("0", "FFFFFF", boxed("anchor", "", navy, white), ""), same},

		// An ink that is left to the program goes by what is behind the letters, but not by a marker.
		"a word on a black marker":             {of(in("", word(marked("black"))), ""), of(in("", word(marked("red"))), ""), same},
		"one that leaves its ink to Word":      {of(in("", word(`<w:color w:val="auto"/>`+marked("black"))), ""), of(in("", word(`<w:color w:val="auto"/>`+marked("yellow"))), ""), same},
		"one on a marker over a light shading": {of(in("", word(shaded("A6A6A6")+marked("black"))), ""), of(in("", word(shaded("999999")+marked("black"))), ""), same},
		"one on a marker over a dark one":      {of(in("", word(shaded("333333")+marked("white"))), ""), of(in("", word(shaded("404040")+marked("white"))), ""), same},
		"one on a marker over a pattern":       {of(in("", word(`<w:shd w:val="solid" w:color="000000"/>`+marked("white"))), ""), of(in("", word(`<w:shd w:val="pct50" w:color="000000"/>`+marked("white"))), ""), same},
		"one on a marker in a dark paragraph":  {of(in(shaded("000000"), word(marked("white"))), ""), of(in(shaded("000000"), word(marked("black"))), ""), same},
		"one on a marker on a canvas":          {of(canvas("", `<a:noFill/>`, marked("black")), ""), of(canvas(navy, `<a:noFill/>`, marked("white")), ""), same},
		"one there in a box that says no fill": {of(canvas(plain, "", marked("black")), ""), of(canvas(navy, "", marked("white")), ""), same},
		"one in a box with a fill on that":     {of(canvas(navy, plain, marked("black")), ""), of(canvas(navy, plain, marked("yellow")), ""), same},
		"one in a box as dark as that":         {of(canvas(navy, navy, marked("white")), ""), of(canvas(navy, navy, marked("black")), ""), same},
		"one in a line there, which has none":  {of(canvas(navy, plain, marked("black")), ""), of(canvas(navy, `<a:prstGeom prst="line"/>`+plain, marked("white")), ""), same},
		"one on a marker in a box on a line":   {of(among(shaded("FFFFFF"), marked("black")), ""), of(among(shaded("000000"), marked("white")), ""), same},
		"one there in an old box with a fill":  {of(oldAmong("rect", `fillcolor="white"`, marked("black")), ""), of(oldAmong("rect", `filled="f"`, marked("white")), ""), same},
		"one there in an old box that is dark": {of(oldAmong("rect", `fillcolor="black"`, marked("white")), ""), of(oldAmong("line", `fillcolor="black"`, marked("white")), ""), same},
		"one there in an arc as dark as that":  {of(oldAmong("arc", `fillcolor="black"`, marked("white")), ""), of(oldAmong("shape", `fillcolor="black" o:spt="136"`, marked("white")), ""), same},
		"one there in a marker":                {of(among(marked("white"), marked("black")), ""), of(among(marked("black"), marked("yellow")), ""), same},

		// Where nobody says an ink, that of the style of a box counts for the words in it.
		"a word in the ink of its box":             {of(inked("FFFFFF", secret), ""), of(inked("000080", secret), ""), same},
		"one there that leaves its ink to Word":    {of(inked("FFFFFF", secret), ""), of(inked("FFFFFF", in("", word(`<w:color w:val="auto"/>`))), ""), same},
		"one there whose own style has another":    {of(inked("000080", in(by("p", "S"), word(""))), style(paragraph, "S", letters(white))), of(inked("FFFFFF", in(by("p", "S"), word(""))), style(paragraph, "S", letters(`<w:color w:val="000080"/>`))), same},
		"one there on a shading":                   {of(inked("FFFFFF", in("", word(shaded("auto")))), ""), of(inked("FFFFFF", in("", word(shaded("EEEEEE")))), ""), same},
		"one there in a paragraph with a shading":  {of(inked("FFFFFF", in(shaded("auto"), word(""))), ""), of(inked("FFFFFF", in(shaded("EEEEEE"), word(""))), ""), same},
		"one there on a marker":                    {of(inked("FFFF00", in("", word(marked("yellow")))), ""), of(inked("000080", in("", word(marked("yellow")))), ""), same},
		"one on a locked canvas":                   {of(in("", run("", lockedIn("FFFFFF"))), ""), of(in("", run("", lockedIn("000080"))), ""), same},
		"one on a marker, in a box without an ink": {of(inked("", in("", word(marked("black")))), ""), of(inked("FFFFFF", in("", word(marked("black")))), ""), same},
		"one on a marker, in a box by its style":   {byStyle("1", "", marked("white")), byStyle("0", "", marked("white")), same},
		"one in a box that says both in its style": {byStyle("1", "000080", ""), byStyle("1", "FFFFFF", ""), same},
		"one in a table in such a box":             {of(inked("FFFFFF", secret), ""), of(inked("FFFFFF", table("", "", secret)), ""), same},
		"one on a marker in a table there":         {of(inked("", table("", "", in("", word(marked("black"))))), ""), of(inked("FFFFFF", table("", "", in("", word(marked("black"))))), ""), same},
		"one in another box in that":               {of(inked("000080", inked("FFFFFF", secret)), ""), of(inked("FFFFFF", in("", run("", boxed("inline", "", plain, "")))), ""), same},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkMarked(t, "a.docx", c.hides, c.shows, c.way)
		})
	}
}
