// Package shortcopy finds a member's copy of a stream that holds fewer
// messages than another member's, takes every lead off it, and has it filled
// anew. A restore asks every server for its count too ([ShortOfRestored]).
//
// # Why the engine compares what the broker replicates
//
// A member that lost messages of a stream (a block's file gone or unreadable,
// its index made anew from what is left) rejoins as if it were whole:
// nats-server compares only the last sequence, so it never refills the copy and
// lets it be elected. As the leader it answers every read, every count and
// every conditional write from what it has left: a lease another node holds
// reads as free, a stored file as missing. As the
// leader of a mailbox's consumer it steps over what it lacks, and what every
// consumer has stepped over is deleted from the whole copies too: measured, 32
// letters of one lost block never reached either of the two that waited for them.
//
// So each member of the embedded cluster compares its own count of messages
// with every other member's, at each election it wins, as soon as a member of a
// stream it holds joins, and once a minute, or every few seconds while a copy of
// its own is short. A short leader hands the lead to the copy that holds more, and
// a short member the consumers it leads. A copy short for a minute is reported
// ([Watch.Short]) until it holds as much again, and refilled ([Watch.Refill]).
//
// # Where the counts come from
//
// Each member answers `JSZ` on the system account, which only this fleet's members share,
// and is read in process for its own half. Just before, each says how far it is in a
// mailbox's log (RAFTZ) and whether it still writes its copies (HEALTHZ), below. An answer
// counts for a stream only where it speaks of the same raft group and comes from a server
// the group counts ([judge]).
//
// A MEMBER IS ITS PEER ID, and has a name only where a text is made ([peerID]). The servers
// that started while a member was down list it by its id alone.
//
// # What a difference proves
//
// Two copies are read at different moments, so they stand at different last
// sequences. A sequence adds one message at most: a difference larger than the
// distance between the two is a loss, whatever the traffic, and a smaller one is
// open and asked again. BUT WHAT A MEMBER TAKES ON AFTER THE OTHER ANSWERED HIDES AS
// MANY THAT IT LACKS. So it holds the answer against its copy as it was before it asked
// too, and that goes no further than the other's ([compare]). Three differences are no
// loss:
//
//   - EXPIRY runs on each member's own clock, which its report carries. A copy
//     whose first messages went no earlier than the two clocks explain is not
//     short.
//   - AN ACKNOWLEDGEMENT takes a message off a mailbox at each member in its own
//     time, so there a difference must last a minute, or show by the log.
//   - A PURGE or a delete adds no sequence, and no setting tells a stream that has
//     them. A look between two members' purges can cost an election nobody
//     needed, as can the return of a member that missed them, but no alarm, which takes a
//     minute's looks in a row.
//
// THE COPY WITH THE MOST MESSAGES IS THE RIGHT ONE, never the majority's: a short
// leader's snapshot makes a member that takes it short too, while a delete one
// copy missed is repaired by the server's next snapshot. But two copies can each
// hold what the other lacks, which no count shows. So a copy that is refilled is
// never deleted for it: its blocks are set aside first.
//
// # What proves a mailbox's copy whole
//
// NEVER ITS COUNT ALONE: while a mailbox is read empty, a short one behind on the drops holds
// as many as a whole one. But a drop is an entry of the raft log, as a write is. So a copy in
// doubt is whole once it MEETS another ([streamCopy.meets]): both at rest behind one entry,
// and alike. TWICE, half a minute apart, and with one in no doubt.
// A SHORT LEADER MAKES THE OTHERS SHORT ([led]). So a start or a cut-off beside one in
// doubt, or its lead ([led]), ends what a copy met; without one, nothing does. Where all are, one
// is whole that met EVERY other ([record.metEvery]), but for the one such leader: two that lost
// different letters can be alike. What was found short stays so until such a proof, or until
// nobody holds a letter of that time ([record.outlived]).
// FEWER LETTERS AT ONE ENTRY PROVE NO LOSS: just after a crash a member may hold some that
// nobody waits for. A crash that costs as many as it leaves of those shows once all
// before are read. Where a power cut costs one copy most,
// two that lost other blocks of one size refill it and count as whole: its old blocks may
// hold what they lack.
//
// # A copy that is no longer written
//
// After a failed write a server refuses the stream until it starts again, and answers on
// (internal/stoppedwrites). Its copy stands still while the others add and drop, so it soon
// holds more than they do and lacks what is new. IT IS COMPARED WITH NONE ([judge]): it gets no
// lead, calls no other copy short or whole, and nothing is refilled from it. How full it is
// is an answer of its own ([copyStopped]), beside whole, lacking and not known. NOR DOES ITS
// MEMBER CONFIRM A WRITE, since the server ends its part in the stream's group. Measured: with
// one of three like that and another stopped, no write was confirmed until that one was back.
//
// Its server says so in its health check, which ends before the streams while the metadata
// group has no leader ([writingUntold] has for how long). THEN A LOSS IS ACTED ON AND
// NOTHING IS TAKEN FOR WHOLE: a short leader that waited for the word would lead for as long
// as a whole fleet takes to start. What only such looks found goes again if the copy turns
// out to stand still ([record.look]).
//
// IT ENDS THERE TOO WHERE THE SERVER'S LIST OF STREAMS IS NO LONGER WRITTEN, the metadata group's
// copy, until the server starts again. So it is asked about each stream's raft group instead, which
// runs for as long as the copy is written ([record.unsaid]). The stopped list alone costs that
// member no lead and no reader: it may hold the only whole copy. But its server refuses any
// request to change a group, whoever asks, before the leader answers. So it gives up leads
// without a request ([Watch.handOverConsumers]), and nobody refills a copy meanwhile
// ([record.spare]).
//
// ITS MEMBER GIVES UP WHAT IS READ THROUGH IT ([record.leaves]). The server moves the stream's
// lead alone. Measured: a mailbox's consumer led there got none of 263 letters in 270 s, and
// none of 28 readers there heard the next write. So a consumer goes to a member that writes its
// copy, and one this member alone holds, which keeps nothing, is removed: its reader opens
// another. Not to a copy seen to lack messages: a consumer steps over those for good, and what
// waits is lost to nobody. A watch leaves by itself (jsapi.Follow).
//
// # Who acts, and what ends it
//
// Only the short leader itself hands over ([record.handsOver]), so a stream has one
// actor, and to the same other member once a minute at most. The other may give it back
// sooner, and a third has limits of its own. A short member elected again within that
// minute leads until it is over, or until the other one's server starts anew.
//
// CONSUMERS go at the first look that finds the copy short, a mailbox's too, where a
// lead waits a minute, since what one steps over is lost for good. BUT ONLY FOR WHAT IT
// LACKED BEFORE THE QUESTION, beside a member as far in the log ([verdict.asAsked]): what is
// read meanwhile looks lost too. As many messages dropped in between hide a lack.
// Then a closer look decides, on the lead as well, a mailbox's after two askings,
// but not on a few letters while more than some 0.2 s lie
// between the counts, at 40 read a second: the first look after that finds them.
//
// The member looks again whenever it wins a consumer of a stream it is short of, or
// was never compared on with a member that is there ([record.suspect]). A look can't
// undo what came before it: a consumer somebody reads from steps over messages in the
// milliseconds it is led here, and one nothing was read from yet is placed at the
// first message this copy has by its very election.
//
// # How a copy is refilled
//
// THE SHORT MEMBER LEAVES THE STREAM'S GROUP AND JOINS IT WITH NOTHING, and the
// leader fills it: the server compares last sequences, so nothing less makes it send
// what a copy lacks. It does so by itself, with every member running, one stream
// after the other (refill.go):
//
//  1. Its blocks get a second name each in a directory of their own ([setAside]).
//     The server's own directory gets a file that goes with the copy, which tells a
//     copy that went from one that never left ([aside.inUse]).
//  2. The member asks the group to remove it by name. Where the cluster has a member
//     to spare, the server gives that one the copy, and this is all.
//  3. With none to spare it refuses (10075) while the stream asks for as many copies
//     as there are members. So the replica count goes down by one, marked with the
//     count it goes back to ([jsprovision.RefillCopies]). The removal is asked for
//     from before that until it is taken ([Watch.leaveLowered]): left alone the
//     stream's leader picks one, and picked a whole copy in four runs of six.
//  4. Once its server has dropped the copy, the count goes back up, the mark comes
//     off, and the server makes the new copy on the one member that is free.
//
// Measured with three members: the short one let go in twelve runs of twelve within 54 ms,
// whole again after 0.3 to 0.45 s for a bucket and 1.3 to 2.3 s for a mailbox of 125 MB,
// no write refused, no letter skipped or repeated. A removal first asked for 450 ms after
// the count was lowered met a whole copy already let go in three runs of eight. Asked for
// from before that, the same hold cost none in 90 refills. Should one be let go all the
// same, both are filled from the leader's, the only whole one meanwhile, and the member
// says so ([letGo]).
//
// FROM THE REMOVAL UNTIL THE NEW COPY IS FILLED THE TWO THAT STAY ARE ALL THERE IS:
// with either away the stream has no leader until it is back (measured in thirteen
// stops of thirteen). So it starts only where every other member is whole, at the
// log's end and up for a while ([record.spare], [settledFor]), and never while this
// member's broker refuses writes, which fill the new copy ([Watch.unwritten]). An emptied copy
// remembers no vote and no acknowledgement, so it leaves the group and comes back as a new
// member. A start empties it in the group, and asks the others first.
//
// WHEREVER IT STOPS, SOMEBODY FINISHES, once the stream has a leader. Before the count
// is lowered nothing has changed, and what was set aside goes ([setAsideIn]). After it
// the stream's leader finds the mark and puts the count back ([mender.raiseLeft]),
// whichever member that is; a node that starts meanwhile goes by the mark
// ([jsprovision.Copies]), or it would refuse a stream that keeps fewer copies than it
// is configured for.
//
// A STOP OF THIS MEMBER WAITS for the moment in which its server drops the copy
// ([Watch.giveAway]). A server cut off in it drops the copy at its next start and leaves
// the copy's raft log behind, and the new copy, made on that log, lacks what the old one
// did: measured in eight restarts of nine, and in none of 14 without that log. So the
// start asks whether the group let it go, and takes the log away ([letLogGo]), on the word
// of the group's leader alone: a copy that is still in the group needs its log. The mark
// that the log got then tells the short copy apart, and it is made anew without counting
// ([aside.onOldLog]).
//
// THE ALARM STANDS UNTIL THE NEW COPY HAS BEEN SEEN WHOLE, through a restart of this
// member too ([mender.keep]), and no longer: what another member's copy lacks is that
// one's to refill ([record.filled]), or two could wait for each other for ever. One that
// comes out short itself is made anew once more; one that is short again after it was
// whole isn't while its old blocks are there ([refusal]). It is held against the third copy by
// two answers given moments apart, which can hide a loss, and the old blocks are kept for that:
// two that end alike may never come.
//
// OF TWO SHORT COPIES NEITHER IS REFILLED while both members run, though the leader is
// whole. While the first one leaves, the second is one of the two that stay. Measured with
// that one leading: a removal sent 450 ms late cost the only whole copy in three runs of
// six. A restart of one heals both: it is filled at its start, and then the other
// is refilled as above. Both alarms name the one that holds less ([poorest]).
//
// A consumer with a replica count of its own keeps one fewer afterwards where the stream
// drops messages by its limits. The engine makes none.
//
// It writes a stream's settings, as the fleet's own do, which leave the copies alone then.
//
// # What a start does with a short copy
//
// IT EMPTIES THE COPY WHERE THE OTHERS CAN FILL IT, before the member's server opens it
// ([BeforeStart]). The copy stays in the group, so nobody else's is touched, and the leader
// sends it everything. Which copies are short the member knows from its last run ([known])
// and from the list of block files that its last clean stop left ([Watch.LeaveList]): one
// that lost a file since is known before it leads or steps over anything. The alarm stands
// from the first second. With no such copy nobody asks.
//
// It asks through a server of its own ([Join]) that holds nothing, listens on loopback alone
// and is gone before the member's starts, which would open the copy and vote with it. Where
// 5 s ([askFor]) aren't enough, the member starts with the copy as it is.
//
// WHAT WAITS FOR A MEMBER THAT IS AWAY SAYS TO COPY ITS STORE FIRST, unless another is known to
// hold all that it does, or it was seen to lack messages itself ([copyFirst]): started beside
// short copies it can come back as short as they are, and may be the only whole one.
//
// AN EMPTIED COPY FORGETS WHAT IT ACKNOWLEDGED, so every other member has to hold all of it.
// One write may be missing there: in the leader's log, acknowledged by this member, and
// neither at the third nor confirmed yet. So every member is asked two things, twice: which
// copies it holds (JSZ), and how far its raft logs go (RAFTZ). These forbid it ([known.judge]):
//
//   - A MEMBER THAT GIVES NO ANSWER, or one this build can't read: it may be the only one
//     that holds a write.
//   - A LEADER ELECTED BETWEEN THE TWO LOOKS, OR A MEMBER LEAVING OR JOINING: who confirms a
//     write isn't settled.
//   - A LOG THAT ENDS BEFORE THE LEADER'S DID AT THE FIRST LOOK, or in another term: the
//     write may be missing there. The streams' ends don't show it: measured, they were alike
//     in 128 streams of 128.
//   - MESSAGES THAT THE LEADER LACKS, on another member or in this copy: the new one would
//     be filled without them, and the short copy may be the fullest left. Its own count is a
//     clean stop's, or after a crash the last look's. One without a count isn't emptied, nor
//     one whose count can't tell. NOT SEEN: a loss of the leader's since this member stopped
//     that as many new messages have made up for.
//
// By raft's rule, not by a measurement: two logs that hold the same last entry of the same
// term hold the same entries, and a vote forgotten in a term that has its leader elects
// nobody.
//
// If the leader stops before the copy is filled, the server elects no member whose log lacks
// what another's has, nor one still to be filled. Measured: none of 128 streams had a leader
// until it was back, and the 32 looked at then had their last write. A third member that is
// up to date takes over, and where its copy is short too, it fills this one as short: the
// old blocks are kept and the alarm stands.
//
// THE BLOCKS AND THE RAFT LOG ARE MOVED, NOT COPIED, THE BLOCKS FIRST. A start that is cut off
// in between is finished by the next one ([finishHalves]). Blocks without their log stayed as
// short as they were in 12 streams of 12. On a log without its blocks the server fills the copy
// before it lets the member be elected, though only as far as the log's last snapshot says the
// old copy went: 26 of 60 short ones came out short again. Measured in 186 streams, after a
// clean stop and after a crash, with the leader stopped at once, asked over and over to hand
// this member the lead, or away while no other log went far enough: the member led 19, each only
// with all that the others held, and what it alone could have led stood still until the leader
// was back. So where the log can't be moved, the member starts on it.
//
// # The old blocks
//
// They stay until every copy has been whole for three days ([keepFor]), and on a node alone
// until a person removes them ([OldBlocks]). NOBODY COMPARES THE COPY WITH THEM, since one
// that expires or drops acknowledged messages always holds less: the days are for a person to
// see what no copy holds. They don't go back into
// the group, since they lack what the copy was refilled for. Measured: a member started
// with them and its raft log dropped what the leader lacked in two runs of three. In the
// third, and in all five without that log, it took the lead by its count, and a block
// it lacked itself then read as missing, though the others held it.
// docs/guides/deployment.md says how to read them with a server of their own.
//
// # Before a member stops
//
// A whole copy that was away can come back as short as the short one. So whoever stops a
// member asks first whether the others lack what its copies hold ([Watch.OthersLack],
// ADR-3395), and waits for no alarm to say so: a member reports its own copy a minute
// after its start, and in a fleet restarted one member after the other the last one that
// holds a message could be gone by then. ONE JUDGEMENT FOR BOTH: the same counts decide, and
// where they can't, what the last look that could tell found stands for the stop as for the
// alarm. On a stream that is always written, where this member's own copy is read last, one is
// whole that lacks only what was written since it was asked ([beside]), and one that lacked some
// has made up for it by an earlier look at this member's ([record.madeUp]). A copy that is no
// longer written is told of as that: its member goes first.
//
// EACH ANSWER NAMES THE PROCESS THAT RUNS ITS MEMBER ([RunBy]). A member that was killed can
// be back within seconds, run by a process whose start may fail yet, while all else that is
// known of its node is still the dead one's word. It says too whether the run before ended with a
// clean stop ([Begun]): AFTER ANY OTHER END A COPY COUNTS AS WHOLE ONCE IT STAYS WHOLE
// ([record.proves]), since its server can cut it seconds after it looked so.
//
// # What it does not cover
//
// While the whole copy is down, the short ones have nobody to compare with that holds
// more, and one leads until it is back. Where that one compacted its raft log
// meanwhile, its snapshot makes the whole copy short too, before any look. Then only the files
// its member keeps are left (internal/shortcopy/lastwhole), and no alarm says so. NO ABSENCE IS
// SHORT ENOUGH: a member compacts every two to three minutes from its start, after 8 MB or
// 65,536 writes, and when elected if it never did. Measured: ones of 40 s that met the first
// cost the copy in 33 of 40, ones of up to 10 s in none of 160. A member that
// lost messages and comes back with others that were stopped before the last one can do
// the same within milliseconds of its election: a race the hand-over can lose.
// A consumer led by a short copy until the look, or of a single copy placed on it,
// steps over what it lacks. A loss that only a copy which is no longer written could
// show is seen once its server has started again. And a member whose list of streams stopped
// keeps what it alone runs, a watch or a feed, and the lead of a stream that it is short of.
// The guide says each to an operator.
package shortcopy

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"

	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/words"
)

