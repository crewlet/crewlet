package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// `crewlet retention` — what the log holds, why, and the gestures that change it.
//
// # Why a GROUP, not top-level verbs
//
// Two verbs stop a machine writing. A group keeps a destructive fleet gesture
// apart from `version`, and makes everything under `retention` answer or change
// one question: what the log may delete.
//
// Every verb talks to a NODE, as `backup` and `budgets` do: the register is a
// coordination bucket on a broker that, on the default topology, is embedded in
// the engine and has NO OTHER CLIENT, so the answer comes from the engine.

// ALL BUT ONE ARE NODE-CLIENT COMMANDS, for `backup`'s reason. `verify --restore`
// reads a backup ARTEFACT off disk (retentionverify.go): the whole point is that
// the artefact alone is enough, so asking a running node would be asking the thing
// under test to test itself.

// runRetention dispatches the group.
func runRetention(environ config.Source, args []string, stdout, stderr io.Writer) error {
	sub, rest := splitSubject(args)
	switch sub {
	case "status":
		return retentionStatus(environ, rest, stdout, stderr)
	case "snapshots":
		return retentionSnapshots(environ, rest, stdout, stderr)
	case "ack":
		return retentionAck(environ, rest, stdout, stderr)
	case "evict":
		return retentionGate(environ, rest, stdout, stderr, true)
	case "readmit":
		return retentionGate(environ, rest, stdout, stderr, false)
	case "reanchor":
		return retentionReanchor(environ, rest, stdout, stderr)
	case "adopt-snapshot":
		return retentionAdoptSnapshot(environ, rest, stdout, stderr)
	case "verify":
		return retentionVerify(rest, stdout, stderr)
	case "", "help":
		fmt.Fprintln(stderr, "usage: crewlet retention "+
			"status|snapshots|ack|evict|readmit|reanchor|adopt-snapshot|"+
			"verify [<config.yaml>] [-api URL]")
		return flag.ErrHelp
	default:
		return fmt.Errorf("unknown retention command %q", sub)
	}
}

// retentionReport is the answer's shape as this command reads it.
//
// DECODED INTO A SHAPE OF THIS COMMAND'S OWN rather than [statelog.Report], for
// `crewlet backup`'s reason: the CLI reads a node's answer over HTTP, and a
// struct shared with the writer would make an older binary refuse a newer node's
// report over a field it does not print.
//
// ITS TESTS THEREFORE SERVE THE WRITER'S OWN TYPE rather than hand-typed JSON: a
// shape of its own can drift. Declaring lists where the node sends maps keyed by
// domain, `eviction` for `evicted` and `known` for `ok` made `status` and
// `snapshots` fail to decode every real node's answer, and `evict`/`readmit`
// swallow that failure and print no watermark.
type retentionReport struct {
	NodeID           string    `json:"node_id"`
	At               time.Time `json:"at"`
	BackupOwner      string    `json:"backup_owner"`
	RegisterReadable bool      `json:"register_readable"`

	// PresenceReadable is that the node could tell which nodes are live or
	// away.
	PresenceReadable bool `json:"presence_readable"`

	// ReadLevel is the level the node served this document at, and it is
	// PRINTED rather than merely decoded: the whole point of the field is
	// that a document which cannot claim an age looks identical to one
	// that can, and an operator reading the second as the first is the
	// silent downgrade the read-level contract exists to prevent.
	ReadLevel string `json:"read_level"`

	Domains   []retentionDomain   `json:"domains"`
	Nodes     []retentionNode     `json:"nodes"`
	Snapshots []retentionSnapshot `json:"snapshots"`
	Replica   retentionReplicaRow `json:"replica"`
	Alarms    []retentionAlarm    `json:"alarms"`

	// Unread is what alarms are judged by and didn't answer the node.
	Unread []retentionUnread `json:"unread"`

	// SetAside is the old blocks of stream copies that the node took anew, and
	// Uncompared its copies that nobody could compare for ten minutes.
	SetAside   []statelog.SetAsideReport   `json:"set_aside"`
	Uncompared []statelog.UncomparedReport `json:"uncompared"`

	// LastWhole is the files that the node keeps of copies as they were when all were last whole.
	LastWhole *statelog.LastWholeReport `json:"last_whole"`
}

// retentionDomain is one registered domain's row.
type retentionDomain struct {
	Domain            string          `json:"domain"`
	Stream            string          `json:"stream"`
	Generation        uint32          `json:"generation"`
	Replay            string          `json:"replay"`
	FirstSeq          uint64          `json:"first_seq"`
	LastSeq           uint64          `json:"last_seq"`
	Bytes             uint64          `json:"bytes"`
	MaxBytes          uint64          `json:"max_bytes"`
	ReserveBytes      uint64          `json:"reserve_bytes"`
	HeadroomFraction  *float64        `json:"headroom_fraction"`
	BytesPerDay       *uint64         `json:"bytes_per_day"`
	TrimFloor         uint64          `json:"trim_floor"`
	TrimTo            uint64          `json:"trim_to"`
	BlockedBy         string          `json:"blocked_by"`
	BlockedSince      time.Time       `json:"blocked_since"`
	Prose             string          `json:"prose"`
	SnapshotBlockedBy string          `json:"snapshot_blocked_by"`
	Terms             []retentionTerm `json:"terms"`

	// TrimFloorState says whether TrimFloor and Terms are a conclusion at
	// all — in the writer's vocabulary, [statelog.TrimFloorState]. Only
	// `published` prints a floor; the others print a dash, because a zero
	// there is the trim having concluded nothing about this generation of
	// the log yet, or a register nobody could read, and never a floor.
	TrimFloorState string `json:"trim_floor_state"`

	// NotReady and WritesRefused are the answering node's own refusals of
	// the domain, printed above every table.
	NotReady      *retentionRefusal `json:"not_ready"`
	WritesRefused *retentionRefusal `json:"writes_refused"`

	// LostRecords is how far each node's rows reach on a log that lost records.
	LostRecords []struct {
		NodeID   string `json:"node_id"`
		Seq      uint64 `json:"seq"`
		Rows     string `json:"rows"`
		Furthest bool   `json:"furthest"`
		Read     uint64 `json:"read"`
	} `json:"lost_records"`

	// LeftOut is what the answering node left out for what a reanchor gave up.
	LeftOut []statelog.LeftOut `json:"left_out"`

	// EvictionsUnreadable says the answering node could not read this
	// log's evictions, so the node block's EVICTED column is not an answer
	// for it — see [statelog.DomainReport.EvictionsUnreadable].
	EvictionsUnreadable bool `json:"evictions_unreadable"`
}

// retentionRefusal is why the answering node refuses a domain.
type retentionRefusal struct {
	Code   string   `json:"code"`
	Causes []string `json:"causes"`
	Detail string   `json:"detail"`
}

// floorOrDash is the TRIM FLOOR cell: the floor where one is published, and
// what stands in its place where none is.
func (d retentionDomain) floorOrDash() string {
	switch d.TrimFloorState {
	case string(statelog.TrimFloorPublished):
		return strconv.FormatUint(d.TrimFloor, 10)
	case string(statelog.TrimFloorUnreadable):
		return "unreadable"
	}
	return "-"
}

// retentionTerm is one of the six, with the third value it can take — in the
// writer's vocabulary, [statelog.TermState].
type retentionTerm struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Seq    uint64 `json:"seq"`
	Detail string `json:"detail"`
	Remedy string `json:"remedy"`
}

