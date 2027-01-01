package mailread_test

import (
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

		vanish, white = `<w:vanish/>`, `<w:color w:val="FFFFFF"/>`
		left          = `<w:ind w:left="-20000"/>`
		flat          = `<w:spacing w:line="14" w:lineRule="exact"/>` // a line without height
	)
	word := func(look string) string { return `<w:r><w:rPr>` + look + `</w:rPr><w:t>SECRET</w:t></w:r>` }
	in := func(look, inside string) string { return `<w:p><w:pPr>` + look + `</w:pPr>` + inside + `</w:p>` }
	by := func(kind, name string) string { return `<w:` + kind + `Style w:val="` + name + `"/>` }
	style := func(about, name, looks string) string {
		return `<w:style ` + about + ` w:styleId="` + name + `">` + looks + `</w:style>`
	}
	letters := func(look string) string { return `<w:rPr>` + look + `</w:rPr>` }
	const letter, paragraph, usual = `w:type="character"`, `w:type="paragraph"`, `w:type="paragraph" w:default="1"`
	of := func(body, looks string) string { return wordOf(t, body, styles(looks)) }
	secret := in("", word(""))

	// listed is an item of a list whose level says this of its paragraphs.
	listed := func(level string) string {
		return wordOf(t, in(`<w:numPr><w:numId w:val="1"/></w:numPr>`, word("")), map[string]string{"word/numbering.xml": `<w:numbering` + officeNames + `>` +
			`<w:abstractNum w:abstractNumId="0"><w:lvl w:ilvl="0"><w:lvlText w:val="-"/><w:pPr>` + level + `</w:pPr></w:lvl></w:abstractNum><w:num w:numId="1"><w:abstractNumId w:val="0"/></w:num></w:numbering>`})
	}
	table := func(place, row, inside string) string {
		return `<w:tbl><w:tblPr>` + place + `</w:tblPr><w:tr><w:trPr>` + row + `</w:trPr><w:tc>` + inside + `</w:tc></w:tr></w:tbl>`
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
		"what a list says of the height of a line": {of(in(flat, word("")), ""), listed(flat), noRoom},
		"where a list puts a frame":                {of(in(`<w:framePr w:x="-20000"/>`, word("")), ""), listed(`<w:framePr w:x="-20000"/>`), off},

		// A shading that leaves its colors to Word.
		"a black word on all of an ink": {of(in("", word(`<w:color w:val="000000"/><w:shd w:val="solid" w:color="auto" w:fill="FFFFFF"/>`)), ""), of(in("", word(white+`<w:shd w:val="solid" w:color="auto" w:fill="FFFFFF"/>`)), ""), same},

		// Sizes.
		"one that is not complex, nor to the left": {of(in("", word(`<w:rtl/><w:cs w:val="0"/><w:szCs w:val="2"/>`)), ""), of(in("", word(`<w:rtl w:val="0"/><w:cs w:val="0"/><w:szCs w:val="2"/>`)), ""), tiny},
		"one of no width, which is the usual":      {of(in("", word(by("r", "S"))), style(letter, "S", letters(`<w:w w:val="1"/>`))), of(in("", word(by("r", "S")+`<w:w w:val="0"/>`)), style(letter, "S", letters(`<w:w w:val="1"/>`))), tiny},
		"lines of a height below 0":                {of(in(`<w:spacing w:line="-14" w:lineRule="auto"/>`, word("")), ""), of(in(`<w:spacing w:line="-14" w:lineRule="exact"/>`, word("")), ""), noRoom},
		"a size in points":                         {of(in("", word(`<w:sz w:val="1pt"/>`)), ""), of(in("", word(`<w:sz w:val="12pt"/>`)), ""), tiny},
		"one in millimeters":                       {of(in("", word(`<w:rtl/><w:szCs w:val="0.3mm"/>`)), ""), of(in("", word(`<w:rtl/><w:szCs w:val="3.5mm"/>`)), ""), tiny},
		"lines in points":                          {of(in(`<w:spacing w:line="0.70pt" w:lineRule="exact"/>`, word("")), ""), of(in(`<w:spacing w:line="13.80pt" w:lineRule="exact"/>`, word("")), ""), noRoom},
		"a row in centimeters":                     {of(table("", `<w:trHeight w:val="0.01cm" w:hRule="exact"/>`, secret), ""), of(table("", `<w:trHeight w:val="1cm" w:hRule="exact"/>`, secret), ""), noRoom},
		"a paragraph that is moved by inches":      {of(in(`<w:ind w:start="-20in"/>`, word("")), ""), of(in(`<w:ind w:start="0.5in"/>`, word("")), ""), off},
		"one that is moved by picas":               {of(in(`<w:ind w:start="-120pc"/>`, word("")), ""), of(in(`<w:ind w:start="3pi"/>`, word("")), ""), off},
		"one that is moved by letters":             {of(in(`<w:ind w:left="0" w:leftChars="-20000"/>`, word("")), ""), of(in(`<w:ind w:left="480" w:leftChars="200"/>`, word("")), ""), off},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkMarked(t, "a.docx", c.hides, c.shows, c.way)
		})
	}
}