const (
	// lookEvery is how often a member compares every stream it holds, and how
	// long a difference stands before it is reported. An election is looked at
	// when it happens; this look finds a loss under a leader that stays, and a
	// short copy that doesn't lead.
	lookEvery = time.Minute

	// relookEvery is how soon a difference is looked at again until it is gone. It
	// has to stand for lookEvery: twelve looks, so that one between two members'
	// purges or acknowledgements doesn't pass for a loss. Measured with whole
	// copies at 1,000 writes a second, up to a quarter of the looks fell on one,
	// and the longest unbroken run was 58 looks, some 0.2 s, on a stream expiring
	// after 2 s: a minute is three hundred times that. It is also how soon a short
	// leader held to handOverEvery is looked at again.
	relookEvery = lookEvery / 12

	// handOverEvery is the least time between two hand-overs of one stream to
	// the same member, unless its server started anew since. One it did not win,
	// having still to catch up, is tried again after relookEvery, then twice that,
	// up to this: each try leaves the stream without a leader for a moment. A second
	// look before the first hand-over would spare whole copies an election, and let
	// a short leader lead that much longer, which is when two nodes take one claim.
	handOverEvery = time.Minute

	// electionAsks bounds how often one election asks again while the counts
	// decide nothing. An answer takes under a millisecond; at 2,500 writes a
	// second whole copies met within 8 looks, and at 10,000 a loss larger than some
	// 130 messages decides at the first.
	electionAsks = 50

	// consumersEvery is how long a consumer given up isn't given up again, unless
	// this member won it back meanwhile: every member's answer to one question
	// finds the copy short, and the election the first one led to takes milliseconds.
	consumersEvery = time.Second

	// staysFor is how long the looks have to go on finding a copy whole before it counts as that, where
	// its server started after a stop that wasn't clean ([record.proves]). Twice the 14 s, rounded up,
	// within which nats-server looks through a mailbox for letters nobody waits for, once a log has
	// been played again. Measured: of 123 copies that came back short, 63 looked whole first, for 8.2 s
	// at most and none of them twice. Each was watched for half a minute; that nothing cuts one
	// later is read in the server's source. It is seven looks, one every relookEvery, for as long as the
	// member is waited for (settledFor). One that is whole for the first time after that may have two, a
	// minute apart.
	staysFor = 30 * time.Second

	// maxUnseen is how long a new difference may go unseen and still be the same
	// one: two looks may go unanswered. After a longer silence it starts anew.
	maxUnseen = 3 * relookEvery

	// expiryMargin is what two members' expiry may differ by beyond their clocks:
	// the next message kept may be that much younger than the last one dropped,
	// and a server drops up to a quarter of a second late. Messages farther apart
	// than this leave a moment without a difference between two of them.
	expiryMargin = relookEvery
)

// asked is what the members are asked for: the streams of the engine's account,
// with their settings and raft groups. askedCloser is that without the settings, for a look that asks four
// times a second ([record.looksCloser]).
var (
	asked = server.JSzOptions{Account: server.DEFAULT_GLOBAL_ACCOUNT, Accounts: true,
		Streams: true, Config: true, RaftGroups: true}
	askedCloser = server.JSzOptions{Account: server.DEFAULT_GLOBAL_ACCOUNT, Accounts: true, Streams: true, RaftGroups: true}
)

// streamCopy is one member's copy of one stream, as its own server counts it.
type streamCopy struct {
	member peerID
	// server is the id its server took at its start.
	server string
	// group is the stream's raft group: a stream made again under its name gets
	// another, whose count says nothing about this one.
	group string
	// created is when the stream was made, by its server and not its creator's stamp: a stream restored
	// in place of an old one keeps that, on new copies (ADR-0083, [streamCopy.remade]).
	created time.Time
	// members are the servers this copy's server counts in the group, itself
	// among them.
	members []peerID
	// leads is whether it leads the stream, ledSince when it was elected by its server's clock, and leader who does by its account.
	leads    bool
	ledSince time.Time
	leader   peerID

	msgs, first, last uint64
	// firstAt is when the first message was stored; zero on an empty copy.
	firstAt time.Time
	// at is the server's own clock at the report, which its expiry goes by.
	at time.Time

	keepsFor    time.Duration
	dropsOnAcks bool
	// replaces is whether a message replaces the last one of its subject, as in a bucket without a history.
	replaces bool
	// ceiling is the most bytes that its server lets it take, 0 for no limit, as of a regular look.
	ceiling int64

	// bytes is what its messages take, copies how many the stream keeps, lowered
	// whether that is one fewer for a refill ([jsprovision.RefillCopies]), and
	// moving whether a member is on its way into the group or out of it.
	bytes           uint64
	copies          int
	lowered, moving bool
	// emptied is the message through which somebody had the stream let go of all, 0 for none, as of a regular look.
	emptied uint64
	// stands is how its server says that all the copies stand, which only the leader's knows.
	stands Stream

	// writes is whether its server still writes it.
	writes writing

	// unfilled is whether this member's own went less far than another one when a question was put ([record.notesUnfilled]).
	unfilled bool

	// place is where it stood in the stream's log while it was counted, by an answer to a closer look
	// alone ([streamCopy.meets]).
	place place

	// term is that of this member's own log of the stream, and ledBy who leads it by that ([Watch.ownTerms]).
	term  uint64
	ledBy peerID
	// least is an entry of the log up to which all is in the copy, as its server said before it counted, and most one past which
	// nothing is, as it said after; 0 is not known.
	least, most uint64
	// ends is the term of the last entry of its log, before it was counted and after; 0 is not known. Two logs that end in one term are the
	// same up to the end of the shorter ([place]), while after a power cut one number may stand for two entries.
	ends uint64
}