// retentionNode is one row of the fleet.
type retentionNode struct {
	NodeID  string    `json:"node_id"`
	Counted bool      `json:"counted"`
	Live    bool      `json:"live"`
	At      time.Time `json:"at"`

	// Away is what it does where it takes no work and isn't gone.
	Away *awayNodeView `json:"away"`

	// Removal is how far somebody's removal of it is, empty for one that nobody removed.
	Removal coord.RemovalStep `json:"removal"`

	// Evicted is the node's tombstone, absent when it has none.
	Evicted *retentionEviction `json:"evicted"`

	// EvictedOn is the logs that it is evicted from where that isn't all of them.
	EvictedOn []string `json:"evicted_on"`

	// RowUnreadable is that its row can't be read, so that nobody can tell where it stands.
	RowUnreadable bool `json:"row_unreadable"`

	// Domains is its progress KEYED BY DOMAIN, as the writer keys it; a
	// domain absent from the map is one the node has not reported on.
	Domains map[string]retentionNodeSeat `json:"domains"`
}

type retentionEviction struct {
	By          string    `json:"by"`
	At          time.Time `json:"at"`
	EffectiveAt time.Time `json:"effective_at"`
	Effective   bool      `json:"effective"`
}

type retentionNodeSeat struct {
	// NIL where the node can't say how far its rows have the log.
	Generation     *uint32 `json:"generation"`
	Seq            *uint64 `json:"seq"`
	AppliedThrough *uint64 `json:"applied_through"`

	// GenerationState is the position's generation against the domain's —
	// [statelog.GenerationState]. A position from another generation is a
	// sequence in another number space, so its LAG cell names the
	// generation instead of a distance.
	GenerationState string `json:"generation_state"`

	// Lag is NIL when the stream could not be read, and printed as `-`:
	// an unknown lag rendered as zero is a node reported as caught up.
	Lag      *uint64 `json:"lag"`
	Deferred int     `json:"deferred"`

	// LogDiverged is the node's own report that the log holds another
	// record at its checkpoint than the one it consumed there.
	LogDiverged bool `json:"log_diverged"`
}

// lagCell is a node row's LAG: a distance within one generation, the
// generation where the position is from another, and a dash where the
// stream could not be read.
func (d retentionNodeSeat) lagCell() string {
	switch d.GenerationState {
	case string(statelog.GenerationLeft):
		return "left gen " + numberCell(d.Generation)
	case string(statelog.GenerationAhead):
		return "ahead gen " + numberCell(d.Generation)
	}
	if d.Lag == nil {
		return "-"
	}
	return strconv.FormatUint(*d.Lag, 10)
}

// numberCell is n, and a dash where nobody can say it: a zero would be the log's beginning.
func numberCell[N uint32 | uint64](n *N) string {
	if n == nil {
		return "-"
	}
	return strconv.FormatUint(uint64(*n), 10)
}

// retentionSnapshot is one node's artefact, or its absence with the reason.
type retentionSnapshot struct {
	NodeID string    `json:"node_id"`
	At     time.Time `json:"at"`
	Bytes  int64     `json:"bytes"`
	Skip   string    `json:"skip"`

	// Domains is the artefact's position KEYED BY DOMAIN.
	Domains map[string]uint64 `json:"domains"`
}

type retentionReplicaRow struct {
	StoreBytes           int64   `json:"store_bytes"`
	ProjectedJoinSeconds float64 `json:"projected_join_seconds"`
	RejoinWindowSeconds  float64 `json:"rejoin_window_seconds"`
	StoreUnmeasured      string  `json:"store_unmeasured"`
}

// retentionUnread is one thing that the node had no answer from, and the alarms judged by it.
type retentionUnread struct {
	Source string    `json:"source"`
	Since  time.Time `json:"since"`
	Kept   bool      `json:"kept"`
	Alarms []string  `json:"alarms"`
}

type retentionAlarm struct {
	Kind    string                 `json:"kind"`
	Detail  string                 `json:"detail"`
	Remedy  string                 `json:"remedy"`
	Domains []retentionAlarmDomain `json:"domains"`
	Entries []retentionAlarmEntry  `json:"entries"`
}

// retentionAlarmEntry is one model, MCP server or node an alarm stands on
// ([statelog.AlarmEntry]).
type retentionAlarmEntry struct {
	Key    string `json:"key"`
	Detail string `json:"detail"`
}

// retentionAlarmDomain is one measurement an alarm stands on and the logs it
// was taken on ([statelog.AlarmDomain]).
type retentionAlarmDomain struct {
	Domains []string `json:"domains"`
	Detail  string   `json:"detail"`
	Term    string   `json:"term"`
}

// retentionStatus prints what the log is holding and what is stopping it from
// shrinking.
//
// # The exit code
//
// NON-ZERO WHEN THIS NODE HAS AN ACTIVE ALARM, and the rule is the report's
// own — see [statelog.Report.ExitNonZero]. A second rule here would be a
// second definition of "is something wrong", and the cron watching this exit
// code would be watching the one nobody maintained.
func retentionStatus(environ config.Source, args []string, stdout, stderr io.Writer) error {
	var domain *string
	client, err := nodeClientFor(environ, args, "retention status", stderr, func(fs *flag.FlagSet) {
		domain = fs.String("domain", "",
			"limit the log and watermark blocks to one domain; empty prints every one")
	})
	if err != nil {
		return err
	}
	var report retentionReport
	if err := client.get(context.Background(), "/query/retention", &report); err != nil {
		return err
	}

	// A DOMAIN THIS NODE REFUSES, BEFORE ANYTHING ELSE ABOUT IT: every
	// figure below describes rows no read or write of it is served from,
	// and the guides send an operator here to find a recreated, restored
	// or diverged log by exactly this line.
	for _, d := range report.Domains {
		if *domain != "" && d.Domain != *domain {
			continue
		}
		if r := d.NotReady; r != nil {
			fmt.Fprintf(stdout, "NOT READY %s: %s: %s\n", d.Domain,
				refusalCode(*r), r.Detail)
		}
		if r := d.WritesRefused; r != nil {
			fmt.Fprintf(stdout, "WRITES REFUSED %s: %s: %s\n", d.Domain,
				refusalCode(*r), r.Detail)
		}
		for _, left := range d.LeftOut {
			fmt.Fprintf(stdout, "LEFT OUT %s: %s written before generation %d was opened, since what they build on was "+
				"given up. The newest is %s.\n", d.Domain, words.Count(int(left.Count), "record", "records"), left.Generation, left.Newest)
		}
	}

	// THE BLOCKING TERM FIRST AND IN PROSE, because it is the answer to
	// the only question anybody runs this for. A table an operator has to
	// read a `blocked_by` column out of is a table they read second.
	for _, d := range report.Domains {
		if *domain != "" && d.Domain != *domain {
			continue
		}
		if d.Prose != "" {
			fmt.Fprintln(stdout, d.Prose)
		}
		if d.SnapshotBlockedBy != "" {
			// ITS OWN LINE BENEATH, never folded into the one
			// above: a fleet that has stopped trimming and one that
			// has stopped snapshotting are two different problems,
			// and the second is silent until a node tries to join.
			fmt.Fprintf(stdout, "  This node is taking no snapshots: %s.\n",
				d.SnapshotBlockedBy)
		}
	}
	if !report.RegisterReadable {
		fmt.Fprintln(stdout, "The fleet register could not be listed, so the node "+
			"block below is what could be read rather than the fleet.")
	}
	if !report.PresenceReadable {
		fmt.Fprintln(stdout, "This node could not read which nodes are live or away, "+
			"so LIVE below says neither (?). Ask again once coordination answers.")
	}
	// AN EVICTION THIS NODE COULD NOT READ IS NOT A NODE THAT WAS NEVER
	// EVICTED, and the node block alone prints the two identically.
	for _, d := range report.Domains {
		if d.EvictionsUnreadable && (*domain == "" || d.Domain == *domain) {
			fmt.Fprintf(stdout, "This node could not read %s's evictions, so no "+
				"node below shows as evicted there. An eviction may be hidden "+
				"rather than absent; ask again once it can.\n", d.Domain)
		}
	}
	// AND WHAT THIS DOCUMENT MAY CLAIM ABOUT ITS OWN AGE, on the one
	// answer that has to keep answering during the outage it describes.
	// `stale` is a claim about age; anything weaker is this node saying
	// it could not measure its distance from the log — which is the
	// ordinary signature of the broker or coordination being unreachable,
	// and the state an operator most needs named rather than inferred.
	if report.ReadLevel != "" && report.ReadLevel != string(statelog.ReadStale) {
		fmt.Fprintf(stdout, "This node could not measure its own distance from "+
			"the log, so the figures below are a coherent point in its order "+
			"with no statement about age (read_level %s).\n", report.ReadLevel)
	}

	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	retentionDomains(w, report, *domain)
	retentionWatermarks(w, report, *domain)
	retentionLostTails(w, report, *domain)
	retentionNodes(w, report)
	retentionReplica(w, report)
	retentionCopies(w, report)
	if err := w.Flush(); err != nil {
		return err
	}
	if report.BackupOwner != "" {
		fmt.Fprintf(stdout, "\nBACKUP OWNER  %s\n", report.BackupOwner)
	}
	retentionNotRead(stdout, report)
	return retentionAlarms(stderr, report)
}

