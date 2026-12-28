package mailread

import (
	"bytes"
	"compress/flate"
	"encoding/ascii85"
	"io"
	"math"
)

// unpack is what stands in a stream, read through its filters. Where one of them is only for
// pictures, or isn't known here, it fails with [unreadForm] and returns what that one was given,
// since programs take a text for what it is there.
func (f *pdfFile) unpack(s *pdfStream) (data []byte, err error) {
	if !f.r.spend(len(s.raw)) {
		return nil, unreadLong
	}
	data = f.key.stream(s)
	filters, settings := f.list(s.dict["Filter"]), f.list(s.dict["DecodeParms"])
	if name := f.name(s.dict["Filter"]); name != "" {
		filters, settings = []any{name}, []any{f.get(s.dict["DecodeParms"])}
	}
	for i, filter := range filters {
		var set pdfDict
		if i < len(settings) {
			set, _ = settings[i].(pdfDict)
		}
		if filter == pdfName("Crypt") {
			continue
		}
		in := f.through(filter, set, bytes.NewReader(data))
		if in == nil {
			return data, unreadForm
		}
		if data, err = f.readAll(in); err != nil {
			return nil, err
		}
		if data, err = f.predicted(data, set); err != nil {
			return nil, err
		}
	}
	return data, nil
}

// through reads data through a filter. It is nil for one that isn't here: beside those for
// pictures that is RunLengthDecode, behind which nobody writes text.
func (f *pdfFile) through(filter any, set pdfDict, data *bytes.Reader) io.Reader {
	switch filter {
	case pdfName("FlateDecode"), pdfName("Fl"):
		if head, err := data.ReadByte(); err == nil && head&0x0f == 8 { // of zlib, whose sum at the end nobody checks
			_, _ = data.ReadByte()
		} else if err == nil {
			_ = data.UnreadByte()
		}
		return flate.NewReader(data)
	case pdfName("LZWDecode"), pdfName("LZW"):
		early := 1
		if v, ok := integer(f.get(set["EarlyChange"])); ok {
			early = v
		}
		return &lzwReader{data: data, early: early}
	case pdfName("ASCII85Decode"), pdfName("A85"):
		text, _ := io.ReadAll(data)
		text = bytes.TrimPrefix(bytes.TrimSpace(text), []byte("<~"))
		text, _, _ = bytes.Cut(text, []byte("~"))
		return ascii85.NewDecoder(bytes.NewReader(text))
	case pdfName("ASCIIHexDecode"), pdfName("AHx"):
		text, _ := io.ReadAll(data)
		l := pdfLexer{data: text}
		return bytes.NewReader([]byte(l.hex()))
	}
	return nil
}

// readAll is all that a filter gives. One that is broken off is read as far as it goes, as
// viewers do.
func (f *pdfFile) readAll(in io.Reader) ([]byte, error) {
	limit := max(0, maxUnpacked-f.r.unpacked)
	data, _ := io.ReadAll(io.LimitReader(in, int64(limit)+1))
	f.r.unpacked += len(data)
	if !f.r.spend(1_000+len(data)) || len(data) > limit { // a filter is set up in ten microseconds
		return nil, unreadLong
	}
	return data, nil
}

// predicted is data whose rows were written as what differs between them, as rows of a
// picture are and tables of places too (section 7.4.4.4).
func (f *pdfFile) predicted(data []byte, set pdfDict) ([]byte, error) {
	setting := func(name pdfName, usual int) int {
		if n, ok := integer(f.get(set[name])); ok && 0 < n && n <= 1<<16 {
			return n
		}
		return usual
	}
	way, size := setting("Predictor", 1), setting("BitsPerComponent", 8)
	bits := setting("Colors", 1) * size
	pixel, row := (bits+7)/8, (bits*setting("Columns", 1)+7)/8
	switch {
	case way == 1:
		return data, nil
	case way == 2 && size == 8: // each byte is what differs from the one to the left
		for i := range data {
			if i%row >= pixel {
				data[i] += data[i-pixel]
			}
		}
		return data, nil
	case way < 10:
		return nil, unreadForm
	}
	out := make([]byte, 0, len(data))
	above := make([]byte, min(row, len(data)))
	for len(data) > 0 {
		kind := data[0]
		now := make([]byte, len(above))
		data = data[1+copy(now, data[1:]):]
		for i := range now {
			var left, corner byte
			if i >= pixel {
				left, corner = now[i-pixel], above[i-pixel]
			}
			switch kind {
			case 1:
				now[i] += left
			case 2:
				now[i] += above[i]
			case 3:
				now[i] += byte((int(left) + int(above[i])) / 2)
			case 4:
				now[i] += paeth(left, above[i], corner)
			}
		}
		out, above = append(out, now...), now
	}
	return out, nil
}

// paeth is the one of three neighbours that is nearest to left + above - corner (PNG,
// section 9.4).
func paeth(left, above, corner byte) byte {
	away := func(n int) int { return max(n, -n) }
	a, b, c := int(left), int(above), int(corner)
	toLeft, toAbove, toCorner := away(b-c), away(a-c), away(a+b-2*c)
	switch {
	case toLeft <= toAbove && toLeft <= toCorner:
		return left
	case toAbove <= toCorner:
		return above
	}
	return corner
}

