package redact

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Written is [Secrets] of text, a file at name that is kept and written back for a program to
// read. A PASSWORD'S VALUE THAT ONLY SAYS WHERE THE PASSWORD IS stays as written:
// `PASSWORD=$DB_PASSWORD`, `password = os.environ["DB_PASSWORD"]` and `password: string;` hold
// none, and with a marker in its place the program no longer runs.
//
// Secrets leans to hide, since a marker costs a reader nothing. Here one breaks a file, so each
// value is judged, and hidden where it may be the password itself: a quoted string, a default,
// a bare word of a text whose language needs no quotes. Where a person or a model is shown the
// text, Secrets is the pass to use, whatever this one left.
func Written(name, text string) string {
	if text == "" {
		return text
	}
	lang := languageOf(name, text)
	text = markKeys(text, keySpans(text))
	table := rules()
	last := len(table) - 1 // the password's, after every other
	for _, r := range table[:last] {
		var keep func(from, to int) (int, bool)
		if r.keyed == addressRule() {
			keep = (&judged{text: text, code: codeReader{text: text, opens: lang.quotes}}).addressRefers
		}
		text = r.applyBut(text, keep)
	}
	j := &judged{text: text, lang: lang, code: codeReader{text: text, opens: lang.opens}}
	return table[last].bounded(&boundFunc{s: j.names}).applyBut(text, j.refers)
}

// language is what the way a file is written tells of a password's value there. The zero value
// is every other file's, where a word outside quotes may be a string.
type language struct {
	// opens is what opens a string or a comment, and what ends it, where every string is quoted.
	opens [][2]string

	// blocks are the words a line opens with that a colon ends: `if not password:`.
	blocks []string

	// lines says that a line's end ends an assignment: `DB_PASSWORD=` is an empty one.
	lines bool

	// quotes is what opens a string and what ends it, where a variable in single quotes is none:
	// `'$ecret1'` is a word.
	quotes [][2]string
}

var (
	python = language{
		opens:  [][2]string{{"#", "\n"}, {`"""`, `"""`}, {`'''`, `'''`}, {`"`, `"`}, {`'`, `'`}},
		blocks: []string{"if", "elif", "while", "for", "with", "async", "except", "case", "class"},
	}
	script = language{ // JavaScript, TypeScript, Go and JSON
		opens:  [][2]string{{"//", "\n"}, {"/*", "*/"}, {"`", "`"}, {`"`, `"`}, {`'`, `'`}},
		blocks: []string{"case"},
	}
	shell = language{lines: true, quotes: [][2]string{{`"`, `"`}, {`'`, `'`}}}
)

// languageOf is the language of text, the file at name: told by the name's ending, or, where it
// has none, by the program its first line names. JSX is none of them: its page's text is bare.
func languageOf(name, text string) language {
	if strings.HasPrefix(path.Base(name), ".env") {
		return shell
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".py", ".pyw", ".pyi":
		return python
	case ".js", ".mjs", ".cjs", ".ts", ".mts", ".cts", ".go", ".json", ".jsonc", ".json5":
		return script
	case ".sh", ".bash", ".zsh", ".ksh", ".env":
		return shell
	case "":
		first, _, _ := strings.Cut(text, "\n")
		switch program := interpreter().FindStringSubmatch(first); {
		case program == nil:
		case program[1] != "":
			return python
		case program[2] != "":
			return script
		default:
			return shell
		}
	}
	return language{}
}

// interpreter is a script's first line that names a program of a [language]: Python, one of
// JavaScript's, a shell.
var interpreter = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^#!.*[/ ](?:(python[0-9.]*)|(node|deno|bun|tsx)|(?:ba|da|z|k|a)?sh)(?:\s|$)`)
})

// judged is a file's text, every other secret in it replaced, as its passwords' keys and values
// are judged: each no earlier in it than the one before.
type judged struct {
	text string
	lang language
	code codeReader
}

// maxJudgedBytes is how far from a password's key or its value the text is read to judge one:
// more than an expression's line. A reference that runs past it is hidden.
const maxJudgedBytes = 512

