package sandbox

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // RFC 6455's handshake names it
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"k8s.io/client-go/rest"

	"github.com/crewlet/crewlet/internal/logging"
)

// silentFrom is how far an API server goes with an exec before it says nothing more.
type silentFrom string

const (
	silentOnceReached  silentFrom = "it takes the connection alone" // no TLS handshake
	silentOnceAsked    silentFrom = "it is asked for the upgrade"
	silentOnceUpgraded silentFrom = "it has upgraded it"
)

// silentAPI is an API server that says nothing to an exec from at on, over TLS as a
// cluster's is. asked is closed as the exec gets there, left as it lets its connection go.
func silentAPI(t *testing.T, at silentFrom) (cfg *rest.Config, asked, left chan struct{}) {
	t.Helper()
	asked, left = make(chan struct{}), make(chan struct{})
	insecure := rest.TLSClientConfig{Insecure: true}
	if at == silentOnceReached {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			defer close(left)
			conn, err := l.Accept()
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			_, _ = conn.Read(make([]byte, 1)) // its handshake began
			close(asked)
			_, _ = io.Copy(io.Discard, conn)
		}()
		t.Cleanup(func() { _ = l.Close() })
		return &rest.Config{Host: "https://" + l.Addr().String(), TLSClientConfig: insecure}, asked, left
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(left)
		if at == silentOnceUpgraded {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("the exec's connection was not taken: %v", err)
				return
			}
			defer func() { _ = conn.Close() }()
			sum := sha1.Sum([]byte(r.Header.Get("Sec-Websocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")) //nolint:gosec // as above
			protocol, _, _ := strings.Cut(r.Header.Get("Sec-Websocket-Protocol"), ",")
			_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
				"Sec-WebSocket-Accept: "+base64.StdEncoding.EncodeToString(sum[:])+"\r\nSec-WebSocket-Protocol: "+protocol+"\r\n\r\n")
			close(asked)
			_, _ = io.Copy(io.Discard, conn)
			return
		}
		close(asked)
		<-r.Context().Done()
	}))
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	return &rest.Config{Host: srv.URL, TLSClientConfig: insecure}, asked, left
}

// execOn runs a command through the exec of cfg's API server, answering what was read of its stdin.
func execOn(ctx context.Context, t *testing.T, cfg *rest.Config, opening time.Duration) (handed int, err error) {
	t.Helper()
	api, err := newKubeAPI(cfg)
	if err != nil {
		t.Fatal(err)
	}
	stdin := strings.NewReader("a command")
	_, err = kubeStreamExec(kubeConfig(cfg), api.Core, opening)(ctx, "boxes", "box-1", []string{"sh"}, stdin, io.Discard, io.Discard)
	return int(stdin.Size()) - stdin.Len(), err
}

// AN API SERVER THAT ACCEPTS AN EXEC AND NEVER ANSWERS HOLDS NOBODY past the opening's
// bound, though its caller names no deadline, wherever in the opening it goes silent: the
// exec is no answer, its command was handed to nobody, and its connection is let go.
//
// Mutations, each red by never ending: leave the bound to the connection's deadline alone,
// which client-go sets once the handshake is over; or give the connection none.
func TestAnExecTheAPIServerNeverOpensEnds(t *testing.T) {
	t.Parallel()
	for _, at := range []silentFrom{silentOnceReached, silentOnceAsked} {
		t.Run(string(at), func(t *testing.T) {
			t.Parallel()
			// A BOUND THAT RAN OUT BEFORE THE API SERVER GOT THERE, as on a loaded machine, left
			// no connection to let go: the exec is made again with twice the time.
			for opening := 100 * time.Millisecond; ; opening *= 2 {
				cfg, asked, left := silentAPI(t, at)
				if handed, err := execOn(t.Context(), t, cfg, opening); !errors.Is(err, errKubeUnopened) || handed != 0 {
					t.Fatalf("the exec = %v with %d bytes of its command read, want %v and none", err, handed, errKubeUnopened)
				}
				select {
				case <-asked:
					<-left
					return
				default:
				}
			}
		})
	}
}

