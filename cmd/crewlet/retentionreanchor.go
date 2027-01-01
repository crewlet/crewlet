package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// reanchorRequestTimeout is how long `crewlet retention reanchor` waits for the
// node's answer to the transition itself.
//
// SIX MINUTES. Once its generation record is appended, a reanchor finishes on
// the node's own budget (the broker's bring-up budget, five minutes on a
// clustered one): it deletes and creates a replicated consumer, each a raft
// round trip. The extra minute covers what it reads before the append. At the
// ten seconds other calls get, a slow metadata group reported the transition
// failed while the node went on; and the node ran it on the request's context,
// so a cancellation stopped it halfway, generation open on the log, nothing
// committed.
const reanchorRequestTimeout = 6 * time.Minute

// retentionReanchor is `crewlet retention reanchor`.
func retentionReanchor(environ config.Source, args []string, stdout, stderr io.Writer) error {
	var stream, confirm *string
	var force, discard *bool
	client, err := nodeClientFor(environ, args, "retention reanchor", stderr,
		func(fs *flag.FlagSet) {
			stream = fs.String("stream", "", "which log was recreated; required")
			confirm = fs.String("confirm", "",
				"the live stream's own created_at, which this verb prints when "+
					"it is omitted")
			force = fs.Bool("force", false,
				"re-anchor although this node may not be the most caught-up "+
					"on the stream its rows came from, the positions "+
					"register cannot be read, or the usage log no longer "+
					"holds records these rows lack. It overrides a peer that "+
					"has already re-anchored the stream, or another one, only where the "+
					"refusal says so (this node can evict nobody there). Otherwise that "+
					"peer's rows are the fleet's history in the new generation, and this "+
					"node adopts its snapshot instead. It never goes past a node that "+
					"still runs and holds what this one lacks")
			discard = fs.Bool("discard", false,
				"re-anchor although records are then applied on no node: "+
					"those a RESTORED log holds that this node's rows do not (written "+
					"after the restore, by a node whose rows were the copy's age), "+
					"those the trim took from it, or those a node that isn't evicted, "+
					"this one included, wrote in a generation the reanchor skips. "+
					"Without it the verb refuses and names the newest of them, or "+
					"which are gone")
		})
	if err != nil {
		return err
	}
	if strings.TrimSpace(*stream) == "" {
		fmt.Fprintln(stderr, "usage: crewlet retention reanchor -stream <name> "+
			"-confirm <the live stream's created_at>")
		return errors.New("name the log")
	}
	return reanchor(context.Background(), client, reanchorAsk{
		stream: *stream, confirm: *confirm, force: *force, discard: *discard,
	}, stdout)
}

// reanchorAsk is what an operator asked `crewlet retention reanchor` for.
type reanchorAsk struct {
	stream, confirm string
	force, discard  bool
}

