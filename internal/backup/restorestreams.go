package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// StreamsRoom is how much a broker has to have left to reserve, for streams of so many
// copies, for [Verified.RestoreStreams] to bring it every one of the backup that is kept in
// as many, and how much of that they go on taking: all that each may hold, whatever it holds
// yet, and for one without a ceiling what it holds, for as long as it comes in alone.
//
// GIVEN says that the restore gives each stream so many copies, whatever it was kept in.
func (m Manifest) StreamsRoom(copies int, given bool) (needs, takes int64, err error) {
	err = m.eachStream(func(config server.StreamConfig, holds int64) {
		if given || max(config.Replicas, 1) == copies {
			most := max(config.MaxBytes, 0)
			needs = max(needs, takes+max(most, holds))
			takes += most
		}
	})
	return needs, takes, err
}

// StreamsCopies is how many copies the backup's streams were kept in, the most where they
// differ, and 0 where it has none: a restore keeps the number, and a broker that is one
// server refuses more than one.
func (m Manifest) StreamsCopies() (most int, err error) {
	err = m.eachStream(func(config server.StreamConfig, _ int64) { most = max(most, config.Replicas, 1) })
	return most, err
}

// eachStream hands visit the configuration that each stream of the backup had, in the order
// that they are restored in, and how many bytes it held.
func (m Manifest) eachStream(visit func(config server.StreamConfig, holds int64)) error {
	for _, artifact := range m.Streams {
		var config server.StreamConfig
		if err := json.Unmarshal(artifact.Config, &config); err != nil {
			return fmt.Errorf("restore: read %s's recorded configuration: %w", artifact.Name, err)
		}
		var state server.StreamState
		if err := json.Unmarshal(artifact.State, &state); err != nil {
			return fmt.Errorf("restore: read %s's recorded state: %w", artifact.Name, err)
		}
		visit(config, int64(state.Bytes))
	}
	return nil
}

// Onto is what the streams are restored onto, where the restore knows its servers. The zero value is any other broker.
type Onto struct {
	Servers int
	// Gone waits until every one of them says that it holds nothing of a stream that was deleted. NO STREAM IS RESTORED AGAIN BEFORE
	// THAT: a server that missed the deletion would have the second under what it holds of the first.
	Gone func(ctx context.Context, stream string) error
}

// RestoreStreams restores every stream snapshot the backup holds through conn,
// in the JetStream API api addresses, in the manifest's order, by the server's
// own protocol (package doc, "Restoring").
//
// A stream the broker already holds is an error naming it: a restore creates
// its stream, and the server refuses one over a stream of the same name. So is
// a restored stream that does not end at the sequence its snapshot ended at,
// the one figure the manifest records that any restore must keep.
//
// Each is kept in as many copies as it was, or in copies where that isn't 0. ITS CONSUMERS ARE THERE with it, each where the backup has
// it, or it is restored again ([Verified.restoreWhole]). The answer is what every copy is held to ([shortcopy.ShortOfRestored]).
func (v Verified) RestoreStreams(ctx context.Context, conn *nats.Conn, api jsapi.API, copies int, onto Onto,
	progress Progress) ([]shortcopy.Restored, error) {
	js, err := api.Client(conn)
	if err != nil {
		return nil, fmt.Errorf("restore: address the broker: %w", err)
	}
	var in []shortcopy.Restored
	for _, artifact := range v.manifest.Streams {
		if copies > 0 {
			if artifact.Config, err = inCopies(artifact.Config, copies); err != nil {
				return nil, fmt.Errorf("restore: read %s's recorded configuration: %w", artifact.Name, err)
			}
		}
		var is server.StreamConfig
		if err = json.Unmarshal(artifact.Config, &is); err != nil {
			return nil, fmt.Errorf("restore: read %s's recorded configuration: %w", artifact.Name, err)
		}
		readers, err := readersIn(ctx, v.dir, artifact)
		if err != nil {
			return nil, err
		}
		kept := max(is.Replicas, 1)
		state, err := v.restoreWhole(ctx, conn, api, js, artifact, readers, onto, max(onto.Servers, kept), progress)
		if err != nil {
			return nil, err
		}
		in = append(in, shortcopy.Restored{Stream: artifact.Name, State: state, Readers: wanted(readers, is.Retention, kept)})
		progress.Say("restored stream %s: %d messages", artifact.Name, artifact.Messages)
	}
	return in, nil
}