// counts is what c's server says of it, for a note.
func (c streamCopy) counts() *counts {
	return &counts{Messages: c.msgs, First: c.first, Last: c.last, FirstAt: c.firstAt, At: c.at}
}

// countsOut is whether c, a copy of group, is its leader's and says that member is none of the
// group's. The leader alone tells who is in it now.
func (c streamCopy) countsOut(group string, member peerID) bool {
	return c.leads && c.group == group && !slices.Contains(c.members, member)
}

// copiesIn reads the report of the server called name into its copies, by stream, and the names
// it tells. A copy whose group it lists without a peer id is left out: who is in it can't be told.
func copiesIn(info *server.JSInfo, name string) (map[string]streamCopy, names) {
	member := idOf(name)
	out, told := map[string]streamCopy{}, names{member: name}
	if info == nil {
		return out, told
	}
	for _, account := range info.AccountDetails {
		if account == nil || account.Id != server.DEFAULT_GLOBAL_ACCOUNT {
			continue
		}
		for _, s := range account.Streams {
			if s.Cluster == nil || s.RaftGroup == "" ||
				slices.ContainsFunc(s.Cluster.Replicas, func(r *server.PeerInfo) bool { return r == nil || r.Peer == "" }) {
				continue
			}
			leader := peerID("")
			if s.Cluster.Leader != "" {
				leader = idOf(s.Cluster.Leader)
				told[leader] = s.Cluster.Leader
			}
			if leader == member && s.Cluster.RaftGroup != "" && s.Cluster.LeaderSince == nil {
				leader = "" // Its log closed while it led: it still names itself, but not since when.
			}
			c := streamCopy{member: member, server: info.ID, at: info.Now, group: s.RaftGroup, created: s.Created, leads: leader == member, leader: leader,
				msgs: s.State.Msgs, first: s.State.FirstSeq, last: s.State.LastSeq, bytes: s.State.Bytes,
				moving: s.Cluster.Desired != nil, members: []peerID{member}, stands: streamOf(s)}
			if c.msgs > 0 {
				c.firstAt = s.State.FirstTime
			}
			if c.leads && s.Cluster.LeaderSince != nil {
				c.ledSince = s.Cluster.LeaderSince.Round(0).UTC() // As a note or another member has it.
			}
			if leader != "" && leader != member {
				c.members = append(c.members, leader)
			}
			for _, r := range s.Cluster.Replicas {
				id := peerID(r.Peer)
				if idOf(r.Name) == id { // Else it is what the server says for a name it doesn't know.
					told[id] = r.Name
				}
				if !slices.Contains(c.members, id) {
					c.members = append(c.members, id)
				}
			}
			if s.Config != nil {
				c.keepsFor = s.Config.MaxAge
				c.dropsOnAcks = s.Config.Retention != server.LimitsPolicy
				c.copies, c.ceiling, c.replaces = s.Config.Replicas, max(s.Config.MaxBytes, 0), s.Config.MaxMsgsPer == 1
				_, c.lowered = s.Config.Metadata[jsprovision.RefillCopies]
				c.emptied = jsprovision.Emptied(s.Config.Metadata)
			}
			out[s.Name] = c
		}
	}
	return out, told
}

// streamsIn is the name of every stream that info lists, those too that [copiesIn] leaves out.
func streamsIn(info *server.JSInfo) map[string]bool {
	out := map[string]bool{}
	for _, account := range info.AccountDetails {
		if account == nil || account.Id != server.DEFAULT_GLOBAL_ACCOUNT {
			continue
		}
		for _, s := range account.Streams {
			out[s.Name] = true
		}
	}
	return out
}

// unnamed is whether c's server names itself alone in a group of several, as while c's raft node isn't started: at its start, and
// while it makes c anew. THAT TELLS NOTHING OF THE GROUP, nor who leads it: it names itself for that too.
func (c streamCopy) unnamed() bool { return len(c.members) < 2 && c.copies > 1 }

// alone is whether c is the only copy its stream keeps. One of two is not while the other is refilled, though it is counted alone.
func (c streamCopy) alone() bool { return len(c.members) < 2 && c.copies == 1 && !c.lowered }

// verdict is what two copies' counts say about the first of them.
type verdict struct {
	// compared is false where the two are not copies of one stream, or the
	// other's server is not in the group: nothing was learned.
	compared bool
	// missing is how many messages the other holds that this one doesn't.
	missing uint64
	// open is a lower count that proves nothing yet: the distance between the
	// two last sequences may be all of it.
	open bool
	// undecided is open where the own copy seems to lack something that it may just have been read of ([verdict.asAsked]).
	undecided bool
	// settles marks a loss that must stand for lookEvery to be one, since
	// whole copies of such a stream differ for a moment too.
	settles bool
	// unsure is a comparison with a copy that may no longer be written.
	unsure bool
	// hidden is a loss that only the own copy as it was before the question tells of, and lags is open
	// because the other copy doesn't go as far as even that one yet ([compare]).
	hidden, lags bool
	// hides is whether a loss may show as nothing missing, since a mailbox's letters are dropped at one member before the
	// other. ONLY WHERE THE TWO COPIES MEET IT CAN'T ([streamCopy.meets]). level is whether nothing seems
	// missing, and by the counts none was dropped between them ([streamCopy.holdsAll]): no proof, and no loss either.
	hides, level bool
	// more is whether the copy held more than the other did, at most looks of a closer one ([record.looksCloser]).
	more bool
	// by is what the log says that another member's copy of a mailbox lacks ([streamCopy.lacks]).
	by span
}

// lastCount is what a member said last of a copy whose place it was asked for, and when that came.
type lastCount struct {
	streamCopy
	at time.Time
}

// met is v of c beside other, counted earlier, with what that tells of a mailbox.
func (v verdict) met(c, other, earlier streamCopy) verdict {
	switch {
	case !c.dropsOnAcks:
	case v.whole() && c.meets(other):
		v.level = true
	default:
		v.hides, v.level = true, v.whole() && c.holdsAll(earlier)
	}
	return v
}

// whole is whether the look shows that the copy lacks nothing.
func (v verdict) whole() bool {
	return v.compared && !v.unsure && !v.open && v.missing == 0
}

// sure is whether it is whole, and nothing may hide a loss.
func (v verdict) sure() bool { return v.whole() && !v.hides }

// judge compares own with other (the package doc has the rule). ONE THAT IS NO LONGER WRITTEN IS
// COMPARED WITH NONE, whichever of the two it is.
func judge(own, other streamCopy) verdict {
	if own.group == "" || own.group != other.group || !slices.Contains(own.members, other.member) ||
		own.writes == writingStopped || other.writes == writingStopped {
		return verdict{}
	}
	v := verdict{compared: true, unsure: own.writes == writingUntold || other.writes == writingUntold}
	if other.msgs <= own.msgs {
		return v
	}
	more, apart := other.msgs-own.msgs, max(own.last, other.last)-min(own.last, other.last)
	if more <= apart {
		v.open = true
		return v
	}
	v.missing, v.settles = more-apart, own.dropsOnAcks
	if v.settles {
		return v
	}
	may, did := own.expired(other, v.missing)
	if did {
		v.missing = 0
	}
	v.settles = may && !did
	return v
}

// agedBeside is how many messages that other holds c may have dropped for its age limit, at most: those before its own first one, once
// other's first is that old. EACH SERVER DROPS THEM BY ITS OWN CLOCK, and no log says so, a mailbox's neither.
func (c streamCopy) agedBeside(other streamCopy) uint64 {
	if !c.agedOut(other.firstAt) || c.first <= other.first {
		return 0
	}
	return c.first - other.first
}

// expired is whether c may lack so many of other's messages for its age limit alone, and whether it does. THEY MAY BE GONE FROM ITS START where
// by its own server's clock other's first message has expired. They are where its own first one is no younger than that clock and the time
// between the two reports account for.
func (c streamCopy) expired(other streamCopy, missing uint64) (may, did bool) {
	aged := c.agedBeside(other)
	may = aged > 0 && missing <= aged
	return may, may && c.msgs > 0 && c.firstAt.Sub(other.firstAt) <= max(c.at.Sub(other.at), 0)+expiryMargin
}

// compare is judge of own, read once other had answered, and of before, own as it was when that was asked:
// it goes no further than other, so nothing written since makes up for what it lacks. WHERE IT DOES GO
// FURTHER, as a leader's does beside a member still to take on the last writes, equal counts prove
// nothing, and it is open. Not on a mailbox, where they rarely are equal: there one whole look isn't
// believed either ([record.mends]).
//
// A MAILBOX'S MAY HAVE MET OTHER BEFORE THE QUESTION, and by now be behind the next entry.
func compare(own, before, other streamCopy) verdict {
	if before.dropsOnAcks && before.meets(other) {
		own = before
	}
	v := judge(own, other)
	switch {
	case !v.compared:
	case before.isStill(own) && before.last <= other.last:
		if b := judge(before, other); b.missing > v.missing {
			b.hidden = v.missing == 0
			return b
		}
	case v.missing == 0 && !own.dropsOnAcks && own.last > other.last && own.last-other.last > own.msgs-other.msgs:
		v.open, v.lags = true, true
	}
	return v.met(own, other, other)
}

// isStill is whether own is the same copy as this earlier count of it: one filled meanwhile goes less far for a while, or holds more than
// was written since, and a stream made anew has another group.
func (c streamCopy) isStill(own streamCopy) bool {
	return c.group == own.group && c.last <= own.last && (own.msgs <= c.msgs || own.msgs-c.msgs <= own.last-c.last)
}

// beside is judge of c, another member's copy, held against the fullest one, read after c's answer came,
// and before, that one as it was when c's member was asked. A COPY THAT GOES AS FAR AS THAT ONE DID
// THEN, and holds every message from the fullest one's first on, lacks what was written since and nothing
// else. Where messages are always written few answers end at the same one, and a whole copy would seldom
// show as whole. ONE WITH GAPS TELLS NOTHING, were it behind by as many messages as sequences: measured on
// keys written and deleted all the time, that called one in ten whole that lacked one to five.
func beside(c, fullest, before streamCopy) verdict {
	if c.dropsOnAcks && c.meets(before) {
		fullest = before
	}
	v := judge(c, fullest)
	if v.open && before.group == c.group && c.last >= before.last && c.first <= fullest.first && c.gapless() {
		v.open = false
	}
	return v.met(c, fullest, before)
}