// names reports whether the password's key from start to end, the whitespace after its separator
// with it, names a value here, and where to read on: past one that names none, or at the value
// where its type stands before it ([rule.bound]). It names none where its colon ends a condition
// or opens a shell's line, or its line ends the assignment, or where the next line is no
// value's: a program's statement, another assignment, a fence.
func (j *judged) names(text string, start, end int) (bool, int) {
	key := start + len(strings.TrimRight(text[start:end], " \t\r\n\f"))
	line, whole := text[max(0, start-maxJudgedBytes):key], start <= maxJudgedBytes
	if i := strings.LastIndexByte(line, '\n'); i >= 0 {
		line, whole = line[i+1:], true
	}
	if whole && j.lang.endsBlock(line) || j.lang.lines && strings.Contains(text[start:key], "\n") {
		return false, end
	}
	if value := j.typed(key); value > 0 {
		return true, value
	}
	if next := text[end:min(len(text), end+maxJudgedBytes)]; strings.Contains(text[key:end], "\n") {
		assigns := strings.HasSuffix(line, "=")
		if assigns && (j.lang.lines || assigned().MatchString(next)) || stated().MatchString(next) {
			return false, end
		}
	}
	return true, 0
}

// endsBlock reports whether line, up to a separator, is a statement's that a colon ends, and the
// separator that colon: not one within brackets, or after another.
func (l language) endsBlock(line string) bool {
	line = strings.TrimLeft(line, " \t")
	word := line[:len(line)-len(strings.TrimLeft(line, "abcdefghijklmnopqrstuvwxyz"))]
	if !slices.Contains(l.blocks, word) || strings.IndexByte(line, ':') < len(line)-1 {
		return false
	}
	depth := 0
	for _, c := range line {
		switch c {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		}
	}
	return depth == 0
}

// typed is where the value begins of a password's key whose separator, ending at at, is
// followed by the value's type and a `=`, as in `password: str = "hunter2"`, or 0.
func (j *judged) typed(at int) int {
	line, _, _ := strings.Cut(j.text[at:min(len(j.text), at+maxJudgedBytes)], "\n")
	end := strings.IndexByte(line, '=')
	if end < 0 || j.text[at-1] != ':' {
		return 0
	}
	if j.lang.opens != nil && j.code.at(at) {
		end = typeEnd(line)
	} else if !typeName().MatchString(line[:end]) {
		return 0
	}
	if end < 0 || strings.TrimSpace(line[:end]) == "" || strings.ContainsAny(line[end-1:end], "!<>+-*/%&|^~:") {
		return 0 // no type, or an operator that ends in `=`
	}
	return passwordTrailEnd(j.text, at+end+1)
}

// typeEnd is where the first `=` of line, a program's, stands outside brackets, or -1 where
// what is before it is no one type: a string, a list, the end of what the line stands in.
func typeEnd(line string) int {
	depth := 0
	for i := 0; i < len(line); i++ {
		switch c := line[i]; c {
		case '"', '\'', '`':
			end := strings.IndexByte(line[i+1:], c)
			if depth == 0 || end < 0 {
				return -1
			}
			i += end + 1
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth--; depth < 0 {
				return -1
			}
		case ',', ';':
			if depth == 0 {
				return -1
			}
		case '=':
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// assigned is a line that assigns, and stated one that opens with a statement's word or a
// Markdown fence: what stands below a key without being its value. A name in small letters
// before a last `=` is no assignment: Base64 text ends in one. typeName is a type alone, in a
// text whose language is not told.
var (
	assigned = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^(?:` + refName + `[ \t]*=[ \t]*[^=\s]|[A-Z][A-Z0-9_]*=(?:\s|$))`)
	})
	stated = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^(?:(?:raise|return|pass|break|continue)\b|print\(|\x60{3,}[A-Za-z]*(?:\s|$))`)
	})
	typeName = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^[ \t]*(?:&(?:'[a-z]+ )?)?(?:` + refPath + `)?` + refType + `(?:\[[^\]"'=]*\]|<[^>"'=]*>|[?!*])*` +
			`(?:[ \t]*\|[ \t]*[A-Za-z_]+)*[ \t]*$`)
	})
)

