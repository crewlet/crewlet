package backup_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// A STREAM IS RESTORED UNTIL ITS READERS ARE WHERE THE BACKUP HAS THEM. A server deletes, once in its life, the consumers that aren't
// assigned yet, which those of a stream that is coming in are: one is then missing, or made anew, at the stream's beginning or, where it
// is to be given what is new, at its end. As often as there are servers, and never a stream that was there before.
//
// Mutations: count the readers by the broker's answer; don't look where they are; take one further on for one that is right, or one that
// lost what was out; restore no second time; one time fewer than there are servers, or without end; hold what the age limit took against
// it; ask only once, or only for those that pull; count one that a gone process left; delete a stream that the broker refused to restore over.
func TestAStreamIsRestoredUntilItsReadersAreWhereTheyWere(t *testing.T) {
	t.Parallel()
	const servers = 2
	at := func(consumer, stream uint64) server.SequencePair {
		return server.SequencePair{Consumer: consumer, Stream: stream}
	}
	was := map[string]server.SnapshotConsumerState{
		"mail": {ConsumerConfig: &server.ConsumerConfig{Durable: "mail"}, ConsumerState: &server.ConsumerState{
			Delivered: at(3, 7), AckFloor: at(1, 5), Pending: map[uint64]*server.Pending{6: {Sequence: 2}, 7: {Sequence: 3}}}},
		"feed": {ConsumerConfig: &server.ConsumerConfig{Durable: "feed", DeliverPolicy: server.DeliverNew, DeliverSubject: "feed"}, // As a bucket is watched.
			ConsumerState: &server.ConsumerState{Delivered: at(0, 4), AckFloor: at(0, 4)}},
		"left": {ConsumerConfig: &server.ConsumerConfig{Name: "left"}, ConsumerState: &server.ConsumerState{Delivered: at(2, 2), AckFloor: at(2, 2)}},
	}
	info := func(name string, delivered, acked server.SequencePair, out int) *server.ConsumerInfo {
		return &server.ConsumerInfo{Stream: logStream, Name: name, Config: was[name].ConsumerConfig, NumAckPending: out,
			Delivered: server.SequenceInfo{Consumer: delivered.Consumer, Stream: delivered.Stream},
			AckFloor:  server.SequenceInfo{Consumer: acked.Consumer, Stream: acked.Stream}}
	}
	mail, feed, left := info("mail", at(3, 7), at(1, 5), 2), info("feed", at(0, 4), at(0, 4), 0), info("left", at(2, 2), at(2, 2), 0)
	right := []*server.ConsumerInfo{mail, feed, left}

	for _, c := range []struct {
		name     string
		has      []*server.ConsumerInfo // after the restores that lose one
		times    int                    // how many do
		first    uint64                 // the stream's first message, as the restore ends
		since    uint64                 // and since
		restores int
		refuses  bool  // the broker has a stream of that name
		silent   int64 // how many questions for a reader nobody answers
		known    int64 // how often the metadata leader still knows a stream that was deleted
		gone     error // what the servers say of one
		lost     string
	}{
		{name: "none was lost", has: right, restores: 1},
		{name: "one begins anew", has: []*server.ConsumerInfo{info("mail", at(0, 0), at(0, 0), 0), feed, left}, times: 1, restores: 2},
		{name: "one begins at the end", has: []*server.ConsumerInfo{mail, info("feed", at(0, 9), at(0, 9), 0), left}, times: 1, restores: 2},
		{name: "one forgot what was out", has: []*server.ConsumerInfo{info("mail", at(3, 7), at(1, 5), 1), feed, left}, times: 1, restores: 2},
		{name: "one isn't there", has: []*server.ConsumerInfo{mail, left}, times: 1, restores: 2},
		{name: "one that nobody reads through isn't", has: []*server.ConsumerInfo{mail, feed}, times: 1, restores: 1},
		{name: "one that nobody reads through begins anew", has: []*server.ConsumerInfo{mail, feed, info("left", at(0, 0), at(0, 0), 0)}, times: 1, restores: 1},
		{name: "age took what was out and unread", has: []*server.ConsumerInfo{info("mail", at(3, 7), at(3, 7), 0), info("feed", at(0, 7), at(0, 7), 0), left},
			times: 1, first: 8, restores: 1},
		{name: "age took it once the stream was in", has: []*server.ConsumerInfo{info("mail", at(3, 7), at(3, 7), 0), info("feed", at(0, 7), at(0, 7), 0), left},
			times: 1, since: 8, restores: 1},
		{name: "every server lost one", has: []*server.ConsumerInfo{info("mail", at(0, 0), at(0, 0), 0), feed, left}, times: servers, restores: servers + 1},
		{name: "one says nothing at first", has: right, silent: 2, restores: 1},
		{name: "it is lost each time", has: []*server.ConsumerInfo{info("mail", at(0, 0), at(0, 0), 0), feed, left}, times: 9, restores: servers + 1, lost: "mail"},
		{name: "the broker has one of that name", refuses: true, restores: 1},
		{name: "the metadata leader hears of the deletion last", has: []*server.ConsumerInfo{mail, left}, times: 1, known: 2, restores: 2},
		{name: "a server doesn't say that it is gone", has: []*server.ConsumerInfo{mail, left}, times: 1, gone: errors.New("node-3 is silent"), restores: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			snapshot := snapshotOf(t, 1<<10, was)
			sum := sha256.Sum256(snapshot)
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "log.snapshot"), snapshot, 0o600); err != nil {
				t.Fatal(err)
			}
			asks, broker := connected(t)
			var restores, deleted, asked, looked atomic.Int64
			state := func() server.StreamState {
				// The server that lost one counts it no more when it answers.
				return server.StreamState{Msgs: 1, FirstSeq: max(c.first, 1), LastSeq: 9, Consumers: len(c.has)}
			}
			config := server.StreamConfig{Name: logStream, Storage: server.FileStorage}
			chunks := broker.NewInbox()
			subscribe(t, broker, subjectOf(t, fmt.Sprintf(server.JSApiStreamRestoreT, logStream)), func(m *nats.Msg) {
				restores.Add(1)
				if c.refuses {
					answer(t, m, server.JSApiStreamRestoreResponse{ApiResponse: server.ApiResponse{Error: server.NewJSStreamNameExistRestoreFailedError()}})
					return
				}
				answer(t, m, server.JSApiStreamRestoreResponse{DeliverSubject: chunks})
			})
			subscribe(t, broker, chunks, func(m *nats.Msg) {
				if len(m.Data) > 0 {
					_ = m.Respond(nil)
					return
				}
				answer(t, m, server.JSApiStreamCreateResponse{StreamInfo: &server.StreamInfo{Config: config, State: state()}})
			})
			subscribe(t, broker, subjectOf(t, fmt.Sprintf(server.JSApiConsumerInfoT, logStream, "*")), func(m *nats.Msg) {
				if asked.Add(1) <= c.silent {
					return
				}
				has := right
				if restores.Load() <= int64(c.times) {
					has = c.has
				}
				for _, is := range has {
					if strings.HasSuffix(m.Subject, "."+is.Name) {
						answer(t, m, server.JSApiConsumerInfoResponse{ConsumerInfo: is})
						return
					}
				}
				answer(t, m, server.JSApiConsumerInfoResponse{ApiResponse: server.ApiResponse{Error: server.NewJSConsumerNotFoundError()}})
			})
			subscribe(t, broker, subjectOf(t, fmt.Sprintf(server.JSApiStreamInfoT, logStream)), func(m *nats.Msg) {
				if deleted.Load() == restores.Load() && looked.Add(1) > c.known {
					answer(t, m, server.JSApiStreamInfoResponse{ApiResponse: server.ApiResponse{Error: server.NewJSStreamNotFoundError()}})
					return
				}
				is := state()
				is.FirstSeq = max(is.FirstSeq, c.since)
				answer(t, m, server.JSApiStreamInfoResponse{StreamInfo: &server.StreamInfo{Config: config, State: is}})
			})
			subscribe(t, broker, subjectOf(t, fmt.Sprintf(server.JSApiStreamDeleteT, logStream)), func(m *nats.Msg) {
				deleted.Add(1)
				answer(t, m, server.JSApiStreamDeleteResponse{Success: true})
			})
			if err := broker.Flush(); err != nil {
				t.Fatal(err)
			}

			var said []string
			gone := 0
			in, err := backup.Unverified(dir, backup.Manifest{Streams: []backup.StreamArtifact{{Name: logStream, File: "log.snapshot",
				Bytes: int64(len(snapshot)), SHA256: hex.EncodeToString(sum[:]), Config: json.RawMessage(`{"name":"` + logStream + `"}`),
				State: json.RawMessage(`{"last_seq":9}`)}}}).
				RestoreStreams(t.Context(), asks, jsapi.Embedded(), 0, backup.Onto{Servers: servers, Gone: func(context.Context, string) error {
					gone++
					if looked.Load() <= c.known {
						t.Error("the servers are asked while the metadata leader still knows the stream")
					}
					return c.gone
				}}, func(line string) { said = append(said, line) })
			deletions := int64(c.restores - 1)
			if c.gone != nil {
				deletions++ // The last one, which no restore follows.
			}
			if restores.Load() != int64(c.restores) || deleted.Load() != deletions || int64(gone) != deletions {
				t.Errorf("restored %d times, deleted %d and asked for %d of them whether it is gone, want %d, %d and %d: %v, %q",
					restores.Load(), deleted.Load(), gone, c.restores, deletions, deletions, err, said)
			}
			switch {
			case c.lost != "":
				if !errors.Is(err, backup.ErrReadersLost) || !strings.Contains(err.Error(), c.lost+" of "+logStream) {
					t.Errorf("a stream whose reader is lost each time answers %v, want ErrReadersLost with both names", err)
				}
			case c.gone != nil:
				if !errors.Is(err, c.gone) {
					t.Errorf("a deletion that a server doesn't confirm answers %v, want its word", err)
				}
			case c.refuses:
				if err == nil || errors.Is(err, backup.ErrReadersLost) {
					t.Errorf("a stream that was there answers %v, want the broker's refusal", err)
				}
			case err != nil:
				t.Errorf("restore: %v", err)
			case len(in) != 1 || len(in[0].Readers) != len(was) || in[0].Readers[2].Name != "mail" || in[0].Readers[2].Acked != 5 || in[0].Readers[2].Delivered != 7:
				t.Errorf("every copy is held to %+v, want where the backup has its %d readers", in, len(was))
			}
		})
	}
}