// gapless is whether c holds every message between its first and its last one.
func (c streamCopy) gapless() bool { return c.msgs > 0 && c.msgs == c.last-c.first+1 }

// pair is a stream and one other member of its group.
type pair struct {
	stream string
	member peerID
}

// Short is a stream this member has held fewer messages of than another member
// for [lookEvery] or longer.
type Short struct {
	Stream string
	// Member is the one that holds the most more, and Missing how many. Both are empty
	// where a file is gone since the last stop and nothing was compared yet.
	Member  string
	Missing uint64
	// Whole is Member and the others whose copy held as much when it was last seen.
	Whole []string
	// Alike is Member and the others whose copies were found equal to that one's twice, where none of them counts as whole:
	// after a power cut none does before the last short one is refilled ([record.metEvery]).
	Alike []string
	// Since is the first look that found it.
	Since time.Time
	// Refill is where taking the copy anew stands ([Watch.Refill]), or why it hasn't
	// begun. Empty where it is about to.
	Refill string
	// Halt is how a sentence goes on that says the stream takes no writes: without which
	// members, and what to do about them ([record.halt]). Empty while it takes some.
	Halt string

	member peerID // Member's
}

// difference is a loss that no look since the first has found gone.
type difference struct {
	// since is the first look that found it, last the latest: a member that
	// stopped answering, or whose counts are open, moves neither.
	since, last time.Time
	// kept is the latest look that could tell nothing of it.
	kept time.Time
	// known is since when the copy was known to be short before this run found it so, or since
	// when it was seen short by one that stopped being written before the difference stood, and
	// zero for any other. A person is told that; what is done goes by since, as for any other.
	known   time.Time
	missing uint64
	// past is the last message that either copy had at the latest of them ([record.outlived]).
	past uint64
	// unsure is whether no look that found it could tell whether the other copy is written.
	unsure bool
	// near is the closer looks that found it, from the first one's start to the latest one's end ([record.nears]).
	near spell
}

// spell is the time over which looks said the same.
type spell struct{ since, last time.Time }

// stands is whether looks a lookEvery apart found it: single ones, or closer ones. THE TWO DON'T ADD UP, for under mail a single
// one finds any copy short now and then, and would make a minute of one closer look.
func (d difference) stands() bool {
	return d.last.Sub(d.since) >= lookEvery || d.near.last.Sub(d.near.since) >= lookEvery
}

// latest is when a look last found it, or could tell nothing of it.
func (d difference) latest() time.Time {
	if d.kept.After(d.last) {
		return d.kept
	}
	return d.last
}

// told is since when a person is told of it, if at all yet.
func (d difference) told() (since time.Time, tell bool) {
	if !d.known.IsZero() {
		return d.known, true
	}
	since = d.since
	if !d.near.since.IsZero() && d.near.since.Before(since) {
		since = d.near.since
	}
	return since, d.stands()
}

// handed is a stream's lead given to a member: to which start of its server, and
// whether that member was elected since. One still catching up is not.
type handed struct {
	at     time.Time
	server string
	took   bool
	// failed is how many before it that start of the server was given in vain.
	failed int
}

// holds is whether that member, now on server, may not be given the lead again
// yet.
func (h handed) holds(server string, now time.Time) bool {
	wait := handOverEvery
	if !h.took {
		wait = min(relookEvery<<h.failed, wait)
	}
	return h.server == server && now.Sub(h.at) < wait
}

// again is the hand-over to server that follows h.
func (h handed) again(server string, now time.Time) handed {
	next := handed{at: now, server: server}
	if h.server == server && !h.took {
		next.failed = min(h.failed+1, 4) // 5 seconds doubled four times is past handOverEvery.
	}
	return next
}

// record is what the looks so far found. It is not safe for concurrent use.
type record struct {
	self peerID
	// names is every name heard, of members that are gone too, and runs what each member's last
	// answer said of the start of its server, this one's own among them ([Begun]).
	names   names
	runs    map[peerID]run
	differs map[pair]difference
	// parted is the copies that a look found to differ from this member's, until it is over, and strayed the streams of which one may
	// have lost messages since all were last whole ([record.parts]), each with when a look last showed that it had, zero if none did.
	parted  map[pair]parting
	strayed map[string]time.Time
	// likened is what the looks found of this member's copies made anew, by stream, and noMore whose copies of a mailbox held no more than this member's own
	// behind the same entry, since that was made anew.
	likened map[string]*likened
	noMore  map[pair]bool
	// shorter is since when the looks find another one's copy to hold fewer than this member's, as differs is of this one's.
	shorter map[pair]difference
	handed  map[pair]handed
	// asks is how often a stream's election may still ask again, and lagged the streams of which another
	// member was, since everyone was last asked, for lagging behind.
	asks   map[string]int
	lagged map[string]bool
	// groups is the members of each stream this one was in the group of at the last
	// look, and own its copies then; heard whose copies were compared since everyone was
	// last asked.
	groups map[string][]peerID
	own    map[string]streamCopy
	heard  map[pair]bool
	// judged is whose copies this one was found whole or short against since this
	// member started.
	judged map[pair]bool
	// full is how full each other member's copy is, by stream, by the notes of the last run
	// where this one has not seen it ([record.weigh]).
	full map[string]map[peerID]fullness
	// lacked is what each copy that full calls lacking did lack, and before this member's
	// copies as they were before the question whose answer was looked at last ([compare], [record.madeUp]).
	lacked map[pair]lack
	before map[string]streamCopy
	// questions is the last regular ones, numbered the number of the latest, waits which of them a member hasn't answered,
	// servers whom one is put to, and everyone when it last went to all ([record.mayBeAsked]).
	questions []asking
	numbered  uint64
	waits     map[peerID]waiting
	servers   map[peerID]heardOf
	everyone  time.Time
	// undecided is the copies beside which the last look couldn't tell whether this member's own lacks something ([verdict.asAsked]).
	undecided map[pair]undecidedLook
	// cut is the copies that were whole and may have been cut down since, and still since when each of this
	// member's own has stood still ([record.doubts], [record.standsStill]).
	cut   map[pair]cut
	still map[string]time.Time
	// mustMeet is the mailboxes whose copies have to meet, and trusted those that count as met because nobody was in doubt. awaited is who
	// has to be heard before that is known, and stopped who had a copy as this member last stopped ([record.startsMet]). cutOff is when
	// somebody was last heard after nobody was for two looks.
	mustMeet map[string]bool
	trusted  map[string]bool
	awaited  map[string]map[peerID]bool
	stopped  map[string]rosterThen
	// noted is the copies that this member knows to have been whole, by stream, each with its group ([record.knowsWhole]).
	noted map[string]string
	// sole is the streams that this member held the only copy of, each with when that stream was made: their group has another name once
	// there are more. Its own counts tell, for a server that was alone is asked by nobody before.
	sole   map[string]time.Time
	cutOff time.Time
	// met is the mailboxes whose copy here met every other one since its server started, or didn't have to ([record.unmet]).
	met map[string]bool
	// counts is the members that each stream's group had as this one last knew it, and besideDoubt whose copy may have been made from one in
	// doubt ([record.comes]).
	counts      map[string][]peerID
	besideDoubt map[pair]bool
	// arrived is the copies that came while this member looked on, until one is found whole ([record.arrives]), and atStart the streams that
	// its server listed from the start on ([record.lists]), nil until it did.
	arrived map[pair]bool
	// arrivals is how far those were filled as somebody asked who wants to stop ([record.fills]).
	arrivals map[pair]arrival
	atStart  map[string]bool
	// led is who led each mailbox's log last ([record.newLeads]).
	led map[string]*led
	// glimpsed is the mailboxes' copies among those that only somebody's asking found short, by the counts of one second
	// ([Watch.OthersLack], [record.glimpses]).
	glimpsed map[pair]glimpse
	// shown is what the last asking by the log showed of the others' copies of mailboxes, for a stop and for a refill ([record.shows]).
	shown map[versus]shown
	// proofs is what was found whole of a copy whose server started after a crash, this member's own
	// among them ([record.proves]).
	proofs map[pair]map[peerID]proof
	// untold is since when no look can tell of this member's own copies, beside each other one ([record.untolds]).
	untold map[versus]time.Time
	// closer is the looks at a mailbox's copy that aren't over ([record.looksCloser]), rest until when the
	// next one waits, and closerAsked what was asked for them and isn't answered yet.
	closer map[versus]closeLook
	rest   map[versus]time.Time
	// stops is since when somebody has asked whether this member may stop, and when last ([record.hurries]).
	stops       spell
	closerAsked map[peerID]question
	// closerNumbered is how many such there were, which numbers them, and giving the streams of which one found this member's own copy
	// short, with who holds more, and yields the leads that go for it ([Watch.givesFound]).
	closerNumbered uint64
	giving         map[string]peerID
	yields         []handOver
	// fewer is the loss that the askings of such looks showed last of a copy ([record.loses]). For this member's own it moves the
	// stream's lead alone ([record.lacksCloser]).
	fewer map[versus]fewer
	// aging is which first letter of a mailbox's copy the other one should have come to by its age limit ([record.ages]).
	aging map[versus]aging
	// counted is what each member said last of the copies whose place it was asked for ([record.asksAbout]).
	counted map[peerID]map[string]lastCount
	// fresh is when a stream's lead was won, or a member of it was last away, this
	// one's own start included: for a lookEvery after, a copy may still be catching
	// up, its counts open.
	fresh map[string]time.Time
	// moved is when a consumer was given up that this member hasn't won since, and kept how many
	// of a stream's stayed at the last try, by the event that says so.
	moved map[consumer]time.Time
	kept  map[consumer]int
	// said is each other member's latest report, for what takes the whole group or
	// asks who is there, stores what each stores by its latest answer, and healths which
	// copies its server writes; held why a short
	// copy is not taken anew, and filling the ones that were and haven't been seen whole
	// since.
	said    map[peerID]report
	stores  map[peerID]store
	healths map[peerID]health
	held    map[string]string
	filling map[string]Short
	// aside is the old blocks that are kept ([Watch.SetAside]).
	aside []SetAside
	// halted is the short streams that take no writes, with whom each lacks, and unled since
	// when nobody has led one whose members are all there.
	halted map[string]lacks
	unled  map[string]time.Time
	// requests is what a person is, or soon will be, asked to restart for a mailbox ([record.wants]).
	requests map[string]request
	// known is the copies that were short when this member last ran, until they have been
	// compared again.
	known map[string]known
	// mending is since when the looks have found a mailbox's copy whole that was short
	// ([record.mends]).
	mending map[pair]time.Time
	// settled is how long the others have to have been up for a refill, and asked when the
	// one that judges whether to take a copy anew last asked them all.
	settled time.Duration
	asked   time.Time
}

// lacks is the members that a stream without a leader does without: away ones, ones whose
// servers switched their streams off, and ones whose servers no longer write its copy.
type lacks struct{ away, off, stopped []peerID }