// refers reports whether the value from from to to, which runs to the next space, says where a
// password is and holds none, and up to where: to, or a password's key at its end whose value
// comes after the space. So must the value of each such key within it: `$PW&password2=hunter2`
// is one value.
func (j *judged) refers(from, to int) (int, bool) {
	k := passwordRule()
	for at := from; ; {
		read, ok := j.says(at, to)
		if !ok {
			return from, false
		}
		at = -1
		for at < 0 {
			i := keyedBeginsBefore(k, j.text, read, to)
			if i < 0 {
				return to, true
			}
			if at = passwordKeyEnd(j.text, i); at > to {
				return i, true
			}
			read = beyond(j.text, i)
		}
	}
}

// says reports whether what the text holds from from, up to to, is empty or opens with a
// reference, and up to where no literal follows it.
func (j *judged) says(from, to int) (int, bool) {
	value := j.text[from:min(to, from+maxJudgedBytes)]
	whole := from+len(value) == to
	if j.lang.opens != nil {
		expr, inCode := value, j.code.at(from)
		if end := j.code.until; !inCode && strings.HasPrefix(value, end) {
			// The string the key stands in ends here: `"password="+pw`.
			expr, inCode = strings.TrimLeft(value[len(end):], "+.,)"), true
		}
		if n, ok := bareExpr(expr); inCode && ok && (whole || n < len(expr)) {
			return from + len(value) - len(expr) + n, true
		}
	}
	if end := references().FindStringIndex(value); end != nil {
		return from, whole || end[1] < len(value)
	}
	if strings.ContainsAny(value, "\"'`") {
		if call := lookup().FindStringSubmatch(value); call != nil {
			return from, whole && !strings.Contains(strings.ToLower(call[1]), "hash") // get_password_hash("hunter2")
		}
	}
	// The key is a variable's name where a shell uses it, and what follows no value of its own.
	before := j.text[max(0, from-maxJudgedBytes):from]
	used := before[max(0, strings.LastIndexByte(before, '$')):]
	return from, shellDefault().MatchString(value) && shellBraced().MatchString(used) ||
		strings.HasPrefix(value, "/") && (shellUsed().MatchString(used) || strings.HasSuffix(before, "`pwd`:"))
}

// bareExpr is where the expression value opens with ends, in a language whose strings are quoted,
// and whether it holds none, nor a number long enough to be a password: a name, a type, a call.
func bareExpr(value string) (int, bool) {
	depth, digits := 0, 0
	for i := range len(value) {
		switch c := value[i]; {
		case c == '"' || c == '\'' || c == '`':
			return i, false
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			depth--
		case depth <= 0 && (c == ',' || c == ';'):
			return i, true
		case '0' <= c && c <= '9' && (digits > 0 || i == 0 || !keyName(value[i-1])):
			if digits++; digits == 4 {
				return i, false
			}
			continue
		}
		digits = 0
	}
	return len(value), true
}

