package mailserver

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"maps"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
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

// heaviest are the ones that take the most: of the fifty that mailproof and mailread were
// measured with, whoever is the first in memory or in time, each as long as an email may be.
var heaviest = map[string]heavy{
	// Five signatures, for each of which the end of the body is looked for anew, and as many
	// header lines as fit.
	"a proof over nothing but line ends": {JobProof, func(t testing.TB) (string, map[string][]string) {
		_, key := signed(t, aLetter)
		return strings.Repeat("DKIM-Signature: v=1; a=ed25519-sha256; c=relaxed/relaxed; d=example.com; s=s; h=from:subject; bh=AAAA; b=AAAA\r\n", mailproof.MaxSignatures) +
				"From: ada@example.com\r\n" + strings.Repeat("a:\r\n", 25_000) + "\r\n" + strings.Repeat("\r\n", mailread.MaxMessage/2-60_000) + "The end.\r\n",
			map[string][]string{"TXT s._domainkey.example.com.": {key}}
	}},
	// Twice as long as an email, once it is unpacked.
	"a page in an archive": {JobReading, func(t testing.TB) (string, map[string][]string) {
		var packed bytes.Buffer
		w := zip.NewWriter(&packed)
		page, err := w.Create("a.html")
		if err == nil {
			_, err = io.WriteString(page, strings.Repeat("&amp; on\t<p>", (2*mailread.MaxMessage-1<<20)/12))
		}
		if err != nil || w.Close() != nil {
			t.Fatal(err)
		}
		return "Content-Type: application/zip; name=a.zip\r\nContent-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString(packed.Bytes()) + "\r\n", nil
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
		if raceBuild && h.job == JobReading && name != "a page in an archive" {
			continue // It is there for its time, which says nothing here.
		}
		t.Run(name, func(t *testing.T) {
			email, records := h.email(t)
			z := dns(records)
			s := opened(t, Options{Names: z})
			if raceBuild {
				s.limits = map[Job]limit{h.job: {memory: limits[h.job].memory}}
			}
			if _, err := opens(t, s, h.job, email); err != nil {
				t.Errorf("it is %v", err)
			}
			if h.job == JobProof && !slices.Contains(z.questions(), "TXT s._domainkey.example.com.") {
				t.Errorf("no signature is looked at: the DNS is asked %q", z.questions())
			}
		})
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
func measured(t testing.TB, do order, conn *net.TCPConn, hear talk) taken {
	t.Helper()
	with := limits[do.Job]
	p, err := walled.Start(t.Context(), walled.Command{Name: WorkerCommand, Memory: with.memory, CPU: with.cpu})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Close() }()
	pid := processes()[0]
	of := func(file string) string {
		text, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/" + file)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	mebibytes := func(name string) int64 {
		_, is, _ := strings.Cut(of("status"), "\n"+name+":")
		kib, err := strconv.ParseInt(strings.Fields(is)[0], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return kib >> 10
	}
	started := mebibytes("VmSize")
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
	// Behind its name, which can hold anything: its state, and the ticks it has computed
	// for are the 12th and 13th from there (proc_pid_stat(5)).
	_, stat, _ := strings.Cut(of("stat"), ") ")
	ticks := 0
	for _, field := range strings.Fields(stat)[11:13] {
		n, err := strconv.Atoi(field)
		if err != nil {
			t.Fatal(err)
		}
		ticks += n
	}
	return taken{room: mebibytes("VmPeak") - started, resident: mebibytes("VmHWM"), cpu: time.Duration(ticks) * time.Second / 100}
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
				var hear talk = new(reading).hear
				if h.job == JobProof {
					do.Envelope = mailproof.Envelope{Client: netip.MustParseAddr(client), Helo: "mail.example.com", From: address(b, "ada@example.com")}
					hear = (&proof{dns: asking(dns(records))}).hear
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
}
