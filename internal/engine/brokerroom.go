package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/raftpeer"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// WHETHER THE BROKER'S SERVERS HAVE ROOM FOR MORE COPIES IS LOOKED AT HERE, since nobody else does: the broker holds a
// stream's own ceiling against what a server has left, and most streams have none. A server that has stored the most it may
// writes nothing any more, and once most of them have, the leases and the fleet's settings stand still with the rest, so that
// nobody could even take the copies back. SO IS WHETHER COPIES CAN BE GIVEN UP, which the broker does without comparing them,
// AND WHETHER EACH SERVER TAKES A CHANGE AT ALL, which it settles for itself and tells nobody.

// storeKeptFree is how much of the most that a server may store stays free when it is given another copy: as little as a log may
// have left before it raises its alarm.
const storeKeptFree = statelog.HeadroomAlarmFraction

// moreRoom is what to do about a server that may store too little, which reads how much that is as it starts.
const moreRoom = "give it a larger volume, or more `stream.store_max_bytes` where that is set, and restart it"

// brokerMembers is who the members of the fleet's broker are, and what each says of its own store. Nil is a broker that has
// none to ask: one server alone, or somebody else's.
type brokerMembers struct {
	peers []jetstream.MetaPeer
	says  map[string]serverStore // by raft peer id
}

// serverStore is what a server says of its store.
type serverStore struct {
	shortcopy.Member
	// toStore and toReserve are what is still to come to it beside that, of the copies that it is to have: what they take, and
	// their streams' ceilings.
	toStore, toReserve int64
}

// stored and reserved are those with what is still to come counted as if it were there.
func (s serverStore) stored() int64   { return s.Stored + s.toStore }
func (s serverStore) reserved() int64 { return s.Reserved + s.toReserve }

// short is that its streams may take more between them than it may store, and what to do, as a sentence goes on from its name, ""
// where they may not. So it is once its limit has come down below what it had promised them: where nobody set one, that is a
// part of what its volume had free as it started.
func (s serverStore) short() string { return s.under(s.Reserved) }

// under is that of promised, whatever has been promised of it.
func (s serverStore) under(promised int64) string {
	if s.Limit < 0 || promised <= s.Limit {
		return ""
	}
	return fmt.Sprintf("may store %s, less than the %s that its streams may take together: %s", statelog.BytesSaid(s.Limit),
		statelog.BytesSaid(promised), moreRoom)
}

// members is that now, with what is still to come to each of streams counted as if it were there. They are heard until each of
// those can give up what it has beyond copies, 0 for nothing.
func (f *FleetBroker) members(ctx context.Context, streams []jetstream.FleetStream, copies int) (*brokerMembers, error) {
	return f.membersUntil(ctx, streams, func(b *brokerMembers) bool {
		return !slices.ContainsFunc(streams, func(s jetstream.FleetStream) bool { return givesUp(s, copies) && b.hinders(s, copies) != "" })
	})
}

// membersUntil is it by the word of whichever member answers first, which has heard the others itself. Where that isn't enough THE
// OTHERS ARE HEARD AS WELL, until it is: only a member with a copy of its own can tell which ones are whole.
func (f *FleetBroker) membersUntil(ctx context.Context, streams []jetstream.FleetStream, enough func(*brokerMembers) bool) (*brokerMembers, error) {
	if f.e.profile.Broker == placement.BrokerClient {
		return nil, nil
	}
	live, _, _, err := f.presentAndAway(ctx)
	if err != nil {
		return nil, err
	}
	var out *brokerMembers
	var peers []jetstream.MetaPeer
	var stores []shortcopy.Member
	why, solo := f.reports(ctx, live, brokerOpStores, func(reply brokerReply) bool {
		if out == nil {
			peers = reply.Group.Peers
		}
		stores = append(stores, reply.Stores...)
		out = membersOf(peers, stores, streams)
		return enough(out)
	})
	switch {
	case solo:
		return nil, nil
	case out == nil:
		return nil, errors.New(cmp.Or(joinReasons(why), "none of them runs that could be asked"))
	}
	return out, nil
}