// report is one member's copies, by stream, as they came in.
type report struct {
	at     time.Time
	copies map[string]streamCopy
	// before is them by the last answer of the server that it ran before this one.
	before map[string]streamCopy
	// asked is this member's own copies just before the question that this answers ([asking]). NOT THOSE BEFORE ANOTHER MEMBER'S:
	// what came or was read between the two questions would show as held, or as lacking.
	asked map[string]streamCopy
	// server is the id of the start of its server that made it, came when that one was first heard, began
	// when it began by its own word, starts how many of them in a row came after a crash ([inARow]), and since how
	// long it has answered every regular question.
	server             string
	came, began, since time.Time
	starts             int
	// stood is since when each copy has ended where it does.
	stood map[string]time.Time
	// off is whether that server has switched its streams off ([record.hearsOff]).
	off bool
}

// hears keeps what a member just reported.
func (r *record) hears(member peerID, server string, copies map[string]streamCopy, now time.Time) {
	r.heardLate(member, server)
	was, heard := r.said[member]
	if !slices.ContainsFunc(slices.Collect(maps.Values(r.said)), func(said report) bool { return now.Sub(said.at) < 2*lookEvery }) {
		r.cutOff = now // Nobody was heard for as long.
	}
	is := report{at: now, copies: copies, before: was.before, asked: r.before, server: server, came: was.came, began: was.began, starts: was.starts, since: now, stood: make(map[string]time.Time, len(copies))}
	if !heard || was.server != server {
		is.before, is.came, is.began, is.starts = was.copies, now, r.runs[member].began, 0
		if r.runs[member].crashed {
			if is.starts = 1; cmp.Or(is.began, is.came).Sub(cmp.Or(was.began, was.came)) < inARow {
				is.starts += was.starts
			}
		}
		r.startedAnew(member)
	}
	same := was.server == server && now.Sub(was.at) < 2*lookEvery
	if same {
		is.since = was.since
	} else if heard && was.server == server {
		r.doubts(member, func(string) bool { return false }) // It may have been cut off from the others too.
	}
	if heard && was.at.Before(r.cutOff) {
		r.apart(member)
	}
	for stream, c := range copies {
		is.stood[stream] = now
		if before, held := was.copies[stream]; same && held && before.last == c.last {
			is.stood[stream] = was.stood[stream]
		}
	}
	r.said[member] = is
}

// versus is a copy held against another member's.
type versus struct {
	pair
	against peerID
}

// proof is the first and the last look that found a copy whole, with none between that found it short. open is that of a mailbox's copy beside one that is in doubt itself ([record.vouches]), and past one from
// before that other copy's member came back from a crash or it was found short: it proves this copy, and says nothing of that
// one now.
type proof struct {
	since, last time.Time
	open, past  bool
}

// twice is whether they are far enough apart ([record.proves]), and stands whether they prove the copy whole too.
func (p proof) twice() bool  { return p.last.Sub(p.since) >= staysFor }
func (p proof) stands() bool { return p.twice() && !p.open }

// proves takes a look at the copy p names, v being what it says of that beside the copy of the member
// against, and is whether the copy counts as whole by it.
//
// AFTER A STOP THAT WASN'T CLEAN ONE WHOLE LOOK PROVES NOTHING: the server plays its log again, and
// cuts the copy some seconds later (staysFor). Two of them that far apart do, with none between that
// found it short, beside any other member's. HOWEVER MANY COME BETWEEN that can't tell: those are neither.
// THE SAME ENDS WHAT WAS FOUND OF A MAILBOX'S COPY, a refilled one too, and one of those is as after a clean
// stop once it was proven: a single look that finds it short is wrong too often to doubt it again ([closeFor]).
func (r *record) proves(p pair, against peerID, v verdict, now time.Time) bool {
	of := versus{p, against}
	crashed, mailbox := r.runs[p.member].unproven(p.stream), r.mailbox(p)
	// One of a stream that this member no longer writes is held against what it held itself ([record.remains]).
	_, alone := r.still[p.stream]
	open := mailbox && (against != r.self || !alone) && !r.vouches(of)
	switch {
	case mailbox && !r.doubted(of) || !mailbox && !crashed:
		return v.whole()
	case mailbox && !crashed && v.missing == 0 && r.onlyGlimpsed(p): // A look that finds the loss ends what was met before it.
		return v.whole() && !open
	}
	switch {
	case v.missing > 0:
		r.disproves(p)
	case v.sure():
		r.meetsAt(of, open, now)
	}
	return v.sure() && r.proofs[of.pair][of.against].stands()
}

// doubted is whether the copy of holds against another's may lack letters: it was found to, or its server
// started after a crash and it isn't proven whole beside that one yet.
func (r *record) doubted(of versus) bool {
	return r.told(of.pair) == copyLacking || r.keepsFromRefill(of) || r.seemsShort(of) || (r.runs[of.member].unproven(of.stream) || r.mendsBeside(of) || of.member == r.self && r.hasToMeet(of.stream)) && !r.proofs[of.pair][of.against].stands()
}

// mendsBeside is whether of is this member's own copy of a mailbox that was short, and the looks have begun to find
// nothing missing beside the other one ([record.mends]).
func (r *record) mendsBeside(of versus) bool {
	_, mending := r.mending[pair{of.stream, of.against}]
	return of.member == r.self && mending && r.own[of.stream].dropsOnAcks
}

// notes keeps is for of.
func (r *record) notes(of versus, is proof) {
	if r.proofs[of.pair] == nil {
		r.proofs[of.pair] = map[peerID]proof{}
	}
	r.proofs[of.pair][of.against] = is
}

// meetsAt notes that the two copies of names were found alike now. open is whether the other one can't vouch yet.
func (r *record) meetsAt(of versus, open bool, now time.Time) {
	is, seen := r.proofs[of.pair][of.against]
	if is.last = now; !seen {
		is = proof{since: now, last: now}
	}
	is.open = open
	r.notes(of, is)
}

// passes ends what one copy met of member's, which may hold less from now on. A proof stands, for that one copy.
func passes(by map[peerID]proof, member peerID) {
	if is, met := by[member]; is.stands() {
		is.past = true
		by[member] = is
	} else if met {
		delete(by, member)
	}
}

// disproves ends every proof of the copy p names, and what others met of it as long as that proves nothing.
func (r *record) disproves(p pair) {
	if p.member == r.self {
		r.unlikens(p.stream)
	}
	delete(r.proofs, p)
	for _, m := range r.groups[p.stream] {
		passes(r.proofs[pair{p.stream, m}], p.member)
	}
}

// unlikens forgets what the looks found of this member's copy of stream since it was made anew: it may lack by now what it had.
func (r *record) unlikens(stream string) {
	delete(r.likened, stream)
	maps.DeleteFunc(r.noMore, func(of pair, _ bool) bool { return of.stream == stream })
	for p, l := range r.lacked {
		if p.stream == stream {
			l.here = false
			r.lacked[p] = l
		}
	}
}

// mailbox is whether p names a copy of a stream that drops what was acknowledged.
func (r *record) mailbox(p pair) bool {
	return r.own[p.stream].dropsOnAcks || r.said[p.member].copies[p.stream].dropsOnAcks
}

// settling is whether member's server started after a crash, and so short a while ago that its copies
// are waited for. PAST settledFor NOBODY WAITS FOR ONE THAT NO LOOK COULD TELL OF: that can't be compared, as
// any other. The looks go on once a minute, and nothing holds it for more doubtful than before. One that was
// found to lack messages does so until it is proven whole.
func (r *record) settling(member peerID, now time.Time) bool {
	since := r.said[member].came
	if member == r.self {
		since = r.runs[member].began
	}
	return r.runs[member].crashed && now.Sub(since) < settledFor
}

// hearsOff keeps that member answers and has no streams on. nats-server switches them all off
// on a full volume, until it is started again: what it had on its disk then counts as no copy.
//
// A server of the cluster that runs no JetStream answers the same, and is left out: it is in
// no group and never was heard with its streams on. Kept, it would be waited for at each look
// once it is gone.
func (r *record) hearsOff(member peerID, server string, own map[string]streamCopy, now time.Time) {
	counted := func(copies map[string]streamCopy) bool {
		return slices.ContainsFunc(slices.Collect(maps.Values(copies)), func(c streamCopy) bool { return slices.Contains(c.members, member) })
	}
	_, heard := r.said[member]
	if !heard && !counted(own) && !slices.ContainsFunc(slices.Collect(maps.Values(r.said)), func(s report) bool { return counted(s.copies) }) {
		return
	}
	r.hears(member, server, nil, now)
	is := r.said[member]
	is.off = true
	r.said[member] = is
}

// away is whether member hasn't answered lately.
func (r *record) away(member peerID, now time.Time) bool {
	return now.Sub(r.said[member].at) > freshFor
}

// consumer names a consumer of a stream.
type consumer struct{ stream, name string }

func newRecord(self string) *record {
	return &record{arrivals: map[pair]arrival{}, waits: map[peerID]waiting{}, servers: map[peerID]heardOf{}, undecided: map[pair]undecidedLook{}, giving: map[string]peerID{},
		self: idOf(self), names: names{idOf(self): self}, runs: map[peerID]run{}, noted: map[string]string{}, sole: map[string]time.Time{}, proofs: map[pair]map[peerID]proof{}, untold: map[versus]time.Time{}, closer: map[versus]closeLook{}, fewer: map[versus]fewer{}, aging: map[versus]aging{}, rest: map[versus]time.Time{}, closerAsked: map[peerID]question{}, mustMeet: map[string]bool{}, trusted: map[string]bool{}, awaited: map[string]map[peerID]bool{}, counted: map[peerID]map[string]lastCount{}, differs: map[pair]difference{}, parted: map[pair]parting{}, likened: map[string]*likened{}, noMore: map[pair]bool{}, strayed: map[string]time.Time{}, shorter: map[pair]difference{}, handed: map[pair]handed{}, asks: map[string]int{}, lagged: map[string]bool{},
		groups: map[string][]peerID{}, counts: map[string][]peerID{}, besideDoubt: map[pair]bool{}, arrived: map[pair]bool{}, heard: map[pair]bool{}, fresh: map[string]time.Time{},
		judged: map[pair]bool{}, full: map[string]map[peerID]fullness{}, lacked: map[pair]lack{}, cut: map[pair]cut{}, met: map[string]bool{}, led: map[string]*led{}, still: map[string]time.Time{}, glimpsed: map[pair]glimpse{}, shown: map[versus]shown{}, moved: map[consumer]time.Time{}, kept: map[consumer]int{}, said: map[peerID]report{}, stores: map[peerID]store{}, healths: map[peerID]health{}, held: map[string]string{},
		filling: map[string]Short{}, halted: map[string]lacks{}, unled: map[string]time.Time{}, requests: map[string]request{},
		known: map[string]known{}, mending: map[pair]time.Time{}, settled: settledFor}
}

// handOver is a lead to give up, to the member called to.
type handOver struct {
	pair
	to                  string
	own, other, missing uint64
}

