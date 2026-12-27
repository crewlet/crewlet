package childrun

import "bytes"

// LineSplitter hands each complete line fed to it to On.
//
// ONE LINE IS BOUNDED at [MaxOutput]: a line longer than that is skipped to its
// end rather than held, and the lines after it still arrive. The capture is
// the buffer; this holds only the line being assembled.
type LineSplitter struct {
	On  func(string)
	buf []byte
	// skipping is a line past the bound, dropped up to its newline.
	skipping bool
}

// Feed is given the stream's next bytes.
func (s *LineSplitter) Feed(b []byte) {
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			if !s.skipping {
				s.buf = append(s.buf, b...)
			}
			if len(s.buf) > MaxOutput {
				s.buf, s.skipping = nil, true
			}
			return
		}
		if !s.skipping && s.On != nil {
			s.On(string(append(s.buf, b[:i]...)))
		}
		s.buf, s.skipping = s.buf[:0], false
		b = b[i+1:]
	}
}

// Rest is the unterminated line fed last, or nothing.
func (s *LineSplitter) Rest() []byte {
	if s.skipping {
		return nil
	}
	return s.buf
}