// lzwReader reads LZW as PDF has it, which the standard library's does not: a code is one
// bit longer from the one on that is early before the last one of its length.
type lzwReader struct {
	data        *bytes.Reader
	early       int
	bits, have  int // read of data and not used yet
	left        []byte
	prefix      [4096]int16
	last, first [4096]byte
	next, width int // the next code to be given, and how many bits one has
	before      int // the code before, or -1
}

func (z *lzwReader) Read(out []byte) (n int, err error) {
	const clear, end = 256, 257
	for len(z.left) == 0 {
		if z.width == 0 {
			z.next, z.width, z.before = end+1, 9, -1
		}
		for z.have < z.width {
			c, err := z.data.ReadByte()
			if err != nil {
				return 0, err
			}
			z.bits, z.have = z.bits<<8&0xffffff|int(c), z.have+8
		}
		code := z.bits >> (z.have - z.width) & (1<<z.width - 1)
		z.have -= z.width
		switch {
		case code == clear:
			z.width = 0
			continue
		case code == end || code > z.next || code == z.next && z.before < 0:
			return 0, io.EOF
		}
		// A code that is only being given stands for the text before and its first sign.
		from := code
		if code == z.next {
			from = z.before
			z.left = append(z.left, z.firstOf(from))
		}
		for ; from > end; from = int(z.prefix[from]) {
			z.left = append(z.left, z.last[from])
		}
		z.left = append(z.left, byte(from))
		if z.before >= 0 && z.next < len(z.prefix) {
			z.prefix[z.next], z.last[z.next] = int16(z.before), z.left[len(z.left)-1]
			z.first[z.next] = z.firstOf(z.before)
			z.next++
		}
		if z.next+z.early >= 1<<z.width && z.width < 12 {
			z.width++
		}
		z.before = code
	}
	for n < len(out) && len(z.left) > 0 { // it was gathered from its end
		out[n] = z.left[len(z.left)-1]
		z.left = z.left[:len(z.left)-1]
		n++
	}
	return n, nil
}

func (z *lzwReader) firstOf(code int) byte {
	if code < 256 {
		return byte(code)
	}
	return z.first[code]
}

// inlineLength is how many bytes a picture takes that stands in a page, or false where nobody
// knows. One that isn't packed is as long as its size says, and another ends where its filter
// does.
func (x *pdfPainter) inlineLength(about func(short, long pdfName) any, data []byte) (int, bool) {
	filter := about("F", "Filter")
	if list, ok := filter.([]any); ok && len(list) > 0 {
		filter = list[0]
	}
	f, end := x.p.f, -1
	switch filter {
	case nil:
		wide, _ := integer(about("W", "Width"))
		high, _ := integer(about("H", "Height"))
		bits := 1
		if space := about("CS", "ColorSpace"); space != nil {
			bits, _ = integer(about("BPC", "BitsPerComponent"))
			name, _ := space.(pdfName)
			by := x.space(name)
			if name == "" {
				by = f.paintOf(space, 0)
			}
			if by.parts == 0 {
				by.parts = 3 // which Chrome takes an unknown one for
			}
			bits *= by.parts
		}
		return int(min(math.Ceil(float64(wide)*float64(bits)/8)*float64(high), float64(len(data)))), true
	case pdfName("ASCII85Decode"), pdfName("A85"):
		end = bytes.Index(data, []byte("~>"))
	case pdfName("ASCIIHexDecode"), pdfName("AHx"):
		end = bytes.IndexByte(data, '>')
	default:
		in := bytes.NewReader(data)
		if out := f.through(filter, nil, in); out != nil {
			n, err := io.Copy(io.Discard, io.LimitReader(out, int64(max(0, maxUnpacked-f.r.unpacked))))
			f.r.unpacked += int(n)
			if f.r.spend(1_000+int(n)) && err == nil && f.r.unpacked < maxUnpacked {
				end = len(data) - in.Len()
			}
		}
	}
	return end, end >= 0
}

// inlineEnd looks for the word EI that ends a picture in a page: it stands between blanks, and
// behind it goes on what the page says, in plain words and numbers. It returns where it is, or
// where data ends, and whether it is the first one there that can be a word at all.
func inlineEnd(data []byte) (end int, only bool) {
	only = true
	for at := 0; ; at += len("EI") {
		n := bytes.Index(data[at:], []byte("EI"))
		if n < 0 {
			return len(data), false
		}
		at += n
		next := data[at+len("EI") : min(len(data), at+len("EI")+16)]
		switch {
		case len(next) > 0 && !isPDFBlank(next[0]) && !isPDFSign(next[0]):
		case (at == 0 || isPDFBlank(data[at-1])) && (len(next) == 0 || isPDFBlank(next[0])) && isText(next):
			return at, only
		default:
			only = false
		}
	}
}
