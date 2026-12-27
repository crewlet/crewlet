package mailread

import (
	"bytes"
	"maps"
)

// pdfFile is a PDF, whose objects are read as they are asked for, and only from where its
// tables say that they stand, as every viewer does. What stands in the file and is named
// by nothing is no part of what a person sees.
type pdfFile struct {
	r       *reader
	data    []byte
	trailer pdfDict
	places  map[int]pdfPlace
	found   map[int]pdfPlace // by a look through the whole file, once that was needed
	objects map[int]any      // those that were read. One that is being read is nil
	packs   map[int]*pdfPack
	fonts   map[pdfRef]*pdfFont
	off     map[pdfRef]bool // for each of its layers whether it is not shown
	key     *pdfKey         // of an encrypted one
	values  int             // how many more it may have
	letters int             // how many its fonts remember
	deep    int             // how many objects are being read, each for the one before it
}

// pdfPlace is where an object stands: at a place in the file, or as one of those in an
// object stream.
type pdfPlace struct {
	at int // in the file, or among the objects of that stream. -1 for one that was deleted
	in int // the number of the stream, or 0
}

// pdfPack is an object stream: many values in one stream, so that they are packed together.
type pdfPack struct {
	data  []byte
	heads []float64 // of each value the number of its object, and its place behind first
	first int
}

// maxPDFVersions is how many times a file may have been saved with what changed behind
// what was there. One that goes back and forth between people has some ten.
const maxPDFVersions = 1_000