// restoreWhole restores the stream a until its readers are where the backup has them.
//
// AGAIN ONCE FOR EACH OF THE SERVERS and no more: each deletes what isn't assigned once in its life ([lostReaders]), so one more
// loss than there are servers has another cause, which another restore wouldn't end.
//
// WHAT IT DELETES IT MADE ITSELF: a broker that had a stream of that name refused the restore, which is an error here. And the caller's
// mark that a restore isn't over stands all the while, so one that ends between the two is begun anew. Two tests hold that together:
// TestARestoreThatEndsBeforeItsSecondTryIsNone here, and the engine's TestARestoreThatFailsPartWayKeepsTheNodeFromStarting.
func (v Verified) restoreWhole(ctx context.Context, conn *nats.Conn, api jsapi.API, js jetstream.JetStream, a StreamArtifact,
	readers map[string]reader, onto Onto, servers int, progress Progress) (is server.StreamState, err error) {
	for again := 0; ; again++ {
		if is, err = restoreStream(ctx, conn, api, v.dir, a); err != nil {
			return is, err
		}
		lost, err := lostReaders(ctx, js, a.Name, is.FirstSeq, readers)
		if err != nil || len(lost) == 0 {
			return is, err
		}
		if again == servers {
			return is, fmt.Errorf("restore: %w: %s of %s, restored %d times",
				ErrReadersLost, strings.Join(lost, ", "), a.Name, again+1)
		}
		progress.Say("restoring stream %s again: the broker lost where %d of its %d reader(s) were", a.Name, len(lost), len(readers))
		if err = jsapi.DeleteStream(ctx, jsprovision.Clustered(servers > 1).Timing(), js, a.Name); err == nil && onto.Gone != nil {
			err = onto.Gone(ctx, a.Name)
		}
		if err != nil {
			return is, fmt.Errorf("restore: delete %s to restore it again: %w", a.Name, err)
		}
	}
}

// inCopies is the recorded configuration config with so many copies, and without what it says of copies that were being made
// or taken anew, which are other servers'. All else stays as the broker wrote it, whatever this build knows of it.
func inCopies(config json.RawMessage, copies int) (json.RawMessage, error) {
	var is map[string]json.RawMessage
	if err := json.Unmarshal(config, &is); err != nil {
		return nil, err
	}
	var metadata map[string]string
	if said, has := is["metadata"]; has {
		if err := json.Unmarshal(said, &metadata); err != nil {
			return nil, err
		}
		delete(metadata, jsprovision.RefillCopies)
		delete(metadata, jsprovision.WholeCopies)
		left, err := json.Marshal(metadata)
		if err != nil {
			return nil, err
		}
		is["metadata"] = left
	}
	is["num_replicas"] = json.RawMessage(strconv.Itoa(copies))
	return json.Marshal(is)
}

// restoreChunkSize is how much of a snapshot one chunk carries: 128 KiB, the
// snapshot side's own ([snapshotChunkSize]) and the server's default.
const restoreChunkSize = snapshotChunkSize

// restoreChunkWait bounds each chunk's round trip and the final message's:
// the snapshot side's own bound ([snapshotChunkWait]), far past a healthy write,
// and the server's stall watchdog gives up after five seconds anyway.
const restoreChunkWait = snapshotChunkWait

// restoreTakenWait is how long something is sent again while nobody takes it ([untilTaken]), restoreTakenStep apart: as long
// as the server that is to take a restore waits for its first chunk (nats-server's processStreamRestore, 2.15.4).
const (
	restoreTakenWait = 5 * time.Second
	restoreTakenStep = 20 * time.Millisecond
)

