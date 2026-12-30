package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
)

// HOW LARGE EACH STATE LOG AND THE BUCKET OF THE COMPANY'S FILES MAY GET, as settings of the whole fleet: each is what the
// broker keeps free for one stream, and so about that one alone.
//
// NONE IS MADE SMALLER THAN WHAT IT HOLDS. Every one of these streams refuses what is new once it is full and never drops
// what is old, so a size below that would delete nothing and stop the company's writes. A log keeps the size it has until its
// trim has brought it down, and the bucket until enough files are deleted.
//
// NOR LARGER THAN EACH OF ITS SERVERS HAS THE ROOM FOR. One that lacks it keeps its own copy as it was, though the others grow,
// refuses what is new by that once it leads, and doesn't open the copy again once it has restarted.

// fleetBucketSize is the path of the size of the files' bucket. A log's is its own ([domainCeiling.Field]).
const fleetBucketSize = "store.objects.nats_max_bytes"

// streamRoom is what a broker of one server, or somebody else's, says of the room for a size, declared here by its caller and
// satisfied by the JetStream queue.
type streamRoom interface {
	GrowthBudget(ctx context.Context, copies int) (jetstream.StorageBudget, error)
	RoomOnce(name string, maxBytes int64) (int64, bool, error)
}

// fleetSizes is the settings of this kind: one for each log there is by the register, and the bucket's.
//
// HELD TO WHAT LEAVES IT ROOM TO WRITE, the least that its own alarm takes for enough: made to fit what it holds to the byte, a
// log would refuse the next write.
func fleetSizes() []fleetSetting {
	var out []fleetSetting
	for _, entry := range register() {
		reservation := statelog.ReservationOf(entry.Domain)
		out = append(out, sizeSetting(ceilingField(entry.Domain), entry.Domain.Stream().Name, entry.Domain.Name(),
			func(to uint64) uint64 { return allBut(statelog.HeadroomAlarmFraction, reservation.Ordinary(to)) },
			func(b *config.Bootstrap) int64 {
				if ceiling := entry.Ceiling(b.Stream, 0); ceiling.Explicit {
					return ceiling.Bytes
				}
				return 0
			}))
	}
	return append(out, sizeSetting(fleetBucketSize, natsobj.Stream, "",
		func(to uint64) uint64 { return allBut(statelog.ObjectsHeadroomAlarmFraction, to) },
		func(b *config.Bootstrap) int64 { return b.Store.Objects.NatsMaxBytes }))
}

// allBut is size without the fraction free of it.
func allBut(free float64, size uint64) uint64 { return uint64((1 - free) * float64(size)) }

// sizeSetting is how large the stream called name may get, which a node's file gives at path. domain is whose log it is, "" for
// none, and most how much the stream may hold to be given a size.
func sizeSetting(path, name, domain string, most func(to uint64) uint64, gives func(*config.Bootstrap) int64) fleetSetting {
	return fleetSetting{
		path:  path,
		gives: gives,
		// ONE THAT IS CLOSED FOR GOOD IS NONE, as the files' bucket may be once they are in another store. NEITHER IS ONE THAT KEEPS NO ROOM
		// WHILE THEY ARE THERE: whoever moves them gives it this size once they are to come back ([brokersBucket.Wake]), as one who asks
		// for it has to know beforehand.
		about: func(s seenStream) bool {
			return s.Name == name && !s.Sealed && (s.ahead || !atRest(s.FleetStream))
		},
		asks: func(s seenStream) int64 { return int64(s.MaxBytes) },
		has:  func(s seenStream) int64 { return int64(s.MaxBytes) },
		own:  func(c shortcopy.Copy) int64 { return c.MaxBytes },
		set: func(ctx context.Context, b streamSettings, stream string, to int64, left bool) error {
			return b.SetStreamSize(ctx, stream, uint64(to), left)
		},
		spells: func(bytes int64) float64 { return float64(bytes) },
		says: func(bytes float64) string {
			if bytes == 0 {
				return "no limit"
			}
			return objstore.SizeAbout(int64(bytes))
		},
		types: func(bytes float64) string { return sizeTyped(int64(bytes)) },
		lacks: func(file, has float64) bool { return has != file },
		most:  func(to int64) uint64 { return most(uint64(to)) },
		judge: func(s *FleetSettings, ctx context.Context, now streamsNow, of fleetSetting, to int64) (foreseen, error) {
			return s.judgeSize(ctx, now, of, name, domain, to)
		},
	}
}

// sizeTyped is how somebody types that many bytes: "2GiB", which a shell takes for one word, and a size that has no such words as its bytes.
func sizeTyped(bytes int64) string {
	return strings.NewReplacer(" bytes", "", " ", "").Replace(objstore.SizeWords(bytes))
}

