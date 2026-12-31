package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/klauspost/compress/s2"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats-server/v2/server/archive"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/shortcopy"
)

// ErrReadersLost ends a restore that a stream's consumers didn't come through as often as it was tried.
var ErrReadersLost = errors.New("the broker lost where a restored stream's readers were")

// reader is a consumer as a snapshot holds it.
type reader struct {
	config           server.ConsumerConfig
	acked, delivered server.SequencePair
	out              []uint64 // what it was given and hasn't confirmed, by the stream's sequences
}

// readersIn is every consumer that the snapshot a holds, by its name.
//
// FROM THE SNAPSHOT, BEFORE IT IS SENT. The broker can have lost one by the time that it answers the restore, with its count and its
// place ([lostReaders]), so nothing that it says afterwards can be held against the backup.
//
// Both of nats-server's forms: its own archive, consumers first, since 2.15 (stream_backup.go), and the tar that a 2.14 writes, which a
// backup of an external broker can be, with the consumers behind the messages (filestore.go streamSnapshot).
func readersIn(ctx context.Context, dir string, a StreamArtifact) (map[string]reader, error) {
	file, _, err := openIn(dir, a.File)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	content := s2.NewReader(file)
	begins := make([]byte, len(archive.MagicBytes))
	if _, err = io.ReadFull(content, begins); err == nil {
		read := tarredReaders
		if string(begins) == archive.MagicBytes {
			read = archivedReaders
		}
		var readers map[string]reader
		if readers, err = read(io.MultiReader(bytes.NewReader(begins), content)); err == nil {
			return readers, nil
		}
	}
	if changed := verifyFile(ctx, dir, a.File, a.Bytes, a.SHA256); changed != nil {
		return nil, fmt.Errorf("restore: %s's snapshot: %w", a.Name, changed)
	}
	return nil, fmt.Errorf("restore: read which consumers %s's snapshot holds: %w", a.Name, err)
}

// archivedReaders reads them where they stand first, behind the stream's state, which has their number.
func archivedReaders(from io.Reader) (map[string]reader, error) {
	entries := archive.NewReader(from)
	if _, err := entries.Next(); err != nil {
		return nil, err
	}
	var state server.StreamState
	if err := json.NewDecoder(entries).Decode(&state); err != nil {
		return nil, fmt.Errorf("the stream's state: %w", err)
	}
	readers := map[string]reader{}
	for range state.Consumers {
		entry, err := entries.Next()
		if err != nil {
			return nil, err
		}
		var is server.SnapshotConsumerState
		if err = json.NewDecoder(entries).Decode(&is); err != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name, err)
		}
		name, found := strings.CutPrefix(entry.Name, "consumers/")
		if !found || is.ConsumerConfig == nil || is.ConsumerState == nil {
			return nil, fmt.Errorf("%q isn't a consumer with where it stands", entry.Name)
		}
		one := reader{config: *is.ConsumerConfig, acked: is.AckFloor, delivered: is.Delivered}
		for seq := range is.Pending {
			one.out = append(one.out, seq)
		}
		readers[name] = one
	}
	return readers, nil
}

// tarredReaders reads them from the files of a server's store: obs/<name>/meta.inf is what a consumer is, and o.dat where it stands.
func tarredReaders(from io.Reader) (map[string]reader, error) {
	readers := map[string]reader{}
	for files := tar.NewReader(from); ; {
		file, err := files.Next()
		if errors.Is(err, io.EOF) {
			return readers, nil
		}
		if err != nil {
			return nil, err
		}
		of, what := path.Split(file.Name)
		name, found := strings.CutPrefix(path.Clean(of), "obs/")
		if !found {
			continue
		}
		one := readers[name]
		switch what {
		case server.JetStreamMetaFile:
			var is server.FileConsumerInfo
			if err = json.NewDecoder(files).Decode(&is); err != nil {
				return nil, fmt.Errorf("%s: %w", file.Name, err)
			}
			one.config = is.ConsumerConfig
		case "o.dat":
			state, err := io.ReadAll(files)
			if err == nil {
				err = one.stands(state)
			}
			if err != nil {
				return nil, fmt.Errorf("%s: %w", file.Name, err)
			}
		}
		readers[name] = one
	}
}

