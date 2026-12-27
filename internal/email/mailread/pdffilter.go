package mailread

import (
	"bytes"
	"compress/flate"
	"encoding/ascii85"
	"io"
)

const (
	// maxPDFStream is how much one stream may come to. The page with the most in it that a
	// person reads, a plan or a map, has some 5 MB of lines.
	maxPDFStream = 16 << 20
	// maxPDFFilters is how many filters one may stand behind. Writers use one or two.
	maxPDFFilters = 8
)

// unpack is what stands in a stream, read through its filters. It fails for one that holds
// a picture, and for one with more in it than may still be unpacked of the message.
func (f *pdfFile) unpack(s *pdfStream) ([]byte, error) {
	if !f.r.spend(1_000 + len(s.raw)) { // a filter is set up in ten microseconds
		return nil, unreadLong
	}
	data := f.key.stream(s)
	filters, settings := f.list(s.dict["Filter"]), f.list(s.dict["DecodeParms"])
	if name := f.name(s.dict["Filter"]); name != "" {
		filters, settings = []any{name}, []any{f.get(s.dict["DecodeParms"])}
	}
	if len(filters) > maxPDFFilters {
		return nil, unreadBroken
	}
	for i, filter := range filters {
		var set pdfDict
		if i < len(settings) {
			set, _ = settings[i].(pdfDict)
		}
		var in io.Reader
		switch filter {
		case pdfName("FlateDecode"), pdfName("Fl"):
			if len(data) >= 2 && data[0]&0x0f == 8 { // the head of zlib, whose sum at the end nobody checks
				data = data[2:]
			}
			in = flate.NewReader(bytes.NewReader(data))
		case pdfName("LZWDecode"), pdfName("LZW"):
			early := 1
			if v, ok := integer(f.get(set["EarlyChange"])); ok {
				early = v
			}
			in = &lzwReader{data: data, early: early}
		case pdfName("ASCII85Decode"), pdfName("A85"):
			data = bytes.TrimPrefix(bytes.TrimSpace(data), []byte("<~"))
			data, _, _ = bytes.Cut(data, []byte("~"))
			in = ascii85.NewDecoder(bytes.NewReader(data))
		case pdfName("ASCIIHexDecode"), pdfName("AHx"):
			l := pdfLexer{data: data}
			in = bytes.NewReader([]byte(l.hex()))
		case pdfName("RunLengthDecode"), pdfName("RL"):
			in = &runReader{data: data}
		case pdfName("Crypt"):
			continue
		default:
			return nil, unreadPictures
		}
		// One that is broken off is read as far as it goes, as viewers do.
		limit := min(maxPDFStream, maxUnpacked-f.r.unpacked)
		data, _ = io.ReadAll(io.LimitReader(in, int64(max(limit, 0))+1))
		f.r.unpacked += len(data)
		if !f.r.spend(len(data)) || len(data) > limit {
			return nil, unreadLong
		}
		data = f.predicted(data, set)
	}
	return data, nil
}

// predicted is data whose rows were written as what differs between them, as rows of a
// picture are and tables of places too (section 7.4.4.4).
func (f *pdfFile) predicted(data []byte, set pdfDict) []byte {
	setting := func(name pdfName, usual int) int {
		if n, ok := integer(f.get(set[name])); ok && 0 < n && n <= 1<<16 {
			return n
		}
		return usual
	}
	way := setting("Predictor", 1)
	bits := setting("Colors", 1) * setting("BitsPerComponent", 8)
	pixel, row := (bits+7)/8, (bits*setting("Columns", 1)+7)/8
	if way < 10 || row > len(data) { // way 2 is for pictures alone
		return data
	}
	out := make([]byte, 0, len(data))
	above := make([]byte, row)
	for len(data) > 0 {
		kind := data[0]
		now := make([]byte, row)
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
	return out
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
	data        []byte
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
			if len(z.data) == 0 {
				return 0, io.EOF
			}
			z.bits, z.have, z.data = z.bits<<8&0xffffff|int(z.data[0]), z.have+8, z.data[1:]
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

// runReader reads runs: a length and as many bytes, or a length and one byte for all of
// them (section 7.4.5).
type runReader struct {
	data []byte
	left []byte
}

func (z *runReader) Read(out []byte) (int, error) {
	for len(z.left) == 0 {
		if len(z.data) < 2 || z.data[0] == 128 {
			return 0, io.EOF
		}
		length := int(z.data[0])
		if z.data = z.data[1:]; length < 128 {
			n := min(length+1, len(z.data))
			z.left, z.data = z.data[:n], z.data[n:]
		} else {
			z.left, z.data = bytes.Repeat(z.data[:1], 257-length), z.data[1:]
		}
	}
	n := copy(out, z.left)
	z.left = z.left[n:]
	return n, nil
}