// membersOf is them by what each of stores says, with what is still to come to each of streams counted as if it were there. Of
// one that several speak of the first word goes, and that a copy is whole where any of them knows it.
func membersOf(peers []jetstream.MetaPeer, stores []shortcopy.Member, streams []jetstream.FleetStream) *brokerMembers {
	out := &brokerMembers{peers: peers, says: make(map[string]serverStore, len(stores))}
	for _, m := range stores {
		id := raftpeer.IDOf(m.Node)
		first, said := out.says[id]
		if !said {
			out.says[id] = serverStore{Member: m}
			continue
		}
		for stream, c := range m.Copies {
			if is, there := first.Copies[stream]; there && c.Whole {
				is.Whole = true
				first.Copies[stream] = is
			}
		}
	}
	for _, s := range streams {
		for _, peer := range s.On {
			says, said := out.says[peer]
			if !said {
				continue
			}
			has := says.Copies[s.Name] // Nothing where it has opened none, and a smaller ceiling where it refused more for itself.
			says.toStore += int64(max(s.Bytes, has.Bytes) - has.Bytes)
			says.toReserve += max(int64(s.MaxBytes)-has.MaxBytes, 0)
			out.says[peer] = says
		}
	}
	return out
}

// name is what peer is called, by its own word where the member that answered never heard it.
func (b *brokerMembers) name(peer jetstream.MetaPeer) string {
	return cmp.Or(peer.Name, b.says[peer.Peer].Node, "the server "+peer.Peer)
}

// givesUp is whether s has to give up a copy that it surely has, to be kept in so many. One that was only asked for is none yet.
func givesUp(s jetstream.FleetStream, copies int) bool {
	return copies > 0 && copies < s.Sure
}

// hinders is why s can't be kept in so many copies yet, "" where it can.
func (b *brokerMembers) hinders(s jetstream.FleetStream, copies int) string {
	switch {
	case b == nil:
		return ""
	case copies < s.Copies:
		return b.keeps(s, "", !givesUp(s, copies))
	}
	return cmp.Or(b.refuses(s, false, ""), b.roomless(s, copies))
}

// refuses is which server would refuse a change of s, whatever it is, and why, "" for none. Where the change only takes back copies
// that were asked for, one whose copy is still being made is passed over: it is the first to go. So is the server with the id goes,
// "" for none, whose copy the change takes away.
//
// EACH SERVER HOLDS A CHANGE AGAINST ITS OWN STORE, and one that may store less than its streams may take takes none, not even a smaller
// ceiling. The others take it all the same. It runs its own copy on as it was, and doesn't open that again once it has restarted.
// The one that leads the broker's metadata refuses it for all of them. So one that runs and hasn't said is waited for.
func (b *brokerMembers) refuses(s jetstream.FleetStream, takenBack bool, goes string) string {
	if b == nil {
		return ""
	}
	for _, peer := range b.peers {
		if peer.Peer == goes {
			continue
		}
		says, said := b.says[peer.Peer]
		has, open := says.Copies[s.Name]
		stays := open && (!takenBack || has.Last >= s.Last)
		switch short := says.short(); {
		case short != "" && (stays || peer.Leader):
			return b.name(peer) + " " + short
		case !said && !peer.Offline && !takenBack && slices.Contains(s.On, peer.Peer):
			return b.name(peer) + roomUnsaid
		}
	}
	return ""
}

// tight is which server lacks the room for s to get as large as to, and what to do, "" for none. Each holds what it is to have more
// against its own store: one with a copy by what that may take now, and the one that leads the broker's metadata by what the
// stream may, for all of them.
func (b *brokerMembers) tight(s jetstream.FleetStream, to int64) string {
	if b == nil {
		return ""
	}
	for _, peer := range b.peers {
		says, said := b.says[peer.Peer]
		has, on := int64(s.MaxBytes), slices.Contains(s.On, peer.Peer)
		if !said || says.Off || says.Limit < 0 || !on && !peer.Leader {
			continue
		}
		if on {
			has = says.Copies[s.Name].MaxBytes
		}
		// What it lacks of the stream's ceiling counts as promised already ([membersOf]).
		left := says.Limit - says.reserved() + max(int64(s.MaxBytes)-has, 0)
		if more := to - has; more <= max(left, 0) {
			continue
		}
		room := "no room for more"
		if left > 0 {
			room = "room for " + objstore.SizeAbout(left) + " more"
		}
		return fmt.Sprintf("%s has %s: %s", b.name(peer), room, moreRoom)
	}
	return ""
}

// grown counts s as if it had the ceiling to on each of its servers.
func (b *brokerMembers) grown(s jetstream.FleetStream, to int64) {
	if b == nil {
		return
	}
	for _, id := range s.On {
		if says, said := b.says[id]; said {
			says.toReserve += to - int64(s.MaxBytes)
			b.says[id] = says
		}
	}
}

