package redact

import (
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"
)

// addressPieces are what decides where an address's password begins and ends, and words between.
var addressPieces = []string{
	"://", ":", "@", "/", "?", "#", " ", "\n", `"`, "'", `\n`, `\r`, `\`, "[", "]", "[::1]", ";", ",", "=", "$", "${A_1}", "${A:-b}",
	"sha256:", "8080", Marker + "aws-key]", addressMarker, passwordMarker, "pwd=", "Password", "tom", "\u00e9", "\xff",
	"${", "{env:", "$(", "{", "}", ")", "${PWD:-", ";a=",
}

// addressText is a text of what data names: a byte below their number one of [addressPieces], and
// any other byte itself.
func addressText(data []byte) string {
	var b strings.Builder
	for _, c := range data {
		if int(c) < len(addressPieces) {
			b.WriteString(addressPieces[c])
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// filledIn is what a program fills in, and leftOpen a user that ends within it; portAlone is what
// stands for a port, and portThenSettings a port and a driver's setting; variableAlone is a password
// that only names variables, and variableCut one that ends within a variable's name.
var (
	filledIn         = regexp.MustCompile(`(?i)(\$[{(]|\{(env|file|input|op|vault|keychain|keyring):)[^@})]*[})]`)
	leftOpen         = regexp.MustCompile(`(?i)(\$[{(]|\{(env|file|input|op|vault|keychain|keyring):)[^@})]*$`)
	variableAlone    = regexp.MustCompile(`^(\$\{[A-Za-z_][A-Za-z0-9_]*\})+$`)
	variableCut      = regexp.MustCompile(`^(\$\{[A-Za-z_][A-Za-z0-9_]*\})*\$\{([A-Za-z_][A-Za-z0-9_]*)?$`)
	portThenSettings = regexp.MustCompile(`^[0-9]+[;,][A-Za-z0-9_]+=`)
	portAlone        = regexp.MustCompile(`^([0-9]*$|[${<%])`)
)

// inVariable reports whether what a program fills in within password, with an `@` after it, holds a
// password's key at key and no value a pass took.
func inVariable(password string, key int) bool {
	for _, at := range filledIn.FindAllStringIndex(password, -1) {
		if at[0] < key && key < at[1] {
			return strings.Contains(strings.ReplaceAll(password[at[1]:], "@sha256:", ""), "@") &&
				!strings.Contains(password[key:at[1]], passwordMarker)
		}
	}
	return false
}

// plainAddresses is text as the address's rule alone redacts it, read a plain and slow way: each
// address cut out of the text, its markers blanked, then split at the signs that part it.
func plainAddresses(text string) string {
	const blank = "\x00"
	marker := regexp.MustCompile(`\[REDACTED:[a-z-]+\]`)
	upTo := func(s, signs string) string {
		if end := strings.IndexAny(s, signs); end >= 0 {
			return s[:end]
		}
		return s
	}
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		b.WriteByte(text[i])
		far, opens := strings.CutPrefix(text[i:min(len(text), i+MaxReach)], addressOpens)
		if !opens {
			continue
		}
		far = upTo(marker.ReplaceAllStringFunc(strings.ReplaceAll(far, blank, "x"), func(m string) string {
			return strings.Repeat(blank, len(m))
		}), "\"'` \t\n\f\r")
		address := upTo(far, "/?#")
		user, _, named := strings.Cut(filledIn.ReplaceAllStringFunc(address, func(m string) string {
			return strings.Repeat("x", len(m))
		}), ":")
		if !named || strings.HasPrefix(user, "[") {
			continue
		}
		from, password := i+len(addressOpens)+len(user)+1, address[len(user)+1:]
		far, _, _ = strings.Cut(far[len(user)+1:], addressOpens)
		for _, b := range escapedBreaks {
			password, _, _ = strings.Cut(password, b)
			far, _, _ = strings.Cut(far, b)
		}
		path := from + len(password)
		if len(far) > len(password) && !portAlone.MatchString(password) && !strings.Contains(address, "@") {
			password = far // no port stands before the path's sign, and no host
		}
		password = strings.ReplaceAll(password, "@sha256:", blank+"sha256:") // an image's digest
		key, end, read := -1, from+len(password), text[:min(len(text), i+MaxReach)]
		for j := i; key < 0 && j < end; j++ {
			if k := passwordRule(); !k.anchored.MatchString(read[j:]) || k.refuses.s(read, j) {
				continue
			}
			if key = j; inVariable(text[from:end], j-from) {
				key, path = -1, end // the password goes on past it, wherever its path begins
			}
		}
		port := portThenSettings.MatchString(password)
		if key >= 0 {
			password = password[:max(0, key-from)]
			port = port || portThenSettings.MatchString(password+"pwd=")
		} else {
			password = password[:max(0, strings.LastIndexByte(password, '@'))]
		}
		if port || key < 0 && variableAlone.MatchString(password) || key >= 0 && variableCut.MatchString(password) ||
			key >= 0 && leftOpen.MatchString(address[:len(user)+1]) || key > path && !strings.Contains(text[path:key], "@") {
			continue
		}
		if strings.Trim(password, blank) == "" {
			continue
		}
		b.WriteString(text[i+1:from] + addressMarker)
		i = from + len(password) - 1
	}
	return b.String()
}

// addressReadPlainly fails t where the address's rule reads text otherwise than [plainAddresses]
// does, or where a second pass, or the stages where asked, redact it otherwise than the first pass.
func addressReadPlainly(t *testing.T, text string, stages bool) {
	t.Helper()
	address := rules()[len(rules())-2]
	if address.keyed != addressRule() {
		t.Fatal("the rule before the password's is not the address's")
	}
	if got, want := address.apply(text), plainAddresses(text); got != want {
		t.Fatalf("%q:\n   read %q\nplainly %q", text, got, want)
	}
	once := Secrets(text)
	if twice := Secrets(once); twice != once {
		t.Fatalf("%q:\n once %q\ntwice %q", text, once, twice)
	}
	if !stages {
		return
	}
	if got := staged(text); got != once {
		t.Fatalf("%q: the stages %s", text, parted(got, once))
	}
}

// AN ADDRESS IS READ AS A PLAIN READING READS IT ([plainAddresses]), over texts of every sign that
// parts one, in any order.
//
// Mutation: keep a password's first `@` as its end, or read one marker less than there is, and a
// text here parts.
func TestAnAddressIsReadAsAPlainReadingReadsIt(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(3870, 3))
	for trial := range 20_000 {
		data := make([]byte, 1+r.IntN(14))
		for i := range data {
			if data[i] = byte(r.IntN(len(addressPieces) + 8)); r.IntN(4) == 0 {
				data[i] = byte(r.IntN(3)) // an address's own signs, often enough to make one
			}
		}
		addressReadPlainly(t, addressText(data), trial%50 == 0)
	}
}

