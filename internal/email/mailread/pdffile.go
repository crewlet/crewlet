package mailread

import (
	"bytes"
	"maps"
	"reflect"
	"slices"
)

// pdfFile is a PDF, whose objects are read as they are asked for.
//
// A PROGRAM FINDS THEM IN ONE OF TWO WAYS: by the tables of places at the end of the file, or
// by a look through all of it, where of two objects with one number the last one counts. It
// goes the second way once it finds a fault in the tables, and what is one differs from program
// to program. So both are gone here. A file in which they lead to two different objects shows
// one page in one program and another page in another, and isn't read.
type pdfFile struct {
	r       *reader
	data    []byte
	trailer pdfDict
	places  map[int]pdfPlace // of its objects by the tables, or by the look where these are broken
	found   map[int]pdfPlace // and by the look
	twice   map[int]bool     // the numbers that the look found more than once
	ends    []pdfDict        // what it found that belongs to the end of the file
	broken  bool             // whether the tables are
	unclear bool             // whether something was read that may be another thing elsewhere
	objects map[int]any      // those that were read. One that is being read is nil
	packs   map[int]*pdfPack
	fonts   map[pdfRef]*pdfFont
	tiles   map[*pdfStream]bool // for each pattern of tiles whether it has text in it
	off     map[pdfRef]bool     // for each of its layers whether it is not shown
	key     *pdfKey             // of an encrypted one
	deep    int                 // how many objects are being read, each for the one before it
}

// pdfPlace is where an object stands: at a place in the file, which begins with something
// else, or as one of those in an object stream. That of an object which isn't there is empty.
type pdfPlace struct {
	at int // in the file, or among the objects of that stream
	in int // the number of the stream, or 0
}

// pdfPack is an object stream: many values in one stream, so that they are packed together.
type pdfPack struct {
	data  []byte
	heads []float64 // of each value the number of its object, and its place behind first
	first int
}

// openPDF finds out where the objects of a PDF stand, and which is the first of them.
func (r *reader) openPDF(data []byte) (*pdfFile, error) {
	f := &pdfFile{r: r, places: map[int]pdfPlace{}, fonts: map[pdfRef]*pdfFont{}, tiles: map[*pdfStream]bool{}}
	// Places are counted from its head, before which other bytes may stand.
	f.data = data[max(0, bytes.Index(data[:min(len(data), 1024)], []byte(pdfHead))):]
	packs := f.lookThrough()
	if f.broken = !f.readTables(); !f.broken {
		if err := f.open(packs); err != nil {
			return nil, err
		}
		f.broken = f.pages() == nil
	}
	if f.broken {
		f.places, f.trailer, f.key = f.found, pdfDict{}, nil
		for _, end := range f.ends {
			maps.Copy(f.trailer, end)
		}
		if err := f.open(packs); err != nil {
			return nil, err
		}
	}
	// Each end can name another first object, and with it other pages.
	first, _ := f.trailer["Root"].(pdfRef)
	for _, end := range slices.Backward(f.ends) {
		other, ok := end["Root"].(pdfRef)
		switch {
		case !ok || other == first || f.dict(f.dict(other)["Pages"]) == nil:
		case f.pages() == nil:
			first, f.trailer["Root"] = other, other
		default:
			f.unclear = true
		}
	}
	switch {
	case r.work < 0:
		return nil, unreadLong
	case f.pages() == nil:
		return nil, unreadBroken
	}
	return f, nil
}

// pages is the first node of the tree of pages, or nil.
func (f *pdfFile) pages() pdfDict {
	return f.dict(f.dict(f.trailer["Root"])["Pages"])
}

// lexer reads what stands in the file from a place on.
func (f *pdfFile) lexer(at int) *pdfLexer {
	l := f.r.lexer(f.data)
	l.at = at
	return l
}

// readTables reads the tables of places, the newest first, and returns whether all of them
// could be read.
func (f *pdfFile) readTables() bool {
	const word = "startxref"
	at := bytes.LastIndex(f.data, []byte(word))
	if at < 0 {
		return false
	}
	newest, _ := f.lexer(at + len(word)).next()
	seen := map[int]bool{}
	for next := []any{newest}; len(next) > 0; next = next[1:] {
		if next[0] == nil {
			continue
		}
		at, ok := integer(next[0])
		if !ok || at >= len(f.data) {
			return false
		}
		if seen[at] {
			continue
		}
		seen[at] = true
		trailer := f.table(at)
		if trailer == nil {
			return false
		}
		if f.trailer == nil {
			f.trailer = trailer
		}
		// A file that is for old viewers as well has the places of its packed objects apart.
		next = append(next, trailer["XRefStm"], trailer["Prev"])
	}
	return f.trailer != nil
}

