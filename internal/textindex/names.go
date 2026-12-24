package textindex

import "unicode/utf8"

// A nameReader is what a NAME is, a character at a time, read beside a text's
// words ([eachTerm]): two words or more of scripts written with spaces, each
// joined to the next by one character of [joins] and nothing else. It is folded
// as its words are, its joiners kept, and a word of one letter counts: "1.2".
//
// ONE JOINER, so an address typed without its `https://` is the name a text
// writes with it, and an ellipsis or a dash written `--` joins nothing. A
// character of a script written without spaces ends a name as it ends a word:
// nothing in the text says that the name began after it.
type nameReader struct {
	// buf holds the run so far, its first n bytes, and joint says the last of
	// them is a joiner no word has followed yet.
	buf   [MaxTermLength + 1 + utf8.UTFMax]byte
	n     int
	joint bool
	// joined says the run is two words at least.
	joined bool
	// long says it ran past [MaxTermLength], which makes it no name: cut there,
	// it would be found by every other that begins as it does. Its words are
	// terms all the same.
	long bool
	// marks is how many the last letter has kept.
	marks int
	// from and to are the bytes of the text the run is written in, without a
	// joiner that no word has followed.
	from, to int
}

// joins reports a character that joins two words of a name: those of a path, a
// metric, a setting, a host with its port, an image with its tag and a work
// item's key.
//
// NOT `@` OR `#`, which over the docs the package doc's figures are from
// ("Names written whole") place no more of the names searched for.
func joins(c rune) bool {
	switch c {
	case '.', '_', '-', '/', ':':
		return true
	}
	return false
}

// read reads c, written at the byte offset at, and hands yield the name it ends,
// if any, with the bytes that is written in. The name is valid only until yield
// returns.
func (r *nameReader) read(c rune, at int, yield func(name []byte, from, to int)) {
	switch k := kindOf(c); {
	case k == spaced:
		if r.n == 0 {
			r.from = at
		}
		r.to = at + utf8.RuneLen(c)
		r.joined = r.joined || r.joint
		r.joint, r.marks = false, 0
		if !r.long {
			r.n = len(appendFolded(r.buf[:r.n], c))
			r.long = r.n > MaxTermLength
		}
	case k == mark:
		if r.n == 0 || r.joint {
			return
		}
		r.to = at + utf8.RuneLen(c)
		if r.long || r.marks == maxMarks || !keepsMark(c) {
			return
		}
		r.marks++
		r.n += utf8.EncodeRune(r.buf[r.n:], c)
		r.long = r.n > MaxTermLength
	case joins(c) && r.n > 0 && !r.joint:
		r.joint = true
		if !r.long {
			r.buf[r.n] = byte(c)
			r.n++
		}
	default:
		r.end(yield)
	}
}

// end ends the run in progress and hands it over, where it is a name.
func (r *nameReader) end(yield func(name []byte, from, to int)) {
	name := r.buf[:r.n]
	if r.joint {
		name = name[:r.n-1]
	}
	held := r.joined && !r.long
	r.n, r.marks, r.joint, r.joined, r.long = 0, 0, false, false, false
	if held {
		yield(name, r.from, r.to)
	}
}

// eachTerm hands each word of text to word, with the byte it begins at, and each
// name to name, with the bytes it is written in: folded, in the order they end,
// valid only until the call returns. It is how a RANKED search reads its
// documents and its query alike.
func eachTerm(text string, word func(form []byte, at int), name func(form []byte, from, to int)) {
	var words wordReader
	var names nameReader
	hear := func(form []byte, at int) bool {
		word(form, at)
		return true
	}
	for at, c := range text {
		words.read(c, at, hear)
		names.read(c, at, name)
	}
	words.end(hear)
	names.end(name)
}
