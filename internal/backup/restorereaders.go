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
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/s2"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats-server/v2/server/archive"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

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
	owed             []shortcopy.Owed
}

// snapshotted is what a snapshot says of a stream's consumers, and which messages they are owed.
type snapshotted struct {
	readers  map[string]reader
	owed     []shortcopy.Owed
	unlisted bool // whether owed isn't known: an older server's snapshot has its files instead of its messages
}

// readersIn is every consumer that the snapshot a holds, by its name, and of a stream that keeps its messages by them, what each is owed.
//
// FROM THE SNAPSHOT, BEFORE IT IS SENT. The broker can have lost one by the time that it answers the restore, with its count and its
// place ([lostReaders]), so nothing that it says afterwards can be held against the backup.
//
// Both of nats-server's forms: its own archive, consumers first, since 2.15 (stream_backup.go), and the tar that a 2.14 writes, which a
// backup of an external broker can be, with the consumers behind the messages (filestore.go streamSnapshot).
func readersIn(ctx context.Context, dir string, a StreamArtifact, keeps server.RetentionPolicy) (is snapshotted, err error) {
	file, _, err := openIn(dir, a.File)
	if err != nil {
		return is, err
	}
	defer func() { _ = file.Close() }()
	content := s2.NewReader(file)
	begins := make([]byte, len(archive.MagicBytes))
	if _, err = io.ReadFull(content, begins); err == nil {
		all := io.MultiReader(bytes.NewReader(begins), content)
		if string(begins) == archive.MagicBytes {
			is, err = archivedReaders(all, keeps)
		} else {
			is.unlisted = keeps != server.LimitsPolicy
			is.readers, err = tarredReaders(all)
		}
		if err == nil {
			return is, nil
		}
	}
	if changed := verifyFile(ctx, dir, a.File, a.Bytes, a.SHA256); changed != nil {
		return is, fmt.Errorf("restore: %s's snapshot: %w", a.Name, changed)
	}
	return is, fmt.Errorf("restore: read which consumers %s's snapshot holds: %w", a.Name, err)
}

// archivedReaders reads them where they stand first, behind the stream's state, which has their number.
func archivedReaders(from io.Reader, keeps server.RetentionPolicy) (is snapshotted, err error) {
	entries := archive.NewReader(from)
	if _, err = entries.Next(); err != nil {
		return is, err
	}
	var state server.StreamState
	if err = json.NewDecoder(entries).Decode(&state); err != nil {
		return is, fmt.Errorf("the stream's state: %w", err)
	}
	readers := map[string]reader{}
	for range state.Consumers {
		entry, failed := entries.Next()
		if failed != nil {
			return is, failed
		}
		var was server.SnapshotConsumerState
		if err = json.NewDecoder(entries).Decode(&was); err != nil {
			return is, fmt.Errorf("%s: %w", entry.Name, err)
		}
		name, found := strings.CutPrefix(entry.Name, "consumers/")
		if !found || was.ConsumerConfig == nil || was.ConsumerState == nil {
			return is, fmt.Errorf("%q isn't a consumer with where it stands", entry.Name)
		}
		one := reader{config: *was.ConsumerConfig, acked: was.AckFloor, delivered: was.Delivered}
		for seq := range was.Pending {
			one.out = append(one.out, seq)
		}
		slices.Sort(one.out)
		readers[name] = one
	}
	is.readers = readers
	if keeps != server.LimitsPolicy {
		is.owed, err = owedIn(entries, readers, keeps)
	}
	return is, err
}

// owedIn reads the messages that entries goes on with, adds to each of readers what it is owed, and answers what anybody is.
//
// WHAT EACH HAS CONFIRMED ITSELF counts, never how far another one is: that one's messages are others. A message may be there that all have
// confirmed, since the server deletes it a little later. A reader that ends by itself is owed nothing, as its messages go with it.
func owedIn(entries *archive.Reader, readers map[string]reader, keeps server.RetentionPolicy) (owed []shortcopy.Owed, err error) {
	reading := map[string][]string{} // who reads a subject
	for {
		message, err := entries.Next()
		if err != nil {
			return nil, fmt.Errorf("its messages: %w", err)
		}
		if message.Name == "" && message.Sequence == 0 {
			return owed, nil // The mark behind the last one.
		}
		who, known := reading[message.Name]
		if !known {
			for name, one := range readers {
				if one.reads(message.Name) {
					who = append(who, name)
				}
			}
			reading[message.Name] = who
		}
		stored := time.Unix(0, message.Timestamp)
		lacks, confirmed := false, false
		for _, name := range who {
			one := readers[name]
			switch {
			case one.confirmed(message.Sequence):
				confirmed = true
			case !one.over() && one.config.InactiveThreshold == 0:
				one.owed, lacks = shortcopy.OwedToo(one.owed, stored), true
				readers[name] = one
			}
		}
		if lacks || keeps == server.WorkQueuePolicy && !confirmed { // One of those goes once somebody has it, and not for want of a reader.
			owed = shortcopy.OwedToo(owed, stored)
		}
	}
}