// ONE THAT ENDS BETWEEN THE DELETION AND THE SECOND RESTORE IS AN ERROR, over which the caller keeps its mark that a restore isn't over.
//
// Mutation: answer what went in so far.
func TestARestoreThatEndsBeforeItsSecondTryIsNone(t *testing.T) {
	t.Parallel()
	was := map[string]server.SnapshotConsumerState{"mail": {ConsumerConfig: &server.ConsumerConfig{Durable: "mail"},
		ConsumerState: &server.ConsumerState{Delivered: server.SequencePair{Consumer: 2, Stream: 2}}}}
	snapshot := snapshotOf(t, 1<<10, was)
	sum := sha256.Sum256(snapshot)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "log.snapshot"), snapshot, 0o600); err != nil {
		t.Fatal(err)
	}
	asks, broker := connected(t)
	ctx, end := context.WithCancel(t.Context())
	defer end()
	config, state := server.StreamConfig{Name: logStream, Storage: server.FileStorage}, server.StreamState{Msgs: 1, FirstSeq: 1, LastSeq: 9, Consumers: 1}
	chunks := broker.NewInbox()
	subscribe(t, broker, subjectOf(t, fmt.Sprintf(server.JSApiStreamRestoreT, logStream)), func(m *nats.Msg) {
		answer(t, m, server.JSApiStreamRestoreResponse{DeliverSubject: chunks})
	})
	subscribe(t, broker, chunks, func(m *nats.Msg) {
		if len(m.Data) > 0 {
			_ = m.Respond(nil)
			return
		}
		answer(t, m, server.JSApiStreamCreateResponse{StreamInfo: &server.StreamInfo{Config: config, State: state}})
	})
	subscribe(t, broker, subjectOf(t, fmt.Sprintf(server.JSApiConsumerInfoT, logStream, "mail")), func(m *nats.Msg) {
		answer(t, m, server.JSApiConsumerInfoResponse{ConsumerInfo: &server.ConsumerInfo{Stream: logStream, Name: "mail", Config: was["mail"].ConsumerConfig}})
	})
	subscribe(t, broker, subjectOf(t, fmt.Sprintf(server.JSApiStreamInfoT, logStream)), func(m *nats.Msg) {
		answer(t, m, server.JSApiStreamInfoResponse{StreamInfo: &server.StreamInfo{Config: config, State: state}})
	})
	subscribe(t, broker, subjectOf(t, fmt.Sprintf(server.JSApiStreamDeleteT, logStream)), func(m *nats.Msg) {
		end()
		answer(t, m, server.JSApiStreamDeleteResponse{Success: true})
	})
	if err := broker.Flush(); err != nil {
		t.Fatal(err)
	}
	in, err := backup.Unverified(dir, backup.Manifest{Streams: []backup.StreamArtifact{{Name: logStream, File: "log.snapshot",
		Bytes: int64(len(snapshot)), SHA256: hex.EncodeToString(sum[:]), Config: json.RawMessage(`{"name":"` + logStream + `"}`),
		State: json.RawMessage(`{"last_seq":9}`)}}}).RestoreStreams(ctx, asks, jsapi.Embedded(), 0, backup.Onto{Servers: 1}, nil)
	if !errors.Is(err, context.Canceled) || in != nil {
		t.Errorf("a restore that was ended while the stream was gone answers %v and %v, want that it was ended", in, err)
	}
}