// reanchor asks client's node about the log ask names, and — once the operator
// has confirmed its created_at — for the transition itself, waiting
// [reanchorRequestTimeout] for that answer rather than the client's own
// timeout. The client is a parameter so the suite can prove that wait against
// an ordinary timeout it can afford to outlast, rather than sitting out the
// real ten seconds.
func reanchor(ctx context.Context, client *nodeClient, ask reanchorAsk, stdout io.Writer) error {
	var status struct {
		Stream     string                `json:"stream"`
		CreatedAt  time.Time             `json:"created_at"`
		Generation uint32                `json:"generation"`
		Case       statelog.ReanchorCase `json:"case"`
		Cursor     uint64                `json:"cursor"`
		Nothing    string                `json:"nothing_to_reanchor"`
		Discarding string                `json:"discarding"`
		Splitting  string                `json:"splitting"`
		Lacking    string                `json:"lacking"`
		Elsewhere  string                `json:"read_elsewhere"`
		LeavesOut  string                `json:"leaves_out"`
		GivesBack  string                `json:"gives_back"`
		Evicted    string                `json:"own_eviction"`
		OwnCopy    bool                  `json:"own_copy"`
		Snapshot   *engine.OwnSnapshot   `json:"own_snapshot"`
	}
	// WHOLE, AND AS PATIENTLY AS THE TRANSITION: it counts every record the reanchor would lose, and
	// a peer that is gone can have left more of them than ten seconds read.
	if err := client.patiently(reanchorRequestTimeout).get(ctx,
		"/worklet/retention/reanchor?whole=true&stream="+url.QueryEscape(ask.stream), &status); err != nil {
		return err
	}
	if strings.TrimSpace(ask.confirm) == "" {
		// PRINTED RATHER THAN ACCEPTED. The confirmation says "I looked
		// at the thing I am re-anchoring", and a verb that read the
		// value and fed it straight back would be confirming against
		// its own output.
		//
		// IN THE ONE SPELLING THE NODE CHECKS ([statelog.ConfirmationOf]):
		// this printed nanoseconds while the check compared whole
		// seconds, so pasting back what it printed was refused.
		instant := statelog.ConfirmationOf(status.CreatedAt)
		fmt.Fprintf(stdout, "%s is at generation %d and was created at %s.\n\n",
			status.Stream, status.Generation, instant)
		if status.Evicted != "" {
			// BEFORE ANYTHING ELSE, whatever that sends to: an eviction from here only makes two evicted nodes.
			fmt.Fprintf(stdout, "%s.\n\n", status.Evicted)
		}
		// WITH EVERY ANSWER: what else a loss takes, an eviction that a refusal sends to included.
		besides := func(as string) {
			for _, said := range []string{status.LeavesOut, status.GivesBack} {
				if said != "" {
					fmt.Fprintf(stdout, as, said)
				}
			}
		}
		if !status.Case.Valid() {
			// NOTHING TO CONFIRM: the node would refuse the transition, and
			// printing a command it would refuse invites running it.
			fmt.Fprintf(stdout, "There is nothing to re-anchor: %s\n", status.Nothing)
			besides("\n%s.\n")
			return errors.New("nothing to re-anchor")
		}
		if status.Splitting != "" {
			// NOR ONE NO FLAG LETS THROUGH.
			fmt.Fprintf(stdout, "%s\n", status.Splitting)
			besides("\n%s.\n")
			return errors.New("another node's rows come first")
		}
		if own := status.Snapshot; own != nil {
			// BEFORE THE REANCHOR, which gives the numbers of what that snapshot holds out again.
			way := "Put it back first, which gives nothing up, and run this again:\n  crewlet retention " +
				"adopt-snapshot -stream " + status.Stream
			if own.Refused != "" {
				way = "It can't be put back: " + own.Refused + "."
			}
			fmt.Fprintf(stdout, "This node's own snapshot of %s reads it up to %s, which neither its rows nor the log "+
				"hold now. %s\n\nWithout it:\n\n", own.TakenAt.UTC().Format(time.RFC3339), own.Read, way)
		}
		reanchorStandings(ctx, client, stdout)
		flags := ""
		if status.Discarding != "" {
			// WHAT IT WOULD DISCARD, before the command that would: the
			// operator's word is the only thing that lets it, and a command
			// printed without it would be refused.
			fmt.Fprintf(stdout, "%s\n\n", status.Discarding)
			flags = " -discard"
		}
		if status.Lacking != "" {
			// AND WHAT IT WOULD GO ON WITHOUT, for the same reason.
			fmt.Fprintf(stdout, "%s\n\n", status.Lacking)
			flags += " -force"
		}
		run := "Re-run with"
		if status.Elsewhere != "" {
			// THE OTHER NODE COMES FIRST, so the command that goes past it is not what to do next.
			fmt.Fprintf(stdout, "%s\n\n", status.Elsewhere)
			run = "Only to give that up, re-run with"
			if status.Lacking == "" {
				flags += " -force"
			}
		}
		besides("%s.\n\n")
		fmt.Fprintf(stdout, "%s\n\n%s:\n  crewlet retention reanchor "+
			"-stream %s -confirm %s%s\n", reanchorCaseText(status.Case, status.Cursor, status.OwnCopy), run,
			status.Stream, instant, flags)
		return errors.New("confirm the stream's own created_at")
	}

	path := fmt.Sprintf("/worklet/retention/reanchor?stream=%s&confirm=%s",
		url.QueryEscape(ask.stream), url.QueryEscape(ask.confirm))
	if ask.force {
		path += "&force=true"
	}
	if ask.discard {
		path += "&discard=true"
	}
	var answer struct {
		Stream     string                `json:"stream"`
		Generation uint32                `json:"generation"`
		Case       statelog.ReanchorCase `json:"case"`
		Cursor     uint64                `json:"cursor"`
		Discarded  *statelog.TailRecord  `json:"discarded"`
		OpenerGone uint32                `json:"opener_gone"`
		Gone       *statelog.GoneRecords `json:"gone"`
		GivenUp    []statelog.GivenUp    `json:"given_up"`
		Unread     []string              `json:"rows_unread"`
		Evicted    int                   `json:"void_of_evicted"`
		NewestVoid *statelog.TailRecord  `json:"newest_void"`
		VoidOf     []string              `json:"void_writers"`
		ReadBefore *statelog.HeldRecord  `json:"read_before"`
		ServedBy   []string              `json:"served_by"`
		WaitOn     []string              `json:"writes_wait_on"`

		Refused *statelog.RefusedWrites `json:"refused_behind"`

		Then      uint32                `json:"then"`
		Over      uint32                `json:"over"`
		Holders   []string              `json:"holders"`
		HoldsMore bool                  `json:"holds_more"`
		Lost      statelog.LostReadings `json:"lost"`

		KeptOut []statelog.EvictedThere `json:"evicted"`

		EmailStopped        bool `json:"email_stopped"`
		EmailStoppedAlready bool `json:"email_stopped_already"`

		StillEvicted *engine.StillEvicted `json:"still_evicted"`
	}
	if err := client.patiently(reanchorRequestTimeout).post(ctx,
		path, &answer); err != nil {
		return err
	}
	if answer.Case == statelog.ReanchorServed {
		gone := "What it may have read beyond that, which nobody could say, is given up, as you accepted."
		if answer.ReadBefore != nil {
			gone = fmt.Sprintf("It had read up to %s. What neither its rows nor the log hold of that is given up, as you "+
				"accepted.", *answer.ReadBefore)
		}
		fmt.Fprintf(stdout, "This node goes on with %s as %s it now, in generation %d. No generation was opened, and no other "+
			"node has to take a snapshot. %s\n", answer.Stream, servesLog(answer.ServedBy), answer.Generation, gone)
		sayUnread(stdout, answer.Unread)
		sayWritesWait(stdout, answer.Stream, answer.ServedBy, answer.WaitOn)
		sayEmailStopped(stdout, answer.EmailStopped, answer.EmailStoppedAlready)
		sayStillEvicted(stdout, answer.StillEvicted)
		return nil
	}
	from := fmt.Sprintf("from its first surviving record, after sequence %d",
		answer.Cursor)
	switch {
	case answer.Case == statelog.ReanchorRestored && status.OwnCopy:
		from = fmt.Sprintf("from the first record written since the restore, after sequence %d",
			answer.Cursor)
	case answer.Case == statelog.ReanchorRestored:
		from = fmt.Sprintf("from its end, after sequence %d, replaying none of "+
			"the records the restored copy kept", answer.Cursor)
	case answer.Case == statelog.ReanchorAbandoned:
		from = fmt.Sprintf("from this node's own checkpoint, after sequence %d, "+
			"with every record of the generation the evicted node abandoned void",
			answer.Cursor)
	case answer.Case == statelog.ReanchorPassed:
		from = fmt.Sprintf("from its first surviving record, after sequence %d, over the rows this node has",
			answer.Cursor)
	case answer.Case == statelog.ReanchorLost:
		from = fmt.Sprintf("from this node's own checkpoint, after sequence %d, with every record it holds", answer.Cursor)
	case answer.Case == statelog.ReanchorRepeated:
		from = fmt.Sprintf("from this node's own checkpoint again, after sequence %d",
			answer.Cursor)
	case answer.Case == statelog.ReanchorReplaced && answer.Over > 0:
		from = fmt.Sprintf("from where it and the rows this node has now agree, after sequence %d, "+
			"through every record of generation %d", answer.Cursor, answer.Over)
	case answer.Case == statelog.ReanchorReplaced:
		from = fmt.Sprintf("from where it and the rows this node has now agree, after sequence %d, "+
			"in the generation that was open already", answer.Cursor)
	}
	fmt.Fprintf(stdout, "%s is re-anchored at generation %d (%s): it is followed "+
		"%s. Every position below the generation is now comparable and safely "+
		"stale, and its applier has resumed on this node; no other log moved.\n",
		answer.Stream, answer.Generation, answer.Case, from)
	switch {
	case answer.Discarded == nil:
	case answer.Case == statelog.ReanchorRepeated:
		fmt.Fprintf(stdout, "The records other nodes wrote in the generations it skips "+
			"are applied on no node, as you accepted; the newest was %s.\n", *answer.Discarded)
	case answer.Case == statelog.ReanchorReplaced && answer.Over == 0:
		fmt.Fprintf(stdout, "The records that landed there and that no node of that generation applies are given up, "+
			"as you accepted; the newest was %s.\n", *answer.Discarded)
	case answer.Case == statelog.ReanchorPassed:
		fmt.Fprintf(stdout, "The records it leaves out are applied on no node, as you accepted; the newest was %s.\n",
			*answer.Discarded)
	case answer.Case == statelog.ReanchorRecreated, answer.Case == statelog.ReanchorAbandoned,
		answer.Case == statelog.ReanchorLost, answer.Case == statelog.ReanchorReplaced:
		fmt.Fprintf(stdout, "The records in the generations it skips are applied on no node, as you "+
			"accepted; the newest was %s.\n", *answer.Discarded)
	default:
		fmt.Fprintf(stdout, "The records written to it after the restore that this "+
			"node's rows did not hold are applied on no node, as you accepted; the "+
			"newest was %s.\n", *answer.Discarded)
	}
	if answer.OpenerGone > 0 {
		lost := "What those held and this node's don't is given up too, as you accepted."
		if answer.Over == answer.OpenerGone {
			lost = "What those held and neither the log nor this node's rows do is given up too, as you accepted, and " +
				"so is any eviction the trim took: look at `crewlet retention status`."
		}
		fmt.Fprintf(stdout, "A trim had removed the record that opened generation %d, so nothing says which rows it was "+
			"opened with. %s\n", answer.OpenerGone, lost)
	}
	if answer.NewestVoid != nil {
		skips := "records"
		if answer.Evicted > 0 {
			skips = words.Count(answer.Evicted, "record", "records")
		}
		fmt.Fprintf(stdout, "It also skips %s by evicted nodes (%s). Evicting them gave up all that only they had, what they "+
			"wrote before the eviction too; the newest was %s.\n", skips, words.And(answer.VoidOf), *answer.NewestVoid)
	}
	if gone := answer.Refused; gone != nil {
		least := ""
		if gone.AtLeast {
			least = "at least "
		}
		fmt.Fprintf(stdout, "It also leaves out %s%s by %s, written after generation %d was opened by nodes that hadn't "+
			"read of it. Those writes were refused, so nobody loses them; the newest was %s.\n", least,
			words.Count(gone.Records, "record", "records"), words.And(gone.Writers), gone.Opened, gone.Newest)
	}
	if answer.ReadBefore != nil {
		fmt.Fprintf(stdout, "This node had read up to %s before its database was replaced. Its rows don't "+
			"hold that now, and what they lack of it is given up, as you accepted.\n", *answer.ReadBefore)
	}
	for _, out := range answer.KeptOut {
		fmt.Fprintf(stdout, "%s evicted %s at sequence %d of the log, and that stands now. To take it back, "+
			"let it take this node's snapshot and readmit it then: `crewlet retention readmit %s -confirm %s`.\n", out.By, out.Node, out.Seq, out.Node, out.Node)
	}
	if answer.HoldsMore {
		fmt.Fprintf(stdout, "It opened the next generation because this node's rows hold records that the ones of "+
			"generation %d never had. Nothing is lost by that.\n", answer.Over)
	}
	for _, lost := range answer.Lost {
		fmt.Fprintf(stdout, "The rows that generation %d was opened over had read up to %s. %s\n", lost.Opened, lost.HeldRecord, whatIsLost(lost))
	}
	if answer.Over > 0 {
		who := fmt.Sprintf("another node comes back from generation %d", answer.Over)
		if len(answer.Holders) > 0 {
			who = words.Or(unquoted(answer.Holders)) + " comes back"
		}
		fmt.Fprintf(stdout, "If %s now, it takes this node's rows. What only its own held is lost then.\n", who)
	}
	if answer.Then > 0 {
		fmt.Fprintf(stdout, "Only evicted nodes went on into generation %d, where this node stops again. Re-anchor "+
			"it once more then: that goes past it.\n", answer.Then)
	}
	if answer.Gone != nil {
		fmt.Fprintf(stdout, "Its records from %d to %d were gone from it: this node goes on without "+
			"those that its rows don't hold, as you accepted.\n", answer.Gone.From, answer.Gone.To)
	}
	if len(answer.GivenUp) > 0 {
		past := make([]words.Said, len(answer.GivenUp))
		for i, peer := range answer.GivenUp {
			past[i] = words.Said(fmt.Sprintf("%s at generation %d", peer.Node, peer.Generation))
		}
		fmt.Fprintf(stdout, "It went past %s, with the force flag: what only their rows hold is given up.\n",
			words.And(past))
	}
	sayUnread(stdout, answer.Unread)
	sayEmailStopped(stdout, answer.EmailStopped, answer.EmailStoppedAlready)
	sayStillEvicted(stdout, answer.StillEvicted)
	return nil
}