// look takes one other member's answer against this member's own copies: the
// leads to hand to it, and whether to ask it again at once.
func (r *record) look(own, others map[string]streamCopy, now time.Time) (hand []handOver, again bool) {
	r.forget(own)
	clear(r.groups)
	r.own = own
	r.standsStill(own, false, now)
	r.givesUp(now) // What this look finds is for the next one to tell.
	r.forgetsGlimpsed(now)
	defer func() {
		r.weigh(others, r.before, now)
		r.remains(others, now)
		r.outlived(now)
		r.untolds(now)
		r.startsMet(own, now)
		r.newLeads(own, now)
	}()
	for stream, mine := range own {
		r.groups[stream] = mine.members
		r.comes(stream, mine)
		theirs := others[stream]
		p := pair{stream, theirs.member}
		v := compare(mine, r.before[stream], theirs).asAsked(mine, r.ages(versus{pair{stream, r.self}, p.member}, r.before[stream], theirs), theirs)
		if !v.compared {
			// Not known is not whole: a difference already found stands. But not one that a
			// copy which stands still now may have shown for that alone. ONE SEEN FOR HALF A
			// MINUTE IS NONE OF THAT, since a server tells of a stop within seconds, and no
			// later look could find it: a person is told of it at once.
			d, found := r.differs[p]
			_, tell := d.told()
			switch {
			case !found || theirs.writes != writingStopped || tell && !d.unsure:
			case d.unsure || d.last.Sub(d.since) < lookEvery/2:
				delete(r.differs, p)
			default:
				d.known = d.since
				r.differs[p] = d
				r.weighAnew(stream)
			}
			continue
		}
		switch other := beside(theirs, mine, r.before[stream]); {
		case v.missing > 0:
			r.parts(p, r.self, now)
		case other.missing > 0:
			r.parts(p, p.member, now)
		case other.whole():
			delete(r.shorter, p)
		}
		if !v.unsure {
			r.heard[p] = true
			r.judged[p] = r.judged[p] || !v.open
		}
		if !v.open {
			delete(r.undecided, p)
		}
		switch {
		case v.undecided:
			r.leavesNoted(p, now)
			r.wonders(p, now)
			continue
		case v.open:
			if mine.leads && r.asks[stream] > 0 {
				r.asks[stream]--
				r.lagged[stream] = r.lagged[stream] || v.lags
				again = true
			}
			continue
		case v.missing == 0 && v.unsure:
			continue
		case v.missing == 0:
			if r.mends(p, mine.dropsOnAcks, now) {
				delete(r.differs, p)
				r.compared(stream, p.member, mine.members)
			}
			continue
		}
		hand = append(hand, r.handsOver(p, v, r.finds(p, v, mine, theirs, now), mine, theirs, now)...)
	}
	for stream, theirs := range others {
		// Counted in the group and not reported yet: this server is still starting.
		if _, held := own[stream]; !held && slices.Contains(theirs.members, r.self) {
			r.groups[stream] = theirs.members
		}
	}
	return hand, again
}

// handsOver is the lead of p's stream where it goes to p's member now, for the lack v that is noted as d.
//
// WHAT ONE MEMBER HAS DROPPED AND THE OTHER NOT YET LOOKS LOST TOO, and the more a look sees or the
// more there are, the more of that. So what none found before moves a lead from the second one on. What a look finds rests on an own
// count read after the other's answer came in, or on two looks a second apart that only the one before it told of; what a closer
// answer finds rests on the count before its question, for an answer whose log had come as far.
func (r *record) handsOver(p pair, v verdict, d difference, mine, theirs streamCopy, now time.Time) []handOver {
	more := (v.hidden || r.lagged[p.stream]) && d.known.IsZero()
	if !mine.leads || (v.settles && !d.stands()) || (more && !d.lasts()) {
		return nil
	}
	last := r.handed[p]
	if last.holds(theirs.server, now) {
		return nil
	}
	r.handed[p] = last.again(theirs.server, now)
	return []handOver{{p, r.names.of(p.member), mine.msgs, theirs.msgs, v.missing}}
}

// finds notes that a look at now found this member's own copy, mine, to lack what v says beside p's, other, and is that difference.
func (r *record) finds(p pair, v verdict, mine, other streamCopy, now time.Time) difference {
	delete(r.mending, p)
	d, found := r.differs[p]
	_, told := d.told()
	if !found || d.since.After(d.last) || (!d.stands() && now.Sub(d.latest()) > maxUnseen) {
		d.since, d.unsure = now, true
	}
	// A LOSS UNTIL THE OTHER SAYS THAT ITS COPY STANDS STILL: waiting for its word would
	// leave a short copy the lead for as long as a whole fleet takes to start.
	d.last, d.missing, d.past, d.unsure = now, v.missing, max(mine.last, other.last), d.unsure && v.unsure
	d = r.foundShort(p, d, told)
	if !v.unsure {
		r.compared(p.stream, p.member, mine.members)
	}
	return d
}

// foundShort notes d, that this member's own copy is short beside the one p names. told is whether a person was told of it before.
func (r *record) foundShort(p pair, d difference, told bool) difference {
	if k, was := r.known[p.stream]; was {
		d.known = k.Since // The restart in between made nothing whole.
	}
	r.differs[p] = d
	if _, tell := d.told(); tell && !told {
		r.disproves(pair{p.stream, r.self})
		r.weighAnew(p.stream)
	}
	return d
}

// fullest is who holds the most of stream as far as is known, and whether this member's copy
// is short of it: of a mailbox only once that stands, as any two copies of one differ now and then.
// Nobody is named where only the files tell that.
func (r *record) fullest(stream string) (member peerID, short bool) {
	most := uint64(0)
	for p, d := range r.differs {
		if _, tell := d.told(); p.stream == stream && (tell || !r.own[stream].dropsOnAcks) && (member == "" || d.missing > most || d.missing == most && p.member < member) {
			member, most = p.member, d.missing
		}
	}
	if member != "" {
		return member, true
	}
	if s, filling := r.filling[stream]; filling {
		return s.member, true
	}
	if k, known := r.known[stream]; known {
		return k.Member, true
	}
	return r.self, false
}

// weigh notes how full the copies are that one member just reported, against the fullest one
// there is now: that of the member this one's is short of, or this one's. Where that member is
// away or no longer writes it, a copy no fuller than the short one here isn't whole any more.
//
// before is this member's copies as they were when it was asked.
func (r *record) weigh(theirs, before map[string]streamCopy, now time.Time) {
	for stream, c := range theirs {
		member, short := r.fullest(stream)
		mine, held := r.own[stream]
		if !held && !short {
			continue
		}
		r.itself(stream, mine, before[stream], c, now)
		p, fullest := pair{stream, c.member}, r.said[member].copies[stream]
		if d := r.differs[p]; d.last.Equal(now) && !d.unsure {
			if _, tell := d.told(); tell || !c.dropsOnAcks {
				delete(r.cut, p) // By this very look it holds more than the one here.
			}
		}
		if witness := r.witness(stream, c.member, now); witness != member {
			member, fullest = witness, r.said[witness].copies[stream]
		}
		switch {
		case member == r.self:
			r.weighs(p, c, mine, before[stream], now)
		case c.member == member:
			r.weighs(p, c, c, c, now)
		case !r.away(member, now) && fullest.writes != writingStopped:
			was := fullest
			if closer := r.counted[member][stream]; c.meets(closer.streamCopy) { // The regular looks ask for no places.
				was = closer.streamCopy
			}
			r.weighs(p, c, fullest, was, now)
		case r.full[stream][c.member] == copyWhole && judge(r.own[stream], c) == verdict{compared: true}:
			r.weighed(p, copyUnseen, lack{}) // No fuller than a short one now.
		default:
			r.weighs(p, c, streamCopy{}, streamCopy{}, now)
		}
		r.hasCome(p, c, before[stream], beside(c, mine, before[stream]))
		r.vouched(stream)
	}
}

// weighs notes how full c, the copy p names, is held against the fullest one, before being an
// earlier look at that one.
//
// A MAILBOX'S COPY IN DOUBT IS FOUND SHORT BY THE LOG ALONE, once two askings showed it ([record.looksCloser]). Should a whole one be found so all
// the same, that ends once the two met twice ([record.refuted]). Until then it holds this member's stop up, but no copy is given away for it: a
// member makes only its own anew, by what it found of that one.
func (r *record) weighs(p pair, c, fullest, before streamCopy, now time.Time) {
	v, was := beside(c, fullest, before), r.told(p)
	_, looked := r.full[p.stream][p.member]
	of := versus{p, fullest.member}
	doubt := v.compared && r.inDoubt(of, c)
	if doubt {
		v.more = judge(fullest, c).missing > 0
		if first, then := before, fullest; p.member != fullest.member {
			if closer, asked := r.counted[fullest.member][p.stream]; asked { // The regular looks ask for no places.
				first, then = closer.streamCopy, closer.streamCopy // May be the one of the asking before: a copy behind one entry doesn't change.
			}
			v.by = r.ages(of, c, then).lacks(first, then)
		}
		var over bool
		if v, _, over = r.looksCloser(of, v, now); !over {
			return
		}
	}
	is, looks := c.fullness(v, was), v
	switch {
	case doubt && v.missing > 0:
		is = copyLacking
	case was == copyLacking && is != copyStopped && v.missing == 0:
		is, looks = copyLacking, verdict{}
		if doubt && v.whole() || !doubt && (r.madeUp(p, c, fullest) || r.madeUp(p, c, before)) {
			is, looks = copyWhole, verdict{compared: true}
		}
	}
	if proven := r.proves(p, fullest.member, looks, now); is == copyWhole && looks.whole() && !proven {
		is = copyUnseen
		if was == copyLacking || was == copyWhole && fullest.member == p.member { // That none is fuller is no news of it.
			is = was
		}
	}
	if doubt && is == copyLacking && r.refuted(p) {
		is = copyUnseen // Not whole: this member's own may lack the same, as it vouches for none yet.
	}
	seen, glimpsed := r.glimpsed[p]
	if r.weighed(p, is, lackOf(v, c, fullest)); glimpsed && is == copyLacking && v.missing == 0 {
		r.glimpsed[p] = seen // A look that can't tell makes no find of it.
	}
	if l, short := r.lacked[p]; short && v.more && l.Beside == fullest.member {
		l.Unlikely = true
		r.lacked[p] = l
	}
	if _, noted := r.cut[pair{p.stream, fullest.member}]; is == copyLacking || is == copyWhole && looks.whole() && fullest.member != p.member && !noted && !r.mailbox(p) {
		delete(r.cut, p)
	}
	if _, noted := r.cut[p]; is == copyWhole && was != copyWhole && !noted && r.mailbox(p) && (looked || !r.met[p.stream] || r.besideDoubt[p]) && !r.metEnough(p.stream, p.member) {
		r.cut[p] = cut{held: c, once: true}
	}
	if !doubt && r.mayBeCut(p) && v.level && v.sure() && fullest.member != p.member {
		r.meets(of, now)
	}
}

// madeUp is whether c, a copy that lacked messages when a look could last tell, has them now:
// it holds as many as the fullest one did at the look other, and goes as far.
//
// OTHER MAY BE AN EARLIER LOOK, since where messages are always written none finds both at the
// same end, and a refilled copy would go on being called short. But then FEWER WERE WRITTEN SINCE
// THAN IT STILL LACKS, had nobody filled it: as many would make up for the loss by themselves.
func (r *record) madeUp(p pair, c, other streamCopy) bool {
	v := judge(c, other)
	return v.compared && !v.unsure && !v.open && v.missing == 0 && (c.last <= other.last || c.last-other.last < r.lacked[p].left(other))
}

