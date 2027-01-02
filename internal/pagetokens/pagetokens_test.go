package pagetokens_test

import (
	"strings"
	"testing"

	"golang.org/x/net/html"

	"github.com/crewlet/crewlet/internal/pagetokens"
)

// read is what the tokens of a page are: its words but for those of its scripts, and the page again
// as they were read from it.
func read(z *pagetokens.Tokenizer) (words, page string) {
	inScript := false
	for {
		kind := z.Next()
		page += string(z.Raw())
		switch kind {
		case html.ErrorToken:
			return words, page
		case html.TextToken:
			if !inScript {
				words += string(z.Text())
			}
		default:
			name, _ := z.TagName()
			inScript = kind == html.StartTagToken && string(name) == "script"
		}
	}
}

// A SCRIPT ENDS WHERE BROWSERS END IT, whatever its comments hold, and the tokens of a page are all
// of the page, none of it twice.
//
// Mutation: read as the library does, which ends a comment at any <; end one at an end tag that is
// the inner script's, or leave it at no -->; take a <script> for an inner one outside of a comment.
func TestAScriptEndsWhereBrowsersEndIt(t *testing.T) {
	t.Parallel()
	for page, want := range map[string]string{
		"<script>in</script>out":                                                                    "out",
		"<script><!-- a < b </script>out":                                                           "out",
		"<script><!-- a < b --> <script></script>out":                                               "out",
		"<script><!-- a < b <script>in</script>in</script>out":                                      "out",
		"<script><!--<!<SCRIPT/></Script >in</script\n>out":                                         "out",
		"<script>a < b <!-- < <script>in</script>in</script>out":                                    "out",
		"<script><!-- < <script>--> in</script>out":                                                 "out",
		"<script><!--> < <script></script>out":                                                      "out",
		"<script><!---> < <script></script>out":                                                     "out",
		"<script><!---- < <script>in</script>in</script>out":                                        "out",
		"<script><!-- < <scripts></script>out":                                                      "out",
		"<script><!-- < <script></scripts></script>in</script>":                                     "",
		"<script><!-- < <script>in</script>in":                                                      "",
		"<script><!-- < <script>in</script>in</script":                                              "",
		"<title><!-- < <script></title>out<b>":                                                      "<!-- < <script>out",
		"a<script><!-- < <script></script>in</script>b<script><!-- < <script></script>in</script>c": "abc",
		"<script>\r\x00<!-- < <script></script>\r\n</script>\r\nout":                                "\nout",
	} {
		words, all := read(pagetokens.New([]byte(page)))
		if words != want {
			t.Errorf("the words of %q are %q, want %q", page, words, want)
		}
		if all != page {
			t.Errorf("%q was read as %q", page, all)
		}
	}
}

// WHAT A READER ASKS OF THE LIBRARY HOLDS BEHIND SUCH A SCRIPT TOO: a drawing has sections of text,
// and a script in one is no text.
//
// Mutation: read on without the one, or look for a script's end in spite of the other.
func TestWhatAReaderAsksForHolds(t *testing.T) {
	t.Parallel()
	page := "<script><!-- < <script></script></script><![CDATA[a<b]]>"
	z := pagetokens.New([]byte(page))
	z.AllowCDATA(true)
	if words, all := read(z); !strings.HasSuffix(words, "a<b") || all != page {
		t.Errorf("%q has the words %q and was read as %q", page, words, all)
	}

	section := "<![CDATA[<!-- < <script></script>]]>"
	z = pagetokens.New([]byte("<script/>" + section + "b</script>"))
	z.AllowCDATA(true)
	z.Next()
	z.NextIsNotRawText()
	if z.Next(); string(z.Raw()) != section {
		t.Errorf("behind a script that is no text stands %q, want %q", z.Raw(), section)
	}
}