// sayUnread says whom a reanchor went past unseen, by a row in the register that can't be read.
func sayUnread(stdout io.Writer, nodes []string) {
	for _, node := range nodes {
		fmt.Fprintf(stdout, "%s's row in the positions register can't be read, so nobody can say how far it had read. What only "+
			"%[1]s holds is given up, as you accepted.\n", node)
	}
}

// unquoted is names as an answer prints them, without quotes.
func unquoted(names []string) []words.Said {
	out := make([]words.Said, len(names))
	for i, name := range names {
		out[i] = words.Said(name)
	}
	return out
}

// sayStillEvicted says which logs go on refusing what the node writes after its reanchor, and what ends that.
func sayStillEvicted(stdout io.Writer, still *engine.StillEvicted) {
	if still == nil {
		return
	}
	if len(still.Logs) > 0 {
		fmt.Fprintf(stdout, "This node is still evicted from %s, so every node drops what it writes there. ", words.And(unquoted(still.Logs)))
	}
	if len(still.Unread) > 0 {
		fmt.Fprintf(stdout, "Whether it is still evicted from %s couldn't be read. ", words.Or(unquoted(still.Unread)))
	}
	fmt.Fprintf(stdout, "%s.\n", still.Back)
}

// sayEmailStopped says that a reanchor stopped the agents' email, or gave up more beside a stop that stood already.
func sayEmailStopped(stdout io.Writer, stopped, already bool) {
	switch {
	case already:
		fmt.Fprintln(stdout, "The agents' email was stopped already, and this gave up more. Whoever has looked for that stop "+
			"has to look anew before it is lifted: `crewlet email status` says why, and what to look at first.")
	case stopped:
		fmt.Fprintln(stdout, "The agents take and send no email until an administrator lifts the stop: "+
			"`crewlet email status` says why, and what to look at first.")
	}
}