// AN ADDRESS IS READ AS WHOLE WHEREVER A STAGE'S WINDOW ENDS IN IT, at the byte past which it trusts
// no decision ([stageAdvance]) and at its last ([stageStep]), whether a password follows further on
// or what looked like one is none, and beside a key whose block asks what the rule claims.
//
// Mutation: trust an address before all it reads stands in the window ([ruleStage.trusted]), and
// a tag before a digest, or a key's piece, is read otherwise.
func TestAnAddressIsReadAsWholeWhereverAWindowEndsInIt(t *testing.T) {
	t.Parallel()
	const begin = "-----BEGIN PRIVATE KEY----- "
	for name, address := range map[string]string{
		"a password": "https://tom:p@ss@git.example.com", "a tag and digest": "docker://alpine:3.19@sha256:9f86",
		"a / in a password": "https://tom:p/ss@git.example.com", "a path's @": "https://git.example.com:80/tom@example.com",
		"beside a key":         begin + testKeyLine + "https://" + testKeyLine[:20] + ":p@ss@h",
		"a digest beside one":  begin + testKeyLine + "https://" + testKeyLine[:20] + ":3@sha256:9f86",
		"no password by a key": begin + testKeyLine + "https://" + testKeyLine[:20] + ":3 @h",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for cut := strings.LastIndex(address, "://"); cut <= len(address); cut++ {
				for _, edge := range []int{stageAdvance, stageStep} {
					text := strings.Repeat("ok\n", edge/3+1)[:edge-cut-1] + "\n" + address + strings.Repeat("\nok", stageStep/3)
					if got, want := staged(text), Secrets(text); got != want {
						t.Fatalf("cut after %q at %d: the stages %s", address[:cut], edge, parted(got, want))
					}
				}
			}
		})
	}
}

// AN ADDRESS'S WORD SHARES ITS BYTES, AND BOTH FIT at [claimsPerByte]: its `://` opens with the `:`
// that may close a password's key, and an AWS secret's key may be its user. The value and `@`
// behind it are no word's, and with them the two words and the value's claim fit. A password's key
// in the user leaves the address no word ([addressPassword]).
//
// Mutation: claim an address's word where no `@` ends its password, and the two are too dense.
func TestAnAddressesWordSharesItsBytes(t *testing.T) {
	t.Parallel()
	for _, k := range runKeys(t) {
		inUser := 2
		if k.marker == passwordMarker {
			inUser = 1
		}
		for text, want := range map[string]int{k.text + "://:x@": 2, addressOpens + k.text + "=:x@": inUser} {
			tokens, words, _ := claimed(text)
			if n := len(words)*wordBytes + len(tokens)*tokenBytes; len(words) != want || n > claimsPerByte*len(text) {
				t.Errorf("%q: %d words, not %d, or %d bytes of claims, past %d a byte: %v", text, len(words), want, n,
					claimsPerByte, words)
			}
		}
	}
}

// FuzzAnAddressIsReadAsAPlainReadingReadsIt is [TestAnAddressIsReadAsAPlainReadingReadsIt] over any
// text.
func FuzzAnAddressIsReadAsAPlainReadingReadsIt(f *testing.F) {
	for _, seed := range []string{
		"https\x00tom\x01hunter2\x02h/x", "\x00\x01a\x02b\x02h", "x\x00h\x018080/a\x02b", "\x00\x18\x01x\x02h", "\x00a\x01\x14\x02h",
		"\x00a\x011;\x1bx\x02h", "\x00a\x013\x02\x16ab", "\x00\x0f\x018080\x02h", "\x1b\x00a\x01b\x02h", "\x00a\x01b\x0ac\x02h",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) { addressReadPlainly(t, addressText(data), len(data)%8 == 0) })
}
