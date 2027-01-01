package jetstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/statelog"
)

// What the whole fleet has one value of (coord.FleetSettings) is carried out on the streams that are
// there, whichever node's file they were made by: read here as the member that leads each has it, and
// changed one field at a time.

// OwnStream reports whether name is one this engine gives its own streams: its logs and mailboxes,
// its coordination buckets and its object bucket, under the coordination prefix it always uses.
func OwnStream(name string) bool {
	for _, prefix := range []string{"CREWLET_", "KV_crewlet_", "OBJ_crewlet_"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// FleetStream is one of the engine's own streams, as the member that leads it has it.
type FleetStream struct {
	Name string
	// Events is whether what it keeps goes by the age of the company's events
	// (config.Stream.EventRetentionHours).
	Events bool
	// Unread is why nothing else is known of it, nil where its leader answered.
	Unread error
	// Copies is how many it is to be kept in, and Sure how many there surely are: as many as there were, until
	// each that is being made holds what those do ([jsprovision.WholeCopies]).
	Copies, Sure int
	// Placed is how many of them the broker has a member for, Has how many members have joined, which one whose copy is
	// still being made hasn't, and Full how many of these run and hold everything, by their leader's word.
	Placed, Has, Full int
	// Moving is whether its copies are being changed: the broker is on its way to another number of
	// them or to other members, or one that was short is being taken anew ([jsprovision.RefillCopies]).
	Moving bool
	// Refilling is whether it has the latter's mark.
	Refilling bool
	// On are the members that have a copy or are to be given one, by raft peer id, the leader first, and Leave those of
	// them that give theirs up once enough others have it. Of the others than its leader, Behind are those that run and
	// lack some of it, by name, and Away those that don't run. Lacks is how many messages the former have still to be given
	// between them.
	On, Leave, Behind, Away []string
	Lacks                   uint64
	// Age is how long it keeps what it holds, 0 for as long as it is wanted.
	Age time.Duration
	// Last is the newest message it has held, and First the oldest that it still does, the one after Last where it holds
	// none: neither ever goes down.
	First, Last uint64
	// Bytes is what one copy takes, and MaxBytes the most that one may, 0 for no such limit.
	Bytes, MaxBytes uint64
}

// Filling reports whether some of its copies are still being made.
func (s FleetStream) Filling() bool { return s.Sure < s.Copies }

// lookTerm is how long [Queue.FleetStreams] waits for the list of the streams, and then for all their leaders together: one answers in a
// round trip, and one that nobody leads would be asked for [jsprovision.LookupBudget].
//
// ALL ARE ASKED AT ONCE, so that a look ends within [FleetLook] however many are without a leader: with a server away that holds the only
// copy of many of them, a look at some after the others takes longer the more there are. That is one small request for each of some sixty
// streams, and two more at most, two seconds apart, for each that doesn't answer.
const lookTerm = 5 * time.Second

// FleetLook is the longest that [Queue.FleetStreams] takes, for whoever bounds more than that.
const FleetLook = 2 * lookTerm

// FleetStreams is every one of the engine's own streams that the fleet's broker holds, by name, within [FleetLook]. One whose leader gave no
// answer by then is among them, and says why ([FleetStream.Unread]): only where the list itself can't be had is there an error.
func (q *Queue) FleetStreams(ctx context.Context) ([]FleetStream, error) {
	out, err := q.listed(ctx)
	if err != nil {
		return nil, fmt.Errorf("jetstream: list the fleet's streams: %w", err)
	}
	look, cancel := context.WithTimeout(ctx, lookTerm)
	defer cancel()
	var looks sync.WaitGroup
	for i := range out {
		looks.Go(func() {
			info, err := jsapi.LookupStream(look, q.js, out[i].Name)
			switch {
			case err == nil:
				out[i] = fleetStreamOf(info)
			case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, jsapi.ErrLeaderless): // By the word of one with a copy.
				out[i].Unread = errUnled
			case allAway(err):
				out[i].Unread = errAllAway
			default:
				out[i].Unread = err
			}
		})
	}
	looks.Wait()
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("jetstream: read the fleet's streams: %w", err)
	}
	// One that is gone since it was listed is none of the fleet's any more.
	out = slices.DeleteFunc(out, func(s FleetStream) bool {
		return errors.Is(s.Unread, jetstream.ErrStreamNotFound)
	})
	slices.SortFunc(out, func(a, b FleetStream) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// errUnled is a stream whose leader was asked for all of a look and gave no answer: a person reads it after the stream's name.
var errUnled = fmt.Errorf("no server that leads it answered within %s", statelog.Spoken(lookTerm))

// errAllAway is one of which the metadata group's leader answered at once that no server with a copy of it runs.
var errAllAway = errors.New("no server that has a copy of it runs")

func allAway(err error) bool {
	said, is := errors.AsType[*jetstream.APIError](err)
	return is && said.ErrorCode == jetstream.ErrorCode(server.JSStreamOfflineErr)
}

// listed is the engine's own streams by name alone, which the metadata group's leader answers.
func (q *Queue) listed(ctx context.Context) (out []FleetStream, err error) {
	ctx, cancel := context.WithTimeout(ctx, lookTerm)
	defer cancel()
	meta, err := jsapi.NewMeta(q.js)
	if err != nil {
		return nil, err
	}
	err = meta.StreamNames(ctx, func(name string) error {
		if OwnStream(name) {
			out = append(out, FleetStream{Name: name, Events: agesWithEvents(name)})
		}
		return nil
	})
	return out, err
}

// FleetStream is the one called name, or [jetstream.ErrStreamNotFound].
func (q *Queue) FleetStream(ctx context.Context, name string) (FleetStream, error) {
	info, err := jsapi.LookupStream(ctx, q.js, name)
	if err != nil {
		return FleetStream{}, fmt.Errorf("jetstream: read %s: %w", name, err)
	}
	return fleetStreamOf(info), nil
}

// fleetStreamOf is a stream as its leader's info has it.
func fleetStreamOf(info *jetstream.StreamInfo) FleetStream {
	cfg := info.Config
	s := FleetStream{Name: cfg.Name, Copies: jsprovision.Copies(cfg.Replicas, cfg.Metadata),
		Sure: jsprovision.Whole(cfg.Replicas, cfg.Metadata), Placed: 1, Has: votingCopies(info.Cluster), Full: 1,
		Age: cfg.MaxAge, Events: agesWithEvents(cfg.Name), First: info.State.FirstSeq, Last: info.State.LastSeq,
		Bytes: info.State.Bytes, MaxBytes: uint64(max(cfg.MaxBytes, 0))}
	if info.State.Msgs == 0 {
		s.First = s.Last + 1
	}
	s.Moving = s.Copies != cfg.Replicas
	_, s.Refilling = cfg.Metadata[jsprovision.RefillCopies]
	if info.Cluster == nil {
		return s
	}
	s.On, s.Placed = []string{raftpeer.IDOf(info.Cluster.Leader)}, 1+len(info.Cluster.Replicas)
	for _, member := range info.Cluster.Replicas {
		s.On = append(s.On, member.Peer)
		switch {
		case member.Offline:
			s.Away = append(s.Away, member.Name)
			continue
		case !member.Current:
			s.Behind = append(s.Behind, member.Name)
			s.Lacks += member.Lag
		case !member.Pending:
			s.Full++
		}
	}
	if to := info.Cluster.Desired; to != nil {
		s.Moving, s.Placed = true, max(s.Placed, len(to.Replicas))
		for _, id := range s.On {
			stays := func(member *jetstream.DesiredPeerInfo) bool { return member.Peer == id }
			if len(to.Replicas) > 0 && !slices.ContainsFunc(to.Replicas, stays) { // Else they are still being picked.
				s.Leave = append(s.Leave, id)
			}
		}
		for _, member := range to.Replicas {
			if slices.Contains(s.On, member.Peer) {
				continue
			}
			if s.On = append(s.On, member.Peer); member.Offline {
				s.Away = append(s.Away, member.Name)
			} else {
				s.Behind = append(s.Behind, member.Name)
			}
		}
	}
	return s
}

// agesWithEvents reports whether [engineStreams] gives the stream called name the age of the company's
// events. It is asked with an age that no stream has of its own, so that nobody keeps a list beside it.
func agesWithEvents(name string) bool {
	const asked = 123456 * time.Hour
	return slices.ContainsFunc(engineStreams(asked), func(s streamSpec) bool {
		return s.name == name && s.maxAge == asked
	})
}

// ErrCopyTakenAnew is a stream whose settings stay as they are for now: a copy that was short is being
// taken anew, and the member that has lowered their number puts it back (internal/shortcopy).
//
// NOT FOR AS LONG AS THE MARK STANDS. The broker refuses to put the number back while it has no member or no
// room for the copy, and fewer copies or a smaller size may be what it takes. So whoever has seen the mark stand
// for longer than a refill lasts says that it is left, and is refused nothing.
var ErrCopyTakenAnew = errors.New("one of its copies is being taken anew")

// SetStreamCopies has the stream called name kept in so many copies. The broker makes or gives up
// the others afterwards, which [FleetStream] tells of, and refuses a number that too few of its
// members are up for. WHETHER THEY HAVE THE ROOM IS THE CALLER'S TO ASK ([Server.Stores]): the broker
// holds what a member has left against a stream's own ceiling alone, and most streams have none. SO IS
// WHETHER A COPY CAN GO: it keeps the leader's and compares none, so the only whole one may be another's.
//
// COPIES THAT AREN'T THERE YET ARE MARKED IN THE SAME WRITE, and count once [Queue.SetStreamSure] says so.
func (q *Queue) SetStreamCopies(ctx context.Context, name string, copies int, left bool) error {
	err := setStream(ctx, q.js, q.provisioning(), name, left, func(cfg *jetstream.StreamConfig, is *jetstream.StreamInfo) error {
		askForCopies(cfg, votingCopies(is.Cluster), copies)
		return nil
	})
	if err != nil {
		return fmt.Errorf("jetstream: keep %s in %d copies: %w", name, copies, err)
	}
	return nil
}

// askForCopies has cfg ask for so many copies of a stream that joined members have one of. As many count as
// surely were there before. A mark that is left goes: its stream has another number to go to.
func askForCopies(cfg *jetstream.StreamConfig, joined, copies int) {
	sure := min(jsprovision.Whole(cfg.Replicas, cfg.Metadata), joined)
	delete(cfg.Metadata, jsprovision.RefillCopies)
	cfg.Replicas = copies
	markSure(cfg, sure)
}

// ErrNotFull is a stream that has fewer copies which hold all of it than somebody took it to have.
var ErrNotFull = errors.New("one of its copies still lacks something")

// SetStreamSure has the stream called name count for so many copies, as many as whoever calls this has seen
// hold all of it. ITS LEADER IS ASKED ONCE MORE HERE, which may know of one that lacks something by now.
func (q *Queue) SetStreamSure(ctx context.Context, name string, copies int, left bool) error {
	err := setStream(ctx, q.js, q.provisioning(), name, left, func(cfg *jetstream.StreamConfig, is *jetstream.StreamInfo) error {
		if fleetStreamOf(is).Full < copies {
			return ErrNotFull
		}
		markSure(cfg, copies)
		return nil
	})
	if err != nil {
		return fmt.Errorf("jetstream: count %d copies of %s: %w", copies, name, err)
	}
	return nil
}

// ErrNowhereElse is a copy that none of the broker's other servers can be given.
var ErrNowhereElse = errors.New("none of the broker's other servers can take it")

// MoveCopy has the broker give the copy that the server with the raft peer id keeps of the stream called name to another
// one, of its own choice, and answers once that has begun: [FleetStream.Leave] tells of it until it is done. THE OLD COPY
// GOES LAST: the broker keeps it until most of those that are to stay hold all of the stream, and its consumers have moved.
// One that is moving already answers [ErrNowhereElse] as well, so whoever asks twice goes by the stream.
//
// WHETHER THE OTHERS HAVE THE ROOM IS THE CALLER'S TO ASK, as it is for another copy ([Queue.SetStreamCopies]). Asked of
// the stream and never of the server, which the broker takes too: that lets go of a copy nobody else can be given, and has
// the server take none of that stream again, somebody having thought better of it or not.
func (q *Queue) MoveCopy(ctx context.Context, name, peer string) error {
	err := q.provisioning().Write(ctx, func(ctx context.Context) error { return q.askToMove(ctx, name, peer) }, nil)
	var said *server.ApiError
	if errors.As(err, &said) {
		switch {
		case server.IsNatsErr(said, server.JSClusterPeerNotMemberErr, server.JSStreamNotFoundErr):
			return nil // It has none any more.
		case server.IsNatsErr(said, server.JSPeerRemapErr):
			err = ErrNowhereElse
		}
	}
	if err != nil {
		return fmt.Errorf("jetstream: move the copy of %s off the server %s: %w", name, peer, err)
	}
	return nil
}

// askToMove is one request of [Queue.MoveCopy], which the client has no call for.
func (q *Queue) askToMove(ctx context.Context, name, peer string) error {
	//metaterm:bound asked by MoveCopy, through jsprovision.Timing.Write
	subject, err := q.API().Subject(fmt.Sprintf(server.JSApiStreamEvacuatePeerT, name))
	if err != nil {
		return err
	}
	body, err := json.Marshal(server.JSApiStreamEvacuatePeerRequest{Peer: peer})
	if err != nil {
		return err
	}
	reply, err := q.nc.RequestWithContext(ctx, subject, body)
	if err != nil {
		return err
	}
	var answer server.JSApiStreamEvacuatePeerResponse
	if err = json.Unmarshal(reply.Data, &answer); err != nil {
		return fmt.Errorf("decode the broker's answer: %w", err)
	}
	if answer.Error != nil {
		return jsapi.ClientError(answer.Error)
	}
	return nil
}

// markSure marks cfg with how many of its copies there surely are, where that isn't all of them
// ([jsprovision.WholeCopies]).
func markSure(cfg *jetstream.StreamConfig, sure int) {
	delete(cfg.Metadata, jsprovision.WholeCopies)
	if sure < jsprovision.Copies(cfg.Replicas, cfg.Metadata) {
		cfg.Metadata[jsprovision.WholeCopies] = strconv.Itoa(sure)
	}
}

// SetStreamAge has the stream called name keep what it holds for age. What is older goes at once.
func (q *Queue) SetStreamAge(ctx context.Context, name string, age time.Duration, left bool) error {
	err := setStream(ctx, q.js, q.provisioning(), name, left, func(cfg *jetstream.StreamConfig, _ *jetstream.StreamInfo) error {
		cfg.MaxAge = age
		return nil
	})
	if err != nil {
		return fmt.Errorf("jetstream: keep what %s holds for %s: %w", name, age, err)
	}
	return nil
}

// SetStreamSize has the stream called name hold at most so many bytes a copy. One that holds more keeps it
// all and takes nothing more, as the engine's streams refuse what is new and never drop what is old. The
// broker refuses more than it has room for ([ErrInsufficientStorage]).
func (q *Queue) SetStreamSize(ctx context.Context, name string, bytes uint64, left bool) error {
	return sizeStream(ctx, q.js, q.provisioning(), name, bytes, left)
}

// SetStreamSize is [Queue.SetStreamSize] for a command that runs beside no node.
func (c *Coordination) SetStreamSize(ctx context.Context, name string, bytes uint64) error {
	return sizeStream(ctx, c.js, c.timing, name, bytes, false)
}

func sizeStream(ctx context.Context, js jetstream.JetStream, timing jsprovision.Timing, name string, bytes uint64, left bool) error {
	err := setStream(ctx, js, timing, name, left, func(cfg *jetstream.StreamConfig, _ *jetstream.StreamInfo) error {
		cfg.MaxBytes = int64(bytes)
		return nil
	})
	if err != nil {
		return fmt.Errorf("jetstream: have %s hold at most %d bytes: %w", name, bytes, err)
	}
	return nil
}

// EmptyStream has the stream called name let go of all that it got up to the message through, and of nothing that it got later,
// HOWEVER LATE THE REQUEST ARRIVES. So one that nobody answered may be asked again.
//
// ITS SETTINGS SAY SO FIRST, for whoever finds the messages gone to know that nobody lost them ([jsprovision.EmptiedThrough]). A
// broker that has promised more room than it has takes no settings, and gets room back by this alone, so it goes on without.
func (q *Queue) EmptyStream(ctx context.Context, name string, through uint64, left bool) error {
	before := through + 1
	if before == 0 { // The broker would take that for all there is.
		return fmt.Errorf("jetstream: empty %s through message %d: no stream gets that many", name, through)
	}
	err := setStream(ctx, q.js, q.provisioning(), name, left, func(cfg *jetstream.StreamConfig, _ *jetstream.StreamInfo) error {
		jsprovision.MarkEmptied(cfg.Metadata, through)
		return nil
	})
	if err != nil && !errors.Is(err, ErrInsufficientStorage) {
		return fmt.Errorf("jetstream: mark %s as emptied through message %d: %w", name, through, err)
	}
	leader, err := jsapi.NewLeader(q.js, name)
	if err == nil {
		_, err = leader.Purge(ctx, q.provisioning(), "", before)
	}
	if err != nil {
		return fmt.Errorf("jetstream: empty %s through message %d: %w", name, through, err)
	}
	return nil
}

// setStream changes the configuration of the running stream called name as set does, which is told how
// the stream stands too, from WHAT THE STREAM HAS RIGHT BEFORE EACH REQUEST ([jsapi.TryChangeSettings]): an
// update replaces the whole, and one made of this node's own settings would take back what others have set.
//
// NONE WHILE A COPY IS TAKEN ANEW ([ErrCopyTakenAnew]), unless the mark is left: all is written, so one that is
// gone by the write would come back, and the stream keep one copy fewer until its leader notices.
//
// ANOTHER WRITER MAY MEET IT all the same, since the broker takes no update on a condition: a refill that begins
// while a request is on its way, which is then tried again, or a node that has just lost the duty. What it takes
// back is written again at the next look, but for the mark of an emptying that is through. So whoever calls this
// goes by what the streams have, never by what it wrote.
func setStream(ctx context.Context, js jetstream.JetStream, timing jsprovision.Timing, name string, left bool,
	set func(cfg *jetstream.StreamConfig, is *jetstream.StreamInfo) error) error {

	err := jsapi.TryChangeSettings(ctx, timing, js, name, func(ctx context.Context, is *jetstream.StreamInfo) error {
		cfg := is.Config
		if _, lowered := cfg.Metadata[jsprovision.RefillCopies]; lowered && !left {
			return ErrCopyTakenAnew
		}
		if cfg.Metadata = maps.Clone(cfg.Metadata); cfg.Metadata == nil {
			cfg.Metadata = map[string]string{}
		}
		if err := set(&cfg, is); err != nil {
			return err
		}
		//metaterm:bound a metadata write's (jsapi.TryChangeSettings)
		_, err := js.UpdateStream(ctx, cfg)
		return err
	})
	if jsprovision.OutOfCapacity(err) {
		return fmt.Errorf("%w: %w", ErrInsufficientStorage, err)
	}
	return err
}