// put notes where an object stands, unless a newer table has said it. It returns false where
// the object doesn't stand there.
func (f *pdfFile) put(number int, place pdfPlace) bool {
	if _, ok := f.places[number]; ok {
		return f.r.spend(1)
	}
	if place.in == 0 && place.at > 0 {
		if id, l := f.headAt(place.at); l == nil || id.number != number {
			return false
		}
		l := f.lexer(place.at)
		l.blanks()
		place.at = l.at
	}
	f.places[number] = place
	return f.r.spend(pdfPlaced)
}

// find notes where the look through the file finds an object, which comes behind all that it
// found before.
func (f *pdfFile) find(number int, place pdfPlace) {
	if _, ok := f.found[number]; ok {
		f.twice[number] = true
	}
	f.found[number] = place
	f.r.spend(pdfPlaced)
}

// table reads the table of places that stands at a place in the file. It returns the
// dictionary that belongs to it, or nil where it can't be read.
func (f *pdfFile) table(at int) pdfDict {
	l := f.lexer(at)
	if word, _ := l.next(); word != pdfWord("xref") {
		_, v := f.objectAt(at)
		if s, ok := v.(*pdfStream); ok && f.packedTable(s) {
			return s.dict
		}
		return nil
	}
	for {
		first, _ := l.next()
		if first == pdfWord("trailer") {
			v, _ := l.next()
			trailer, _ := v.(pdfDict)
			return trailer
		}
		second, _ := l.next()
		number, ok := integer(first)
		count, whole := integer(second)
		if !ok || !whole {
			return nil
		}
		for ; count > 0; count, number = count-1, number+1 {
			place, _ := l.next()
			_, _ = l.next() // how often its number was given anew
			kind, _ := l.next()
			at, ok := integer(place)
			if kind == pdfWord("f") { // which was deleted
				at = 0
			}
			if !ok || kind != pdfWord("f") && kind != pdfWord("n") || !f.put(number, pdfPlace{at: at}) {
				return nil
			}
		}
	}
}

// packedTable reads a table of places that is a stream (section 7.5.8). It returns whether
// it is one.
func (f *pdfFile) packedTable(s *pdfStream) bool {
	widths := numbers(s.dict["W"], 3)
	data, err := f.unpack(s)
	if widths == nil || err != nil {
		return false
	}
	row := 0
	for _, w := range widths {
		if w < 0 || w > 7 || w != float64(int(w)) {
			return false
		}
		row += int(w)
	}
	ranges, _ := s.dict["Index"].([]any)
	if ranges == nil {
		ranges = []any{0.0, s.dict["Size"]}
	}
	for ; len(ranges) >= 2; ranges = ranges[2:] {
		number, ok := integer(ranges[0])
		count, whole := integer(ranges[1])
		if !ok || !whole || row == 0 {
			return false
		}
		for ; count > 0 && len(data) >= row; count, number = count-1, number+1 {
			field := [3]int{1, 0, 0} // the kind may be left out
			for i, w := range widths {
				if w > 0 {
					field[i] = 0
				}
				for _, c := range data[:int(w)] {
					field[i] = field[i]<<8 | int(c)
				}
				data = data[int(w):]
			}
			place := pdfPlace{}
			switch field[0] {
			case 1:
				place.at = field[1]
			case 2:
				place = pdfPlace{at: field[2], in: field[1]}
			}
			if !f.put(number, place) {
				return false
			}
		}
	}
	return true
}

