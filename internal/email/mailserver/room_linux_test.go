package mailserver

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/mailread"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
	"github.com/crewlet/crewlet/internal/walled"
)

// heavy is an email that takes much of what its process may, with the DNS of its writer.
type heavy struct {
	job   Job
	email func(t testing.TB) (string, map[string][]string)
}

// heaviest are the ones that take the most: of the ninety that mailproof and mailread were
// measured with, whoever is the first in memory or in time, each as long as an email may be.
var heaviest = map[string]heavy{
	// Five signatures, for each of which the end of the body is looked for anew, and as many
	// header lines as fit. It is the first in memory.
	"a proof over nothing but line ends": {JobProof, func(t testing.TB) (string, map[string][]string) {
		_, key := signed(t, aLetter)
		return strings.Repeat("DKIM-Signature: v=1; a=ed25519-sha256; c=relaxed/relaxed; d=example.com; s=s; h=from:subject; bh=AAAA; b=AAAA\r\n", mailproof.MaxSignatures) +
				"From: ada@example.com\r\n" + strings.Repeat("a:\r\n", 25_000) + "\r\n" + strings.Repeat("\r\n", mailread.MaxMessage/2-60_000) + "The end.\r\n",
			map[string][]string{"TXT s._domainkey.example.com.": {key}}
	}},
	// The first in time: it asks for five keys, and gives its memory back each time.
	"a proof with five keys": {JobProof, func(t testing.TB) (string, map[string][]string) {
		_, key := signed(t, aLetter)
		var signatures strings.Builder
		records := map[string][]string{}
		for n := range mailproof.MaxSignatures {
			fmt.Fprintf(&signatures, "DKIM-Signature: v=1; a=ed25519-sha256; c=relaxed/relaxed; d=example.com; s=s%d; h=from:subject; bh=AAAA; b=AAAA\r\n", n)
			records[fmt.Sprintf("TXT s%d._domainkey.example.com.", n)] = []string{key}
		}
		return signatures.String() + "From: ada@example.com\r\n\r\n" + strings.Repeat("\r\n", mailread.MaxMessage/2-500) + "The end.\r\n", records
	}},
	"names of files": {JobReading, func(testing.TB) (string, map[string][]string) {
		part := "--b\r\nContent-Type: a/b" + strings.Repeat(";name=\u00e4", 11_000) + "\r\n\r\n"
		return "Content-Type: multipart/mixed; boundary=b\r\n\r\n" + strings.Repeat(part, (mailread.MaxMessage-100)/len(part)), nil
	}},
	"a page of lines": {JobReading, func(testing.TB) (string, map[string][]string) {
		return "Content-Type: text/html\r\n\r\n<pre>" + strings.Repeat("x\r\n", (mailread.MaxMessage-100)/3), nil
	}},
}

// THE HEAVIEST EMAIL FITS INTO WHAT ITS PROCESS MAY TAKE, or honest ones that are half as
// heavy would come close to being refused.
func TestTheWorstMessageFitsItsRoom(t *testing.T) {
	for _, name := range slices.Sorted(maps.Keys(heaviest)) {
		h := heaviest[name]
		t.Run(name, func(t *testing.T) {
			email, records := h.email(t)
			z := &resting{zone: dns(records), t: t}
			s := opened(t, Options{Names: z})
			if raceBuild { // which computes ten times as long, and has room of its own ([walled.Hold])
				s.limits = map[Job]limit{h.job: {memory: limits[h.job].memory, cpu: 10 * limits[h.job].cpu}}
			}
			if _, err := opens(t, s, h.job, email); err != nil {
				t.Errorf("it is %v", err)
			}
			for name := range records {
				if !slices.Contains(z.questions(), name) {
					t.Errorf("a signature is not looked at: the DNS is asked %q", z.questions())
				}
			}
			if h.job == JobProof && z.gaveBack < 100 {
				t.Errorf("it waits for the DNS with all but %d MiB of the most that it had, and others work meanwhile", z.gaveBack)
			}
		})
	}
}

// resting is a DNS that looks at the process of a proof while that waits for an answer: at
// what it holds, once it has computed over the email.
type resting struct {
	*zone
	t        *testing.T
	gaveBack int64 // in MiB, of the most that it had
}

func (r *resting) LookupTXT(ctx context.Context, name string) ([]string, error) {
	if strings.HasPrefix(name, "_dmarc.") {
		pid := processes()[0]
		r.gaveBack = max(r.gaveBack, mebibytes(r.t, pid, "VmHWM")-mebibytes(r.t, pid, "VmRSS"))
	}
	return r.zone.LookupTXT(ctx, name)
}