// reads is whether r is given what is sent to subject.
func (r reader) reads(subject string) bool {
	filters := r.config.FilterSubjects
	if r.config.FilterSubject != "" {
		filters = []string{r.config.FilterSubject}
	}
	return len(filters) == 0 || slices.ContainsFunc(filters, func(filter string) bool { return server.SubjectMatchesFilter(subject, filter) })
}

// confirmed is whether r had confirmed the message at seq: all up to its floor, and above that what it was given and isn't out.
func (r reader) confirmed(seq uint64) bool {
	if seq > r.acked.Stream && seq <= r.delivered.Stream {
		_, out := slices.BinarySearch(r.out, seq)
		return !out
	}
	return seq <= r.acked.Stream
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
			Copies: is.copies(copies), Ends: is.config.InactiveThreshold > 0, Owed: is.owed})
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

// restoreConsumersWait is how long the consumers of a restored stream may take from one that turns up to the next, and the first from the
// question on: nats-server asks for one again every five seconds that isn't there yet (requestConsumerAssignment, v2.15.4), so this is six
// tries of its own. FROM THE LAST ONE ON, as a cluster assigns them one after the other: two thousand take longer than this together.
// LONGER WOULD SAVE NOTHING: with 500 agents, on two cores shared with 14 busy loops, 970 of 1,000 turned up at most 13.3 seconds apart,
// and the rest not in four minutes, as the servers were busy electing.
const restoreConsumersWait = 30 * time.Second

// restoreLook is how long the first question for a consumer waits for its answer, and the next one twice as long where nobody turned up and
// somebody was silent, up to restoreLookMost. The first is often asked before its servers know it, when nobody answers: that one ends soon,
// and on a busy broker a later one waits long enough. ONE THAT WAS ASKED TOO EARLY IS NEVER ANSWERED, so none waits longer than nats-server
// takes to ask for a consumer again.
const (
	restoreLook     = 250 * time.Millisecond
	restoreLookMost = 5 * time.Second
)

// restoreAbsent is how long it counts that a consumer isn't there, once nothing more is said of it: two of the longest looks. EVERY RESTORE
// BEGINS WITH THAT ANSWER, as its servers don't know the consumers yet, so with silence behind it nobody knows whether one was lost.
const restoreAbsent = 2 * restoreLookMost

// restoreAsks is how many consumers are asked for at once. ONE THAT IS SILENT COSTS ITS WHOLE TERM, so with this many the two thousand of
// a thousand agents have all been asked for in eight seconds, well within restoreConsumersWait. Neither fewer nor more bring them sooner:
// 1,000 took 49 to 62 seconds with 16, with 64, with 256 and with hardly a question (three servers, two cores).
const restoreAsks = 64

// restoreSays is how often a restore says how many of a stream's consumers are there: those of a thousand agents take minutes.
const restoreSays = 5 * time.Second

