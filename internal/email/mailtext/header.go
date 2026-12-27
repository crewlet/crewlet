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
	var (
		h     Header
		value []byte // of the last field, as far as it goes
	)
	// done puts the last field's value where it belongs. It is gathered beside the
	// fields because one may be folded over thirty thousand lines.
	done := func() Header {
		if len(h) > 0 {
			h[len(h)-1].Value = string(bytes.Trim(value, " \t"))
		}
		return h
	}
	for at := 0; ; {
		if at == len(message) {
			return done(), at, nil // a message without a body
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
		at += end + 2
		if len(line) == 0 {
			return done(), at, nil
		}
		if bytes.ContainsAny(line, "\r\n\x00") {
			return nil, 0, fmt.Errorf("%w: line %d holds a lone CR or LF, or a NUL", ErrHeader, len(h)+1)
		}
		if line[0] == ' ' || line[0] == '\t' {
			if len(h) == 0 {
				return nil, 0, fmt.Errorf("%w: the first one goes on, and none is before it", ErrHeader)
			}
			value = append(value, line...)
			continue
		}
		name, rest, ok := bytes.Cut(line, []byte(":"))
		if !ok || !isFieldName(name) {
			return nil, 0, fmt.Errorf("%w: line %d is no field", ErrHeader, len(h)+1)
		}
		done()
		h = append(h, Field{Name: string(name)})
		value = append(value[:0], rest...)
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