// reanchorStandings prints, before the first reanchor, every log that lost records
// and how far each node's rows reach on it ([retentionLostTails]). The transition
// moves one log, and the other nodes then replace their whole database: which node
// is chosen decides about every log at once. Unread, it says so, never that there
// is no other.
func reanchorStandings(ctx context.Context, client *nodeClient, stdout io.Writer) {
	var report retentionReport
	if err := client.get(ctx, "/query/retention", &report); err != nil {
		fmt.Fprintf(stdout, "Couldn't read how far each node's rows reach on the other logs (%v). Look at "+
			"`crewlet retention status` before you confirm.\n\n", err)
		return
	}
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	retentionLostTails(w, report, "")
	_ = w.Flush()
	fmt.Fprintln(stdout)
}

// servesLog is who serves a log, with the verb.
func servesLog(nodes []string) string {
	if len(nodes) == 1 {
		return nodes[0] + " serves"
	}
	said := make([]words.Said, len(nodes))
	for i, node := range nodes {
		said[i] = words.Said(node)
	}
	return words.And(said) + " serve"
}

// whatIsLost is what became of a reading that the log lost: whether this node's rows have it, and who decided to go on.
func whatIsLost(lost statelog.LostReading) string {
	says := "Neither the log nor this node's rows hold that"
	if lost.Untold {
		says = "The log doesn't hold that, and nobody can tell any more whether this node's rows do"
	}
	if lost.Asked {
		return says + ". You accepted going on without it."
	}
	return says + ". No other node that counts is known to hold it, so nobody was asked."
}