// retentionNotRead names what didn't answer the node and which alarms can't be judged for it: one of those that isn't listed
// isn't known to be over, or not there.
func retentionNotRead(w io.Writer, report retentionReport) {
	for i, u := range report.Unread {
		if i == 0 {
			fmt.Fprintln(w)
		}
		since := ""
		if !u.Since.IsZero() {
			since = " since " + u.Since.UTC().Format(time.RFC3339)
		}
		judged := "stand as they stood"
		if u.Kept {
			judged = "are judged on what it last said"
		}
		fmt.Fprintf(w, "NOT READ%s: %s. Its alarms %s: %s.\n", since, strings.ReplaceAll(u.Source, "_", " "), judged,
			strings.Join(u.Alarms, ", "))
	}
}

// retentionDomains prints one row per registered domain.
//
// ONE ROW PER DOMAIN rather than a second command, so a third domain grows a line,
// not an argument. A term that does not apply prints `n/a`, not `0`: an absent
// term and one that permits nothing are different facts. PER DAY is the trailing
// day's intake measured from the log's own records, `-` where nobody measured it
// (a compacted log, one younger than a day, a node yet to tick), which is not a
// log that took in nothing. RESERVE is the top of CEILING kept for gate records on
// a log that claims identity; HEADROOM is the rest, where ordinary writes are
// refused `log_full`, so a log at 0% still takes an eviction.
func retentionDomains(w io.Writer, report retentionReport, only string) {
	fmt.Fprintln(w, "\nDOMAIN\tSTREAM\tGEN\tREPLAY\tFIRST\tLAST\tBYTES\tPER DAY\tCEILING\tRESERVE\tHEADROOM\tTRIM FLOOR")
	for _, d := range report.Domains {
		if only != "" && d.Domain != only {
			continue
		}
		fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%d\t%d\t%s\t%s\t%s\t%s\t%s\t%s\n",
			d.Domain, d.Stream, d.Generation, d.Replay, d.FirstSeq, d.LastSeq,
			humanBytes(int64(d.Bytes)), perDayOrDash(d.BytesPerDay),
			ceilingOrDash(d.MaxBytes), reserveOrDash(d.ReserveBytes),
			headroomOrDash(d.HeadroomFraction), d.floorOrDash())
	}
}

// retentionWatermarks prints each domain's six terms.
func retentionWatermarks(w io.Writer, report retentionReport, only string) {
	for _, d := range report.Domains {
		if only != "" && d.Domain != only {
			continue
		}
		fmt.Fprintf(w, "\nWATERMARKS %s\tTERM\tSTATE\tAT\tDETAIL\n", d.Domain)
		// NOTHING CONCLUDED IS SAID, never printed as an empty block: an
		// empty block beside no blocking term reads as a trim with
		// nothing holding it — advancing — about one that has not yet
		// looked at the stream it now runs.
		switch d.TrimFloorState {
		case string(statelog.TrimFloorUnreadable):
			fmt.Fprintf(w, "\tthe trim floor register could not be read, so "+
				"nothing is known here about the trim of generation %d\t\t\t\n",
				d.Generation)
			continue
		case string(statelog.TrimFloorPublished):
		default:
			fmt.Fprintf(w, "\tthe trim has concluded nothing about generation %d "+
				"yet; its first tick on this stream is pending\t\t\t\n", d.Generation)
			continue
		}
		for _, t := range d.Terms {
			// A SEQUENCE ONLY WHERE THE TERM WAS READ AND BINDS: an
			// unreadable, absent or unbounded term carries a number
			// that describes no position.
			at := strconv.FormatUint(t.Seq, 10)
			if t.State != string(statelog.TermKnown) {
				at = "-"
			}
			fmt.Fprintf(w, "\t%s\t%s\t%s\t%s\n", t.Name, t.State, at, t.Detail)
		}
		if d.BlockedBy != "" {
			fmt.Fprintf(w, "\tblocked_by\t%s\tsince %s\t\n",
				d.BlockedBy, stampOrDash(d.BlockedSince))
		}
	}
}