// left is what the server of s that has the least has beside the ceilings of its streams, and its name, "" where none of them says that
// it is limited.
func (b *brokerMembers) left(s jetstream.FleetStream) (node string, bytes int64) {
	for _, peer := range b.peers {
		says, said := b.says[peer.Peer]
		if !said || says.Off || says.Limit < 0 || !slices.Contains(s.On, peer.Peer) {
			continue
		}
		if left := says.Limit - says.reserved(); node == "" || left < bytes {
			node, bytes = b.name(peer), left
		}
	}
	return node, bytes
}

// roomUnsaid is that a server runs and hasn't said what it stores, as a sentence goes on from its name.
const roomUnsaid = " hasn't said how much room it has"

// roomless is what the servers lack for the copies that s hasn't, to be kept in so many, "" for nothing.
//
// EVERY SERVER THAT THE BROKER COULD GIVE ONE HAS TO HAVE THE ROOM, since nobody can tell which it will. One that isn't running is let
// through: it is the last that the broker takes, and only where enough others run to go on without it.
func (b *brokerMembers) roomless(s jetstream.FleetStream, copies int) string {
	if copies <= s.Copies {
		return ""
	}
	if there := len(b.peers); there < copies {
		return fmt.Sprintf("the broker has %s, and each copy takes one of its own", words.Count(there, "server", "servers"))
	}
	return b.roomFor(s, copies-len(s.On))
}

// roomFor is what the servers without a copy of s lack for so many more of it, "" for nothing.
func (b *brokerMembers) roomFor(s jetstream.FleetStream, more int) string {
	free, small := 0, []words.Said{}
	for _, peer := range b.peers {
		if slices.Contains(s.On, peer.Peer) {
			continue
		}
		switch says, said := b.says[peer.Peer]; {
		case !said && !peer.Offline:
			return b.name(peer) + roomUnsaid
		case !said || says.Off || says.Limit < 0:
			free++
		case s.MaxBytes > 0 && says.Limit-max(says.stored(), says.reserved()) < int64(s.MaxBytes): // The broker passes it over.
			small = append(small, words.Said(b.name(peer)))
		case says.short() != "": // Which the broker doesn't, and it refuses the copy.
			return b.name(peer) + " " + says.short()
		case float64(says.stored())+float64(s.Bytes) > (1-storeKeptFree)*float64(says.Limit):
			return fmt.Sprintf("%s may store %s, and one more copy would leave less than a tenth of that free: %s", b.name(peer),
				statelog.BytesSaid(says.Limit), moreRoom)
		default:
			free++
		}
	}
	if len(small) == 0 || free >= more {
		return ""
	}
	has := "has"
	if len(small) > 1 {
		has = "have"
	}
	return fmt.Sprintf("%s %s too little room for the %s that it may come to hold", words.And(small), has,
		statelog.BytesSaid(int64(s.MaxBytes)))
}

// gives counts the copies that s would be given for that many as there, on the servers with the most room.
func (b *brokerMembers) gives(s jetstream.FleetStream, copies int) {
	if b == nil {
		return
	}
	var to []string
	for peer := range b.says {
		if !slices.Contains(s.On, peer) {
			to = append(to, peer)
		}
	}
	left := func(peer string) int64 {
		if says := b.says[peer]; says.Limit >= 0 {
			return says.Limit - says.stored()
		}
		return math.MaxInt64
	}
	slices.SortFunc(to, func(x, y string) int { return cmp.Or(cmp.Compare(left(y), left(x)), cmp.Compare(x, y)) })
	for _, peer := range to[:min(len(to), max(copies-len(s.On), 0))] {
		says := b.says[peer]
		says.toStore, says.toReserve = says.toStore+int64(s.Bytes), says.toReserve+int64(s.MaxBytes)
		b.says[peer] = says
	}
}

// What keeps a copy from having all that its stream has, as a sentence goes on from its server's name to the stream's.
const (
	copyAway    = "is away with its copy of"
	copyStopped = "no longer writes its copy of"
	copyClosed  = "hasn't opened its copy of"
	copyUnsaid  = "doesn't say what it has of"
	copyBehind  = "isn't catching up with"
	// copyApart is that one has all of it, and hasn't taken a change that the stream has.
	copyApart = "hasn't taken that yet for its copy of"
)