// A STOP FREES AN EXEC THAT IS STILL OPENING AT ONCE, not at the opening's bound.
//
// Mutation, red by never ending: wait for the opening whatever ends the caller's context.
func TestAStopFreesAnExecStillOpening(t *testing.T) {
	t.Parallel()
	for _, at := range []silentFrom{silentOnceReached, silentOnceAsked} {
		t.Run(string(at), func(t *testing.T) {
			t.Parallel()
			cfg, asked, _ := silentAPI(t, at)
			ctx, stop := context.WithCancel(t.Context())
			go func() { <-asked; stop() }()
			if handed, err := execOn(ctx, t, cfg, 24*time.Hour); !errors.Is(err, context.Canceled) || handed != 0 {
				t.Errorf("the exec = %v with %d bytes of its command read, want it stopped and none", err, handed)
			}
		})
	}
}

// AN EXEC REFUSED ITS WEBSOCKET DID NOT RUN ITS COMMAND, and is tried no other way. Its
// error names the version and the proxy to look at, but for one the API server answers in
// its own words, which are the ones to read: one for a right the engine lacks names a single
// verb, so the error names both an exec needs.
//
// Mutations, each red: answer the refusal as an exit; name the version for every refusal, or
// the rights for every one in the API server's words, or for none.
func TestAnExecRefusedItsWebSocketSaysWhatToLookAt(t *testing.T) {
	t.Parallel()
	const look, rights = "Kubernetes 1.30 or later", "needs both get and create on pods/exec"
	for name, c := range map[string]struct {
		code         int
		body, says   string
		looks, lacks bool
	}{
		"a gateway's 400":           {http.StatusBadRequest, "no upgrade here", "400 Bad Request", true, false},
		"an older API server's 403": {http.StatusForbidden, "", "403 Forbidden", true, false},
		"a right the engine lacks":  {http.StatusForbidden, `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"no right to exec","reason":"Forbidden","code":403}`, "no right to exec", false, true},
		"a pod that is gone":        {http.StatusNotFound, `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"no such pod","reason":"NotFound","code":404}`, "no such pod", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var asked atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				asked.Add(1)
				w.WriteHeader(c.code)
				_, _ = io.WriteString(w, c.body)
			}))
			t.Cleanup(srv.Close)
			handed, err := execOn(t.Context(), t, &rest.Config{Host: srv.URL}, time.Minute)
			if err == nil || handed != 0 || errors.Is(err, errKubeUnopened) {
				t.Fatalf("the exec = %v with %d bytes of its command read, want it refused and none", err, handed)
			}
			if said := err.Error(); !strings.Contains(said, c.says) || strings.Contains(said, look) != c.looks || strings.Contains(said, rights) != c.lacks {
				t.Errorf("the exec said %q, want %q in it, %q: %v, and %q: %v", said, c.says, look, c.looks, rights, c.lacks)
			}
			if got := asked.Load(); got != 1 {
				t.Errorf("the API server was asked %d times, want once", got)
			}
		})
	}
}

// AN API SERVER THAT OPENS AN EXEC AND GOES SILENT ENDS IT TOO, by client-go's ping after
// about a minute, which this test takes: nothing of the engine's own does, so a release of
// client-go that pings no more turns this red, by never ending.
func TestAnExecWhoseAPIServerGoesSilentEnds(t *testing.T) {
	t.Parallel()
	cfg, _, _ := silentAPI(t, silentOnceUpgraded)
	if handed, err := execOn(t.Context(), t, cfg, 10*time.Second); err == nil || errors.Is(err, errKubeUnopened) || handed == 0 {
		t.Errorf("the exec = %v with %d bytes of its command read, want it ended as one that opened", err, handed)
	}
}

// logLines is the process's log, a line at a time.
type logLines chan string

func (l logLines) Write(line []byte) (int, error) {
	l <- string(line)
	return len(line), nil
}

// lastWords is a command whose caller gives its exec up as soon as it has been read.
type lastWords struct {
	io.Reader
	giveUp func()
}

