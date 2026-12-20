package executor

import "strings"

// A SCHEMA ROW IS ONE STATEMENT OF ITS KIND. The driver runs every statement
// a text holds, and its prepare reads only the first while the statement it
// returns still runs them all, so the tail a row's text may carry past its
// statement (a VACUUM INTO writing a file anywhere, an INSERT) is refused
// here, before the text reaches the driver: by SQLite's own reading of where
// a statement ends (sqlite3_complete, complete.c), which no text SQLite wrote
// itself fails, and by the words it begins with, which must be its row's kind.

// The tokens and states of SQLite's statement-completion automaton, in its
// own order (complete.c): a statement inside CREATE TRIGGER ends only at the
// `;` after its END.
const (
	tkSemi = iota
	tkWS
	tkOther
	tkExplain
	tkCreate
	tkTemp
	tkTrigger
	tkEnd
)

const (
	stInvalid = iota
	stStart
	stNormal
	stExplain
	stCreate
	stTrigger
	stSemi
	stEnd
)

var completeTrans = [8][8]int{
	stInvalid: {stStart, stInvalid, stNormal, stExplain, stCreate, stNormal, stNormal, stNormal},
	stStart:   {stStart, stStart, stNormal, stExplain, stCreate, stNormal, stNormal, stNormal},
	stNormal:  {stStart, stNormal, stNormal, stNormal, stNormal, stNormal, stNormal, stNormal},
	stExplain: {stStart, stExplain, stExplain, stNormal, stCreate, stNormal, stNormal, stNormal},
	stCreate:  {stStart, stCreate, stNormal, stNormal, stNormal, stCreate, stTrigger, stNormal},
	stTrigger: {stSemi, stTrigger, stTrigger, stTrigger, stTrigger, stTrigger, stTrigger, stTrigger},
	stSemi:    {stSemi, stSemi, stTrigger, stTrigger, stTrigger, stTrigger, stTrigger, stEnd},
	stEnd:     {stStart, stEnd, stTrigger, stTrigger, stTrigger, stTrigger, stTrigger, stTrigger},
}

// sqlToken is one token of text at i as complete.c reads it: its kind, the
// word it is where it is one, and where the next begins; ok is false for a
// quote, bracket or block comment the text never closes.
func sqlToken(text string, i int) (kind int, word string, next int, ok bool) {
	switch c := text[i]; {
	case c == ';':
		return tkSemi, "", i + 1, true
	case c == ' ' || c == '\r' || c == '\t' || c == '\n' || c == '\f':
		return tkWS, "", i + 1, true
	case c == '/' && strings.HasPrefix(text[i:], "/*"):
		next, ok = closedAt(text, i+2, "*/")
		return tkWS, "", next, ok
	case c == '-' && strings.HasPrefix(text[i:], "--"):
		next, _ = closedAt(text, i+2, "\n")
		return tkWS, "", next, true
	case c == '[':
		next, ok = closedAt(text, i+1, "]")
		return tkOther, "", next, ok
	case c == '\'' || c == '"' || c == '`':
		// A quote doubled within reads as the text closed and opened again,
		// which leaves the same words outside it.
		next, ok = closedAt(text, i+1, text[i:i+1])
		return tkOther, "", next, ok
	case sqlWordByte(c):
		end := i + 1
		for end < len(text) && sqlWordByte(text[end]) {
			end++
		}
		word = text[i:end]
		kind = tkOther
		switch {
		case strings.EqualFold(word, "create"):
			kind = tkCreate
		case strings.EqualFold(word, "trigger"):
			kind = tkTrigger
		case strings.EqualFold(word, "temp"), strings.EqualFold(word, "temporary"):
			kind = tkTemp
		case strings.EqualFold(word, "end"):
			kind = tkEnd
		case strings.EqualFold(word, "explain"):
			kind = tkExplain
		}
		return kind, word, end, true
	}
	return tkOther, "", i + 1, true
}

// oneStatementOf says whether text is exactly one statement creating an
// object of kind (a table, index, view or trigger): no statement ends inside
// it, it is whole once a `;` is put after it, and its first words are
// CREATE and the kind's (CREATE UNIQUE INDEX an index's too), never TEMP.
func oneStatementOf(kind, text string) bool {
	state := stInvalid
	var words []string
	for i := 0; i < len(text); {
		tok, word, next, ok := sqlToken(text, i)
		if !ok {
			return false
		}
		if state = completeTrans[state][tok]; state == stStart {
			return false
		}
		if word != "" && len(words) < 3 {
			words = append(words, strings.ToUpper(word))
		}
		i = next
	}
	if completeTrans[state][tkSemi] != stStart || len(words) < 2 || words[0] != "CREATE" {
		return false
	}
	switch kind {
	case "table":
		return words[1] == "TABLE" && columnsFollowName(text)
	case "view", "trigger":
		return words[1] == strings.ToUpper(kind)
	case "index":
		return words[1] == "INDEX" || len(words) == 3 && words[1] == "UNIQUE" && words[2] == "INDEX"
	}
	return false
}

// columnsFollowName says whether a CREATE TABLE text names its columns: its
// name ([IF NOT EXISTS] and a schema's before it) is followed by `(`. SQLite
// stores a table made AS SELECT with the columns it chose, never in that
// form, so a row holding it is the box's own, and its SELECT would run here
// (the pinned driver refuses to open such a store; this holds a later one).
func columnsFollowName(text string) bool {
	var toks []string
	for i := 0; i < len(text) && len(toks) < 9; {
		tok, _, next, ok := sqlToken(text, i)
		if !ok {
			return false
		}
		if tok != tkWS {
			toks = append(toks, text[i:next])
		}
		i = next
	}
	at := 2 // past CREATE TABLE
	if len(toks) > at+3 && strings.EqualFold(toks[at], "IF") && strings.EqualFold(toks[at+1], "NOT") &&
		strings.EqualFold(toks[at+2], "EXISTS") {
		at += 3
	}
	at++ // the name
	if len(toks) > at+1 && toks[at] == "." {
		at += 2
	}
	return len(toks) > at && toks[at] == "("
}

// closedAt is where text from i ends, past the first end after it; ok is
// false where none is, and the text's end is returned.
func closedAt(text string, i int, end string) (int, bool) {
	if j := strings.Index(text[i:], end); j >= 0 {
		return i + j + len(end), true
	}
	return len(text), false
}

// sqlWordByte says whether c is part of a bare word of SQL text (IdChar,
// complete.c).
func sqlWordByte(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}