// told is how full the copy p names was when a look could last tell. One that lacked messages
// before it stood still lacks them once it is written again: the start fills nothing by itself.
func (r *record) told(p pair) fullness {
	is := r.full[p.stream][p.member]
	if is == copyStopped && r.lacked[p].Missing > 0 {
		return copyLacking
	}
	return is
}

// weighed notes how full the copy p names is, and what it lacks. One that is short, and lacks
// nothing by a look that can't tell, lacks what it did, as does one that stands still.
func (r *record) weighed(p pair, is fullness, lacks lack) {
	if r.full[p.stream] == nil {
		r.full[p.stream] = map[peerID]fullness{}
	}
	r.full[p.stream][p.member] = is
	if !r.glimpsed[p].over || is == copyLacking {
		delete(r.glimpsed, p)
	}
	if is == copyLacking {
		r.unshows(p)
	}
	switch {
	case is != copyLacking && is != copyStopped:
		delete(r.lacked, p)
	case lacks.Missing > 0:
		lacks.here = lacks.Beside == r.self
		r.lacked[p] = lacks
	}
}

// weighAnew judges every copy of stream reported in this run once more, now that this member's
// own, which they were held against, turns out to be short.
func (r *record) weighAnew(stream string) {
	member, _ := r.fullest(stream)
	for other, said := range r.said {
		if c, holds := said.copies[stream]; holds && other != member && r.full[stream] != nil {
			p, fullest := pair{stream, other}, r.said[member].copies[stream]
			if r.inDoubt(versus{p, member}, c) { // By the looks from here on, but one that lacks messages still does.
				if r.disproves(p); r.told(p) == copyWhole {
					r.weighed(p, copyUnseen, lack{})
				}
				continue
			}
			v := judge(c, fullest)
			is := c.fullness(v, copyUnseen)
			if proven := r.proves(p, member, v, said.at); is == copyWhole && !proven {
				is = copyUnseen
			}
			r.weighed(p, is, lackOf(v, c, fullest))
		}
	}
}

// mends is whether a copy that was short is whole again, now that a look at p found
// nothing missing.
//
// A MAILBOX'S HAS TO BE FOR lookEvery, as it has to be short for that long. Measured with a
// file lost and entries in its raft log: four starts of eight looked whole a second later,
// and all eight were short in the end. Inferred: the log is played again, its letters first
// and their acknowledgements after them. Until then the alarm stands, and a difference that
// didn't stand yet begins anew: looks between two acknowledgements move no lead, however many. AND THE TWO HAVE TO MEET TWICE, for
// these looks go by the counts alone. THE OTHER NEEDN'T VOUCH FOR THAT: it may not before it met every copy, this one too, and each would
// wait for the other. But then this one has to meet them all itself before it counts as whole. ANY OTHER COPY'S HAS TO BE FOR staysFor,
// where this member's own server started after a crash.
func (r *record) mends(p pair, mailbox bool, now time.Time) bool {
	d, found := r.differs[p]
	stays := time.Duration(0)
	if _, known := r.known[p.stream]; known || d.stands() || !d.known.IsZero() {
		switch {
		case mailbox:
			stays = lookEvery
		case r.runs[r.self].crashed:
			stays = staysFor
		}
	}
	if stays > 0 {
		if found && !d.stands() {
			d.since = now // Past last, which the next one goes by.
			r.differs[p] = d
		}
		since, seen := r.mending[p]
		if !seen {
			r.mending[p] = now
		}
		met := r.proofs[pair{p.stream, r.self}][p.member]
		if !seen || now.Sub(since) < stays || mailbox && !met.twice() {
			return false
		}
		if mailbox && !met.stands() && r.met[p.stream] {
			r.unmeets(p.stream)
		}
	} else if !d.near.last.IsZero() && now.Sub(d.near.last) <= nearFor {
		d.since = now // A closer look says more than one asking, and only another one ends what it found ([record.nears]).
		r.differs[p] = d
		return false
	}
	delete(r.mending, p)
	return true
}

// remade is whether c is of a stream made anew since one of its name in group was made at created. ONLY BOTH TELL THAT. The group
// alone gets a new name where one of two copies is refilled, as the stream has a single one for a moment. The time alone
// changes at the member that took a restore in: it tells the snapshot's until its next start. Where that snapshot is of
// the very stream it had, it tells no other one until then, and a copy noted as short counts as that until it is compared.
// So created decides nothing alone, and is told to nobody outside this package (ADR-0083).
func (c streamCopy) remade(group string, created time.Time) bool {
	return c.group != group && !c.created.Equal(created)
}

// forget drops what was found of a stream this member no longer holds, or
// against a server its group no longer counts. A STREAM MADE ANEW UNDER ITS NAME KEEPS NOTHING of
// the old one, nor what the last run noted of that: its whole copy would be called short by the old one's
// difference, and the next passing one could have it let go. A refill of the old one doesn't stand in its way
// either ([refusal], [mender.takeAnew]).
func (r *record) forget(own map[string]streamCopy) {
	anew := func(stream string) bool {
		is, held := own[stream]
		was, before := r.own[stream]
		k, noted := r.known[stream]
		return held && (before && is.remade(was.group, was.created) || noted && is.remade(k.Group, k.Created))
	}
	gone := func(stream string) bool { _, held := own[stream]; return !held || anew(stream) }
	for stream, is := range own {
		if was, before := r.own[stream]; before && !anew(stream) && r.wasWhole(stream, was) {
			r.noted[stream] = is.group // A group has another name once its copies were one.
		}
	}
	r.drop(gone)
	maps.DeleteFunc(r.full, func(stream string, _ map[peerID]fullness) bool {
		is, held := own[stream]
		was, before := r.own[stream]
		_, short := r.fullest(stream)
		return !held && !short || anew(stream) || held && before && is.group != was.group // A new group has other copies of the same stream.
	})
	maps.DeleteFunc(r.lacked, func(p pair, _ lack) bool { return r.full[p.stream] == nil })
	maps.DeleteFunc(r.cut, func(p pair, _ cut) bool { return r.full[p.stream] == nil })
	maps.DeleteFunc(r.glimpsed, func(p pair, _ glimpse) bool { return r.full[p.stream] == nil })
	maps.DeleteFunc(r.shown, func(of versus, _ shown) bool { return gone(of.stream) })
	maps.DeleteFunc(r.met, func(stream string, _ bool) bool { return gone(stream) })
	maps.DeleteFunc(r.trusted, func(stream string, _ bool) bool { return gone(stream) })
	// WHILE IT IS REFILLED, its group goes on as it was: the others' copies aren't new to it afterwards, but for one that was before.
	left := func(stream string) bool {
		_, filling := r.filling[stream]
		return gone(stream) && (!filling || anew(stream))
	}
	maps.DeleteFunc(r.counts, func(stream string, _ []peerID) bool { return left(stream) })
	maps.DeleteFunc(r.besideDoubt, func(p pair, _ bool) bool {
		return gone(p.stream) || !slices.Contains(r.counts[p.stream], p.member) || r.metEnough(p.stream, p.member) // It holds for that copy until it met one.
	})
	maps.DeleteFunc(r.arrived, func(p pair, _ bool) bool { return left(p.stream) || !slices.Contains(r.counts[p.stream], p.member) })
	maps.DeleteFunc(r.arrivals, func(p pair, _ arrival) bool { return !r.arrived[p] })
	// NOT WHERE IT ISN'T LISTED FOR A LOOK, or it would come back trusted.
	maps.DeleteFunc(r.mustMeet, func(stream string, _ bool) bool { return anew(stream) })
	maps.DeleteFunc(r.awaited, func(stream string, _ map[peerID]bool) bool { return anew(stream) })
	maps.DeleteFunc(r.proofs, func(p pair, _ map[peerID]proof) bool { return r.full[p.stream] == nil })
	maps.DeleteFunc(r.closer, func(of versus, _ closeLook) bool { return gone(of.stream) })
	maps.DeleteFunc(r.rest, func(of versus, _ time.Time) bool { return gone(of.stream) })
	maps.DeleteFunc(r.fewer, func(of versus, _ fewer) bool { return gone(of.stream) })
	maps.DeleteFunc(r.aging, func(of versus, _ aging) bool { return gone(of.stream) })
	maps.DeleteFunc(r.untold, func(of versus, _ time.Time) bool { return gone(of.stream) })
	maps.DeleteFunc(r.differs, func(p pair, _ difference) bool {
		mine := own[p.stream]
		return !mine.unnamed() && !slices.Contains(mine.members, p.member) // While its log is closed this member can't name them.
	})
	maps.DeleteFunc(r.known, func(stream string, _ known) bool { return anew(stream) }) // Last: anew goes by it.
}

// drop forgets what was found of the copies gone names.
func (r *record) drop(gone func(stream string) bool) {
	maps.DeleteFunc(r.differs, func(p pair, _ difference) bool { return gone(p.stream) })
	maps.DeleteFunc(r.parted, func(p pair, _ parting) bool { return gone(p.stream) })
	maps.DeleteFunc(r.noMore, func(p pair, _ bool) bool { return gone(p.stream) })
	maps.DeleteFunc(r.likened, func(stream string, _ *likened) bool { return gone(stream) })
	maps.DeleteFunc(r.undecided, func(p pair, _ undecidedLook) bool { return gone(p.stream) })
	maps.DeleteFunc(r.strayed, func(stream string, _ time.Time) bool { return gone(stream) })
	maps.DeleteFunc(r.shorter, func(p pair, _ difference) bool { return gone(p.stream) })
	maps.DeleteFunc(r.handed, func(p pair, _ handed) bool { return gone(p.stream) })
	maps.DeleteFunc(r.judged, func(p pair, _ bool) bool { return gone(p.stream) })
	maps.DeleteFunc(r.led, func(stream string, _ *led) bool { return gone(stream) })
	maps.DeleteFunc(r.mending, func(p pair, _ time.Time) bool { return gone(p.stream) })
	maps.DeleteFunc(r.asks, func(stream string, _ int) bool { return gone(stream) })
	maps.DeleteFunc(r.fresh, func(stream string, _ time.Time) bool { return gone(stream) })
	maps.DeleteFunc(r.held, func(stream string, _ string) bool { return gone(stream) })
	maps.DeleteFunc(r.requests, func(stream string, _ request) bool { return gone(stream) })
	maps.DeleteFunc(r.kept, func(c consumer, _ int) bool { return gone(c.stream) })
}

// shortHere is whether this member's copy of stream has been short for a minute.
func (r *record) shortHere(stream string) bool {
	for p, d := range r.differs {
		if p.stream == stream && d.stands() {
			return true
		}
	}
	return false
}

// leaves is the streams of own that this member no longer writes and member does, by the copies
// it just reported: their consumers get nothing new here. NOT TO A COPY THAT LACKS MESSAGES,
// which steps over them for good, where waiting here loses none. anywhere is a member whose server
// chooses who gets them ([Watch.handOverConsumers]), so nobody who could may lack any.
func (r *record) leaves(member peerID, own, theirs map[string]streamCopy, anywhere bool, now time.Time) (streams []string) {
	for stream, mine := range own {
		c := theirs[stream]
		if mine.writes != writingStopped || c.writes != writingOn || c.group != mine.group || r.lacksSome(stream, member, now) {
			continue
		}
		if anywhere && slices.ContainsFunc(mine.members, func(other peerID) bool { return !r.away(other, now) && r.lacksSome(stream, other, now) }) {
			continue
		}
		streams = append(streams, stream)
	}
	slices.Sort(streams)
	return streams
}