// restoreRequest is server.JSApiStreamRestoreRequest with its two fields kept
// raw, so the manifest's configuration and state reach the server byte for
// byte. The tags are the server's own, and restorerequest_internal_test.go holds the
// two shapes to one another.
type restoreRequest struct {
	Config json.RawMessage `json:"config"`
	State  json.RawMessage `json:"state"`
}

// restoreStream restores one stream from its snapshot, and answers what the broker has of it then.
func restoreStream(ctx context.Context, conn *nats.Conn, api jsapi.API, dir string, a StreamArtifact) (is server.StreamState, _ error) {
	var snapshotted server.StreamState
	if err := json.Unmarshal(a.State, &snapshotted); err != nil {
		return is, fmt.Errorf("restore: read %s's recorded state: %w", a.Name, err)
	}
	file, _, err := openIn(dir, a.File)
	if err != nil {
		return is, err
	}
	defer func() { _ = file.Close() }()
	// HASHED AS IT IS SENT: a file changed since [Verify] read it is refused
	// before the message that ends the restore, so the broker keeps nothing.
	sum := sha256.New()
	var sent int64

	request, err := json.Marshal(restoreRequest{Config: a.Config, State: a.State})
	if err != nil {
		return is, fmt.Errorf("restore: encode the restore of %s: %w", a.Name, err)
	}
	// IN THE API THE CLIENT SPEAKS, as the snapshot was asked for: the
	// library has no restore call, and a raw subject formed against the
	// account's own API is answered by nothing on a broker serving its
	// JetStream under a domain.
	//metaterm:bound asked once (a repeat begins a second restore) at restoreChunkWait, past any write's term
	subject, err := api.Subject(fmt.Sprintf(server.JSApiStreamRestoreT, a.Name))
	if err != nil {
		return is, fmt.Errorf("restore: address the restore of %s: %w", a.Name, err)
	}
	started, err := begin(ctx, conn, subject, request)
	if err != nil {
		return is, fmt.Errorf("restore: ask to restore %s: %w", a.Name, err)
	}
	if started.Error != nil {
		return is, fmt.Errorf("restore: the broker refused to restore %s: %s", a.Name, started.Error.Description)
	}

	buf, send := make([]byte, restoreChunkSize), askFirst
	for {
		n, readErr := io.ReadFull(file, buf)
		sum.Write(buf[:n])
		sent += int64(n)
		if n > 0 {
			credit, sendErr := send(ctx, conn, started.DeliverSubject, buf[:n])
			send = ask
			if sendErr != nil {
				return is, fmt.Errorf("restore: send %s's snapshot: %w", a.Name, sendErr)
			}
			// AN EMPTY REPLY IS THE CREDIT; one with a body is the
			// server's refusal of the chunk, after which it reads no
			// more of the restore.
			if len(credit) > 0 {
				if _, refusal := restored(credit, a.Name); refusal != nil {
					return is, refusal
				}
				return is, fmt.Errorf("restore: the broker answered %s's chunk with a stream "+
					"before the restore was ended", a.Name)
			}
		}
		if errors.Is(readErr, io.EOF) || errors.Is(readErr, io.ErrUnexpectedEOF) {
			break
		}
		if readErr != nil {
			return is, fmt.Errorf("restore: read %s's snapshot: %w", a.Name, readErr)
		}
	}
	if got := hex.EncodeToString(sum.Sum(nil)); got != a.SHA256 || sent != a.Bytes {
		return is, fmt.Errorf("%w: %s's snapshot was sent as %d bytes of SHA-256 %s, and the backup "+
			"recorded %d of %s; the restore of it was not ended", ErrUnverified, a.Name, sent, got,
			a.Bytes, a.SHA256)
	}
	// THE EMPTY MESSAGE ENDS IT, and its reply is the verdict.
	end, err := ask(ctx, conn, started.DeliverSubject, nil)
	if err != nil {
		return is, fmt.Errorf("restore: end the restore of %s: %w", a.Name, err)
	}
	info, err := restored(end, a.Name)
	if err != nil {
		return is, err
	}
	if info.State.LastSeq != snapshotted.LastSeq {
		return is, fmt.Errorf("restore: %s was restored ending at sequence %d and its snapshot "+
			"ended at %d", a.Name, info.State.LastSeq, snapshotted.LastSeq)
	}
	return info.State, nil
}