// retentionLostTails prints every log that lost records some node's rows hold, with
// how far each node's rows reach: which node to re-anchor on is one choice for all of
// them, since the others adopt its database whole. The node judges it
// ([statelog.DomainReport.LostRecords]), as it judges the alarm; nothing where there
// is none.
func retentionLostTails(w io.Writer, report retentionReport, only string) {
	headed, read, unread := false, false, false
	for _, d := range report.Domains {
		if (only != "" && d.Domain != only) || len(d.LostRecords) == 0 {
			continue
		}
		if !headed {
			fmt.Fprintln(w, "\nLOGS THAT LOST RECORDS\tENDS AT\tNODE\tROWS REACH\tROWS ARE")
			headed = true
		}
		stream, last := d.Stream, strconv.FormatUint(d.LastSeq, 10)
		for _, at := range d.LostRecords {
			said := rowsStandingText(at.Rows)
			if at.Furthest {
				said += ", the furthest"
			}
			if at.Read > 0 {
				said += fmt.Sprintf(", had read %d", at.Read)
				read = true
			}
			reach := strconv.FormatUint(at.Seq, 10)
			if at.Rows == string(statelog.RowsUnread) {
				reach, unread = "?", true
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", stream, last, at.NodeID, reach, said)
			stream, last = "", ""
		}
	}
	if headed {
		fmt.Fprintln(w, "Re-anchor all of them on one node. The others replace their whole database with its.")
		if read {
			fmt.Fprintln(w, "A node that had read more than its rows hold may have a snapshot of it. Before you re-anchor "+
				"anywhere else, look on that node: `crewlet retention reanchor -stream <log>` there says what it can put back.")
		}
		if unread {
			fmt.Fprintln(w, "A node whose row can't be read may reach further than every other here. Start it if it is down, "+
				"which writes that row again, or upgrade this node if a newer build runs there. If it is gone for good, evict it "+
				"(`crewlet retention evict <node>`), which gives up what only its rows hold.")
		}
	}
}

// rowsStandingText is a [statelog.RowsStanding] in words, and one this build
// doesn't know as the node sent it.
func rowsStandingText(rows string) string {
	switch statelog.RowsStanding(rows) {
	case statelog.RowsWithin:
		return "within the log"
	case statelog.RowsPastEnd:
		return "past its end"
	case statelog.RowsOtherHistory:
		return "another history"
	case statelog.RowsOtherStream:
		return "of the deleted stream"
	case statelog.RowsUnread:
		return "unknown, its row can't be read"
	}
	return rows
}

// liveCell is n's LIVE cell: what it does where it takes no work, since an eviction is refused then
// too unless it is stopped, that it was removed, and "?" where the node asked couldn't tell.
func (r retentionReport) liveCell(n retentionNode) string {
	switch {
	case n.Removal == coord.RemovalOut:
		return "removed"
	case !r.PresenceReadable:
		return "?"
	case n.Away != nil:
		return strings.TrimPrefix(n.Away.doing(), "is ")
	}
	return yesNo(n.Live)
}

// retentionNodes prints the fleet's own rows.
func retentionNodes(w io.Writer, report retentionReport) {
	if len(report.Nodes) == 0 {
		return
	}
	fmt.Fprintln(w, "\nNODE\tDOMAIN\tGEN\tSEQ\tAPPLIED\tLAG\tDEFERRED\tCOUNTED\tLIVE\tAT")
	for _, n := range report.Nodes {
		if len(n.Domains) == 0 {
			// A COUNTED NODE WITH NO POSITION STILL GETS A ROW.
			// It is a live data node whose heartbeat has not yet
			// written its row, and it blocks every term derived
			// from the counted set, so dropping the row would hide
			// the block's cause. (A node adopting a snapshot at
			// boot is not one: it holds no presence lease yet, and
			// what keeps its tail is its own pin, under min_hold.)
			fmt.Fprintf(w, "%s\t-\t-\t-\t-\t-\t-\t%s\t%s\t%s\n",
				n.NodeID, yesNo(n.Counted), report.liveCell(n), noteOrStamp(n))
			continue
		}
		// SORTED, because the writer keys the block by domain and a map's
		// order would move a node's lines between two runs of the command.
		names := make([]string, 0, len(n.Domains))
		for name := range n.Domains {
			names = append(names, name)
		}
		sort.Strings(names)
		for i, domain := range names {
			d := n.Domains[domain]
			name := n.NodeID
			if i > 0 {
				name = ""
			}
			// A DIVERGED NODE IS MARKED, because nothing else on its
			// line shows it: its position is at or below the log's end,
			// where a lagging node's is, while every other node refuses
			// its own writes of that log on its account.
			note := noteOrStamp(n)
			if d.LogDiverged {
				note = "LOG DIVERGED at its checkpoint; " + note
			}
			if d.Seq == nil {
				note = "CAN'T SAY how far its rows have this log: its database is damaged there; " + note
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\n",
				name, domain, numberCell(d.Generation), numberCell(d.Seq), numberCell(d.AppliedThrough), d.lagCell(),
				d.Deferred, yesNo(n.Counted), report.liveCell(n), note)
		}
	}
}

// refusalCode is a refusal's word, with the findings behind a `wrong_stream`.
func refusalCode(r retentionRefusal) string {
	if len(r.Causes) == 0 {
		return r.Code
	}
	return r.Code + " (" + strings.Join(r.Causes, ", ") + ")"
}

// retentionReplica prints what THIS node costs to replace.
func retentionReplica(w io.Writer, report retentionReport) {
	if why := report.Replica.StoreUnmeasured; why != "" {
		fmt.Fprintf(w, "\nREPLICA (%s)\tstore couldn't be measured: %s\n", report.NodeID, why)
		return
	}
	fmt.Fprintf(w, "\nREPLICA (%s)\tstore %s\tprojected join %s\trejoin window %s\n",
		report.NodeID, humanBytes(report.Replica.StoreBytes),
		roundSeconds(report.Replica.ProjectedJoinSeconds),
		roundSeconds(report.Replica.RejoinWindowSeconds))
}

// retentionCopies prints what the node's broker says of its copies of streams beside its alarms, and
// nothing where it has nothing to say. NONE IS AN ALARM: the old blocks, and those of the last whole copies, are
// kept in case somebody misses what only they hold, and a copy nobody could compare isn't known to lack anything.
func retentionCopies(w io.Writer, report retentionReport) {
	until := func(at *time.Time) string {
		if at == nil {
			return "-"
		}
		return at.UTC().Format(time.RFC3339)
	}
	if len(report.SetAside) > 0 {
		fmt.Fprintf(w, "\nOLD BLOCKS (%s)\tDIRECTORY\tKEPT AT LEAST UNTIL\n", report.NodeID)
		for _, s := range report.SetAside {
			fmt.Fprintf(w, "%s\t%s\t%s\n", s.Stream, s.Dir, until(s.KeptUntil))
		}
	}
	if last := report.LastWhole; last != nil {
		fmt.Fprintf(w, "\nLAST WHOLE (%s)\tSIZE\tGIVEN UP\tDIRECTORY\tKEPT AT LEAST UNTIL\n%d stream(s)\t%s\t%d\t%s\t%s\n",
			report.NodeID, last.Streams, humanBytes(last.Bytes), last.GivenUp, cmp.Or(strings.Join(last.Dirs, ", "), "-"), until(last.KeptUntil))
	}
	if len(report.Uncompared) > 0 {
		fmt.Fprintf(w, "\nNOT COMPARED (%s)\tBESIDE\tSINCE\tWHY\n", report.NodeID)
		for _, u := range report.Uncompared {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", u.Stream, u.Beside, u.Since.UTC().Format(time.RFC3339), u.Why)
		}
	}
}

// retentionAlarms prints every active condition and decides the exit code.
//
// STDERR ONLY, so it takes no stdout: the report itself has already gone to
// stdout by the time this runs, and a second writer here would be a parameter
// whose only honest value is the one nothing writes to.
func retentionAlarms(stderr io.Writer, report retentionReport) error {
	if len(report.Alarms) == 0 {
		return nil
	}
	// ON STDERR, so a cron that captures stdout for a dashboard still puts
	// the reason in its own mail.
	fmt.Fprintln(stderr)
	for _, alarm := range report.Alarms {
		printRetentionAlarm(stderr, alarm)
	}
	return fmt.Errorf("%d retention alarm(s) active on %s",
		len(report.Alarms), report.NodeID)
}

// printRetentionAlarm prints one alarm: its kind and measurement, the logs, models,
// MCP servers or nodes it stands on, and its remedy.
//
// ONE MEASUREMENT IS FOLDED INTO THE HEADLINE. An alarm whose only entry's
// measurement is the headline's printed that sentence twice, once as the
// alarm and once as its entry; it reads `kind on logs (term): detail`
// instead. Several entries are one line each under it, each with its own
// measurement, the logs it was taken on and the term holding them. The report
// already carries a measurement taken alike on several logs once, naming
// them, so nothing here folds repeats of its own.
func printRetentionAlarm(w io.Writer, alarm retentionAlarm) {
	if len(alarm.Domains) == 1 && alarm.Domains[0].Detail == alarm.Detail {
		fmt.Fprintf(w, "%s on %s: %s\n  %s\n",
			alarm.Kind, alarmLog(alarm.Domains[0]), alarm.Detail, alarm.Remedy)
		return
	}
	fmt.Fprintf(w, "%s: %s\n", alarm.Kind, alarm.Detail)
	for _, d := range alarm.Domains {
		fmt.Fprintf(w, "  %s: %s\n", alarmLog(d), d.Detail)
	}
	if len(alarm.Entries) > 1 { // One alone is the headline, which names it.
		for _, e := range alarm.Entries {
			fmt.Fprintf(w, "  %s: %s\n", e.Key, e.Detail)
		}
	}
	fmt.Fprintf(w, "  %s\n", alarm.Remedy)
}

// alarmLog names the logs one of an alarm's measurements was taken on, with
// the trim term holding them.
func alarmLog(d retentionAlarmDomain) string {
	logs := strings.Join(d.Domains, ", ")
	if d.Term == "" {
		return logs
	}
	return logs + " (" + d.Term + ")"
}

// retentionSnapshots prints the per-node snapshot inventory.
//
// # Why it is its own verb and not a block of `status`
//
// The repository is PER NODE: "which of my machines can donate, and how old is
// what they hold" is a disk question, and it is the one an operator asks when a
// join has failed. Folding it into `status` would put it behind the trim's own
// story, which is a different failure with a different remedy.
func retentionSnapshots(environ config.Source, args []string, stdout, stderr io.Writer) error {
	client, err := nodeClientFor(environ, args, "retention snapshots", stderr, nil)
	if err != nil {
		return err
	}
	var report retentionReport
	if err := client.get(context.Background(), "/query/retention", &report); err != nil {
		return err
	}
	if len(report.Snapshots) == 0 {
		fmt.Fprintln(stdout, "No node has reported a snapshot. A single-node "+
			"deployment takes none by design: its recovery artefact is "+
			"`crewlet backup`.")
		return nil
	}
	w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NODE\tPOSITIONS\tAGE\tBYTES\tSTATE")
	for _, s := range report.Snapshots {
		positions := make([]string, 0, len(s.Domains))
		for domain, seq := range s.Domains {
			positions = append(positions, fmt.Sprintf("%s %d", domain, seq))
		}
		sort.Strings(positions)
		state, age := "holding", ageOrDash(s.At, report.At)
		if s.Skip != "" {
			// A NODE WITH NO ARTEFACT AND NO REASON STILL GETS A
			// ROW, and so does one whose reason is known: the
			// absence is the answer to "why did the join fail", and
			// dropping the row renders it as a node nobody asked.
			state = "none: " + s.Skip
		}
		if len(positions) == 0 {
			positions = []string{"-"}
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", s.NodeID,
			strings.Join(positions, " / "), age, humanBytes(s.Bytes), state)
	}
	return w.Flush()
}

// retentionAck publishes an operator backup floor.
//
// It exists because the engine cannot see a copy that has left the host, and
// `backup_floor: operator` is the policy that says only such a copy counts.
//
// -taken-at is required, for the route's reason: the acknowledgement is given
// after the copy left, and the backup's age is measured from when the copy was
// taken, never from when somebody said so.
func retentionAck(environ config.Source, args []string, stdout, stderr io.Writer) error {
	var stream, taken *string
	var position *uint64
	client, err := nodeClientFor(environ, args, "retention ack", stderr, func(fs *flag.FlagSet) {
		stream = fs.String("stream", "",
			"the log this acknowledgement is about; required")
		position = fs.Uint64("position", 0,
			"the sequence your copy reaches; required")
		taken = fs.String("taken-at", "",
			"when your copy was taken, as an RFC 3339 instant (2026-11-17T03:00:00Z); required")
	})
	if err != nil {
		return err
	}
	const usage = "usage: crewlet retention ack -stream <name> -position <n> -taken-at <RFC 3339 instant>"
	if strings.TrimSpace(*stream) == "" || *position == 0 {
		fmt.Fprintln(stderr, usage)
		return fmt.Errorf("an acknowledgement moves the floor the trim deletes " +
			"against, so both the log and the sequence have to be named")
	}
	takenAt, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(*taken))
	if err != nil {
		fmt.Fprintln(stderr, usage)
		return fmt.Errorf("-taken-at must say when your copy was taken, as an RFC 3339 "+
			"instant such as 2026-11-17T03:00:00Z: the backup's age is measured from it, "+
			"so it has no default (%q: %w)", *taken, err)
	}
	var answer struct {
		Stream     string    `json:"stream"`
		Position   uint64    `json:"position"`
		Generation uint32    `json:"generation"`
		TakenAt    time.Time `json:"taken_at"`
	}
	path := "/worklet/retention/ack?stream=" + url.QueryEscape(*stream) +
		"&position=" + strconv.FormatUint(*position, 10) +
		"&taken_at=" + url.QueryEscape(takenAt.UTC().Format(time.RFC3339Nano))
	if err := client.post(context.Background(), path, &answer); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "acknowledged %s through %d at generation %d, a copy taken %s\n",
		answer.Stream, answer.Position, answer.Generation, answer.TakenAt.UTC().Format(time.RFC3339))
	return nil
}