// about is what the kernel says of a process in one of its files.
func about(t testing.TB, pid int, file string) string {
	t.Helper()
	text, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/" + file)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// mebibytes is one of the lines about a process's memory.
func mebibytes(t testing.TB, pid int, name string) int64 {
	t.Helper()
	_, is, _ := strings.Cut(about(t, pid, "status"), "\n"+name+":")
	kib, err := strconv.ParseInt(strings.Fields(is)[0], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return kib >> 10
}

// STRANGERS CANNOT FILL THE PROCESS OF ALL TALKS, or everybody else's would be cut. Here as many as
// a server lets in each send it the heaviest that TLS has room for before there is a word of a
// talk: a hello that knows 32,000 protocols, and most of a certificate that nobody asked for.
func TestStrangersCannotFillTheProcessOfAllTalks(t *testing.T) {
	said := logged(t)
	s := opened(t, Options{Folder: t.TempDir()})
	honest, over := speaks(t.Context(), t, s, here, &porter{})
	honest.hears()
	much := hello(32_000)
	piece := append([]byte{22, 3, 3, 0x40, 0}, make([]byte, 1<<14)...) // a record of a handshake, as long as one is
	copy(piece[5:], []byte{11, 4, 0, 0})                               // with the begin of a certificate of 256 KiB
	much = append(much, piece...)
	clear(piece[5:])
	much = append(much, bytes.Repeat(piece, 14)...)

	var all sync.WaitGroup
	for range crowd - 1 {
		all.Go(func() {
			d, over := speaks(t.Context(), t, s, here, &porter{})
			_ = d.conn.SetDeadline(time.Now().Add(time.Minute)) // else this would hang where all of it is taken
			d.hears()
			d.says("EHLO out.example.com")
			d.says("STARTTLS")
			_, _ = d.conn.Write(much)
			if _, err := io.Copy(io.Discard, d.in); errors.Is(err, os.ErrDeadlineExceeded) {
				t.Error("it is still there")
			}
			d.leaves()
			<-over
		})
	}
	all.Wait()
	if heard := honest.says("NOOP"); !strings.HasPrefix(heard, "250 ") {
		t.Errorf("whoever talks meanwhile hears %q", heard)
	}
	honest.leaves()
	if err := <-over; err != nil {
		t.Errorf("his talk is %v", err)
	}
	if left := processes(); len(left) != 1 || said.String() != "" {
		t.Errorf("there are the processes %v, and the log says %q", left, said)
	}
}

// taken is what a process took for its job.
type taken struct {
	room     int64 // of addresses, beside those it took to start, which is what [limit] counts
	resident int64 // of this machine's memory, all in all
	cpu      time.Duration
}

// measured has a process do a job, as [Server.start] does, and looks at it from outside
// before it ends.
func measured(t testing.TB, do order, conn *net.TCPConn, hear hearing) taken {
	t.Helper()
	with := limits[do.Job]
	p, err := walled.Start(t.Context(), walled.Command{Name: WorkerCommand, Memory: with.memory, CPU: with.cpu})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	pid := processes()[0]
	started := mebibytes(t, pid, "VmSize")
	ch, err := p.Open(t.Context(), conn)
	if err == nil {
		err = ch.Send(t.Context(), do)
	}
	if err == nil {
		err = hear(t.Context(), ch)
	}
	if err != nil {
		t.Fatal(err)
	}
	return tookBy(t, pid, started)
}

// tookBy is what a process has taken by now that had started mebibytes of addresses once it had
// started.
func tookBy(t testing.TB, pid int, started int64) taken {
	t.Helper()
	// Behind its name, which can hold anything: its state, and the ticks it has computed
	// for are the 12th and 13th from there (proc_pid_stat(5)).
	_, stat, _ := strings.Cut(about(t, pid, "stat"), ") ")
	ticks := 0
	for _, field := range strings.Fields(stat)[11:13] {
		n, err := strconv.Atoi(field)
		if err != nil {
			t.Fatal(err)
		}
		ticks += n
	}
	return taken{room: mebibytes(t, pid, "VmPeak") - started, resident: mebibytes(t, pid, "VmHWM"), cpu: time.Duration(ticks) * time.Second / 100}
}

// BenchmarkRoom is where [limits] and the package doc have their numbers from.
func BenchmarkRoom(b *testing.B) {
	report := func(b *testing.B, job func() taken) {
		var most taken
		for b.Loop() {
			one := job()
			most = taken{max(most.room, one.room), max(most.resident, one.resident), max(most.cpu, one.cpu)}
		}
		b.ReportMetric(float64(most.room), "MiB-room")
		b.ReportMetric(float64(most.resident), "MiB-resident")
		b.ReportMetric(most.cpu.Seconds(), "cpu-s")
	}
	for _, name := range slices.Sorted(maps.Keys(heaviest)) {
		h := heaviest[name]
		b.Run(strings.ReplaceAll(name, " ", "-"), func(b *testing.B) {
			email, records := h.email(b)
			report(b, func() taken {
				do := order{Job: h.job, Size: int64(len(email))}
				var hear hearing = new(reading).hear
				if h.job == JobProof {
					do.Envelope = mailproof.Envelope{Client: netip.MustParseAddr(client), Helo: "mail.example.com", From: address(b, "ada@example.com")}
					hear = (&proof{dns: asking(dns(records)), at: place{s: New(Options{})}}).hear
				}
				return measured(b, do, nil, func(ctx context.Context, ch *walled.Channel) error {
					if err := give(ctx, ch, strings.NewReader(email)); err != nil {
						return err
					}
					return hear(ctx, ch)
				})
			})
		})
	}
	for _, encrypted := range []bool{false, true} {
		b.Run(fmt.Sprintf("a-delivery,-encrypted-%t", encrypted), func(b *testing.B) {
			email := strings.Repeat(strings.Repeat("x", 76)+"\r\n", smtptalk.MaxMessage/78)
			report(b, func() taken {
				its, mine := connected(b)
				there := serves(mine, map[string]string{"EHLO": "250-mx.example.org\r\n250 STARTTLS"}, certified(b))
				v := visiting{to: visit{Name: "out.example.com", To: address(b, "ann@example.org"), Plain: !encrypted}, email: strings.NewReader(email)}
				took := measured(b, order{Job: JobDeliver, Visit: v.to}, its, v.hear)
				if v.result.Outcome != smtptalk.Delivered || v.result.Encrypted != encrypted {
					b.Fatalf("it comes to %+v", v.result)
				}
				there.hears()
				return took
			})
		})
	}
	for _, stops := range []string{inHandshake, inEmail, "nowhere"} {
		b.Run("two-hundred-talks-that-stop-"+strings.ReplaceAll(stops, " ", "-"), func(b *testing.B) {
			report(b, func() taken { return throng(b, stops) })
		})
	}
}

// crowd is as many talks as a server has at once (internal/email/door).
const crowd = 200

// Where a talk may stop, and wait for nothing.
const (
	inHandshake = "in the handshake"
	inEmail     = "in the email"
)

// hello is what a client says first that knows so many protocols, by the version of TLS at which
// a server keeps all of that until the handshake is over.
func hello(protocols int) []byte {
	with := anyKey()
	with.MaxVersion, with.NextProtos = tls.VersionTLS12, slices.Repeat([]string{"x"}, protocols)
	var said deaf
	_ = tls.Client(&said, with).Handshake() // which nobody answers
	return said.Bytes()
}

// deaf is a connection at whose other end nobody is.
type deaf struct {
	net.Conn
	bytes.Buffer
}

func (*deaf) Read([]byte) (int, error)      { return 0, io.EOF }
func (d *deaf) Write(p []byte) (int, error) { return d.Buffer.Write(p) }
func (*deaf) Close() error                  { return nil }

// throng has a server talk with a crowd, each of whom says the longest hello that is taken and
// brings a megabyte, or stops somewhere. It looks at the process of all of them.
func throng(t testing.TB, stops string) taken {
	t.Helper()
	s := opened(t, Options{Folder: t.TempDir()})
	defer func() { _ = s.Close() }() // so that the next one has the only process there is
	if _, err := s.speaker(t.Context()); err != nil {
		t.Fatal(err)
	}
	pid := processes()[0]
	started := mebibytes(t, pid, "VmSize")
	const size = 1 << 20
	ctx, end := context.WithCancel(t.Context())
	defer end()
	var there, all sync.WaitGroup
	for range crowd {
		there.Add(1)
		all.Go(func() {
			d, over := speaks(ctx, t, s, here, &porter{reads: func(ctx context.Context, _ smtptalk.Envelope, message io.Reader) error {
				if _, err := io.CopyN(io.Discard, message, size/4); err != nil {
					t.Error(err)
				}
				if stops == inEmail {
					there.Done()
					<-ctx.Done()
					return ctx.Err()
				}
				_, err := io.Copy(io.Discard, message)
				there.Done()
				return err
			}})
			d.hears()
			d.says("EHLO out.example.com")
			d.says("STARTTLS")
			if stops == inHandshake {
				_, err := d.conn.Write(hello(9000))
				if err == nil {
					_, err = d.in.Peek(1) // it has all of that by now, and waits for the rest
				}
				if err != nil {
					t.Error(err)
				}
				there.Done()
				<-over
				return
			}
			with := anyKey()
			with.NextProtos = slices.Repeat([]string{strings.Repeat("x", 255)}, 70)
			if _, err := d.encrypts(with); err != nil {
				t.Error(err)
			}
			for _, line := range []string{"EHLO out.example.com", "MAIL FROM:<ada@example.com>", "RCPT TO:<ann@example.org>", "DATA"} {
				d.says(line)
			}
			d.says(strings.Repeat(strings.Repeat("x", 998)+"\r\n", size/1000) + ".")
			d.leaves()
			<-over
		})
	}
	there.Wait()
	is := tookBy(t, pid, started)
	end()
	all.Wait()
	return is
}