// The pieces a reference is written in ([references], [lookup]). A quote among them may be
// escaped, as in a string within another, and `\x60` is a back quote.
const (
	refName = `[A-Za-z_][A-Za-z0-9_]*`
	refWord = `[A-Za-z_]+` // a name with no digit, which a password is seldom without

	// refScheme is what says, before a `:`, where a place's value is: `{env:DB_PASS}`.
	refScheme = `(?i:env|file|input|op|vault|keychain|keyring)`

	refNamed = `[A-Za-z0-9_]*(?i:passw(?:or)?d|pwd)`
	refDot   = `(?:[?!]?\.|\??->|::)`
	refPath  = `(?:[$@]?` + refName + refDot + `)*`
	refCalls = `(?:` + refPath + refName + `[(\[])*` // what a reference is handed to: `quote(`
	refQuote = `(?:[A-Za-z]{0,2}\\*["'\x60])?`

	// refKey is what a list or a map is indexed by.
	refKey = `(?:\[(?:\\*["'][^"'\]\s]*\\*["']|[-:$A-Za-z0-9_.]*)\]|\{["']?[A-Za-z0-9_.]+["']?\})`

	// refNone is a literal that holds none: empty, punctuation alone, or an encoding's name.
	refNone = `[A-Za-z]{0,2}\\*["'](?:[^A-Za-z0-9"'\s]*|(?i:utf-?8|ascii|latin-?1|hex|base64))\\*["']`

	// refType is the name of a type a password's value has.
	refType = `(?i:(?-i:Secret)?str(?:ing)?|text|bytes|bool(?:ean)?|int(?:eger)?|number|any|object|array|list|dict|map|optional|unknown)`

	// refProps is what is asked of a value found: `.strip()`, `["password"]`, `.split("\n")`, whose
	// break ends the value.
	refProps = `(?:` + refDot + refWord + `(?:\((?:[^"'\x60\s)]|` + refNone + `)*(?:\)|["'\x60]?$))?|(?:->)?` + refKey + `)*`

	// refPlace is a place something else fills, whatever quotes it stands in: a shell's or a
	// template's braces with no default in them, a formatter's, an environment's.
	refExpr  = `(?:` + refDot + refName + `|` + refKey + `|\([^"'\x60\s]*\))`
	refPlace = `(?:[$#]\{[!#]?(?:` + refName + `|[0-9@*])` + refExpr + `*(?:[%/#^,@][^\s}]*|:[0-9][^\s}]*)?\}|` +
		`\{(?:[0-9]?|` + refWord + `|` + refName + refExpr + `+)\}|` +
		`%` + refName + `%|%\(` + refName + `\)s|%[svqdr])`

	// refVar is one, or a variable, which single quotes would make the password itself.
	refVar = `(?:\$(?:(?:env|script|global|local|using|private):)?` + refName + `|\$[0-9@*#?!$]|` + refPlace + `)` + refProps

	// refCall is a method called with no literal, up to the value's end: `.join(`.
	refCall = `\.` + refWord + `\([^"'\x60]*["'\x60]?$`

	// refEnd is where a reference ends: what closes it, and then the value's end or what a
	// value stops at, so `$A-hunter2` is none.
	refEnd = `(?:[\\"'\x60)\]}:.!?*|]*(?:$|[,;<>)\]}]|&[^&|"'\x60]|\\[nrt]|["'\x60]\)?%[A-Za-z_(])|["'\x60]` + refCall + `)`

	// refPattern is what a search finds after a password's key: `s/^PASSWORD=.*/PASSWORD=$NEW/`,
	// `(\S+)`, `[^&]+`; or what it does there: `s/^PASSWORD=//p`, `/^PASSWORD=/d`. A literal the
	// key is given in a replacement is one after a key of its own ([judged.refers]).
	refFinds   = `(?:\\{0,2}[()]|\\{1,2}K|(?:\.|\\{1,2}[SwWds]|\[[^\]\s]*\])(?:[*+?]\??|\{[0-9]+,?[0-9]*\}))+`
	refSed     = `[/|#]!?[a-zA-Z]{0,2}` + refEnd // what ends a command of sed's, or of a like program's
	refPattern = `(?:` + refFinds + `(?:` + refEnd + `|(?:[/|#](?:\\{1,2}[0-9]|` + refVar + `)*)?(?:[/|#]` + refNamed + `|` + refSed + `))|` +
		`[*/|#]*` + refSed + `|/\{[a-z])`

	// refSaid is a word a sentence on a password goes on with, and none is one: of its state,
	// of where it is, of what is done with it.
	refSaid = `(?i:required|missing|empty|invalid|incorrect|wrong|unset|set|` +
		`the|an?|this|that|these|those|it|you|we|your|my|our|its|their|here|there|same|` +
		`is|are|was|were|be|has|have|had|do|does|did|can|could|may|must|should|will|would|` +
		`not|never|always|only|at|if|when|where|which|who|what|how|why|` +
		`from|in|inside|under|via|through|by|for|of|to|with|without|and|or|but|as|than|then|so|all|each|every|some|` +
		`ask|change|check|comes|copy|enter|expected|fetch|find|found|generated?|get|given|handled|held|injected|keep|kept|lives|` +
		`look|managed|optional|passed|provided|read|rotated?|run|saved?|see|specifie[ds]|stored?|supplied|type|use|` +
		`1password|bitwarden|keepass(?:xc)?|lastpass|vault|keychain)`
)