// stands reads where a consumer is from its state's file: a mark and version 2, then the sequences, then each message that is out
// with its distance from the last confirmed one (nats-server v2.15.4, store.go encodeConsumerState, which it doesn't export).
func (r *reader) stands(state []byte) error {
	const mark, version = 22, 2
	if len(state) < 2 || state[0] != mark || state[1] != version {
		return errors.New("not a consumer's state as nats-server 2.14 writes it")
	}
	from := bytes.NewReader(state[2:])
	var out uint64
	for _, into := range []*uint64{&r.acked.Consumer, &r.acked.Stream, &r.delivered.Consumer, &r.delivered.Stream, &out} {
		var err error
		if *into, err = binary.ReadUvarint(from); err != nil {
			return err
		}
	}
	if out == 0 {
		return nil
	}
	_, err := binary.ReadVarint(from) // the time that the others' are counted from
	for range out {
		seq, seqErr := binary.ReadUvarint(from)
		_, asErr := binary.ReadUvarint(from)
		_, atErr := binary.ReadVarint(from)
		if err = errors.Join(err, seqErr, asErr, atErr); err != nil {
			return err
		}
		r.out = append(r.out, r.acked.Stream+seq)
	}
	return nil
}

// over is whether nobody reads through it any more: one that isn't durable was made by a process for as long as it ran, as a watch of a
// bucket is, and that one is gone. A backup of a running company has many, and WHERE ONE STANDS IS NO MATTER, or whether it is there.
func (r reader) over() bool { return r.config.Durable == "" }

// ends is whether a consumer may be gone by the time that a restore looks for it, sooner than [restoreConsumersWait] once nobody reads
// through it.
func (r reader) ends() bool {
	return r.config.InactiveThreshold > 0 && r.config.InactiveThreshold <= restoreConsumersWait
}

// at is whether is stands where r did, in a stream whose first message is first. EXACTLY THERE, since nobody reads yet: one that was made
// anew stands at the stream's beginning, or at its END where it is to be given what is new, and would pass over all in between. Only what
// the stream's age limit took from its beginning may have moved it on, and only that may be missing of what was out.
func (r reader) at(is *jetstream.ConsumerInfo, first uint64) bool {
	gone := max(first, 1) - 1
	stands := func(was server.SequencePair, now jetstream.SequenceInfo) bool {
		return now.Consumer >= was.Consumer && now.Stream >= was.Stream && now.Stream <= max(was.Stream, gone)
	}
	out := 0
	for _, seq := range r.out {
		if seq > gone {
			out++
		}
	}
	return stands(r.acked, is.AckFloor) && stands(r.delivered, is.Delivered) && is.NumAckPending >= out
}

// wanted is what every copy of the readers has to hold, whose stream is kept in so many copies.
func wanted(readers map[string]reader, copies int) (all []shortcopy.RestoredReader) {
	for name, is := range readers {
		all = append(all, shortcopy.RestoredReader{Name: name, Acked: is.acked.Stream, Delivered: is.delivered.Stream, Given: is.delivered.Consumer > 0,
			Copies: is.copies(copies), Ends: is.config.InactiveThreshold > 0})
	}
	slices.SortFunc(all, func(a, b shortcopy.RestoredReader) int { return strings.Compare(a.Name, b.Name) })
	return all
}

// copies is on how many servers r has to be where it was, of a stream that has so many copies: as many as nats-server keeps of it
// (v2.15.4, consumer.go replicas), and none for one that is [reader.over].
func (r reader) copies(ofStream int) int {
	switch {
	case r.over():
		return 0
	case r.config.Replicas > 0:
		return min(r.config.Replicas, ofStream)
	}
	return ofStream
}

// restoreConsumersWait is how long a restored stream's consumers may take to be there, asked for restoreTakenStep apart: they
// took 60 to 400 ms on three servers on one computer, and nats-server asks for one again every five seconds that isn't there yet
// (requestConsumerAssignment, v2.15.4), so this is six tries of its own.
const restoreConsumersWait = 30 * time.Second

// restoreLook is how long the first question for a consumer waits for its answer, and each one after a silence twice as long. The first is
// often asked before its servers know it, when nobody answers: that one ends soon, and on a busy broker a later one waits long enough.
const restoreLook = 250 * time.Millisecond