// retentionGate evicts a node or takes it back.
//
// ONE FUNCTION FOR BOTH: one gesture with a sign, so the confirmation, printing
// and outcome vocabulary cannot drift.
//
// # One gesture, every identity-claiming log, one line per log
//
// The node judges the gesture once and writes its record to every log the trim
// counts nodes on, so the answer is PER LOG: its own three-valued outcome or the
// refusal that stopped it. A gesture that did not reach every log exits non-zero
// and says how to finish it: the same command with the operation id it answered
// with, which a log already holding the record answers from its own ledger.
func retentionGate(environ config.Source, args []string, stdout, stderr io.Writer, evict bool) error {
	verb := "readmit"
	if evict {
		verb = "evict"
	}
	node, rest := splitSubject(args)
	var confirm, opID *string
	var force *bool
	var past []string
	client, err := nodeClientFor(environ, rest, "retention "+verb, stderr, func(fs *flag.FlagSet) {
		says := "repeat the node id, because this changes whether that machine's records apply"
		if evict {
			says += "; without it, only what the eviction comes to is said"
		}
		confirm = fs.String("confirm", "", says)
		opID = opIDFlag(fs,
			"the operation id an earlier run of this gesture answered with, to "+
				"finish it on the logs it did not reach; empty starts a new one")
		fs.Func("past", "a record that an earlier run named and this node can't read or get past, as "+
			"<stream>@<generation>:<sequence>, to have it decided without that record; repeat it for more", func(at string) error {
			if _, err := statelog.ParsePosition(at); err != nil {
				return err
			}
			past = append(past, at)
			return nil
		})
		if evict {
			force = fs.Bool("force", false,
				"evict a node that still shows as live or away (one that won't "+
					"stop, or isn't coming back), or one this node cannot look for "+
					"(503 eviction_unjudged); only when you know it is gone, or on "+
					"the node itself, to give up its rows")
		} else {
			force = fs.Bool("force", false,
				"readmit a node whose rows are of an earlier generation of a log, of "+
					"one that a restore took from it, or of a log that was deleted, to "+
					"keep what only they hold: re-anchor the log on it then. The refusal "+
					"without this says what that costs")
		}
	})
	if err != nil {
		return err
	}
	if evict && node != "" && *confirm == "" && *opID == "" {
		return evictionCheck(client, node, *force, past, stdout)
	}
	if node == "" || *confirm != node {
		fmt.Fprintf(stderr, "usage: crewlet retention %s <node-id> -confirm <node-id>\n", verb)
		if evict {
			fmt.Fprintf(stderr, "%s\n", rowsGivenUp)
		}
		return fmt.Errorf("an eviction stops a machine's records applying anywhere "+
			"in the fleet and a readmission lets them apply again; repeat the "+
			"node id in -confirm to run %s", verb)
	}

	// THE OPERATION ID IS MINTED HERE, BEFORE THE REQUEST, when the operator brought
	// none. A gesture writes one log after another and the node finishes it whatever
	// happens to this connection, so a timed-out request has very likely done its
	// work, and an id minted by the node was lost with the answer, leaving only a
	// second gesture under a fresh id. It comes from the state log's own mint
	// ([statelog.NewOpID]), under the route's name, so it carries its instant (the node
	// refuses one that does not: no ledger could vouch for it); the node enters that
	// name through [statelog.OpNamePart] because a node id may hold the dot that begins
	// a step. An id the operator brought is held, before anything is asked, to
	// [operationFor], the rule every keyed write here mints and checks its id through.
	gesture, err := operationFor(verb+"-"+statelog.OpNamePart(node), *opID)
	if err != nil {
		return err
	}
	forced := *force
	// THE COMMAND THAT FINISHES THIS GESTURE, with the flags that decide it:
	// -force carried, because a retry without it is judged again against
	// the very lease the operator overrode, and refused.
	again := "-op-id " + gesture
	if forced {
		again += " -force"
	}
	again += pastFlags(past)

	// THE WATERMARK BEFORE AND AFTER, so an operator sees what the gesture
	// did rather than being told it succeeded. The trim floor is what an
	// eviction is FOR — it is how a floor an absent node is pinning gets
	// to move — and a readmission can be refused by exactly that number.
	before, beforeErr := retentionFloors(client)
	var answer gateAnswer
	query := url.Values{"confirm": {node}, "op_id": {gesture}}
	if forced {
		query.Set("force", "true")
	}
	query["past"] = past
	path := fmt.Sprintf("/worklet/retention/%s/%s?%s", verb, url.PathEscape(node),
		query.Encode())
	// PATIENTLY, for the reason [nodeClient.patiently] names: how long a
	// gesture takes is a property of what it waits on — a write per log,
	// each resolved against this node's applier — and not of the network.
	// And for as long as [engine.GateClientWait] says: past the node's own
	// bound on the gesture, so its answer — every log's outcome and what to
	// do about the ones it could not finish — reaches the operator rather
	// than a client timeout that knows none of it. The ten seconds every
	// other verb waits was two of the five-second resolutions a gesture
	// legitimately makes, back to back.
	if err := client.patiently(engine.GateClientWait()).post(context.Background(), path,
		&answer); err != nil {
		var lost noAnswer
		if errors.As(err, &lost) {
			fmt.Fprintf(stderr, "The node did not answer, so what the %s did is "+
				"unknown: it may have reached every log. Run the same command "+
				"again with %s: every log that already holds the record answers "+
				"from its own rows, and only a missing one is written.\n", verb, again)
		}
		// A REFUSAL NAMES WHAT TO DO AS ACTIONS, which this command renders
		// as the flags it has: the node's own sentence names no surface's
		// controls, because the dashboard renders the same refusal. It is
		// the node's JUDGEMENT of the gesture, a 503 included
		// ([nodeRefusal.asJudgement]), and what an action means can turn on
		// which refusal it came with ([gateAdviceContext.refusal]).
		return gateRefused(err, gateAdviceContext{again: again, forced: forced, readmit: !evict, node: node})
	}
	fmt.Fprintf(stdout, "%s %s (operation %s)\n", verb, node, answer.OpID)
	if answer.GivesUp != "" {
		fmt.Fprintf(stdout, "  %s.\n", answer.GivesUp)
	}
	// retry is a log the same command finishes NOW, and keep one it finishes
	// once what its own line names is done — both under this gesture's own
	// operation id, never a fresh one.
	// waits is a log whose record this node applies only once something is done here.
	pending, waits, retry, keep := false, false, false, false
	for _, d := range answer.Domains {
		switch {
		case d.Outcome == string(statelog.OutcomeUnknown) && d.Unvouched:
			// NOT FOR THIS NODE TO SETTLE: its line below sends the
			// gesture elsewhere, because asking this node again answers
			// the same way every time.
			fmt.Fprintf(stdout, "  %s: unknown (this node cannot tell whether "+
				"the record is on the log)\n", d.Domain)
		case d.Outcome == string(statelog.OutcomeUnknown):
			// NO POSITION, which is the whole content of unknown: printed
			// as "at 0" it read as a record landed at the log's origin.
			fmt.Fprintf(stdout, "  %s: unknown (the record may or may not be "+
				"on the log)\n", d.Domain)
		case d.Outcome != "" && d.Position != nil:
			fmt.Fprintf(stdout, "  %s: %s at %s %d\n", d.Domain, d.Outcome,
				d.Position.Stream, d.Position.Seq)
			pending = pending || d.Outcome == string(statelog.OutcomePending)
		case d.Outcome != "":
			fmt.Fprintf(stdout, "  %s: %s\n", d.Domain, d.Outcome)
			pending = pending || d.Outcome == string(statelog.OutcomePending)
		case d.Reason != "":
			fmt.Fprintf(stdout, "  %s: not written (%s): %s\n", d.Domain, d.Reason, d.Error)
		default:
			fmt.Fprintf(stdout, "  %s: no outcome: %s\n", d.Domain, d.Error)
		}
		for _, says := range []string{d.GivesUp, d.ReanchorGivesUp} {
			if says != "" {
				fmt.Fprintf(stdout, "    %s\n", says)
			}
		}
		// WHAT TO DO ABOUT A LOG THE GESTURE DID NOT FINISH, or one whose
		// record waits on a reanchor: the node's
		// sentence, then its actions as this command's own flags — and
		// only where it has some: running the command again is the
		// remedy for some refusals and a loop for others. The same
		// gesture again is said once, below, for every log it finishes.
		if d.Hint != "" {
			fmt.Fprintf(stdout, "    %s\n", d.Hint)
			waits = waits || d.Outcome == string(statelog.OutcomePending)
		}
		retry = retry || slices.Contains(d.Actions, string(statelog.GateRetrySameOp))
		keep = keep || slices.ContainsFunc(d.Actions, func(a string) bool {
			return statelog.GateAction(a).KeepsOperation()
		})
		for _, line := range gateAdvice(d.Actions, gateAdviceContext{
			again: again, forced: forced, readmit: !evict, node: node,
			stream: d.Stream, past: d.Past, perLog: true}) {
			fmt.Fprintf(stdout, "    %s\n", line)
		}
	}
	if pending {
		// THE THREE-VALUED OUTCOME, said plainly. A gate the operator
		// believes has landed and which is only durable is the
		// difference between a node that has stopped writing and one
		// that is about to.
		how := "the gate takes effect as each data node reaches it."
		if waits {
			// NEVER THAT IT FINISHES BY ITSELF: this node's applier stands on
			// such a log until somebody does what the line says.
			how = "where its line above says what it waits for, this node applies it only " +
				"after that. On any other the gate takes effect as each data node reaches it."
		}
		fmt.Fprintln(stdout, "  A pending log holds the record durably and this node "+
			"has not applied it yet: "+how)
	}
	if !answer.Complete {
		// NOT A FAILURE TO RETRY BLINDLY: the logs that answered hold
		// their record, a fresh operation id would be a second gesture
		// rather than this one finished, and a log whose refusal no
		// retry clears is not offered one — its own line above says
		// what does.
		if !retry && keep {
			// NOT NOW, AND NOT AFRESH. A log waiting on a larger ceiling
			// or a reanchor is finished by THIS gesture once that is done:
			// a fresh operation id would write every log that already
			// holds the record again, re-dating each eviction.
			return fmt.Errorf("the %s of %s did not reach every log: do what each "+
				"log's line names, then run it again with %s, because a fresh operation id "+
				"would write the logs that already hold the record again",
				verb, node, again)
		}
		if !retry {
			return fmt.Errorf("the %s of %s did not reach every log, and running "+
				"it again cannot finish it: each log's line says what does", verb, node)
		}
		fmt.Fprintf(stdout, "  The gesture has not reached every log. Run it again "+
			"with %s to finish it: a log that already holds the record answers "+
			"from its own rows and is not written twice.\n", again)
		return fmt.Errorf("the %s of %s did not reach every log; run it again "+
			"with %s", verb, node, again)
	}
	if evict {
		fmt.Fprintf(stdout, "  %s stays COUNTED for about %s, so a live node is "+
			"certain to have read its own tombstone before the trim passes it.\n",
			node, evictionFenceWindow)
		fmt.Fprintf(stdout, "  %s\n", rowsGivenUp)
	}
	after, afterErr := retentionFloors(client)
	if err := errors.Join(beforeErr, afterErr); err != nil {
		fmt.Fprintf(stdout, "  The trim floors could not be read, so no watermark "+
			"is printed: %v\n", err)
		return nil
	}
	now := make(map[string]string, len(after))
	for _, d := range after {
		now[d.domain] = d.floor
	}
	for _, d := range before {
		after, ok := now[d.domain]
		if !ok {
			after = "-"
		}
		fmt.Fprintf(stdout, "  %s trim floor %s → %s\n", d.domain, d.floor, after)
	}
	return nil
}