// openPDF finds out where the objects of a PDF stand, and which is the first of them.
func (r *reader) openPDF(data []byte) (*pdfFile, error) {
	f := &pdfFile{
		r: r, places: map[int]pdfPlace{}, objects: map[int]any{}, packs: map[int]*pdfPack{}, fonts: map[pdfRef]*pdfFont{},
		values: maxPDFValues,
	}
	// Places are counted from its head, before which other bytes may stand.
	f.data = data[max(0, bytes.Index(data[:min(len(data), 1024)], []byte(pdfHead))):]
	if f.readTables() {
		if err := f.unlock(); err != nil {
			return nil, err
		}
	}
	if f.pages() == nil {
		clear(f.places)
		clear(f.objects)
		clear(f.packs)
		if f.lookThrough(); f.pages() == nil {
			return nil, unreadBroken
		}
		if err := f.unlock(); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// pages is the first node of the tree of pages, or nil.
func (f *pdfFile) pages() pdfDict {
	return f.dict(f.dict(f.trailer["Root"])["Pages"])
}

// readTables reads the tables of places, the newest first, and returns whether all of them
// could be read.
func (f *pdfFile) readTables() bool {
	l := pdfLexer{f.data, bytes.LastIndex(f.data, []byte("startxref")) + len("startxref"), &f.values}
	newest, _ := l.next()
	seen := map[int]bool{}
	for next := []any{newest}; len(next) > 0; next = next[1:] {
		if next[0] == nil {
			continue
		}
		at, ok := integer(next[0])
		if !ok || at >= len(f.data) || len(seen) == maxPDFVersions {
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

// put notes where an object stands, unless a newer table has said it.
func (f *pdfFile) put(number int, place pdfPlace) {
	if _, ok := f.places[number]; !ok && f.values > 0 {
		f.values--
		f.places[number] = place
	}
}

// table reads the table of places that stands at a place in the file. It returns the
// dictionary that belongs to it, or nil where it can't be read.
func (f *pdfFile) table(at int) pdfDict {
	l := pdfLexer{f.data, at, &f.values}
	if word, _ := l.next(); word != pdfWord("xref") {
		_, v, _ := f.objectAt(at)
		if s, ok := v.(*pdfStream); ok && f.packedTable(s) {
			return s.dict
		}
		return nil
	}
	defer func() { f.r.spend(l.at - at) }()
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
			switch at, ok := integer(place); {
			case ok && kind == pdfWord("n"):
				f.put(number, pdfPlace{at: at})
			case ok && kind == pdfWord("f"):
				f.put(number, pdfPlace{at: -1})
			default:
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
			switch field[0] {
			case 0:
				f.put(number, pdfPlace{at: -1})
			case 1:
				f.put(number, pdfPlace{at: field[1]})
			case 2:
				f.put(number, pdfPlace{at: field[2], in: field[1]})
			}
		}
	}
	return true
}

// lookThrough looks for the objects in the whole file, for one whose tables are broken. Of
// two with one number the later one counts, which was written later.
func (f *pdfFile) lookThrough() {
	if f.found != nil {
		return
	}
	f.found = map[int]pdfPlace{}
	f.r.spend(len(f.data))
	var packs, firsts []int
	for at := 0; f.values > 0 && f.r.spend(100); { // which is what one turn takes
		n := bytes.Index(f.data[at:], []byte("obj"))
		if n < 0 {
			break
		}
		at += n + len("obj")
		number, from := headBefore(f.data[:at-len("obj")])
		if from < 0 {
			continue
		}
		f.values--
		f.found[number] = pdfPlace{at: from}
		// What packs others, or is the first of them, says so near its beginning.
		about, _, _ := bytes.Cut(f.data[at:min(len(f.data), at+1<<10)], []byte("endobj"))
		switch {
		case bytes.Contains(about, []byte("/ObjStm")):
			packs = append(packs, number)
		case bytes.Contains(about, []byte("/Catalog")):
			firsts = append(firsts, number)
		case bytes.Contains(about, []byte("/XRef")):
			l := pdfLexer{f.data, at, &f.values}
			v, _ := l.next()
			f.r.spend(l.at - at) // which can go on to the end of the file each time
			trailer, _ := v.(pdfDict)
			f.endsWith(trailer)
		}
	}
	for at := 0; f.r.spend(100); {
		n := bytes.Index(f.data[at:], []byte("trailer"))
		if n < 0 {
			break
		}
		l := pdfLexer{f.data, at + n + len("trailer"), &f.values}
		v, _ := l.next()
		trailer, _ := v.(pdfDict)
		f.endsWith(trailer)
		at = l.at
	}
	if f.unlock() != nil {
		return
	}
	for _, number := range packs {
		p := f.pack(number)
		if p == nil {
			continue
		}
		for i := range len(p.heads) / 2 {
			n := int(p.heads[2*i])
			if _, ok := f.found[n]; ok || n < 0 || f.r.work < 0 {
				continue
			}
			f.found[n] = pdfPlace{at: i, in: number}
			if f.dict(f.packed(p, i))["Type"] == pdfName("Catalog") {
				firsts = append(firsts, n)
			}
		}
	}
	clear(f.objects) // some were asked for before all were found
	for i := len(firsts) - 1; i >= 0 && f.pages() == nil; i-- {
		f.endsWith(pdfDict{"Root": pdfRef(firsts[i])})
	}
}

// endsWith takes over what a dictionary says that names the first object of the file.
func (f *pdfFile) endsWith(trailer pdfDict) {
	if trailer["Root"] == nil {
		return
	}
	if f.trailer == nil {
		f.trailer = pdfDict{}
	}
	maps.Copy(f.trailer, trailer)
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
	place, ok := f.places[number]
	if ok && place.at >= 0 {
		v, ok = f.valueAt(number, place)
	}
	if !ok && (f.found != nil || place != pdfPlace{}) { // the tables are wrong about it
		f.lookThrough()
		if place, ok = f.found[number]; ok {
			v, _ = f.valueAt(number, place)
		}
	}
	f.objects[number] = v
	return v
}

// valueAt reads an object at its place, and returns whether it stands there.
func (f *pdfFile) valueAt(number int, place pdfPlace) (any, bool) {
	if place.in > 0 {
		p := f.pack(place.in)
		if p == nil || 2*place.at >= len(p.heads) || p.heads[2*place.at] != float64(number) {
			return nil, false
		}
		return f.packed(p, place.at), true
	}
	id, v, ok := f.objectAt(place.at)
	if !ok || id.number != number {
		return nil, false
	}
	if s, ok := v.(*pdfStream); ok {
		s.id = id
	}
	return f.opened(v, id), true
}

// objectAt reads the object that stands at a place in the file.
func (f *pdfFile) objectAt(at int) (id pdfID, v any, ok bool) {
	if at < 0 || at >= len(f.data) {
		return id, nil, false
	}
	l := pdfLexer{f.data, at, &f.values}
	defer func() { f.r.spend(l.at - at) }()
	first, _ := l.next()
	second, _ := l.next()
	word, _ := l.next()
	if id.number, ok = integer(first); !ok || word != pdfWord("obj") {
		return id, nil, false
	}
	id.generation, _ = integer(second)
	switch v, _ := l.next(); v := v.(type) {
	case float64: // which may be the first of a reference
		_, _ = l.next()
		if word, _ := l.next(); word == pdfWord("R") {
			n, _ := integer(v)
			return id, pdfRef(n), true
		}
		return id, v, true
	case pdfDict:
		if word, _ := l.next(); word == pdfWord("stream") {
			return id, &pdfStream{dict: v, raw: f.streamAt(l.at, v)}, true
		}
		return id, v, true
	case pdfWord: // an object with nothing in it
		return id, nil, true
	default:
		return id, v, true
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
	if length, ok := integer(f.get(d["Length"])); ok && length <= len(data) {
		l := pdfLexer{data, length, &f.values}
		if word, _ := l.next(); word == pdfWord("endstream") {
			return data[:length]
		}
	}
	end := bytes.Index(data, []byte("endstream"))
	if end < 0 {
		end = len(data)
	}
	f.r.spend(end / 32) // looking for a word is that much faster than reading
	return bytes.TrimSuffix(bytes.TrimSuffix(data[:end], []byte("\n")), []byte("\r"))
}

// pack is the object stream with a number, or nil.
func (f *pdfFile) pack(number int) *pdfPack {
	if p, ok := f.packs[number]; ok {
		return p
	}
	f.packs[number] = nil
	s := f.stream(pdfRef(number))
	if s == nil {
		return nil
	}
	data, err := f.unpack(s)
	first, ok := integer(f.get(s.dict["First"]))
	if err != nil || !ok || first > len(data) {
		return nil
	}
	l := pdfLexer{data[:first], 0, &f.values}
	heads := l.list("", 0)
	p := &pdfPack{data: data, heads: numbers(heads, len(heads)/2*2), first: first}
	f.packs[number] = p
	return p
}

// packed is one of the values of an object stream, counted from 0.
func (f *pdfFile) packed(p *pdfPack, index int) any {
	at := p.first + int(min(max(p.heads[2*index+1], 0), float64(len(p.data))))
	l := pdfLexer{p.data, min(at, len(p.data)), &f.values}
	v, _ := l.next()
	f.r.spend(l.at - at)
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
