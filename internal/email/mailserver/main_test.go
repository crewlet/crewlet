package mailserver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/email/door"
	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailtext"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
)

// Where a platform has such processes, standIn is one in place of the package's own, and left
// are the ones that still are.
var (
	standIn func(command string)
	left    = func() []int { return nil }
)

// What says yes and no to an email has its texts, its proofs and its readings from here.
var _ door.Mail = (*Server)(nil)

func TestMain(m *testing.M) {
	DispatchIfWorker()
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case standInCommand, plainCommand:
			standIn(os.Args[1])
		case stillbornCommand:
			panic(stillborn)
		case keeperCommand:
			keeper(os.Args[2])
		}
	}
	logging.Configure(slog.LevelError, logging.FormatText, io.Discard)
	code := m.Run()
	// NOTHING OF A CASE IS LEFT, whatever it had a process do.
	if all := left(); len(all) > 0 && code == 0 {
		fmt.Fprintln(os.Stderr, "the cases are over, and there still are the processes", all)
		code = 1
	}
	os.Exit(code)
}

// standInCommand plays a script in place of a job, stillbornCommand falls before it is behind
// its walls, plainCommand does its job but takes email only in the clear, and keeperCommand is
// an engine that keeps texts until it is killed.
const (
	standInCommand   = "email-stand-in"
	stillbornCommand = "email-stillborn"
	plainCommand     = "email-plain"
	stillborn        = "a fault before there is an email"
	keeperCommand    = "email-keeper"
)

// keeper keeps one text whole, and as much of another as comes in, and says what it has.
func keeper(folder string) {
	s := New(Options{Folder: folder})
	s.texts.free = 0
	for _, text := range []io.Reader{strings.NewReader("whole"), os.Stdin} {
		if _, err := s.Keep(context.Background(), email.NetworkOf(netip.MustParseAddr(client)), io.TeeReader(text, os.Stdout)); err != nil {
			panic(err)
		}
	}
}

// opened is a server for one case.
func opened(t testing.TB, o Options) *Server {
	t.Helper()
	s := New(o)
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// theirs is a word of a stranger's, which a line of the log or an error may never hold.
const theirs = "a-stranger-wrote-this"

// errHasGone is what the calls of these cases end for.
var errHasGone = errors.New("the sender has gone")

// client is where the emails of these cases come from. It is on the public internet, unlike
// the addresses for documentation.
const client = "93.184.215.14"

// envelope is how an email comes from there.
func envelope() mailproof.Envelope {
	return mailproof.Envelope{Client: netip.MustParseAddr(client), Helo: "mail.example.com"}
}

// zone is a DNS that is a map, by kind and name: `TXT example.com.`, `A mail.example.com.`,
// `AAAA mail.example.com.`, `MX example.com.`, `PTR 93.184.215.14`. What is not in it there is
// not, and what is there without a record is silent. It writes down what it is asked.
type zone struct {
	records map[string][]string

	mu    sync.Mutex
	asked []string
}

func dns(records map[string][]string) *zone { return &zone{records: records} }

// What a resolver says that is not this package's: that there is no such record, and that
// nobody answered.
var (
	errNowhere = &net.DNSError{Err: "no such host", IsNotFound: true}
	errSilent  = &net.DNSError{Err: "i/o timeout", IsTimeout: true}
)

func (z *zone) ask(question string) ([]string, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.asked = append(z.asked, question)
	records, is := z.records[question]
	switch {
	case !is:
		return nil, errNowhere
	case len(records) == 0:
		return nil, errSilent
	}
	return records, nil
}

func (z *zone) questions() []string {
	z.mu.Lock()
	defer z.mu.Unlock()
	return slices.Clone(z.asked)
}

func (z *zone) LookupTXT(_ context.Context, name string) ([]string, error) {
	return z.ask("TXT " + name)
}
func (z *zone) LookupAddr(_ context.Context, a string) ([]string, error) { return z.ask("PTR " + a) }

func (z *zone) LookupMX(_ context.Context, name string) (records []*net.MX, err error) {
	hosts, err := z.ask("MX " + name)
	for i, h := range hosts {
		records = append(records, &net.MX{Host: h, Pref: uint16(i)})
	}
	return records, err
}

func (z *zone) LookupNetIP(_ context.Context, network, name string) (records []netip.Addr, err error) {
	ips, err := z.ask(map[string]string{"ip4": "A ", "ip6": "AAAA "}[network] + name)
	for _, ip := range ips {
		records = append(records, netip.MustParseAddr(ip))
	}
	return records, err
}

func address(t testing.TB, text string) mailtext.Address {
	t.Helper()
	a, err := mailtext.ParseAddress(text)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// fileOf is an email in a file that has no name, read to its end, as where it was written.
func fileOf(t testing.TB, email string) *os.File {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "")
	if err == nil {
		_, err = f.WriteString(email)
	}
	if err = errors.Join(err, os.Remove(f.Name())); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// recorder counts for one case.
func recorder(t testing.TB) *metrics.Recorder {
	t.Helper()
	r, err := metrics.New()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// counted is what r has counted of name, each as its attributes and how often: `job outcome
// times`, or `kind outcome times`.
func counted(r *metrics.Recorder, name string) (all []string) {
	for _, s := range r.Read() {
		if s.Name == name {
			all = append(all, fmt.Sprintf("%s%s %s %d", s.Attrs["job"], s.Attrs["kind"], s.Attrs["outcome"], s.Total))
		}
	}
	slices.Sort(all)
	return all
}

// logged is what the engine writes down from here on, down to what only a developer sees.
func logged(t *testing.T) *lineBuffer {
	t.Helper()
	b := &lineBuffer{}
	logging.Configure(slog.LevelDebug, logging.FormatText, b)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	return b
}

type lineBuffer struct {
	mu   sync.Mutex
	text strings.Builder
}

func (b *lineBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.Write(p)
}

func (b *lineBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.text.String()
}