// sayWritesWait says whose rows still keep every node from writing to stream, and how each is given up on one of serves.
func sayWritesWait(w io.Writer, stream string, serves, nodes []string) {
	if len(nodes) == 0 || len(serves) == 0 {
		return
	}
	fmt.Fprintf(w, "NO NODE CAN WRITE TO %s YET (`log_truncated`): it lost records that the rows of these nodes hold. Evict each "+
		"on %s, or stop it, "+statelog.MoveAside+" and start it again. Either gives up what only its rows hold:\n", stream, serves[0])
	for _, node := range nodes {
		fmt.Fprintf(w, "  crewlet retention evict %s -confirm %s\n", node, node)
	}
}

// reanchorCaseText is what a reanchor of this case would do, in the words an
// operator confirms against.
//
// ONE PARAGRAPH PER CASE, because where the log is followed from is the whole
// difference between them and the one fact the operator has to agree with: a
// recreated log holds none of what the rows came from, a restored one holds a
// prefix the rows already have, and an abandoned one holds everything the rows
// are missing in a generation nobody left can vouch for. A repeated one is this node's
// own reanchor done again, from where that one had it.
//
// ownCopy is a log each data node follows from its own rows, where no node adopts for
// a reanchor and a restored log goes on from the first record written since.
func reanchorCaseText(c statelog.ReanchorCase, cursor uint64, ownCopy bool) string {
	common := "A reanchor moves THIS log alone to its NEXT generation, declaring " +
		"every position below it stale; its applier resumes on this node with no " +
		"restart, and no other log moves."
	if c == statelog.ReanchorAbandoned {
		return fmt.Sprintf("This log CONTINUES IN A GENERATION ONLY AN EVICTED NODE "+
			"HELD: it is the stream this node's rows are keyed to and it holds every "+
			"record they are missing, but that generation's history was on the "+
			"evicted node's disk and nowhere else. It is followed from THIS NODE'S "+
			"CHECKPOINT, after sequence %d, in the generation after the evicted "+
			"node's; every record written in the generation it abandoned is void "+
			"here. %s Every other node adopts a snapshot from this one.", cursor, common)
	}
	if c == statelog.ReanchorPassed {
		return fmt.Sprintf("A TRIM WENT PAST THIS NODE'S ROWS: this log is the stream they are keyed to, and it begins "+
			"after the next record they would read, as after an older backup was put back. A node whose rows hold more gives "+
			"this one its snapshot. Where none is left, the log is followed from its FIRST SURVIVING RECORD, after sequence "+
			"%d, over the rows this node has, and what lay between is gone for good. %s Every other node adopts a snapshot "+
			"from this one.", cursor, common)
	}
	if c == statelog.ReanchorLost {
		return fmt.Sprintf("THIS LOG ENDS BEFORE WHAT THIS NODE HAD READ: it came back from an older copy, and the database "+
			"that held the rest was replaced. It is followed from THIS NODE'S CHECKPOINT, after sequence %d, and every record "+
			"it holds is kept. What this node had read past its end is gone for good. %s Every other node adopts a snapshot "+
			"from this one.", cursor, common)
	}
	if c == statelog.ReanchorServed {
		return fmt.Sprintf("THIS LOG ENDS BEFORE WHAT THIS NODE HAD READ, AND ANOTHER NODE SERVES IT AS IT IS. This node goes "+
			"on from ITS OWN CHECKPOINT, after sequence %d, beside the others and in the same generation. What this node had "+
			"read past the log's end is gone for good. Nothing on the log changes, and no other node has to take a snapshot.",
			cursor)
	}
	if c == statelog.ReanchorRepeated {
		return fmt.Sprintf("This log was RESTORED TO BEFORE THIS NODE'S LAST REANCHOR OF IT, "+
			"and this node's rows had not read the record of that one yet, so it is done AGAIN: "+
			"the log is followed from THIS NODE'S CHECKPOINT, after sequence %d, and keeps every "+
			"record it holds that the rows are missing. Only what other nodes wrote in "+
			"the generations it skips is void here. %s Every other node adopts a snapshot from "+
			"this one.", cursor, common)
	}
	if c == statelog.ReanchorReplaced {
		return fmt.Sprintf("A GENERATION OF THIS LOG IS OPEN THAT THESE ROWS CAN GO ON IN. Either this node's "+
			"database was replaced since, by an older copy or an empty one, or an evicted node opened it over the same "+
			"rows as these. The record that opened it says which rows those were, so "+
			"the log is read AGAIN from where it and the rows this node has now agree, after sequence %d, and "+
			"what every other node dropped is dropped here too. It opens no new generation and appends nothing, "+
			"unless these rows end up other than the ones that generation was opened over, or short of what this node had "+
			"read there: then it opens the next one, "+
			"and asks for the force flag first where something is lost for good. The log's applier resumes on this node with no restart, and no other log moves.", cursor)
	}
	if c == statelog.ReanchorRestored && ownCopy {
		return fmt.Sprintf("This log was RESTORED from an older copy: it is the "+
			"stream this node's rows are keyed to, and past the copy it is not "+
			"their history. Each data node keeps its own rows of this log, so it is "+
			"followed from the FIRST RECORD WRITTEN SINCE THE RESTORE, after "+
			"sequence %d, and this node keeps what its rows hold past the copy. %s", cursor, common)
	}
	if c == statelog.ReanchorRestored {
		return fmt.Sprintf("This log was RESTORED from an older copy: it is the "+
			"stream this node's rows are keyed to, and past the copy it is not "+
			"their history: it ends below their checkpoint, or another record was "+
			"written at their checkpoint's sequence after the restore. The "+
			"rows already hold every record the copy kept, so it is followed from "+
			"its END, after sequence %d, and none of them is replayed. %s What the "+
			"rows hold past the copy is on no log, so every other node adopts a "+
			"snapshot from this one.", cursor, common)
	}
	return fmt.Sprintf("This log was RECREATED: it is not the stream this node's "+
		"rows are keyed to, so it is followed from its first surviving record, "+
		"after sequence %d. %s It does NOT recover records that were on the old "+
		"stream and were never applied here.", cursor, common)
}