// references is every form of a reference a password's value opens with, in a text of any
// language, each up to where it ends. A form it does not know is hidden.
var references = sync.OnceValue(func() *regexp.Regexp {
	oneOf := func(forms ...string) string { return `(?:` + strings.Join(forms, "|") + `)` }
	// A list's or a table's markup is read with the value after it.
	return regexp.MustCompile(`^(?:(?:[-|>*+]|[0-9]{1,2}[.)])[ \t]+)*(?:&'(?:static|[a-z])$|[(&]*` + oneOf( // `&'static str`, a type in Rust
		// Nothing: `""`, a quote alone, a bracket; or what a search looks for.
		`[A-Za-z]{0,2}\\*(?:""|'')(?:`+refEnd+`|`+refCall+`)`,
		`["'\x60()\[\]{}<>,;:|*.\\\-_=?+&^~/#]*$`,
		refPattern,
		// Variables and places, one after another, and a path after them.
		`(?:[A-Za-z]{0,2}\\*["\x60]|(?:\\*["'\x60]){2,})?`+refVar+`(?:[-:@/._+]*`+refVar+`)*(?:/[^\s"'\x60]*)?`+refEnd,
		// An object, by its first key.
		`[\[({]*\{(?:\\*"[^"\\]*\\*"|\\*'[^'\\]*\\*'|`+refName+`)\??:`,
		// A tag of YAML's.
		`!{1,2}(?i:secret|vault|env|ref|getatt|sub|importvalue|join|select|str|reference|include)$`,
		// A field whose name says it is a password's.
		`(?:\.|`+refName+refDot+`)`+refPath+refNamed+refProps+refEnd,
		refPath+oneOf(
			// A command's output.
			`(?i:exec|spawn|popen|system|command|check_output|getoutput|run)[A-Za-z_]*\(`,
			// What an environment or a map holds.
			`(?:env|environ|secrets|vars?)\.`+refName+refProps+refEnd,
			refName+refKey+refProps+refEnd,
			// A call handed names alone, or literals that hold none: `.split(":")`.
			refName+`\((?:(?:[$@:*&]?`+refName+refExpr+`*|[0-9]{1,3}|`+refNone+`),?)*(?:\)+|$)`+refProps+refEnd,
		),
		// What stands in quotes or in none.
		refQuote+oneOf(
			refPlace+refEnd,
			// A shell's variable that must be set, or whose default is empty or another's.
			`\$\{(?:`+refName+`|[0-9@*]):?(?:\?|[-=+][$}])`,
			// A command's output, or a template's expression.
			`(?:\$\(|\$?\{\{|<%)`,
			// The variable's own name, a query's or a document's place for it, one to be replaced.
			`(?i:password|passwd|pwd)`+refEnd,
			`(?:[:@*&]`+refNamed+`|_*(?:[A-Z][A-Z0-9]*_+)+(?:PASSW(?:OR)?D|PWD)(?:_+[A-Z]+)*_*|(?i:your[-_](?:[a-z]+[-_])*(?:passw(?:or)?d|pwd)))`+refEnd,
			`</?[A-Za-z][A-Za-z_-]*(?:>|$)`,
			// A place by its scheme or its path.
			`\$?\{?`+refScheme+`:[^\s"'\x60@=]*`+refEnd,
			`[a-z][a-z0-9+.-]*://[^\s"'\x60@]*`+refEnd,
			`(?:(?:/var)?/run/secrets/[^\s"'\x60]*|[A-Za-z0-9_./~-]*\.env(?:\.[a-z]+)*)`+refEnd,
			// A type, a switch, or a word of the sentence it stands in.
			refType+refEnd,
			`(?i:true|false|yes|no|on|off|null|nil|none|undefined)`+refEnd,
			refSaid+refEnd,
		),
	) + `)`)
})

// addressRefers is [judged.refers] for what stands in an address for its password, from from to to:
// [addressed], but for a variable where the address opens a shell's string in single quotes, which
// is read as it is written. Further on in one it may be another shell's to read:
// `sh -c 'curl https://$USER:$TOKEN@h'`.
func (j *judged) addressRefers(from, to int) (int, bool) {
	value := j.text[from:to]
	if len(value) > maxJudgedBytes || !addressed().MatchString(value) {
		return from, false
	}
	if !variable().MatchString(value) || j.code.at(from) || j.code.until != "'" {
		return to, true
	}
	scheme := strings.TrimRightFunc(j.text[:strings.LastIndex(j.text[:from], addressOpens)], func(r rune) bool {
		return isAlnum(r) || strings.ContainsRune("+-.:", r)
	})
	return to, !strings.HasSuffix(scheme, "'")
}