// lookThrough finds the objects by the word that begins them, wherever that stands, and what
// the ends of the file say. It returns the numbers of the object streams, in which there are
// more that nobody can read before the file is open.
func (f *pdfFile) lookThrough() (packs []int) {
	f.found, f.twice = map[int]pdfPlace{}, map[int]bool{}
	l := f.lexer(0)
	l.each = workKept // an object is let go soon, and there is no bound to how much stands in one
	for at := 0; f.r.spend(10); {
		n := bytes.Index(f.data[at:], []byte("obj"))
		if n < 0 {
			break
		}
		at += n + len("obj")
		number, from := headBefore(f.data[:at-len("obj")])
		if from < 0 {
			continue
		}
		f.find(number, pdfPlace{at: from})
		l.at = at
		v, _ := l.next()
		about, _ := v.(pdfDict)
		if about["Type"] == pdfName("XRef") {
			f.ends = append(f.ends, about)
		}
		if about["First"] != nil {
			if word, _ := l.next(); word == pdfWord("stream") {
				packs = append(packs, number)
			}
		}
	}
	for l.at = 0; f.r.spend(10); {
		n := bytes.Index(f.data[l.at:], []byte("trailer"))
		if n < 0 {
			break
		}
		l.at += n + len("trailer")
		v, _ := l.next()
		if end, ok := v.(pdfDict); ok {
			f.ends = append(f.ends, end)
		}
	}
	return packs
}

// open finds the key of the file, and what stands in its object streams.
func (f *pdfFile) open(packs []int) error {
	f.objects, f.packs = map[int]any{}, map[int]*pdfPack{}
	if err := f.unlock(); err != nil {
		return err
	}
	for _, number := range packs {
		place := f.found[number]
		if place.in > 0 {
			continue
		}
		_, v := f.objectAt(place.at)
		s, ok := v.(*pdfStream)
		if !ok {
			continue
		}
		p, err := f.packOf(s)
		if err != nil {
			return err // since nobody knows what else stands in it
		}
		for i := range len(p.heads) / 2 {
			n := int(p.heads[2*i])
			last := f.found[n]
			if last.in > 0 {
				last = f.found[last.in]
			}
			if last.at > place.at {
				f.twice[n] = true
				continue
			}
			f.find(n, pdfPlace{at: i, in: number})
		}
	}
	// Some objects were asked for before all were found.
	clear(f.objects)
	f.unclear = false
	return nil
}

// headBefore reads the number of an object from the end of what stands before the word
// obj: two numbers with blanks behind each. It returns where they begin, or -1.
func headBefore(data []byte) (number, from int) {
	back := func(end int, is func(c byte) bool) int {
		for end > 0 && is(data[end-1]) {
			end--
		}
		return end
	}
	digit := func(c byte) bool { return '0' <= c && c <= '9' }
	generation := back(len(data), isPDFBlank)
	gap := back(generation, digit)
	end := back(gap, isPDFBlank)
	from = back(end, digit)
	if gap == generation || end == gap || from == end || end-from > 9 {
		return 0, -1
	}
	for _, c := range data[from:end] {
		number = number*10 + int(c-'0')
	}
	return number, from
}

// object is the value of an object, or nil where there is none.
func (f *pdfFile) object(number int) any {
	v, ok := f.objects[number]
	if ok || f.r.work < 0 || f.deep == maxPDFDepth {
		return v
	}
	f.deep++
	defer func() { f.deep-- }()
	f.objects[number] = nil // what asks for itself while it is read gets nothing
	place, last := f.places[number], f.found[number]
	v = f.valueAt(number, place)
	if f.broken && f.twice[number] || place != last && !reflect.DeepEqual(v, f.valueAt(number, last)) {
		f.unclear = true
	}
	f.objects[number] = v
	return v
}

// valueAt reads an object at its place, or returns nil where it isn't there.
func (f *pdfFile) valueAt(number int, place pdfPlace) any {
	if place.in > 0 {
		p := f.pack(place.in)
		if p == nil || 2*place.at >= len(p.heads) || p.heads[2*place.at] != float64(number) {
			return nil
		}
		return f.packed(p, place.at)
	}
	id, v := f.objectAt(place.at)
	if place.at == 0 || id.number != number {
		return nil
	}
	return f.opened(v, id)
}

// headAt reads the words that begin an object, at a place in the file or behind some blanks
// there. The lexer that it returns stands behind them, and is nil where they aren't there.
func (f *pdfFile) headAt(at int) (id pdfID, l *pdfLexer) {
	if at >= len(f.data) {
		return id, nil
	}
	l = f.lexer(at)
	first, _ := l.next()
	second, _ := l.next()
	word, _ := l.next()
	number, ok := integer(first)
	if !ok || word != pdfWord("obj") {
		return id, nil
	}
	id.number = number
	id.generation, _ = integer(second)
	return id, l
}

