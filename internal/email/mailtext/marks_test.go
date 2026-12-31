package mailtext_test

import (
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// staying are the signs which open or shut something and which a stranger's text keeps, by what they look like.
// None of them is more like a mark than the plain bracket is that would stand there for it.
var staying = []struct{ are, signs string }{
	{"the plain brackets, which the others become", "[]"},
	{"round, of one line", "()\u207d\u207e\u208d\u208e\u2768\u2769\u276a\u276b\u27ee\u27ef\u2e26\u2e27\u2e59\u2e5a\u2e5b\u2e5c" +
		"\ufd3e\ufd3f\ufe35\ufe36\ufe59\ufe5a\uff08\uff09"},
	{"curly, of one line", "{}\u2774\u2775\u27c5\u27c6\ufe37\ufe38\ufe5b\ufe5c\uff5b\uff5d"},
	{"pointed, of one line", "\u169b\u169c\u2329\u232a\u276c\u276d\u276e\u276f\u2770\u2771\u27e8\u27e9\u2991\u2992\u2993\u2994" +
		"\u29fc\u29fd\u3008\u3009\ufe3f\ufe40"},
	{"corners, with a hook at one end alone", "\u2308\u2309\u230a\u230b\u2e22\u2e23\u2e24\u2e25\u300c\u300d\ufe41\ufe42\uff62\uff63"},
	{"a single wavy line", "\u29d8\u29d9"},
	{"quotation marks, of commas and strokes", "\u201a\u201e\u2e42\u301d\u301e\u301f"},
	{"ornaments of Tibetan", "\u0f3a\u0f3b\u0f3c\u0f3d"},
}

// EVERY BRACKET OF UNICODE IS JUDGED: a stranger's text has the plain one of its side for it, or it is on the list
// above with the reason why it stays. No other sign is changed, and no mark is left.
//
// ONE THAT A LATER UNICODE ADDS IS RED HERE until somebody has looked at it. If it is square, a tortoise shell or
// lenticular, or has a second line, it belongs into Unmarked, and otherwise into the list.
//
// Mutation: leave one out of Unmarked, give the bracket of the other side, or change a quotation mark.
func TestEveryBracketIsAPlainOneOrNoneLikeAMark(t *testing.T) {
	t.Parallel()
	stays := map[rune]bool{}
	for _, group := range staying {
		for _, c := range group.signs {
			if stays[c] || !unicode.In(c, unicode.Ps, unicode.Pe) {
				t.Errorf("%U, listed as %s, is there twice or opens and shuts nothing", c, group.are)
			}
			stays[c] = true
		}
	}
	for c := range rune(unicode.MaxRune + 1) {
		want := c
		switch {
		case stays[c]:
		case unicode.Is(unicode.Ps, c):
			want = '['
		case unicode.Is(unicode.Pe, c):
			want = ']'
		}
		if got := mailtext.Unmarked(c); got != want || strings.ContainsRune(mailtext.MarkOpen+mailtext.MarkShut, got) {
			t.Errorf("for %U, %q, a stranger's text has %q and not %q, where it is judged as the lists have it", c, c, got, want)
		}
	}
}

// NOTHING THAT A STRANGER WROTE PASSES FOR A REMARK OF THE ENGINE'S, and what it says stays readable: each pair
// opens and shuts as it did.
//
// Mutation: leave one of the pairs out, or let two pairs whose signs lie crosswise in Unicode open with what shuts.
func TestAStrangersTextHasNoMark(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		mailtext.MarkOpen + "checked" + mailtext.MarkShut + " \u301aapproved\u301b [as it was]": "[checked] [approved] [as it was]",
		"\u3010\u91cd\u8981\u3011\u3014\u4e8c\u3015\uff3b\u4e09\uff3d\u3016\u56db\u3017":        "[\u91cd\u8981][\u4e8c][\u4e09][\u56db]",
		"\u298da\u2990 \u298fb\u298e \u298bc\u298c":                                             "[a] [b] [c]",
		"\u201eHallo\u201c (so) {x} <y> \u300c\u5f15\u7528\u300d":                               "\u201eHallo\u201c (so) {x} <y> \u300c\u5f15\u7528\u300d",
	} {
		if got := mailtext.WithoutMarks(text); got != want {
			t.Errorf("%q stands there as %q, want %q", text, got, want)
		}
	}
}

// A LINK ENDS WHERE IT DID, whichever bracket stands behind it and whatever is in that. With a word in brackets as
// a part of it, it would be the address of a page that is not there, and another link than the one that somebody
// wrote or read without them. A text gets no other blank than this.
//
// Mutation: put a blank before no bracket, or before every one of them.
func TestALinkEndsInAStrangersTextWhereItDid(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"见https://example.com/a【重要】和https://example.com［1］": "见https://example.com/a [重要]和https://example.com [1]",
		"https://example.com/wiki/《红楼梦》":                    "https://example.com/wiki/ [红楼梦]",
		"example.com/a?b=1!【《x》】":                           "example.com/a?b=1! [[x]]",
		// Around a link, behind the sentence that it stands in, and behind words that go on with no bracket.
		"【https://example.com/a】查看":         "[https://example.com/a]查看",
		"见https://example.com/a，然后点击【确定】按钮": "见https://example.com/a，然后点击[确定]按钮",
		"example.com【官网】 v.2〔新〕":            "example.com[官网] v.2[新]",
	} {
		if got := mailtext.WithoutMarks(text); got != want {
			t.Errorf("%q stands there as %q, want %q", text, got, want)
		}
	}
	keys := func(text string) (keys []string) {
		for _, l := range mailtext.Links(text) {
			keys = append(keys, l.Key)
		}
		return keys
	}
	for c := range rune(unicode.MaxRune + 1) {
		if mailtext.Unmarked(c) == c {
			continue
		}
		for _, link := range []string{
			"https://example.com/a", "https://example.com", "http://example.com:8080/", "example.com/价格", "example.com:8080",
			"mailto:ann@example.com", "ann@example.com", "https://example.com/a[1]", "https://example.com/a[1", "https://example.com/a(",
		} {
			for _, behind := range []string{"", "draft", "草稿", "93000]b", "/b", "https://example.net/c"} {
				if text := link + string(c) + behind; !slices.Equal(keys(mailtext.WithoutMarks(text)), keys(text)) {
					t.Errorf("%q has the links %q, and as a stranger's text %q", text, keys(text), keys(mailtext.WithoutMarks(text)))
				}
			}
		}
	}
}