func (w lastWords) Read(p []byte) (int, error) {
	n, err := w.Reader.Read(p)
	if err != nil {
		w.giveUp()
	}
	return n, err
}

// WHAT BECAME OF A STREAM IS ITS EXEC'S ERROR, AND NONE OF THE LOG'S, where whoever watches
// for errors would find one with every run that was stopped and every closed box. What
// client-go tells of it is there at debug: that the copying of its output failed, or, where
// the connection was closed before anything was read from it, that setting its deadline did.
//
// Mutation: leave client-go the process's own logger.
//
// NOT PARALLEL: it reads the process's log.
func TestAStreamsEndIsNoErrorOfTheLogs(t *testing.T) {
	lines := make(logLines, 256)
	logging.Configure(slog.LevelDebug, logging.FormatText, lines)
	t.Cleanup(func() { logging.Configure(slog.LevelError, logging.FormatText, io.Discard) })
	cfg, _, _ := silentAPI(t, silentOnceUpgraded)
	api, err := newKubeAPI(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, giveUp := context.WithCancel(t.Context())
	defer giveUp()
	_, err = kubeStreamExec(kubeConfig(cfg), api.Core, time.Minute)(ctx, "boxes", "box-1", []string{"sh"},
		lastWords{strings.NewReader("a command"), giveUp}, io.Discard, io.Discard)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("an exec that was given up ended with %v", err)
	}
	for told := ""; !strings.Contains(told, "Copying stdout failed") && !strings.Contains(told, "setting read deadline failed"); {
		select {
		case told = <-lines:
			if !strings.Contains(told, "level=DEBUG") {
				t.Errorf("its stream's end is told as: %s", told)
			}
		case <-time.After(time.Minute): //fixedwait:liveness
			t.Fatal("client-go told nothing of a stream that was given up")
		}
	}
}

// openedAfter is an exec opened after before, whose command runs for after and then says
// its stdin; late, where given, is told what one opened too late could still read and say.
//
//fixedwait:bubble
func openedAfter(before, after time.Duration, late chan<- error) func(context.Context, io.Reader, io.Writer, io.Writer) error {
	return func(ctx context.Context, stdin io.Reader, stdout, _ io.Writer) error {
		time.Sleep(before)
		script, err := io.ReadAll(stdin)
		if late != nil {
			_, werr := stdout.Write([]byte("late"))
			late <- errors.Join(err, werr)
		}
		if err != nil {
			return err
		}
		select {
		case <-time.After(after):
		case <-ctx.Done():
			return ctx.Err()
		}
		_, err = stdout.Write(script)
		return err
	}
}

// THE OPENING'S BOUND ENDS NOTHING THAT OPENED: a command runs for as long as its caller
// lets it, and what it says is its caller's. One opened too late is handed no command and
// says nothing.
//
// Mutations, each red: bound the whole stream; hand a command over after giving it up.
func TestAnOpenedExecRunsPastItsOpeningsBound(t *testing.T) {
	t.Parallel()
	const within = 30 * time.Second
	synctest.Test(t, func(t *testing.T) {
		var said bytes.Buffer
		if err := streamOpened(t.Context(), within, strings.NewReader("ran"), &said, io.Discard,
			openedAfter(within/2, 100*within, nil)); err != nil || said.String() != "ran" {
			t.Errorf("a command past the bound = %v saying %q, want it run to its end", err, said.String())
		}
	})
	synctest.Test(t, func(t *testing.T) {
		var said bytes.Buffer
		ctx, stop := context.WithTimeout(t.Context(), within/2)
		defer stop()
		stdin, late := strings.NewReader("ran"), make(chan error, 1)
		err := streamOpened(ctx, within, stdin, &said, io.Discard, openedAfter(within, 0, late))
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("an exec given up = %v, want its caller's end", err)
		}
		if err := <-late; !errors.Is(err, errKubeUnopened) || stdin.Len() != 3 || said.Len() != 0 {
			t.Errorf("opened after it was given up, it read %d bytes and said %q (%v); want nothing", 3-stdin.Len(), said.String(), err)
		}
	})
}
