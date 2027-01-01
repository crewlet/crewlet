package backup_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/jsapi"
)

// A CLUSTER THAT SAYS YES BEFORE IT LISTENS TAKES THE WHOLE STREAM, each byte once. The server that takes a restore can be
// another than the one that is asked, and its answer arrives before the word that it listens. One that listens no more once
// it took something has ended the restore, so nothing is sent to it again.
//
// Mutations: send the first chunk once; send every chunk again.
func TestTheFirstChunkWaitsForWhoeverTakesIt(t *testing.T) {
	t.Parallel()
	snapshot := snapshotOf(t, 320<<10, nil) // three chunks
	sum := sha256.Sum256(snapshot)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "log.snapshot"), snapshot, 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := backup.Manifest{Streams: []backup.StreamArtifact{{Name: logStream, File: "log.snapshot",
		Bytes: int64(len(snapshot)), SHA256: hex.EncodeToString(sum[:]), Config: json.RawMessage(`{}`), State: json.RawMessage(`{"last_seq":7}`)}}}

	for _, c := range []struct {
		name     string
		takes    int // chunks, before it listens no more
		restored bool
	}{{"it takes them all", 4, true}, {"it ends after one", 1, false}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			asks, takes := connected(t)
			var got []byte
			var sent uint64 // by the time it listens no more
			var listens sync.WaitGroup
			chunks := takes.NewInbox()
			subscribe(t, takes, subjectOf(t, fmt.Sprintf(server.JSApiStreamRestoreT, logStream)), func(m *nats.Msg) {
				before := asks.Stats().InMsgs
				answer(t, m, server.JSApiStreamRestoreResponse{DeliverSubject: chunks})
				listens.Go(func() {
					// The answer, and then the word that nobody takes the chunk.
					poll := time.NewTicker(time.Millisecond) //fixedwait:liveness
					defer poll.Stop()
					for asks.Stats().InMsgs < before+2 {
						select {
						case <-poll.C:
						case <-t.Context().Done():
							return
						}
					}
					taken := 0
					subscribe(t, takes, chunks, func(m *nats.Msg) {
						if len(m.Data) == 0 {
							answer(t, m, server.JSApiStreamCreateResponse{StreamInfo: &server.StreamInfo{
								Config: server.StreamConfig{Name: logStream, Storage: server.FileStorage}, State: server.StreamState{LastSeq: 7}}})
							return
						}
						got = append(got, m.Data...)
						if taken++; taken == c.takes {
							_ = m.Sub.Unsubscribe()
							sent = asks.Stats().OutMsgs
						}
						_ = m.Respond(nil)
					})
				})
			})
			if err := takes.Flush(); err != nil {
				t.Fatal(err)
			}
			_, err := backup.Unverified(dir, manifest).RestoreStreams(t.Context(), asks, jsapi.Embedded(), 1, backup.Onto{Servers: 1}, nil)
			listens.Wait()
			switch {
			case c.restored && (err != nil || !bytes.Equal(got, snapshot)):
				t.Errorf("the restore answers %v, and %d of %d bytes arrived", err, len(got), len(snapshot))
			case !c.restored && !errors.Is(err, nats.ErrNoResponders):
				t.Errorf("a restore that was ended answers %v, want that nobody takes it", err)
			case !c.restored:
				if more := asks.Stats().OutMsgs - sent; more != 1 {
					t.Errorf("a restore that was ended was sent %d chunks more, want the one that found nobody", more)
				}
			}
		})
	}
}

// connected is two connections of one server that has no JetStream, so that a test can answer for it.
func connected(t *testing.T) (asks, takes *nats.Conn) {
	t.Helper()
	ns, err := server.NewServer(&server.Options{ServerName: "stands-in", DontListen: true, NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	go ns.Start()
	t.Cleanup(ns.Shutdown)
	if !ns.ReadyForConnections(time.Minute) {
		t.Fatal("the server takes no connection")
	}
	conns := make([]*nats.Conn, 2)
	for i := range conns {
		if conns[i], err = nats.Connect("", nats.InProcessServer(ns)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conns[i].Close)
	}
	return conns[0], conns[1]
}

func subjectOf(t *testing.T, subject string) string {
	t.Helper()
	out, err := jsapi.Embedded().Subject(subject)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// subscribe has takes answer what comes on subject until the test is over. NONE OUTLIVES THE TEST, which its failure to answer would take
// the whole binary down with: the cleanup waits for the one that runs, before those of [connected] close what it answers over.
func subscribe(t *testing.T, conn *nats.Conn, subject string, takes nats.MsgHandler) {
	var runs sync.Mutex // A subscription's handler runs once at a time, so this holds up none.
	over := false
	if _, err := conn.Subscribe(subject, func(m *nats.Msg) {
		runs.Lock()
		defer runs.Unlock()
		if !over {
			takes(m)
		}
	}); err != nil {
		t.Errorf("subscribe to %s: %v", subject, err)
	}
	t.Cleanup(func() {
		runs.Lock()
		defer runs.Unlock()
		over = true
	})
}

func answer(t *testing.T, m *nats.Msg, with any) {
	body, err := json.Marshal(with)
	if err == nil {
		err = m.Respond(body)
	}
	if err != nil {
		t.Errorf("answer on %s: %v", m.Subject, err)
	}
}