// gateRefused is err as a gate verb ends with it: where the node refused, with what to do about that as the flags this command has.
func gateRefused(err error, c gateAdviceContext) error {
	refused, is := errors.AsType[*nodeRefusal](err)
	if !is {
		return err
	}
	refused = refused.asJudgement()
	c.refusal = refused.Code
	if advice := gateAdvice(refused.Actions, c); len(advice) > 0 {
		return fmt.Errorf("%w\n  %s", refused, strings.Join(advice, "\n  "))
	}
	return refused
}

// evictionCheck says what evicting node comes to, as a node of the fleet answers it, and that nothing was done. WHERE NO ANSWER COMES the
// eviction can be confirmed all the same: it's for a fleet that isn't whole. WHATEVER THE CHECK IS REFUSED WITH THE EVICTION IS TOO, a 503
// included, so -confirm alone is no way on there. NOT THE OTHER WAY ROUND: a log refuses its own record as it's written, as where past has to
// name one first, and the eviction's answer says so. past is asked of no log here, and goes into the command that evicts.
func evictionCheck(client *nodeClient, node string, force bool, past []string, stdout io.Writer) error {
	query := url.Values{authz.DryRunQuery: {"true"}}
	if force {
		query.Set("force", "true")
	}
	var says evictionCheckAnswer
	err := client.post(context.Background(), "/worklet/retention/evict/"+url.PathEscape(node)+"?"+query.Encode(), &says)
	if _, unanswered := errors.AsType[noAnswer](err); err != nil && !unanswered {
		return gateRefused(err, gateAdviceContext{check: true, forced: force, node: node, past: past})
	}
	fmt.Fprintf(stdout, "evict %s\n", node)
	nothing := err == nil && says.AllRead
	if err != nil {
		fmt.Fprintf(stdout, "  What that gives up couldn't be read: %v\n", err)
	} else if says.GivesUp != "" {
		fmt.Fprintf(stdout, "  %s.\n", says.GivesUp)
	}
	for _, d := range says.Domains {
		nothing = nothing && d.GivesUp == ""
		for _, sentence := range []string{d.GivesUp, d.ReanchorGivesUp} {
			if sentence != "" {
				fmt.Fprintf(stdout, "  %s: %s.\n", d.Domain, sentence)
			}
		}
	}
	if nothing {
		fmt.Fprintln(stdout, "  No log is known to lose anything by it.")
	}
	fmt.Fprintf(stdout, "  %s\n", rowsGivenUp)
	again := "-confirm " + node
	if force {
		again += " -force"
	}
	return fmt.Errorf("nothing was evicted yet: an eviction stops that machine's records applying anywhere in the fleet. To evict it, "+
		"run this again with %s. A log can still refuse it then, and its line says what to do", again+pastFlags(past))
}