// lostReaders names each of the readers that the stream called name, just restored, doesn't have, or not where the backup has it. first
// is the stream's first message by the restore's answer.
//
// A CLUSTER ANSWERS A RESTORE BEFORE THEY ARE ASSIGNED (v2.15.4, jetstream_cluster.go monitorStream, restoreDoneCh): until then the
// server that took it alone knows them. That one can lose them. Once in its life, 30 seconds after its start, each server deletes every
// consumer that isn't assigned (checkForOrphans), and those of a stream that is coming in are not. One is never there then, or is
// assigned without its place, since the error of reading it is passed over. A restore onto a whole cluster waits that out first.
//
// EACH IS ASKED FOR BY ITS NAME: a listing waits four seconds for every one whose servers haven't elected a leader yet
// (jsClusteredConsumerListRequest), as right after each restore. The answer is what is wrong once all have answered, or whichever aren't
// there once none has turned up for restoreConsumersWait; an error, that the broker didn't say, or refused in a way that no wait ends
// ([passes]). One that is [reader.over] isn't asked for.
func lostReaders(ctx context.Context, js jetstream.JetStream, name string, first uint64, readers map[string]reader,
	progress Progress) (lost []string, err error) {
	left := slices.DeleteFunc(slices.Sorted(maps.Keys(readers)), func(one string) bool { return readers[one].over() })
	all, spoke := len(left), time.Now()
	absent, turnedUp := map[string]time.Time{}, new(lastTurn) // when it was last said of one that it isn't there
	turnedUp.now()
	for term := restoreLook; len(left) > 0; {
		before := turnedUp.at()
		said, err := askForReaders(ctx, js, name, first, readers, left, term, turnedUp)
		if err != nil {
			return nil, err
		}
		var silent error // of one, for them all
		var again []string
		unheard := 0
		for i, is := range said {
			one := left[i]
			if errors.Is(is.err, jetstream.ErrConsumerNotFound) {
				absent[one] = time.Now()
			}
			missing := is.err != nil && !absent[one].IsZero() && time.Since(absent[one]) < restoreAbsent
			switch {
			case missing && !readers[one].ends():
				again = append(again, one)
			case is.err != nil && !missing:
				again = append(again, one)
				// AN ANSWER BEFORE SILENCE, since it says more. All of them would be hundreds of lines.
				if unheard++; silent == nil || errors.Is(silent, context.DeadlineExceeded) && !errors.Is(is.err, context.DeadlineExceeded) {
					silent = fmt.Errorf("%s: %w", one, is.err)
				}
			case is.err == nil && !is.right:
				lost = append(lost, one)
			}
		}
		if left = again; len(left) == 0 {
			break
		}
		if time.Since(spoke) >= restoreSays {
			spoke = time.Now()
			progress.Say("stream %s is in: %d of its %d readers are there", name, all-len(left), all)
		}
		if silent != nil && turnedUp.at().Equal(before) {
			term = min(2*term, restoreLookMost)
		}
		if time.Since(turnedUp.at()) >= restoreConsumersWait {
			if silent != nil {
				return nil, fmt.Errorf("restore: nothing is known of %d of the %d consumers of %s, and for %s no other turned up, "+
					"as on servers too busy to answer. One is %w", unheard, all, name, restoreConsumersWait, silent)
			}
			lost = append(lost, left...)
			break
		}
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-time.After(restoreTakenStep):
		}
	}
	slices.Sort(lost)
	return lost, nil
}

// lastTurn is when the last of a stream's consumers turned up, wherever it stands. SILENCE IS NO PROGRESS, nor is that one isn't there.
type lastTurn struct{ is atomic.Pointer[time.Time] }

func (l *lastTurn) now()          { now := time.Now(); l.is.Store(&now) }
func (l *lastTurn) at() time.Time { return *l.is.Load() }

// readerSaid is what the broker answered for one reader.
type readerSaid struct {
	right bool
	err   error
}

// askForReaders asks for each of the readers called names, restoreAsks at once, and waits for each answer as long as term, but for none once
// nobody has turned up for restoreConsumersWait: whoever is asked for late in a long list would wait past the end otherwise. It ends at
// once with an answer that no wait changes ([passes]), or as ctx does.
func askForReaders(ctx context.Context, js jetstream.JetStream, stream string, first uint64, readers map[string]reader, names []string,
	term time.Duration, turnedUp *lastTurn) ([]readerSaid, error) {
	said := make([]readerSaid, len(names))
	asking, all := errgroup.WithContext(ctx)
	asking.SetLimit(restoreAsks)
	for i, one := range names {
		asking.Go(func() error {
			look, end := context.WithTimeout(all, min(term, restoreConsumersWait-time.Since(turnedUp.at())))
			defer end()
			right, err := standsRight(look, js, stream, one, first, readers[one])
			switch {
			case err == nil:
				turnedUp.now()
			case all.Err() == nil && !passes(all, err):
				return fmt.Errorf("restore: ask where the consumer %s of %s is: %w", one, stream, err)
			}
			said[i] = readerSaid{right: right, err: err}
			return nil
		})
	}
	err := asking.Wait()
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	return said, err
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