// restored reads the server's answer to the end of a restore: the restored
// stream's information, or its refusal.
func restored(reply []byte, name string) (*server.StreamInfo, error) {
	var answer server.JSApiStreamCreateResponse
	if err := json.Unmarshal(reply, &answer); err != nil {
		return nil, fmt.Errorf("restore: read the end of restoring %s: %w", name, err)
	}
	if answer.Error != nil {
		return nil, fmt.Errorf("restore: the broker could not restore %s: %s", name, answer.Error.Description)
	}
	if answer.StreamInfo == nil {
		return nil, fmt.Errorf("restore: the broker ended the restore of %s naming no stream", name)
	}
	return answer.StreamInfo, nil
}

// untilTaken has send try again while nobody takes what it sends. In a cluster the server that is to take it can be another
// than the one that answered, and that answer can overtake the word that it listens: 4 of 180 streams met that over the
// network, and 38 of 180 asked from inside a member's process (three servers on one computer). NOBODY GOT WHAT NOBODY TOOK,
// so nothing arrives twice.
func untilTaken(ctx context.Context, send func() error) error {
	waitCtx, cancel := context.WithTimeout(ctx, restoreTakenWait)
	defer cancel()
	for {
		err := send()
		if !errors.Is(err, nats.ErrNoResponders) && !errors.Is(err, jetstream.ErrNoStreamResponse) {
			return err
		}
		select {
		case <-waitCtx.Done():
			return err
		case <-time.After(restoreTakenStep):
		}
	}
}

// restorePlacedWait is how long a cluster may say that it has no servers for a stream: the leader of one that has just formed
// counts a server as away until it has heard of it twice, seconds apart.
const restorePlacedWait = 30 * time.Second

// begin asks to restore a stream, and asks again only where the broker has refused it for want of servers, for as long as
// restorePlacedWait: one that gave no answer may have begun.
func begin(ctx context.Context, conn *nats.Conn, subject string, request []byte) (*server.JSApiStreamRestoreResponse, error) {
	placed, cancel := context.WithTimeout(ctx, restorePlacedWait)
	defer cancel()
	for {
		reply, err := ask(ctx, conn, subject, request)
		if err != nil {
			return nil, err
		}
		var started server.JSApiStreamRestoreResponse
		if err = json.Unmarshal(reply, &started); err != nil {
			return nil, fmt.Errorf("read the answer: %w", err)
		}
		if started.Error == nil || !jsprovision.Unplaceable(jsapi.ClientError(started.Error)) {
			return &started, nil
		}
		select {
		case <-placed.Done():
			return &started, nil
		case <-time.After(restoreTakenStep):
		}
	}
}

// askFirst is [ask] for a restore's first chunk, [untilTaken]. Once one chunk was taken, a server that doesn't listen any
// more has ended the restore.
func askFirst(ctx context.Context, conn *nats.Conn, subject string, data []byte) (reply []byte, err error) {
	err = untilTaken(ctx, func() (askErr error) {
		reply, askErr = ask(ctx, conn, subject, data)
		return askErr
	})
	return reply, err
}

// ask sends one request and waits, bounded, for its reply.
func ask(ctx context.Context, conn *nats.Conn, subject string, data []byte) ([]byte, error) {
	waitCtx, cancel := context.WithTimeout(ctx, restoreChunkWait)
	defer cancel()
	reply, err := conn.RequestWithContext(waitCtx, subject, data)
	if err != nil {
		return nil, err
	}
	return reply.Data, nil
}
