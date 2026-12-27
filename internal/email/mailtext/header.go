package mailtext

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
)

// MaxHeader is how many bytes a message's header lines may take. It is Postfix's own
// limit (header_size_limit): a message past it is one that few servers would take.
const MaxHeader = 102_400

// ErrHeader is a message whose header lines are not ones: they are too long, or a line
// is no field.
var ErrHeader = errors.New("the message's header lines are broken")

// Field is one header line.
type Field struct {
	// Name is as it was written. Names are compared by [Header.All], in any case.
	Name string
	// Value is what stands behind the colon, on one line: the line breaks of a folded
	// one are taken out, and the spaces at its two ends.
	Value string
}

// Header is a message's header lines, in the order they stand.
type Header []Field

// All is the value of each line called name.
func (h Header) All(name string) []string {
	var values []string
	for _, f := range h {
		if strings.EqualFold(f.Name, name) {
			values = append(values, f.Value)
		}
	}
	return values
}

// First is the value of the first line called name, and whether there is one.
func (h Header) First(name string) (string, bool) {
	for _, f := range h {
		if strings.EqualFold(f.Name, name) {
			return f.Value, true
		}
	}
	return "", false
}

// ReadHeader reads the header lines at the beginning of message, and returns how many
// bytes they take with the empty line behind them: the body is what follows. Its error
// is an [ErrHeader].
func ReadHeader(message []byte) (Header, int, error) {
	lines, body, err := SplitHeader(message)
	if err != nil {
		return nil, 0, err
	}
	h := make(Header, len(lines))
	for i, line := range lines {
		name, value, _ := bytes.Cut(line, []byte(":"))
		h[i] = Field{Name: string(name), Value: string(bytes.Trim(bytes.ReplaceAll(value, []byte("\r\n"), nil), " \t"))}
	}
	return h, body, nil
}

// SplitHeader cuts the header lines at the beginning of message apart, each as it came:
// with its folds, its spaces and the CRLF at its end. It is for a reader to whom every
// byte of a line counts, such as the check of a signature. The lines are the ones that
// [ReadHeader] reads, in the same order, and the length and the error are its own.
func SplitHeader(message []byte) ([][]byte, int, error) {
	var (
		lines [][]byte
		begin int // of the last line
	)
	for at := 0; ; {
		if at == len(message) {
			return lines, at, nil // a message without a body
		}
		// A line that ends past the limit is as good as one that does not end.
		end := bytes.Index(message[at:min(len(message), MaxHeader)], []byte("\r\n"))
		if end < 0 {
			if len(message) > MaxHeader {
				return nil, 0, fmt.Errorf("%w: they take more than %d bytes", ErrHeader, MaxHeader)
			}
			return nil, 0, fmt.Errorf("%w: the last one does not end", ErrHeader)
		}
		line := message[at : at+end]
		next := at + end + 2
		if len(line) == 0 {
			return lines, next, nil
		}
		if bytes.ContainsAny(line, "\r\n\x00") {
			return nil, 0, fmt.Errorf("%w: line %d holds a lone CR or LF, or a NUL", ErrHeader, len(lines)+1)
		}
		if line[0] == ' ' || line[0] == '\t' {
			if len(lines) == 0 {
				return nil, 0, fmt.Errorf("%w: the first one goes on, and none is before it", ErrHeader)
			}
			lines[len(lines)-1] = message[begin:next:next]
		} else {
			if name, _, ok := bytes.Cut(line, []byte(":")); !ok || !isFieldName(name) {
				return nil, 0, fmt.Errorf("%w: line %d is no field", ErrHeader, len(lines)+1)
			}
			begin = at
			lines = append(lines, message[begin:next:next])
		}
		at = next
	}
}

// isFieldName is whether name is what may stand before the colon: signs one can see,
// and no space.
func isFieldName(name []byte) bool {
	for _, c := range name {
		if c <= ' ' || c > '~' {
			return false
		}
	}
	return len(name) > 0
}
