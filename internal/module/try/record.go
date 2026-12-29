package try

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/module/deliver"
)

// recorded is an answer of the app's, as somebody wrote it down.
type recorded struct {
	status int
	header http.Header
	body   []byte
}

// answerOf reads a recorded answer of the app's: as `curl -i` prints one, or its body
// alone, which is taken for one of status 200.
func answerOf(raw []byte) (*recorded, error) {
	out := &recorded{status: http.StatusOK, header: http.Header{}}
	// SEVERAL HEADS IN A ROW are one of a proxy, a 100 or a redirect that curl followed. The
	// last one is the answer.
	for bytes.HasPrefix(raw, []byte("HTTP/")) {
		line, header, rest, err := head(raw)
		if err != nil {
			return nil, err
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return nil, fmt.Errorf("its first line, %q, says no status", line)
		}
		if _, err := fmt.Sscanf(fields[1], "%3d", &out.status); err != nil || out.status < 100 {
			return nil, fmt.Errorf("its first line, %q, says no status", line)
		}
		out.header, raw = header, rest
	}
	out.body = raw
	return out, nil
}

// requestLine is the first line of a request.
var requestLine = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^([A-Z]+) (\S+)( HTTP/\S+)?$`) })

// deliveryOf reads a recorded delivery: the request's own line where it is there, its
// header lines, an empty line and its body. get says that it only tries the address.
func deliveryOf(raw []byte) (d deliver.Delivery, get bool, err error) {
	d.Query = url.Values{}
	first, _, _ := strings.Cut(string(raw), "\n")
	if m := requestLine().FindStringSubmatch(strings.TrimRight(first, "\r")); m != nil {
		target, wrong := url.Parse(m[2])
		if wrong != nil {
			return d, false, errors.New("its first line has no address that can be read")
		}
		d.Query, get = target.Query(), m[1] != http.MethodPost
	} else {
		raw = append([]byte("\n"), raw...)
	}
	_, d.Header, d.Body, err = head(raw)
	if err == nil && len(d.Header) == 0 {
		err = errors.New("it has no header lines: it is written as the request came, its header lines, an empty line and its body")
	}
	return d, get, err
}

// head takes the first line, the header and the rest of a message apart. A header line that
// is none is named by its number and never shown, since it may hold a token.
func head(raw []byte) (line string, header http.Header, body []byte, err error) {
	first, rest, more := bytes.Cut(raw, []byte("\n"))
	line, header = strings.TrimRight(string(first), "\r"), http.Header{}
	n := 0
	if line != "" {
		n++ // It counts too, where the recording has one.
	}
	for more {
		var text []byte
		text, rest, more = bytes.Cut(rest, []byte("\n"))
		if n++; len(bytes.TrimRight(text, "\r")) == 0 {
			break
		}
		name, value, ok := strings.Cut(string(text), ":")
		if name = strings.TrimSpace(name); !ok || name == "" || strings.ContainsAny(name, " \t\"{}") {
			return "", nil, nil, fmt.Errorf("its line %d is no header line, NAME: VALUE, and an empty line ends those", n)
		}
		header.Add(textproto.CanonicalMIMEHeaderKey(name), strings.TrimSpace(value))
	}
	return line, header, rest, nil
}
