package mailread

import (
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// asPainted is what a code says that stands for several letters, as in "fi" or in a pair of
// Arabic ones, in the order that its letters stand in on the page: from left to right.
func asPainted(text string) string {
	signs := []rune(text)
	if len(signs) < 2 || !isLeftward(text) {
		return text
	}
	slices.Reverse(signs)
	return string(signs)
}

// letterset is what each byte of a text stands for in one of the sets that PDF has names
// for (ISO 32000-1, annex D).
type letterset [256]string

// lettersetOf is the one with a name, or that of a font that names none.
func lettersetOf(name pdfName) *letterset {
	switch name {
	case "WinAnsiEncoding":
		return windowsSet()
	case "MacRomanEncoding":
		return macSet()
	case "Symbol":
		return symbolSet()
	case "ZapfDingbats":
		return dingbatSet()
	}
	return standardSet()
}

// oneByOne is a set by what a list says of the bytes from one on, a sign for each.
func (s *letterset) oneByOne(from int, signs string) {
	for _, c := range signs {
		if s[from] = string(c); c == utf8.RuneError {
			s[from] = ""
		}
		from++
	}
}

// allBytes are the bytes that the older sets of a computer have signs for.
func allBytes() []byte {
	all := make([]byte, 0, 256)
	for c := ' '; c < 256; c++ {
		all = append(all, byte(c))
	}
	return all
}

var windowsSet = sync.OnceValue(func() *letterset {
	s := &letterset{}
	s.oneByOne(' ', mailtext.Decode("windows-1252", allBytes()))
	return s
})

var macSet = sync.OnceValue(func() *letterset {
	s := &letterset{}
	s.oneByOne(' ', mailtext.Decode("macintosh", allBytes()))
	return s
})

var standardSet = sync.OnceValue(func() *letterset {
	s := &letterset{}
	s.oneByOne(' ', mailtext.Decode("us-ascii", allBytes()[:'\x7f'-' ']))
	s['\''], s['`'] = "\u2019", "\u2018"
	s.oneByOne(0xa1, "\u00a1\u00a2\u00a3\u2044\u00a5\u0192\u00a7\u00a4'\u201c\u00ab\u2039\u203a\ufb01\ufb02\ufffd\u2013\u2020\u2021"+
		"\u00b7\ufffd\u00b6\u2022\u201a\u201e\u201d\u00bb\u2026\u2030\ufffd\u00bf\ufffd`\u00b4\u02c6\u02dc\u00af\u02d8\u02d9\u00a8"+
		"\ufffd\u02da\u00b8\ufffd\u02dd\u02db\u02c7\u2014")
	s.oneByOne(0xe1, "\u00c6\ufffd\u00aa\ufffd\ufffd\ufffd\ufffd\u0141\u00d8\u0152\u00ba\ufffd\ufffd\ufffd\ufffd\ufffd\u00e6"+
		"\ufffd\ufffd\ufffd\u0131\ufffd\ufffd\u0142\u00f8\u0153\u00df")
	return s
})

var symbolSet = sync.OnceValue(func() *letterset {
	s := *standardSet()
	s.oneByOne('A', "\u0391\u0392\u03a7\u0394\u0395\u03a6\u0393\u0397\u0399\u03d1\u039a\u039b\u039c\u039d\u039f\u03a0\u0398\u03a1"+
		"\u03a3\u03a4\u03a5\u03c2\u03a9\u039e\u03a8\u0396")
	s.oneByOne('a', "\u03b1\u03b2\u03c7\u03b4\u03b5\u03c6\u03b3\u03b7\u03b9\u03d5\u03ba\u03bb\u03bc\u03bd\u03bf\u03c0\u03b8\u03c1"+
		"\u03c3\u03c4\u03c5\u03d6\u03c9\u03be\u03c8\u03b6")
	s.oneByOne(0xa0, "\u20ac\u03d2\u2032\u2264\u2044\u221e\u0192\u2663\u2666\u2665\u2660\u2194\u2190\u2191\u2192\u2193\u00b0\u00b1"+
		"\u2033\u2265\u00d7\u221d\u2202\u2022\u00f7\u2260\u2261\u2248\u2026")
	return &s
})

var dingbatSet = sync.OnceValue(func() *letterset {
	s := &letterset{}
	s[' '] = " "
	for c := 0x21; c < 0x7f; c++ { // Unicode has them in their old order, but for a few
		s[c] = string(rune(0x2700 + c - ' '))
	}
	for c, sign := range map[byte]string{
		0x25: "\u260e", 0x2a: "\u261b", 0x2b: "\u261e", 0x48: "\u2605", 0x6c: "\u25cf", 0x6e: "\u25a0", 0x73: "\u25b2",
		0x74: "\u25bc", 0x75: "\u25c6", 0x77: "\u25d7",
	} {
		s[c] = sign
	}
	return s
})

// letterNamed is what a letter says whose name is as fonts have them (Adobe's glyph list
// and the rules beside it), or nothing for a name that says nothing, such as g17.
func letterNamed(name string) string {
	name, _, _ = strings.Cut(name, ".") // behind it stands how it is drawn: a.sc
	if first, second, ok := strings.Cut(name, "_"); ok && first != "" {
		return letterNamed(first) + letterNamed(second)
	}
	if len(name) == 1 {
		return name
	}
	if sign, ok := letterNames()[name]; ok {
		return sign
	}
	if hex, ok := strings.CutPrefix(name, "uni"); ok && len(hex) >= 4 && len(hex)%4 == 0 {
		var b strings.Builder
		for ; hex != ""; hex = hex[4:] {
			n, err := strconv.ParseUint(hex[:4], 16, 16)
			if err != nil {
				return ""
			}
			b.WriteRune(rune(n))
		}
		return b.String()
	}
	if hex, ok := strings.CutPrefix(name, "u"); ok && 4 <= len(hex) && len(hex) <= 6 {
		if n, err := strconv.ParseUint(hex, 16, 21); err == nil {
			return string(rune(n))
		}
	}
	// A letter with a sign on it: eacute, or Scaron.
	_, size := utf8.DecodeRuneInString(name)
	for i, accent := range []string{
		"grave", "acute", "circumflex", "tilde", "macron", "breve", "dotaccent", "dieresis", "ring", "hungarumlaut", "caron",
		"commaaccent", "cedilla", "ogonek",
	} {
		if name[size:] == accent {
			signs := []rune("\u0300\u0301\u0302\u0303\u0304\u0306\u0307\u0308\u030a\u030b\u030c\u0326\u0327\u0328")
			return norm.NFC.String(name[:size] + string(signs[i]))
		}
	}
	return ""
}

// letterNames are the names of those that are no plain letters.
var letterNames = sync.OnceValue(func() map[string]string {
	words := strings.Fields(namesOfLetters)
	names := make(map[string]string, len(words)/2+8)
	for i := 0; i < len(words); i += 2 {
		names[words[i]] = words[i+1]
	}
	for _, name := range []string{"space", "nbspace", "nonbreakingspace"} {
		names[name] = " "
	}
	names["sfthyphen"], names["softhyphen"] = "-", "-"
	return names
})

const namesOfLetters = `zero 0 one 1 two 2 three 3 four 4 five 5 six 6 seven 7 eight 8 nine 9 exclam ! quotedbl " ` +
	`numbersign # dollar $ percent % ampersand & quotesingle ' parenleft ( parenright ) asterisk * plus + comma , ` +
	`hyphen - minus − period . slash / colon : semicolon ; less < equal = greater > question ? at @ bracketleft [ ` +
	`backslash \ bracketright ] asciicircum ^ underscore _ grave ` + "`" + ` braceleft { bar | braceright } asciitilde ~ ` +
	`quoteleft ‘ quoteright ’ quotedblleft “ quotedblright ” quotesinglbase ‚ quotedblbase „ quoteleftbase ‚ ` +
	`guillemotleft « guillemotright » guilsinglleft ‹ guilsinglright › endash – emdash — bullet • ellipsis … dagger † ` +
	`daggerdbl ‡ perthousand ‰ paragraph ¶ section § copyright © registered ® trademark ™ degree ° plusminus ± ` +
	`multiply × divide ÷ mu µ onehalf ½ onequarter ¼ threequarters ¾ onesuperior ¹ twosuperior ² threesuperior ³ ` +
	`ordfeminine ª ordmasculine º exclamdown ¡ questiondown ¿ cent ¢ sterling £ yen ¥ currency ¤ Euro € euro € ` +
	`florin ƒ fraction ⁄ periodcentered · middot · brokenbar ¦ logicalnot ¬ macron ¯ cedilla ¸ dieresis ¨ acute ´ ` +
	`circumflex ˆ caron ˇ breve ˘ ring ˚ tilde ˜ ogonek ˛ dotaccent ˙ hungarumlaut ˝ AE Æ ae æ OE Œ oe œ Oslash Ø ` +
	`oslash ø Lslash Ł lslash ł germandbls ß dotlessi ı dotlessj ȷ Eth Ð eth ð Thorn Þ thorn þ Dcroat Đ dcroat đ ` +
	`dbar đ hbar ħ Hbar Ħ kgreenlandic ĸ Eng Ŋ eng ŋ longs ſ ff ff fi fi fl fl ffi ffi ffl ffl st st ` +
	`Alpha Α Beta Β Gamma Γ Delta Δ Epsilon Ε Zeta Ζ Eta Η Theta Θ Iota Ι Kappa Κ Lambda Λ Mu Μ Nu Ν Xi Ξ Omicron Ο ` +
	`Pi Π Rho Ρ Sigma Σ Tau Τ Upsilon Υ Phi Φ Chi Χ Psi Ψ Omega Ω alpha α beta β gamma γ delta δ epsilon ε zeta ζ ` +
	`eta η theta θ iota ι kappa κ lambda λ nu ν xi ξ omicron ο pi π rho ρ sigma σ sigma1 ς tau τ upsilon υ phi φ ` +
	`chi χ psi ψ omega ω theta1 ϑ phi1 ϕ omega1 ϖ infinity ∞ partialdiff ∂ summation ∑ product ∏ radical √ ` +
	`integral ∫ approxequal ≈ notequal ≠ lessequal ≤ greaterequal ≥ lozenge ◊ arrowleft ← arrowup ↑ arrowright → ` +
	`arrowdown ↓ arrowboth ↔ proportional ∝ equivalence ≡ element ∈ emptyset ∅ intersection ∩ union ∪ similar ∼ ` +
	`universal ∀ existential ∃ nabla ∇ gradient ∇ angle ∠ logicaland ∧ logicalor ∨ minute ′ second ″ prime ′ ` +
	`club ♣ diamond ♦ heart ♥ spade ♠ filledbox ■ H22073 □ H18543 ▪ H18533 ■ H18551 ▫ triagup ▲ triagdn ▼ circle ○ ` +
	`checkmark ✓ checkbox ☐ checkboxchecked ☑ openbullet ◦ visiblespace ␣ asteriskmath ∗ circlecopyrt © square □ ` +
	`triangle △ overline ‾ micro µ ij ĳ IJ Ĳ`

// plainLetters is text with each sign that stands for two letters, as fi has one, or for the
// form that an Arabic letter takes between others, written as what it stands for.
func plainLetters(text string) string {
	if !strings.ContainsFunc(text, isLetterForm) {
		return text
	}
	var b strings.Builder
	for _, c := range text {
		if isLetterForm(c) {
			b.WriteString(norm.NFKC.String(string(c)))
		} else {
			b.WriteRune(c)
		}
	}
	return b.String()
}

func isLetterForm(c rune) bool {
	return 0xfb00 <= c && c <= 0xfdfb && c != 0xfd3e && c != 0xfd3f || 0xfe70 <= c && c <= 0xfefc
}

// symbolOf is what a sign shows of the fonts Symbol and Wingdings, which Microsoft's
// programs write as places that Unicode leaves to everybody. The others are not known.
func symbolOf(c rune) rune {
	switch c {
	case 0xf0b7, 0xf09f:
		return '\u2022'
	case 0xf0a7, 0xf06e:
		return '\u25aa'
	case 0xf0fc, 0xf050:
		return '\u2713'
	case 0xf0fb, 0xf04f:
		return '\u2717'
	case 0xf0fe, 0xf052:
		return '\u2611'
	case 0xf0fd, 0xf078, 0xf051:
		return '\u2612'
	case 0xf0a8, 0xf06f, 0xf071, 0xf0a3:
		return '\u2610'
	case 0xf0e0, 0xf0e8, 0xf0d8:
		return '\u2192'
	case 0xf076:
		return '\u2756'
	case 0xf04a:
		return '\u263a'
	}
	return c
}

// standardWidths are how wide the letters are, from the blank to ~ and in thousandths of
// their size, of the fonts that a PDF need not hold and may use without saying it. The
// slanted ones are nearly as wide.
var standardWidths = map[string]string{
	"Helvetica": "278 278 355 556 556 889 667 191 333 333 389 584 278 333 278 278 556 556 556 556 556 556 556 556 556 556 " +
		"278 278 584 584 584 556 1015 667 667 722 722 667 611 778 722 278 500 667 556 833 722 778 667 778 722 667 611 722 " +
		"667 944 667 667 611 278 278 278 469 556 333 556 556 500 556 556 278 556 556 222 222 500 222 833 556 556 556 556 " +
		"333 500 278 556 500 722 500 500 500 334 260 334 584",
	"Helvetica-Bold": "278 333 474 556 556 889 722 238 333 333 389 584 278 333 278 278 556 556 556 556 556 556 556 556 556 " +
		"556 333 333 584 584 584 611 975 722 722 722 722 667 611 778 722 278 556 722 611 833 722 778 667 778 722 667 611 " +
		"722 667 944 667 667 611 333 278 333 584 556 333 556 611 556 611 556 333 611 611 278 278 556 278 889 611 611 611 " +
		"611 389 556 333 611 556 778 556 556 500 389 280 389 584",
	"Times": "250 333 408 500 500 833 778 180 333 333 500 564 250 333 250 278 500 500 500 500 500 500 500 500 500 500 278 " +
		"278 564 564 564 444 921 722 667 667 722 611 556 722 722 333 389 722 611 889 722 722 556 722 667 556 611 722 722 " +
		"944 722 722 611 333 278 333 469 500 333 444 500 444 500 444 333 500 500 278 278 500 278 778 500 500 500 500 333 " +
		"389 278 500 500 722 500 500 444 480 200 480 541",
	"Times-Bold": "250 333 555 500 500 1000 833 278 333 333 500 570 250 333 250 278 500 500 500 500 500 500 500 500 500 " +
		"500 333 333 570 570 570 500 930 722 667 722 722 667 611 778 778 389 500 778 667 944 722 778 611 778 722 556 667 " +
		"722 722 1000 722 722 667 333 278 333 581 500 333 500 556 444 556 444 333 500 556 278 333 556 278 833 556 500 556 " +
		"556 444 389 333 556 500 722 500 500 444 394 220 394 520",
}

// standardFont is the one of these that a font with this name is like, or Courier.
func standardFont(name string) (like string) {
	switch has := func(part string) bool { return strings.Contains(name, part) }; {
	case has("Courier"), has("Mono"):
		return "Courier"
	case has("Times"), has("Serif"):
		like = "Times"
	default:
		like = "Helvetica"
	}
	if strings.Contains(name, "Bold") {
		like += "-Bold"
	}
	return like
}

// standardWidth is how wide a letter of one of these is, in letters of size 1.
func standardWidth(font, letter string) float64 {
	if font == "Courier" {
		return 0.6
	}
	c, _ := utf8.DecodeRuneInString(norm.NFD.String(letter)) // without its accent
	if c < ' ' || c > '~' {
		if c == '\u2014' || c == '\u2026' {
			return 1
		}
		return 0.5
	}
	width, _ := strconv.Atoi(strings.Fields(standardWidths[font])[c-' '])
	return float64(width) / 1000
}