// copyOn is what the server with the id has of s, by what it is called, and which of those keeps it from being all that s had when
// it was read, "" for none.
func (b *brokerMembers) copyOn(s jetstream.FleetStream, id string) (node string, has shortcopy.Copy, lacks string) {
	peer := jetstream.MetaPeer{Peer: id, Offline: true} // As one is that the broker no longer counts.
	if i := slices.IndexFunc(b.peers, func(p jetstream.MetaPeer) bool { return p.Peer == id }); i >= 0 {
		peer = b.peers[i]
	}
	says, said := b.says[id]
	has, open := says.Copies[s.Name]
	node = b.name(peer)
	switch {
	case !said && peer.Offline:
		return node, has, copyAway
	case !said:
		return node, has, copyUnsaid
	case says.Off || has.Stopped:
		return node, has, copyStopped
	case !open:
		return node, has, copyClosed
	case has.Last < s.Last:
		return node, has, copyBehind
	}
	return node, has, ""
}

// lackingCopy is a copy that hasn't all that its stream has, on a member that runs.
type lackingCopy struct {
	node string
	// lacks is how many messages it is behind, by what is known of it, and why the reason, one of those above. help is what to do
	// about it, "" for nothing but to wait.
	lacks     uint64
	why, help string
}

// copiesOf is how many copies of s hold all that it had when it was read, and which of the others are on members that run.
//
// BY EACH MEMBER'S OWN WORD: the stream's leader takes one that has joined for whole until that one asks for what it lacks. Only
// of a broker that is somebody else's has its word to do.
func (b *brokerMembers) copiesOf(s jetstream.FleetStream) (full int, lacking []lackingCopy) {
	if b == nil {
		for _, node := range s.Behind {
			lacking = append(lacking, lackingCopy{node: node, lacks: s.Lacks, why: copyBehind})
		}
		return s.Full, lacking
	}
	for _, id := range s.On {
		switch node, has, lacks := b.copyOn(s, id); lacks {
		case copyAway:
		case copyBehind:
			lacking = append(lacking, lackingCopy{node: node, lacks: s.Last - has.Last, why: lacks})
		case copyStopped, copyClosed, copyUnsaid:
			lacking = append(lacking, lackingCopy{node: node, lacks: math.MaxUint64, why: lacks, help: b.help(id, node, lacks)})
		default:
			if full++; slices.Contains(s.Behind, node) { // Which the leader is asked about once more ([jetstream.ErrNotFull]).
				lacking = append(lacking, lackingCopy{node: node, lacks: s.Lacks, why: copyBehind})
			}
		}
	}
	return full, lacking
}

// help is what to do about the server with the id, called node, by what its copy lacks, "" for nothing but to wait. What a copy may take
// that it hasn't opened is none that it says it has promised, and is what keeps it from that all the same.
func (b *brokerMembers) help(id, node, lacks string) string {
	says := b.says[id]
	switch short := says.under(says.reserved()); {
	case lacks == copyClosed && short != "":
		return "it " + short
	case lacks == copyClosed, lacks == copyStopped:
		return "restart it with `crewlet fleet restart " + node + "`"
	}
	return ""
}

// takers is how many servers run and could be given the copy of s that another one keeps.
func (b *brokerMembers) takers(s jetstream.FleetStream) int {
	n := 0
	for _, peer := range b.peers {
		if !peer.Offline && !b.says[peer.Peer].Off && !slices.Contains(s.On, peer.Peer) {
			n++
		}
	}
	return n
}

// holdsBack is why the copy of s that the server with the id keeps can't move to another yet, "" where it can.
func (b *brokerMembers) holdsBack(s jetstream.FleetStream, id string) string {
	return cmp.Or(b.keeps(s, id, false), b.roomFor(s, 1))
}

// keeps is why s can't give a copy up yet, "" where it can: that of the server with the id goes, or one of the broker's choice where that
// is "". takenBack is whether it only takes back copies that were asked for. WHOEVER MOVES A COPY OR LOWERS THEIR NUMBER ASKS THIS. A copy
// that is taken anew goes by a stricter rule of its own (internal/shortcopy).
func (b *brokerMembers) keeps(s jetstream.FleetStream, goes string, takenBack bool) string {
	why := cmp.Or(b.hangs(s, goes), b.refuses(s, takenBack, goes))
	if why != "" || takenBack {
		return why
	}
	return b.unsure(s, goes)
}