// lostReaders names each of the readers that the stream called name, just restored, doesn't have, or not where the backup has it. first
// is the stream's first message by the restore's answer.
//
// A CLUSTER ANSWERS A RESTORE BEFORE THEY ARE ASSIGNED (v2.15.4, jetstream_cluster.go monitorStream, restoreDoneCh): until then the
// server that took it alone knows them. That one can lose them. Once in its life, 30 seconds after its start, each server deletes every
// consumer that isn't assigned (checkForOrphans), and those of a stream that is coming in are not. One is never there then, or is
// assigned without its place, since the error of reading it is passed over (requestConsumerAssignment).
//
// EACH IS ASKED FOR BY ITS NAME: a listing waits four seconds for every one whose servers haven't elected a leader yet
// (jsClusteredConsumerListRequest), as right after each restore. The answer is what is wrong once all have answered, or whichever aren't
// there after restoreConsumersWait; an error, that the broker didn't say, or refused in a way that no wait ends ([passes]). One that is
// [reader.over] isn't asked for.
func lostReaders(ctx context.Context, js jetstream.JetStream, name string, first uint64, readers map[string]reader) (lost []string, err error) {
	wait, cancel := context.WithTimeout(ctx, restoreConsumersWait)
	defer cancel()
	left := slices.DeleteFunc(slices.Sorted(maps.Keys(readers)), func(one string) bool { return readers[one].over() })
	missing := map[string]bool{}
	for term := restoreLook; len(left) > 0; {
		var silent error
		var again []string
		for _, one := range left {
			look, end := context.WithTimeout(wait, term)
			right, err := standsRight(look, js, name, one, first, readers[one])
			end()
			if err != nil && ctx.Err() == nil && !passes(ctx, err) {
				return nil, fmt.Errorf("restore: ask where the consumer %s of %s is: %w", one, name, err)
			}
			switch missing[one] = missing[one] && err != nil || errors.Is(err, jetstream.ErrConsumerNotFound); {
			case missing[one] && !readers[one].ends():
				again = append(again, one)
			case err != nil && !missing[one]:
				again, silent = append(again, one), errors.Join(silent, fmt.Errorf("%s: %w", one, err))
			case err == nil && !right:
				lost = append(lost, one)
			}
		}
		if left = again; len(left) == 0 {
			break
		}
		if silent != nil {
			term *= 2
		}
		select {
		case <-wait.Done():
			if ctx.Err() != nil {
				return nil, context.Cause(ctx)
			}
			if silent != nil {
				return nil, fmt.Errorf("restore: ask where the consumers of %s are: %w", name, silent)
			}
			lost = append(lost, left...)
			slices.Sort(lost)
			return lost, nil
		case <-time.After(restoreTakenStep):
		}
	}
	slices.Sort(lost)
	return lost, nil
}

// passes is whether what kept the broker from saying where a consumer is can be over by the next question: nobody answered, a server
// answered that it can't now, or doesn't know of the stream or the consumer yet. ANY OTHER ANSWER STAYS WHAT IT IS, and waiting for
// another would end with a word about silence.
func passes(ctx context.Context, err error) bool {
	var refused *jetstream.APIError
	return jsprovision.Unanswered(ctx, err) || jsprovision.Leaderless(err) || jsprovision.NotYetVisible(err) ||
		errors.As(err, &refused) && refused.Code >= http.StatusInternalServerError
}

// standsRight is whether the consumer called so of the stream called name is where was is. BY WHERE THE STREAM BEGINS NOW if not by
// first, where it began as it was restored: its age limit goes on.
func standsRight(ctx context.Context, js jetstream.JetStream, name, called string, first uint64, was reader) (bool, error) {
	is, err := jsprovision.Lookup(ctx, func(ctx context.Context) (*jetstream.ConsumerInfo, error) {
		if was.config.DeliverSubject != "" { // The client answers for one kind alone, and with an error for the other.
			pushed, err := js.PushConsumer(ctx, name, called)
			if err != nil {
				return nil, err
			}
			return pushed.CachedInfo(), nil
		}
		pulled, err := js.Consumer(ctx, name, called)
		if err != nil {
			return nil, err
		}
		return pulled.CachedInfo(), nil
	})
	if err != nil || was.at(is, first) {
		return err == nil, err
	}
	stream, err := jsapi.LookupStream(ctx, js, name)
	return err == nil && was.at(is, stream.State.FirstSeq), err
}