// pastFlags is past as the flags that name it again.
func pastFlags(past []string) string {
	var flags strings.Builder
	for _, at := range past {
		flags.WriteString(" -past " + at)
	}
	return flags.String()
}

// evictionCheckAnswer is what the eviction's route answers a check with, as this command reads it.
type evictionCheckAnswer struct {
	GivesUp string       `json:"gives_up"`
	AllRead bool         `json:"all_read"`
	Domains []gateDomain `json:"domains"`
}

// gateAnswer is the gate routes' answer as this command reads it — a shape of
// its own, for [retentionReport]'s reason.
type gateAnswer struct {
	Node     string       `json:"node"`
	Evicted  bool         `json:"evicted"`
	OpID     string       `json:"op_id"`
	Complete bool         `json:"complete"`
	Domains  []gateDomain `json:"domains"`

	// GivesUp is the node's sentence on as of when it is known what an
	// evicted node had read.
	GivesUp string `json:"gives_up"`
}

// gateDomain is one log's answer: an outcome and its position, or the reason
// and the error that stopped it.
type gateDomain struct {
	Domain  string `json:"domain"`
	Stream  string `json:"stream"`
	OpID    string `json:"op_id"`
	Outcome string `json:"outcome"`

	// Unvouched marks an `unknown` this node cannot settle: its operation
	// ledger may have lost the row the operation needs, so the same
	// gesture through it answers the same way every time.
	Unvouched bool `json:"unvouched"`

	// Position is ABSENT for an unknown outcome, and a pointer so that
	// absence is observable rather than a zero position that reads as a
	// record at the log's origin.
	Position *gatePosition `json:"position"`

	// GivesUp is the node's sentence on what the evicted node had read of
	// this log that the log doesn't hold.
	GivesUp string `json:"gives_up"`

	// ReanchorGivesUp is its sentence on what a re-anchor there gives up of what the log holds, once the node is evicted.
	ReanchorGivesUp string `json:"reanchor_gives_up"`

	Reason string `json:"reason"`
	Error  string `json:"error"`

	// Past is each record to name with -past, beside the action that says so.
	Past []string `json:"past"`

	// Actions and Hint are the node's own judgement of a log the gesture
	// did not finish: what to do, as values this command renders as its
	// own flags ([gateAdvice]), and the sentence saying why in no
	// surface's vocabulary. Absent on a finished log.
	Actions []string `json:"actions"`
	Hint    string   `json:"hint"`
}

// gatePosition is where a log's record is durable.
type gatePosition struct {
	Stream     string `json:"stream"`
	Generation uint32 `json:"generation"`
	Seq        uint64 `json:"seq"`
}

// gateAdviceContext is what [gateAdvice] needs to spell an action as a
// command: the flags that finish this gesture, whether it was forced or is a
// readmission, and — for one log's line — which log.
type gateAdviceContext struct {
	again   string
	forced  bool
	readmit bool
	node    string
	stream  string
	past    []string

	// refusal is the code of the refusal the actions came with — empty
	// for a log's line under a 200 — because one action names a
	// different thing to wait for under each refusal that sends it
	// ([waitAdvice]).
	refusal string

	// perLog is a line under one log of a 200, where the same gesture
	// again is said once below for every log it finishes rather than on
	// each.
	perLog bool

	// check is a refusal of what an eviction comes to, which has no operation to finish.
	check bool
}