// hangs is what is to be done before s gives that copy up, since a server that it may be taken off may hang, "" for nothing.
//
// ONE THAT LED THE STREAM AND WHOSE DISK HANGS NEVER LEARNS THAT ANOTHER WAS ELECTED, nor that it was taken out: it would go on answering
// as the leader, and the others' answers name it no more then. So its copy stays while the leader doesn't hear it
// ([jetstream.FleetStream.Unheard]), or it doesn't answer, as in the moment before the others elect one. A DISK THAT FAILED IS ANOTHER
// MATTER: such a server says that it no longer writes the copy, or has none open, and its part in the stream's group has ended.
func (b *brokerMembers) hangs(s jetstream.FleetStream, goes string) string {
	for _, id := range s.On {
		if goes != "" && id != goes || slices.Contains(s.Joins, id) { // One that joins has nothing yet that it could answer from.
			continue
		}
		node, _, lacks := b.copyOn(s, id)
		const why = ". If it hangs, it goes on with the copy it loses, so end it on its machine; if it is down, this goes on within minutes"
		switch {
		case lacks == copyAway, lacks == copyStopped, lacks == copyClosed:
		case slices.Contains(s.Unheard, id):
			return "the server that leads it doesn't hear " + node + why
		case lacks == copyUnsaid:
			return node + " doesn't answer" + why
		}
	}
	return ""
}

// ownCopy is a server's own copy of a stream, by its own word. Open is whether it has opened the one that it is to have.
type ownCopy struct {
	shortcopy.Copy
	open bool
}

// own is that of each server which s is on and that runs, by the server's name. One that doesn't say has what it had, by was: a
// change that it refused is none that it has taken since.
func (b *brokerMembers) own(s jetstream.FleetStream, was map[string]ownCopy) map[string]ownCopy {
	if b == nil {
		return nil
	}
	out := make(map[string]ownCopy, len(s.On))
	for _, id := range s.On {
		node, has, lacks := b.copyOn(s, id)
		last, said := was[node]
		switch {
		case lacks == copyAway:
		case lacks != copyUnsaid && !b.says[id].Off:
			out[node] = ownCopy{Copy: has, open: lacks != copyClosed}
		case said:
			out[node] = last
		}
	}
	return out
}

// unsure is why s can't give a copy up yet, "" where it can, once each of its servers that runs has said what it has ([brokerMembers.refuses]).
// It is the one of the server with the id goes that it gives up, and one of the broker's choice where that is "".
//
// THE BROKER KEEPS ITS LEADER'S AND DELETES OTHERS FOR GOOD, whatever each holds. So every copy that may lead then has to be known to hold
// all that any other does. One that is away, no longer written or behind can't lead, and holds nothing more once any is known to be
// whole, which it was held against. Another server's first copy is made from the leader's, whoever that is by then.
func (b *brokerMembers) unsure(s jetstream.FleetStream, goes string) string {
	whole := slices.ContainsFunc(s.On, func(id string) bool { return b.says[id].Copies[s.Name].Whole })
	type server struct{ node, help string }
	of := map[string][]server{} // By what each one's copy lacks.
	for i, id := range s.On {
		if id == goes {
			continue
		}
		node, has, lacks := b.copyOn(s, id)
		if leads := i == 0 || lacks == ""; !has.Whole && (leads || !whole) {
			of[lacks] = append(of[lacks], server{node: node, help: b.help(id, node, lacks)})
		}
	}
	for _, lacks := range []string{copyAway, copyStopped, copyClosed, "", copyBehind} { // The last can't lead.
		if len(of[lacks]) == 0 {
			continue
		}
		first := slices.MinFunc(of[lacks], func(x, y server) int { return cmp.Compare(x.node, y.node) })
		switch lacks {
		case copyAway:
			return first.node + " is away, and may hold what the others lack: start it, or remove it for good with `crewlet fleet remove`"
		case copyStopped, copyClosed:
			return first.node + " " + strings.TrimSuffix(lacks, " of") + ", which may hold what the others lack: " + first.help
		}
		return first.node + "'s copy isn't known to hold all that the others do, and could be the one that stays"
	}
	return ""
}

// storesHere is what each member of this node's broker says of its own store, and who they are.
func (e *Engine) storesHere(ctx context.Context) brokerReply {
	group, err := e.backends.broker.MetaGroup()
	if err != nil {
		return replyFor(e.id, err)
	}
	stores, err := e.backends.broker.Stores(ctx)
	if err != nil {
		return replyFor(e.id, err)
	}
	return brokerReply{Node: e.id, Group: &group, Stores: stores}
}