// addressed is what stands in an address for a password and is none, whole: variables, places, a
// command's output, a template's expression, one after another or as another's default, and signs,
// as a mask and a search's pattern write them, with no other letter or digit; a place in angle
// brackets; or the name of a password's variable. Any other word is the password there, of whatever
// sentence. variable is one in no braces.
var (
	addressed = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^(?:` + strings.Join([]string{
			`(?:` + refVar + `|\$\{(?:` + refName + `|[0-9@*]):?[-=+]|\$?\{` + refScheme + `:[A-Za-z0-9_.-]+\}|` +
				`\$?\{\{[^{}]*\}\}|[$\\]\([^()]*\)|[^\pL\p{Nd}]|\\{1,2}[SwWds0-9]|\{[0-9]+,?[0-9]*\})*`,
			`<[A-Za-z][A-Za-z0-9_-]*>`,
			`(?i:password|passwd|pwd|your[-_](?:[a-z]+[-_])*(?:passw(?:or)?d|pwd))`,
			`_*(?:[A-Z][A-Z0-9]*_+)+(?:PASSW(?:OR)?D|PWD)(?:_+[A-Z]+)*_*`,
		}, "|") + `)$`)
	})
	variable = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\$[A-Za-z0-9_]`) })
)

// lookup is a call that finds a value by the name it is handed, with no other string but one
// that holds none or a password's name, the callee its first submatch: one whose own name says
// so, or one handed the name of a variable or of a password. `SecretStr("hunter2")` is none.
var lookup = sync.OnceValue(func() *regexp.Regexp {
	const (
		open  = `\\*["'\x60]`
		opens = `[A-Za-z]{0,2}` + open
		finds = `(?i:(?:get|fetch|read|load|look_?up|find|input|prompt|ask|require|resolve|decrypt)[A-Za-z0-9_]*|` +
			`open|path|env|vars?|params?|config|secrets?|query|flag|option)`
		named = `[-#.:$]*(?:[A-Za-z0-9]+[._-])*(?i:passw(?:or)?d|pwd)`
		tail  = open + `(?:,(?:` + refNone + `|None|null|nil|undefined|` + opens + named + open + `))?(?:\)+|,$)` + refProps + refEnd
	)
	return regexp.MustCompile(`^` + refCalls + `(?:` +
		`(` + refPath + finds + `)\(` + refCalls + opens + `[^"'\x60\s]*(?:$|` + tail + `)|` +
		refPath + refName + `\(` + opens + `(?:[A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+|` + named + `)[=:]?` + tail + `)`)
})

// shellBraced is a shell's variable opened in braces, up to the `:` after its name, and
// shellDefault what may follow there: what is said where it is not set, a default that is none
// or another variable's, a cut of its text. shellUsed is one used before a path: `-v $PWD:/work`.
var (
	shellBraced  = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^\$\{` + refName + `:$`) })
	shellDefault = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^(?:\?|[-=+][$}]|-?[0-9]{1,2}(?::-?[0-9]{1,2})?\})`)
	})
	shellUsed = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^\$` + refName + `\\*["']?:$`) })
)

// codeReader tells, going forward through a program's text, what of it is code and what is in
// a string or a comment ([language.opens]).
type codeReader struct {
	text  string
	opens [][2]string
	read  int    // how far it has read
	until string // what ends the string or comment it is in, "" in code
}

// at reports whether the byte at i, no earlier than any it was asked of, is code.
func (c *codeReader) at(i int) bool {
	for c.read < i {
		rest, step := c.text[c.read:], 1
		switch {
		case c.until == "":
			for _, o := range c.opens {
				if strings.HasPrefix(rest, o[0]) {
					c.until, step = o[1], len(o[0])
					break
				}
			}
		case strings.HasPrefix(rest, c.until):
			c.until, step = "", len(c.until)
		case rest[0] == '\\' && c.until != "\n" && c.until != "*/":
			step = 2
		case rest[0] == '\n' && (c.until == `"` || c.until == `'`):
			c.until = "" // a quote left open costs its line alone, as an apostrophe in a pattern does
		}
		c.read += step
	}
	return c.until == ""
}
