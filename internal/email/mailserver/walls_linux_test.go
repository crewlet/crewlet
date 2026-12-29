package mailserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/email/mailproof"
	"github.com/crewlet/crewlet/internal/email/smtptalk"
)

// lingering is an email that says when it is wanted, and has nothing until its reader goes.
type lingering struct {
	wanted chan<- struct{}
	until  <-chan struct{}
}

func (l lingering) Read([]byte) (int, error) {
	l.wanted <- struct{}{}
	<-l.until
	return 0, errNoMore
}

// WHOEVER GETS INTO SUCH A PROCESS FINDS THE EMAIL THERE, AND NOTHING OF THE ENGINE'S: no key,
// no password, no environment and no file. It is looked for from inside, by a process that
// says what it has, and from outside, in all the memory of the real ones while they work.
func TestNothingBehindTheWallsHoldsAKey(t *testing.T) {
	key := rand.Text() // of this run alone, so that it stands in no binary
	t.Setenv("CREWLET_TEST_KEY", key)
	file := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(file, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	// Not closed where another program starts, as a library may open one.
	left, err := syscall.Open(file, syscall.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(left) }()

	t.Run("from inside", func(t *testing.T) {
		s := played(t, Options{Names: dns(nil)})
		is, err := s.Prove(t.Context(), envelope(), fileOf(t, "look"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(is.Name, "env MALLOC_ARENA_MAX=1,args crewlet "+standInCommand+",fd 0 ") ||
			strings.Contains(is.Name, "opens") || regexp.MustCompile(`fd \d+ 0`).MatchString(is.Name) {
			t.Errorf("it has %s", is.Name)
		}
	})

	h := held()
	h.holdsOn = true // else the process asks on while it is looked at, and is gone soon after
	wanted := make(chan struct{})
	for job, c := range map[Job]struct {
		atWork <-chan struct{}
		begin  func(ctx context.Context, t *testing.T, s *Server) <-chan error
	}{
		JobProof: {h.asked, func(ctx context.Context, t *testing.T, s *Server) <-chan error {
			context.AfterFunc(ctx, func() { close(h.answers) })
			return proves(ctx, t, s, "From: "+theirs+"@example.com\r\n\r\n")
		}},
		JobTalk: {wanted, func(ctx context.Context, t *testing.T, s *Server) <-chan error {
			d, over := speaks(ctx, t, s, here, &porter{})
			go func() {
				d.hears()
				d.says("EHLO out.example.com")
				d.says("MAIL FROM:<" + theirs + "@example.com>")
				wanted <- struct{}{}
				d.hears()
				d.leaves()
			}()
			return over
		}},
		JobDeliver: {wanted, func(ctx context.Context, t *testing.T, s *Server) <-chan error {
			its, mine := connected(t)
			serves(mine, nil, nil)
			d := smtptalk.Delivery{Name: "out.example.com", From: address(t, theirs+"@example.com"), To: address(t, "ann@example.org"),
				Message: lingering{wanted, ctx.Done()}}
			over := make(chan error, 1)
			go func() { _, err := s.Deliver(ctx, its, d); over <- err }()
			return over
		}},
	} {
		t.Run("from outside, "+string(job), func(t *testing.T) {
			ctx, leave := context.WithCancel(t.Context())
			over := c.begin(ctx, t, opened(t, Options{Names: h, Folder: t.TempDir()}))
			defer func() { leave(); <-over }()
			<-c.atWork
			all := processes()
			if len(all) != 1 {
				t.Fatalf("there are the processes %v", all)
			}
			of := func(what string) string { return "/proc/" + strconv.Itoa(all[0]) + "/" + what }
			environment, err := os.ReadFile(of("environ"))
			if err != nil || string(environment) != "MALLOC_ARENA_MAX=1\x00" {
				t.Errorf("its environment is %q (%v)", environment, err)
			}
			if folder, err := os.Readlink(of("cwd")); err != nil || folder != "/" {
				t.Errorf("it is in the folder %q (%v)", folder, err)
			}
			descriptors, err := os.ReadDir(of("fd"))
			if err != nil || len(descriptors) == 0 {
				t.Errorf("it has the descriptors %v (%v)", descriptors, err)
			}
			for _, fd := range descriptors {
				to, err := os.Readlink(of("fd/" + fd.Name()))
				if err != nil || filepath.IsAbs(to) && to != os.DevNull {
					t.Errorf("its descriptor %s is %q (%v)", fd.Name(), to, err)
				}
			}
			for word, want := range map[string]bool{key: false, "CREWLET_TEST_KEY": false, theirs: true} {
				if has := remembers(t, all[0], word); has != want {
					t.Errorf("that %q is in its memory is %t", word, has)
				}
			}
		})
	}
}

// remembers is whether word stands anywhere in what a process can write to of its memory.
func remembers(t *testing.T, pid int, word string) bool {
	t.Helper()
	maps, err := os.ReadFile(fmt.Sprintf("/proc/%d/maps", pid))
	if err != nil {
		t.Fatal(err)
	}
	memory, err := os.Open(fmt.Sprintf("/proc/%d/mem", pid))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = memory.Close() }()
	read := 0
	for line := range strings.Lines(string(maps)) {
		var from, to uint64
		var may string
		if _, err := fmt.Sscanf(line, "%x-%x %s", &from, &to, &may); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(may, "rw") || to-from > 1<<30 {
			continue // no words are in the second: it is what the race detector knows of the rest
		}
		piece := make([]byte, 1<<20+len(word))
		for ; from < to; from += 1 << 20 {
			n, _ := memory.ReadAt(piece[:min(uint64(len(piece)), to-from)], int64(from)) // the kernel's own pages are none to read
			read += n
			if bytes.Contains(piece[:n], []byte(word)) {
				return true
			}
		}
	}
	if read == 0 {
		t.Fatal("nothing of its memory can be read")
	}
	return false
}

// NO WORD OF ANYBODY'S EMAIL STANDS IN A LINE OF THE LOG OR IN AN ERROR, which goes into one:
// not of the email, not of who brought it, not of what the DNS and another mail server say.
// That holds for a process that falls over the email and for one that was broken into.
func TestNoWordOfAnEmailReachesALogLine(t *testing.T) {
	said := logged(t)
	var errs []error
	letter := "Received: from " + theirs + "\r\nReturn-Path: <" + theirs + "@example.com>\r\nDKIM-Signature: v=1; a=rsa-sha256; d=" + theirs +
		".example.com; s=s; h=from:subject; bh=AAAA; b=AAAA\r\nFrom: \"" + theirs + "\" <" + theirs + "@example.com>\r\nReply-To: " + theirs +
		"@example.org\r\nTo: " + theirs + "@example.org\r\nSubject: " + theirs + "\r\nMessage-ID: <" + theirs + "@example.com>\r\n" + theirs +
		": " + theirs + "\r\nContent-Type: multipart/mixed; boundary=\"" + theirs + "\"\r\n\r\n--" + theirs + "\r\nContent-Type: text/html; charset=" +
		theirs + "\r\n\r\n<" + theirs + ">" + theirs + "\r\n--" + theirs + "\r\nContent-Type: application/zip; name=\"" + theirs + ".zip\"\r\n\r\nPK\x03\x04" +
		theirs + "\r\n--" + theirs + "--\r\n"
	z := dns(map[string][]string{"TXT example.com.": {"v=spf1 include:" + theirs + ".example.net exists:" + theirs + ".%{h} -all"},
		"TXT " + theirs + ".example.net.": {"v=spf1 " + theirs}, "TXT s._domainkey." + theirs + ".example.com.": {theirs}, "PTR " + client: {theirs + ".example.com."}})
	from := mailproof.Envelope{Client: envelope().Client, Helo: theirs + ".example.com", From: address(t, theirs+"@example.com")}
	visit := func(s *Server, answers map[string]string, message io.Reader) {
		for _, name := range []string{theirs + ".example.com", theirs + " is no name"} {
			its, mine := connected(t)
			serves(mine, answers, nil)
			_, err := s.Deliver(t.Context(), its, smtptalk.Delivery{Name: name, From: from.From, To: address(t, theirs+"@example.org"), Message: message})
			errs = append(errs, err)
			its, mine = connected(t)
			serves(mine, answers, nil)
			_, err = s.Greet(t.Context(), its, name)
			errs = append(errs, err)
		}
	}

	talk := func(s *Server, name string, lines ...string) {
		d, over := speaks(t.Context(), t, s, name, &porter{})
		d.script(t, lines...)
		errs = append(errs, <-over)
	}

	real := opened(t, Options{Names: z, Folder: t.TempDir()})
	for _, letter := range []string{letter, theirs, strings.Repeat("Received: "+theirs+"\r\n", mostReceived+1) + letter} {
		_, err := real.Prove(t.Context(), from, fileOf(t, letter))
		errs = append(errs, err)
		_, err = real.Read(t.Context(), fileOf(t, letter))
		errs = append(errs, err)
	}
	visit(real, nil, strings.NewReader(letter))
	visit(real, map[string]string{"": "554 " + theirs}, strings.NewReader(letter))
	visit(real, map[string]string{"RCPT": "550 5.1.1 " + theirs}, strings.NewReader(letter))
	visit(real, map[string]string{"EHLO": theirs}, strings.NewReader(letter))
	visit(real, nil, strings.NewReader(theirs))
	talk(real, here, "EHLO "+theirs, "MAIL FROM:<"+theirs+"@example.com>", "RCPT TO:<"+theirs+"@example.org>", "DATA", letter+".", theirs)
	talk(real, here, theirs)
	talk(real, here, "EHLO "+theirs, "STARTTLS", theirs)

	broken := []string{"panic " + theirs, "note " + theirs + "\nexit", "note " + theirs + "\nleave", `say {"` + theirs + `":1}`, `say "` + theirs + `"`,
		`say {"ask":{"kind":"` + theirs + `","name":"` + theirs + `"}}`, `say {"ask":{"kind":"txt","name":"` + theirs + `"}}`,
		`say {"broken":"` + theirs + `"}`, `say {"result":{"Outcome":"` + theirs + `","Step":"` + theirs + `","Text":"` + theirs + `"}}`, "stream " + theirs}
	for _, script := range broken {
		s := played(t, Options{Names: z}) // each with lines of its own, which come once a minute
		for _, job := range []Job{JobProof, JobReading} {
			_, err := opens(t, s, job, script)
			errs = append(errs, err)
		}
		its, _ := connected(t)
		_, err := s.Deliver(t.Context(), its, smtptalk.Delivery{Name: script, To: from.From, Message: strings.NewReader(letter)})
		errs = append(errs, err)
		talk(s, script)
	}

	for _, err := range errs {
		if err != nil && strings.Contains(err.Error(), theirs) {
			t.Errorf("an error says %v", err)
		}
	}
	lines := said.String()
	if strings.Contains(lines, theirs) {
		t.Errorf("the log says %s", lines)
	}
	for _, job := range Jobs {
		for _, line := range []string{"email_worker_lost", "email_worker_lied"} {
			if !regexp.MustCompile("msg=" + line + " .*job=" + string(job)).MatchString(lines) {
				t.Errorf("the log has no line %s about a %s, so it is not listened to: %s", line, job, lines)
			}
		}
	}
	if failed := errors.Join(errs...); failed == nil {
		t.Error("nothing failed")
	}
}
