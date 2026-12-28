package harnesscheck

import (
	"context"
	"net"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// waitsForItsModel holds a harness whose model's address takes no connection to what
// the run shows of it: that it waits for that address, while it does, and that it goes
// on, by itself, once the address answers.
func (f *fact) waitsForItsModel(t *testing.T) {
	c := f.check
	box := c.box(t)
	// AN ADDRESS NOBODY LISTENS AT until the run says it waits.
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	at := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(box.Home(), filepath.FromSlash(c.rig.ownKeyIn)),
		strings.NewReplacer("{URL}", "http://"+at, "{KEY}", key).Replace(ownEndpoint))
	model, err := url.Parse(c.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	opened := make(chan error, 1)
	go func() { opened <- answersOnceWaitedFor(ctx, box, at, httputil.NewSingleHostReverseProxy(model)) }()
	out := c.run(t, box, "model-wait", sandbox.RunRequest{Brief: hostBrief})
	stop()
	if err := <-opened; err != nil {
		f.broke("a run whose model takes no connection never showed that it waits: %v", err)
		return
	}
	f.ended(out, hostAnswer)
	waits, back := strings.Index(out.Transcript, "waiting for the model: "+at), strings.Index(out.Transcript, at+" takes connections again")
	if waits < 0 || back < waits {
		f.broke("the transcript of a run that waited for its model says so at %d and that it went on at %d: %.2000s", waits, back, out.Transcript)
	}
}

// answersOnceWaitedFor has model answer at the address at once the stream of the run in box
// says that it waits, until ctx is over.
func answersOnceWaitedFor(ctx context.Context, box sandbox.Sandbox, at string, model *httputil.ReverseProxy) error {
	look := time.NewTicker(200 * time.Millisecond) //fixedwait:liveness
	defer look.Stop()
	for {
		if raw, err := box.ReadFile(ctx, executor.PathsFor(box).Result()); err == nil && strings.Contains(string(raw), `"crewlet.model_wait"`) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-look.C:
		}
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", at)
	if err != nil {
		return err
	}
	server := httptest.NewUnstartedServer(model)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	defer server.Close()
	<-ctx.Done()
	return nil
}