// overfull reports whether the stream holds too much to be given to: more than leaves it room to write. One that gets more
// than it has never does.
func (s fleetSetting) overfull(stream seenStream, to int64) bool {
	grows := stream.MaxBytes > 0 && uint64(to) >= stream.MaxBytes
	return s.most != nil && !grows && stream.Bytes > s.most(to)
}

// judgeSize is what whoever asks for the stream called name to get no larger than to should know beforehand. domain is whose
// log it is, "" for none.
//
// NOTHING IS REFUSED FOR WANT OF ROOM: how much the stream holds, and how much its servers have left, will be another by the time
// it matters, and the duty goes by what they are then. Only a size that nothing could ever have is.
func (s *FleetSettings) judgeSize(ctx context.Context, now streamsNow, of fleetSetting, name, domain string, to int64) (
	out foreseen, _ error) {

	onBroker := func(o config.StoreObjects) bool { return o.BackendOrDefault() == config.ObjectBackendNATS }
	if name == natsobj.Stream && !slices.ContainsFunc(append(s.e.backends.filesIn(s.e.boot.Store.Objects), now.files...), onBroker) {
		return out, &SettingsInvalid{Problems: config.Problems(&config.Fault{Path: config.Path{"store", "objects", "nats_max_bytes"},
			Kind: config.ErrConflict, Detail: fmt.Sprintf("is the size of the files' bucket on the broker, and store.objects.backend "+
				"is %q, whose files aren't there", s.e.backends.Over(s.e.boot).Store.Objects.BackendOrDefault())})}
	}
	out.warns = s.fits(ctx, now, of, name, to)
	// What a log takes in is measured where it is applied, on every node with the data role.
	r := s.e.retention.Load()
	if r == nil || domain == "" {
		return out, nil
	}
	if rate := r.rateOf(domain); rate != nil {
		if text, short := statelog.CeilingShort(*rate, uint64(to), r.cfg.MinAge()); short {
			out.warns = append(out.warns, text+": it fills up, and then takes no change")
		}
	}
	return out, nil
}

// fits is what keeps the stream called name from getting that size now, and what the size leaves the others.
func (s *FleetSettings) fits(ctx context.Context, now streamsNow, of fleetSetting, name string, to int64) (says []string) {
	i := slices.IndexFunc(now.streams, func(stream jetstream.FleetStream) bool { return stream.Name == name })
	switch {
	case now.unread != nil:
		return []string{unheard(now.unread)}
	case i < 0:
		return []string{name + " isn't there yet, and gets this size once it is"}
	case now.streams[i].Unread != nil:
		return []string{name + " can't be read, so whether the size fits it isn't known"}
	case now.streams[i].Sealed:
		return []string{name + " is closed for good, since the company's files have moved, and stays as it is"}
	}
	stream := now.streams[i]
	if of.overfull(seenStream{FleetStream: stream}, to) {
		says = append(says, fmt.Sprintf("%s holds %s, so it stays as it is until it holds less than %s", name,
			objstore.SizeAbout(int64(stream.Bytes)), objstore.SizeAbout(int64(of.most(to)))))
	}
	if hinders := now.hinders(of, to); hinders != "" {
		return append(says, hinders)
	}
	if uint64(to) > stream.MaxBytes {
		if text := s.roomFor(ctx, now.servers, stream, to); text != "" {
			says = append(says, text)
		}
	}
	return says
}

// roomFor is what the broker lacks for the stream to get as large as to, more than it is now, "" for nothing. Where the broker has
// members to ask they said by now that each has the room, to be counted as taken ([brokerMembers.grown]).
func (s *FleetSettings) roomFor(ctx context.Context, servers *brokerMembers, stream jetstream.FleetStream, to int64) string {
	leaves := func(node string, left int64) string {
		if left >= objectsCoordinationFloor {
			return ""
		}
		return fmt.Sprintf("it leaves %s of %s's broker for all that has no size of its own, such as what waits for the agents and "+
			"what the nodes agree on, which are to have %s: give `stream.store_max_bytes` more first", objstore.SizeAbout(max(left, 0)),
			node, objstore.SizeAbout(objectsCoordinationFloor))
	}
	if servers != nil {
		node, left := servers.left(stream)
		if node == "" {
			return ""
		}
		return leaves(node, left)
	}
	broker, ok := s.e.backends.Queue.(streamRoom)
	if !ok {
		return ""
	}
	is := int64(stream.MaxBytes)
	budget, err := broker.GrowthBudget(ctx, stream.Copies)
	if err != nil {
		return "whether the broker has the room can't be told now: " + err.Error()
	}
	if free := budget.Available(); budget.Limit >= 0 && to-is > free {
		return fmt.Sprintf("the broker has room for %s more, so %s is the most that %s can be: %s", objstore.SizeAbout(free),
			objstore.SizeAbout(is+free), stream.Name, limitSource(budget.Source, streamVolume(s.e.boot)))
	}
	if left, keeps, unread := broker.RoomOnce(stream.Name, to); unread == nil && keeps {
		return leaves("this node", left)
	}
	return ""
}