// lacksSome is whether member's copy of stream is shown to lack messages, or is a mailbox's in doubt, which may lack some though no
// count shows it. THAT ONE WAITS ONLY WHILE ANOTHER WOULD GET WHAT IT DOESN'T: one in no doubt that is there, is written and isn't
// shown to lack any. AND FOR settledFor AT MOST since this member's own stands still, as for any that crashed: that one meets no other
// any more, so nothing ends the doubt for certain, and what comes meanwhile is read by nobody.
func (r *record) lacksSome(stream string, member peerID, now time.Time) bool {
	c := r.said[member].copies[stream]
	short := r.shownShort(stream, member, now)
	since, stands := r.still[stream]
	if short || !c.dropsOnAcks || stands && now.Sub(since) >= settledFor || r.doubtOf(stream, member) == doubtNone {
		return short
	}
	for other, said := range r.said {
		is := said.copies[stream]
		if is.writes == writingOn && is.group == c.group && slices.Contains(c.members, other) && !r.away(other, now) &&
			r.doubtOf(stream, other) == doubtNone && !r.shownShort(stream, other, now) {
			return true
		}
	}
	return false
}

// shownShort is whether member's copy of stream lacks messages by the last look that could tell or
// by what another one shows now: where this member's own stands still, nothing else compares them.
func (r *record) shownShort(stream string, member peerID, now time.Time) bool {
	c := r.said[member].copies[stream]
	for other, said := range r.said {
		if !r.away(other, now) && judge(c, said.copies[stream]).missing > 0 {
			return true
		}
	}
	return r.told(pair{stream, member}) == copyLacking
}

// unlisted is the members whose servers no longer wrote their list of streams when last heard. One
// that has switched its streams off since refuses nothing any more (internal/brokerleave).
func (r *record) unlisted() (members []peerID) {
	for member, h := range r.healths {
		if said := r.said[member]; h.list && h.server == said.server && !said.off {
			members = append(members, member)
		}
	}
	slices.Sort(members)
	return members
}

// refusing is those of them that answer, and so refuse every change of a group.
func (r *record) refusing(now time.Time) []peerID {
	return slices.DeleteFunc(r.unlisted(), func(member peerID) bool { return r.away(member, now) })
}

// alone is whether member, whose copy of stream is no longer written, may be the only one that
// holds it whole: this one's doesn't show that it holds as much, and no other whole one does.
func (r *record) alone(stream string, member peerID, now time.Time) bool {
	_, short := r.fullest(stream)
	return (short || !r.judged[pair{stream, member}]) && r.copyFirst(stream, member, now)
}

// giveUp is the streams whose consumers this member may not lead: the look at now
// found its copy short. One look does, on a mailbox too.
func (r *record) giveUp(now time.Time) (streams []string) {
	for p, d := range r.differs {
		if d.last.Equal(now) {
			streams = append(streams, p.stream)
		}
	}
	slices.Sort(streams)
	return streams
}

// moves is which of the consumers led on stream are given up at now: all but those
// whose election is under way already ([consumersEvery]).
func (r *record) moves(stream string, led []string, now time.Time) (names []string) {
	maps.DeleteFunc(r.moved, func(_ consumer, at time.Time) bool { return now.Sub(at) >= consumersEvery })
	for _, name := range led {
		c := consumer{stream, name}
		if _, moved := r.moved[c]; !moved {
			r.moved[c] = now
			names = append(names, name)
		}
	}
	return names
}

// suspect is whether this member's copy of stream is known to be short or to stand still, or
// may be short and asking can tell: no look has held it yet, or a member that is there was
// never compared with it. One that is away, or has its streams off, can't tell, its consumers
// are won by the hundred just then, and everyone is asked when it is back ([Watch.announced]).
func (r *record) suspect(stream string, now time.Time) bool {
	members, held := r.groups[stream]
	return !held || r.own[stream].writes == writingStopped || slices.ContainsFunc(members, func(member peerID) bool {
		p := pair{stream, member}
		if _, short := r.differs[p]; short {
			return true
		}
		said, there := r.said[member]
		return member != r.self && !r.judged[p] && there && !said.off && now.Sub(said.at) < maxUnseen
	})
}

// elected takes a stream's election.
func (r *record) elected(stream string, leader peerID, now time.Time) {
	if leader == r.self {
		r.asks[stream], r.fresh[stream] = electionAsks, now
		return
	}
	p := pair{stream, leader}
	if h, ok := r.handed[p]; ok {
		h.took = true
		r.handed[p] = h
	}
}

// unheard is whether a stream held here has a member whose copy was not compared
// since everyone was last asked: that member, or any where none is named. Of every
// stream, not of the led ones alone: a short copy that leads nothing still leads
// consumers, and waits for its refill. Where none is named, also whether a copy that a new
// leader may have cut down is still to be met.
func (r *record) unheard(member peerID, now time.Time) bool {
	found := member == "" && r.leadsPend()
	for stream, members := range r.groups {
		for _, m := range members {
			if m != r.self && (member == "" || m == member) && !r.heard[pair{stream, m}] {
				r.fresh[stream], found = now, true
			}
		}
	}
	return found
}

// unsettled is whether the next look can't wait for lookEvery: a copy here is short,
// and may be elected or lead a consumer at any time, or a stream is fresh.
func (r *record) unsettled(now time.Time) bool {
	for _, d := range r.differs {
		if now.Sub(d.latest()) < lookEvery {
			return true
		}
	}
	for _, is := range r.undecided {
		if now.Sub(is.last) < lookEvery {
			return true
		}
	}
	for stream := range r.groups {
		if at, ok := r.fresh[stream]; ok && now.Sub(at) < lookEvery {
			return true
		}
	}
	for p := range r.arrived { // Who wants to stop waits for it.
		if now.Sub(r.said[p.member].at) < lookEvery {
			return true
		}
	}
	return false
}

// standing is what stands, by stream, but for the copies being filled.
func (r *record) standing() map[string]Short {
	worst := map[string]Short{}
	for p, d := range r.differs {
		since, tell := d.told()
		if !tell {
			continue
		}
		at, ok := worst[p.stream]
		if !ok || d.missing > at.Missing || (d.missing == at.Missing && p.member < at.member) {
			s := Short{Stream: p.stream, member: p.member, Missing: d.missing, Since: since}
			if why := r.held[p.stream]; why != "" {
				s.Refill = "not refilled: " + why
			}
			worst[p.stream] = s
		}
	}
	for stream, k := range r.known {
		if _, found := worst[stream]; !found {
			s := k.short()
			if why := r.held[stream]; why != "" {
				s.Refill = "not refilled: " + why
			}
			worst[stream] = s
		}
	}
	return worst
}

// lacking is what stands, by stream, the copies being filled among them.
func (r *record) lacking() map[string]Short {
	out := r.standing()
	maps.Copy(out, r.filling)
	return out
}

// short is every copy to raise the alarm for at now, one entry a stream, by name.
func (r *record) short(now time.Time) []Short {
	worst := r.lacking()
	out := make([]Short, 0, len(worst))
	for _, s := range worst {
		if s.member != "" {
			s.Member = r.names.of(s.member)
		}
		for member, c := range r.full[s.Stream] {
			if c == copyWhole && (member == s.member || r.covers(s.Stream, member, s.member, now)) {
				s.Whole = append(s.Whole, r.names.of(member))
			}
		}
		slices.Sort(s.Whole)
		if len(s.Whole) == 0 {
			s.Alike = r.alike(pair{s.Stream, s.member})
		}
		s.Halt = r.halt(s.Stream, now)
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Short) int { return strings.Compare(a.Stream, b.Stream) })
	return out
}

// alike is whose copies met the one p names twice, and p's member before them, or nobody where there is none.
func (r *record) alike(p pair) (members []string) {
	for _, m := range r.groups[p.stream] {
		of := pair{p.stream, m}
		if m != r.self && m != p.member && !r.lacks(p.stream, m) && (r.proofs[of][p.member].twice() || r.proofs[p][m].twice()) {
			members = append(members, r.names.of(m))
		}
	}
	if len(members) == 0 {
		return nil
	}
	slices.Sort(members)
	return append([]string{r.names.of(p.member)}, members...)
}

// halt is how the sentence goes on that says stream takes no writes: why, and what to do. The
// store of a member that may be the only one to hold it whole is copied before that one starts.
func (r *record) halt(stream string, now time.Time) string {
	without, halted := r.halted[stream]
	if !halted {
		return ""
	}
	toCopy := func(members []peerID) (first []words.Said) {
		for _, member := range members {
			if member != r.self && r.copyFirst(stream, member, now) {
				first = append(first, r.names.said(member))
			}
		}
		return first
	}
	if len(without.away)+len(without.off)+len(without.stopped) == 0 {
		says := ": restart the member that raises stream_writes_stopped, once its volume is well"
		if first := toCopy(r.groups[stream]); len(first) > 0 {
			says += " (if that is " + words.Or(first) + ", copy its stream.store_dir first, while it runs: crewlet fleet restart then says when to force it)"
		}
		return says
	}
	says, next := "", ": "
	if away := without.away; len(away) > 0 {
		said := make([]words.Said, len(away))
		for i, member := range away {
			said[i] = r.names.said(member)
		}
		says = " while " + words.And(said) + " can't be reached: "
		switch first := toCopy(away); {
		case len(away) == 1:
			start, _ := again(len(first) > 0)
			says += start
		case len(first) == 0:
			says += "start them"
		case len(first) == len(away):
			says += "copy the stream.store_dir of each, then start them"
		default:
			says += "copy the stream.store_dir of " + words.And(first) + ", then start them"
		}
		next = "; "
	}
	restarts := func(members []peerID, why string) {
		for _, member := range members {
			_, restart := again(r.copyFirst(stream, member, now))
			says += next + "the broker of " + string(r.names.said(member)) + why + restart
			next = "; "
		}
	}
	restarts(without.off, " switched its streams off: ")
	restarts(without.stopped, notWritten)
	return says
}

// copyFirst is whether member's store is to be copied before it starts again ([copyFirst]).
func (r *record) copyFirst(stream string, member peerID, now time.Time) bool {
	fullest, short := r.fullest(stream)
	doubted := r.lacked[pair{stream, member}].Unlikely || short && fullest == member
	return copyFirst(member, r.full[stream], doubted, func(other peerID) bool { return r.covers(stream, other, member, now) })
}

// covers is whether other, whose copy is whole, holds what member's holds too ([record.goesAsFar]).
func (r *record) covers(stream string, other, member peerID, now time.Time) bool {
	return r.goesAsFar(stream, other, r.said[member].copies[stream].last, now)
}

// goesAsFar is whether member's copy went through the message last when it was last seen, or is behind
// for a moment only, as any two are that take writes. One whose server switched its streams off shows none.
func (r *record) goesAsFar(stream string, member peerID, last uint64, now time.Time) bool {
	said := r.said[member]
	c, holds := said.copies[stream]
	takesOn := !r.away(member, now) && now.Sub(said.since) >= r.settled && now.Sub(said.stood[stream]) < lookEvery
	return holds && (takesOn || c.last >= last)
}