// gateAdvice renders the node's remedy actions as what to type.
//
// # Why the command line renders them, and not the node
//
// The node used to send one sentence in this command's vocabulary — "evict it
// with -force", "run it again without -op-id", "(-api)" — and the dashboard
// rendered that sentence word for word beside a dialog with none of those
// flags. So the node now says WHAT to do as a closed set of actions and a
// sentence naming no surface's controls, and each surface says HOW: here, as
// flags. An action this build does not know renders nothing, and the node's
// sentence above it still says what it is.
func gateAdvice(actions []string, c gateAdviceContext) []string {
	var out []string
	for _, a := range actions {
		switch statelog.GateAction(a) {
		case statelog.GateRetrySameOp:
			switch {
			case c.perLog:
			case c.check:
				out = append(out, "run it again in a moment")
			default:
				out = append(out, "run it again with "+c.again)
			}
		case statelog.GateNewGesture:
			out = append(out, "run it again without -op-id, so it takes a fresh one")
		case statelog.GateForce:
			switch {
			case c.forced:
			case c.readmit:
				out = append(out, "or, to keep what only "+c.node+"'s rows hold, readmit it with -force and "+
					"re-anchor there: `crewlet retention reanchor` on "+c.node+" says what that gives up")
			case c.check:
				out = append(out, "or, if you know "+c.node+" is gone, evict it with -confirm "+c.node+" -force"+pastFlags(c.past)+". With "+
					"-force alone this says what that gives up")
			default:
				out = append(out, "or, if you know "+c.node+" is gone, evict it with "+
					"-force")
			}
		case statelog.GateOtherNode:
			out = append(out, "run it through another node the fleet still counts: "+
				"-api <that node> "+c.again)
		case statelog.GateReanchor:
			out = append(out, "crewlet retention reanchor -stream "+c.stream+
				", then run this again with "+c.again)
		case statelog.GateMoreRoom:
			out = append(out, "give "+c.stream+" more room with `crewlet fleet set`, then "+
				"run this again with "+c.again)
		case statelog.GateNameRecord:
			out = append(out, "to go past it, run this again with "+c.again+pastFlags(c.past))
		case statelog.GateWait:
			if line := waitAdvice(c.refusal); line != "" {
				out = append(out, line)
			}
		}
	}
	return out
}

// waitAdvice is where to watch what a refusal's `wait` waits on — keyed on the
// REFUSAL, never on the verb, because each waits on something else: an
// eviction's on the node being gone, a readmission's on the node catching up.
//
// Nothing for a refusal this build does not know: the node's own hint above
// the line still says what it waits on, and a guess here would contradict it.
func waitAdvice(refusal string) string {
	switch refusal {
	case "eviction_refused":
		return "its LIVE column in `crewlet retention status` reads no once it is " +
			"gone; then run this again"
	case "readmission_refused":
		return "its SEQ in `crewlet retention status`, at the domain's own GEN, " +
			"says when it has caught up, and `crewlet retention snapshots` whether " +
			"a peer can donate one; then run this again"
	}
	return ""
}

// rowsGivenUp is what an eviction decides about the node's own rows, said before it is
// confirmed and again once it is done. The dashboard's dialog and docs/guides/retention.md
// say the same.
const rowsGivenUp = "Rows only that node holds can be lost: it keeps them until it takes " +
	"another node's snapshot, which replaces them."

// evictionFenceWindow is how long an evicted node stays counted, as this
// command says it.
//
// A STRING rather than the constant, because the CLI is a client: importing
// the engine's own value would make an older binary print a window a newer
// node is not using, which is worse than printing an approximation and saying
// "about".
const evictionFenceWindow = "a minute"

// retentionFloors reads each domain's published floor, for the before-and-after
// print, in the report's own domain order.
//
// A FAILURE NEVER FAILS THE GESTURE — it has already run, and failing here
// would report a failure that did not happen — but it is SAID rather than
// swallowed. Swallowed, it hid for as long as this file existed that these
// reads decoded nothing from any real node: the gesture promised a watermark
// and printed none, and nothing looked wrong.
func retentionFloors(client *nodeClient) ([]domainFloor, error) {
	var report retentionReport
	if err := client.get(context.Background(), "/query/retention", &report); err != nil {
		return nil, err
	}
	out := make([]domainFloor, 0, len(report.Domains))
	for _, d := range report.Domains {
		out = append(out, domainFloor{domain: d.Domain, floor: d.floorOrDash()})
	}
	return out, nil
}

// domainFloor is one domain's published floor, as the watermark print reads
// it: the number where one is published, and a dash or `unreadable` where
// none is — never a zero standing in for no conclusion.
type domainFloor struct {
	domain string
	floor  string
}

func ceilingOrDash(maxBytes uint64) string {
	if maxBytes == 0 {
		// A LOG WITH NO CEILING is a real setting, and printing `0`
		// would read as the opposite — a log that may hold nothing.
		return "none"
	}
	return humanBytes(int64(maxBytes))
}

func reserveOrDash(reserve uint64) string {
	if reserve == 0 {
		// A LOG THAT KEEPS NO RESERVE — one claiming no identity, or
		// one with no ceiling to keep it under — rather than one whose
		// reserve is empty: nothing is ever written into it.
		return "-"
	}
	return humanBytes(int64(reserve))
}

func headroomOrDash(fraction *float64) string {
	if fraction == nil {
		// NOT ZERO. A fraction of an unknown ceiling is not zero
		// headroom, and zero is what the one alarm an operator cannot
		// ignore fires on.
		return "-"
	}
	return fmt.Sprintf("%.0f%%", *fraction*100)
}

func perDayOrDash(perDay *uint64) string {
	if perDay == nil {
		// NOT ZERO. A log nobody has measured — compacted, younger
		// than a day, or on a node that has not ticked — is not a log
		// that took in nothing, and `0 B` is the value that says it
		// did.
		return "-"
	}
	return humanBytes(int64(*perDay))
}

func yesNo(v bool) string {
	if v {
		return "yes"
	}
	return "no"
}

// noteOrStamp is a node row's last column: its tombstone, the absence of any
// report, one that can't be read, or when it last reported.
//
// A NODE THAT HAS NEVER REPORTED is said so rather than printed as `-`: it is
// counted at position zero and blocks every term derived from the counted
// set, and the row is how an operator finds the block's cause.
func noteOrStamp(n retentionNode) string {
	if n.Evicted != nil {
		if !n.Evicted.Effective {
			// INSIDE THE FENCE WINDOW the node is still counted, and
			// an operator reading an unchanged floor beside a bare
			// "evicted" runs the gesture again.
			return fmt.Sprintf("evicted by %s, still counted until %s",
				n.Evicted.By, stampOrDash(n.Evicted.EffectiveAt))
		}
		return fmt.Sprintf("evicted by %s, effective %s", n.Evicted.By,
			stampOrDash(n.Evicted.EffectiveAt))
	}
	if len(n.EvictedOn) > 0 {
		return "evicted on " + strings.Join(n.EvictedOn, ", ")
	}
	if n.RowUnreadable {
		return "row can't be read"
	}
	if n.At.IsZero() {
		return "no position yet"
	}
	return stampOrDash(n.At)
}

func stampOrDash(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func ageOrDash(at, now time.Time) string {
	if at.IsZero() {
		return "-"
	}
	return roundSeconds(now.Sub(at).Seconds()) + " ago"
}

func roundSeconds(seconds float64) string {
	if seconds <= 0 {
		return "-"
	}
	return (time.Duration(seconds) * time.Second).Round(time.Second).String()
}