// A SNAPSHOT THAT AN OLDER SERVER WROTE NAMES ITS READERS TOO: an external broker may still be a 2.14, whose snapshots are tars of its
// files. The one here is 2.14.11's own, of 11 messages: "mail" was given 7 and confirmed 5, and "feed", which is to be given what is new,
// was made behind the ninth. That they are read right is the restore's own answer: it compares them with what the server made of them.
//
// Mutations: read no more than the newer form; read the sequences in another order.
func TestAnOlderServersSnapshotNamesItsReaders(t *testing.T) {
	t.Parallel()
	const stream = "CREWLET_OLD"
	snapshot, err := os.ReadFile(filepath.Join("testdata", "stream-2.14.snapshot"))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(snapshot)
	var said []string
	in, err := backup.Unverified("testdata", backup.Manifest{Streams: []backup.StreamArtifact{{Name: stream, File: "stream-2.14.snapshot",
		Bytes: int64(len(snapshot)), SHA256: hex.EncodeToString(sum[:]), State: json.RawMessage(`{"messages":11,"first_seq":1,"last_seq":11,"consumer_count":2}`),
		Config: json.RawMessage(`{"name":"` + stream + `","subjects":["old"],"retention":"limits","storage":"file","num_replicas":1}`)}}}).
		RestoreStreams(t.Context(), broker(t, "newer"), jsapi.Embedded(), 0, backup.Onto{Servers: 1}, func(line string) { said = append(said, line) })
	if err != nil || len(said) != 1 {
		t.Fatalf("restore: %v, %q, want it restored once", err, said)
	}
	want := []shortcopy.RestoredReader{{Name: "feed", Acked: 9, Delivered: 9, Copies: 1}, {Name: "mail", Acked: 5, Delivered: 7, Given: true, Copies: 1}}
	if !slices.Equal(in[0].Readers, want) {
		t.Errorf("its readers are read as %+v, want %+v", in[0].Readers, want)
	}
}