// objectAt reads the object that stands at a place in the file.
func (f *pdfFile) objectAt(at int) (id pdfID, v any) {
	id, l := f.headAt(at)
	if l == nil {
		return id, nil
	}
	l.each = workKept
	switch v, _ := l.next(); v := v.(type) {
	case float64: // which may be the first of a reference
		_, _ = l.next()
		if word, _ := l.next(); word == pdfWord("R") {
			n, _ := integer(v)
			return id, pdfRef(n)
		}
		return id, v
	case pdfDict:
		if word, _ := l.next(); word == pdfWord("stream") {
			return id, &pdfStream{dict: v, raw: f.streamAt(l.at, v), id: id}
		}
		return id, v
	case pdfWord: // an object with nothing in it
		return id, nil
	default:
		return id, v
	}
}

// streamAt is what stands in a stream whose bytes begin at a place in the file. Where its
// length is wrong it goes on to the word that ends one.
func (f *pdfFile) streamAt(at int, d pdfDict) []byte {
	if bytes.HasPrefix(f.data[at:], crlf) {
		at += 2
	} else if at < len(f.data) && (f.data[at] == '\n' || f.data[at] == '\r') {
		at++
	}
	data := f.data[at:]
	end, ok := integer(f.get(d["Length"]))
	if ok = ok && end <= len(data); ok {
		word, _ := f.r.lexer(data[end:]).next()
		ok = word == pdfWord("endstream")
	}
	if !ok {
		if end = bytes.Index(data, []byte("endstream")); end < 0 {
			end = len(data)
		}
		data = bytes.TrimSuffix(bytes.TrimSuffix(data[:end], []byte("\n")), []byte("\r"))
	}
	f.r.spend(end / 32) // to look for a word, or whether another stream is the same, is that much faster than to read
	return data[:min(end, len(data))]
}

// pack is the object stream with a number, or nil.
func (f *pdfFile) pack(number int) *pdfPack {
	p, ok := f.packs[number]
	if !ok {
		f.packs[number] = nil // so that it can't stand in itself
		if s := f.stream(pdfRef(number)); s != nil {
			p, _ = f.packOf(s) // which read it before, when it looked through all of them
		}
		f.packs[number] = p
	}
	return p
}

func (f *pdfFile) packOf(s *pdfStream) (*pdfPack, error) {
	data, err := f.unpack(s)
	if err != nil {
		return nil, err
	}
	first, ok := integer(f.get(s.dict["First"]))
	if !ok || first > len(data) {
		return nil, unreadBroken
	}
	heads := f.r.lexer(data[:first]).list("", 0)
	return &pdfPack{data: data, heads: numbers(heads, len(heads)/2*2), first: first}, nil
}

// packed is one of the values of an object stream, counted from 0.
func (f *pdfFile) packed(p *pdfPack, index int) any {
	at := p.first + int(min(max(p.heads[2*index+1], 0), float64(len(p.data))))
	l := f.r.lexer(p.data[min(at, len(p.data)):])
	l.each = workKept
	v, _ := l.next()
	if _, ok := v.(pdfWord); ok {
		return nil
	}
	return v
}

// get is the value that v stands for, where it is a reference, and otherwise v itself.
func (f *pdfFile) get(v any) any {
	for range maxPDFDepth {
		ref, ok := v.(pdfRef)
		if !ok {
			return v
		}
		v = f.object(int(ref))
	}
	return nil
}

// dict is the dictionary that v stands for, that of a stream included, or an empty one.
func (f *pdfFile) dict(v any) pdfDict {
	switch v := f.get(v).(type) {
	case pdfDict:
		return v
	case *pdfStream:
		return v.dict
	}
	return nil
}

// stream is the stream that v stands for, or nil.
func (f *pdfFile) stream(v any) *pdfStream {
	s, _ := f.get(v).(*pdfStream)
	return s
}

// list is the array that v stands for, with what its own values stand for, or an empty one.
func (f *pdfFile) list(v any) []any {
	named, _ := f.get(v).([]any)
	if !f.r.spend(3 * len(named)) { // the garbage it makes included
		return nil
	}
	list := make([]any, len(named))
	for i, v := range named {
		list[i] = f.get(v)
	}
	return list
}

// name is the name that v stands for, or an empty one.
func (f *pdfFile) name(v any) pdfName {
	name, _ := f.get(v).(pdfName)
	return name
}

// number is the number that v stands for, or 0.
func (f *pdfFile) number(v any) float64 {
	n, _ := f.get(v).(float64)
	return n
}
