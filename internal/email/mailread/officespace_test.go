package mailread_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailread"
)

// TestAWordOfAnotherNamespaceIsPassedOver holds that an attribute counts only under the namespace that its
// element has for it, as in LibreOffice. Of each row nobody sees the word in the first letter, and everybody does in the
// second.
func TestAWordOfAnotherNamespaceIsPassedOver(t *testing.T) {
	t.Parallel()
	const secret = `<w:t>SECRET</w:t>`
	word := func(look string) string {
		return wordOf(t, `<w:p><w:r><w:rPr>`+look+`</w:rPr>`+secret+`</w:r></w:p>`, nil)
	}
	boxed := func(size string) string {
		return wordOf(t, `<w:p><w:r><w:drawing><wp:inline><wp:extent cy="900000" `+size+`/><wps:wsp><wps:txbx><w:txbxContent><w:p><w:r>`+secret+
			`</w:r></w:p></w:txbxContent></wps:txbx></wps:wsp></wp:inline></w:drawing></w:r></w:p>`, nil)
	}
	inked := func(about string) string {
		return word(`<w14:textFill><w14:solidFill><w14:srgbClr ` + about + `/></w14:solidFill></w14:textFill>`)
	}
	strict := func(look string) string {
		return wordOf(t, `<s:p xmlns:s="http://purl.oclc.org/ooxml/wordprocessingml/main"><s:r><s:rPr>`+look+`</s:rPr><s:t>SECRET</s:t></s:r></s:p>`, nil)
	}
	for name, c := range map[string]struct {
		hides, shows string
		way          mailread.SignKind
	}{
		"a switch":                          {word(`<w:vanish o:val="0"/>`), word(`<w:vanish w:val="0"/>`), mailread.SignNotShown},
		"one without a namespace":           {word(`<w:vanish val="0"/>`), word(`<w:vanish w:val="0" val="1"/>`), mailread.SignNotShown},
		"a color, before the one of Word":   {word(`<w:color o:val="000000" w:val="FFFFFF"/>`), word(`<w:color o:val="FFFFFF" w:val="000000"/>`), mailread.SignSameColor},
		"a color of 2010":                   {inked(`w:val="000000" w14:val="FFFFFF"`), inked(`w:val="FFFFFF" w14:val="000000"`), mailread.SignSameColor},
		"a switch in the strict form":       {strict(`<s:vanish o:val="0"/>`), strict(`<s:vanish s:val="0"/>`), mailread.SignNotShown},
		"one in both forms":                 {strict(`<s:vanish val="0"/>`), strict(`<s:vanish w:val="0"/>`), mailread.SignNotShown},
		"how wide a box is, which has none": {boxed(`w:cx="900000" cx="0"`), boxed(`w:cx="0" cx="900000"`), mailread.SignNoRoom},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkMarked(t, "a.docx", c.hides, c.shows, c.way)
		})
	}

	t.Run("a link", func(t *testing.T) {
		t.Parallel()
		const leads = "SECRET \u27e6link 1: https://example.com/a?b=c\u27e7"
		for about, text := range map[string]string{`o:id="rId2"`: "SECRET", `id="rId2"`: "SECRET", `r:href="rId2"`: "SECRET", `o:id="rId9" r:id="rId2"`: leads,
			`xmlns:q="http://purl.oclc.org/ooxml/officeDocument/relationships" q:id="rId2"`: leads} {
			if got, _ := textOfFile(t, "a.docx", wordOf(t, `<w:p><w:hyperlink `+about+`><w:r>`+secret+`</w:r></w:hyperlink></w:p>`, nil)); got != text {
				t.Errorf("a link that says %s reads as %q, not as %q", about, got, text)
			}
		}
	})
}
