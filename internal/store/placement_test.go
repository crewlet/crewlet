package store_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/store/storetest"
)

// EVERY TABLE IN THIS FILE ANSWERS "WHO HAS TO AGREE ON IT?" IN WRITING.
//
// Anything the COMPANY has to agree on belongs in the coordination store, never
// in a file one process owns exclusively. Migrations 0010-0013 and 0028
// repaired that five times: a table had a migration describing shared state and
// a per-node placement, and nothing compared the two because the rule was prose.
//
// The gate cannot judge what a table MEANS. It makes the judgement
// un-skippable: every table appears below with an answer and a reason, two-sided,
// so a table without one fails and so does an entry for a gone table. The
// REPLICATED estate's gate is internal/storegate.
func TestEveryNodeTableSaysWhoHasToAgreeOnIt(t *testing.T) {
	t.Parallel()

	declared := storetest.Tables(t, store.EstateNode)
	if len(declared) == 0 {
		t.Fatal("no tables were derived from the node estate's schema; this " +
			"guard is watching an estate it cannot see and would pass " +
			"whatever the tree did")
	}

	placed := map[string]bool{}
	for _, p := range nodeEstatePlacements {
		if placed[p.Table] {
			t.Errorf("%s is declared twice, so one of the two reasons is "+
				"unread and neither is the answer", p.Table)
		}
		placed[p.Table] = true
		if strings.TrimSpace(p.Why) == "" {
			t.Errorf("%s has no reason — the point of the entry is the "+
				"sentence, not the row", p.Table)
		}
	}

	var undeclared []string
	for name := range declared {
		if !placed[name] {
			undeclared = append(undeclared, name)
		}
	}
	slices.Sort(undeclared)
	for _, name := range undeclared {
		t.Errorf("%s is a table in the node's own file and nothing says who "+
			"has to agree on it.\n"+
			"\tThis file is owned exclusively by one process, so a fact the "+
			"COMPANY has to agree on cannot live here: every node would read "+
			"its own copy and draw a fleet of one. That mistake has been made "+
			"nine times and repaired in five migrations — read "+
			"internal/store/schema/node/0010 before answering. If the answer "+
			"is genuinely 'this node alone', add it to nodeEstatePlacements "+
			"with the reason; if it is 'the whole company', it belongs in "+
			"internal/coord instead.", name)
	}

	// AND THE OTHER DIRECTION, which is what stops this list becoming a
	// museum: an entry whose table left the estate is a reason nobody can
	// check, sitting where the next reader will take it for a live one.
	var stale []string
	for _, p := range nodeEstatePlacements {
		if !declared[p.Table] {
			stale = append(stale, p.Table)
		}
	}
	slices.Sort(stale)
	for _, name := range stale {
		t.Errorf("%s is declared here and is not a table of the node estate "+
			"— it moved, or it was dropped. Delete the entry, so the list "+
			"stays a description of this file rather than of one it used to be",
			name)
	}

	t.Logf("node estate: %d table(s), all placed", len(declared))
}

// placement is one node-estate table and the answer it gives.
type placement struct {
	// Table is the name the schema declares.
	Table string

	// Why answers "who has to agree on this, and what would a peer's copy
	// get wrong?" — in terms of the FACT rather than of the code. "The
	// scheduler writes it" is not an answer; "this node's audit row for the
	// fires it ran, the claim to run one being coordination's" is.
	Why string
}

// nodeEstatePlacements is every table in the node's own database, with the
// case for it being there rather than in coordination.
//
// ORDERED BY WHAT THEY ARE, not alphabetically, because the groups are the
// argument: four kinds of thing end up in a file one process owns, and a new
// table almost always belongs to one of them.
var nodeEstatePlacements = []placement{
	// -----------------------------------------------------------------
	// This node's own record of what it did. Nobody else's copy is even
	// meaningful: two nodes ran different turns.
	// -----------------------------------------------------------------
	{
		Table: "crewlet_events",
		Why: "The audit log of what THIS node did. A publish listener writes " +
			"it inline on the publishing node, so there is no consumer group " +
			"and no two nodes can write one row. A peer's copy is a different " +
			"node's history, not a stale version of this one. On a data node " +
			"it also holds the custody batches of nodes without `data` that " +
			"this node KEEPS — taken from a group, so two nodes can write one " +
			"batch, and a create-only claim in coordination decides the one " +
			"that keeps it (custody_unsettled).",
	},
	{
		Table: "custody_unsettled",
		Why: "This node's record that it wrote a stateless node's batch and " +
			"has not yet learned whether it keeps it. Which node keeps a batch " +
			"is the company's answer and lives in coordination; this is only " +
			"the question THIS node still has to ask about its own rows, so a " +
			"peer's copy would be a question about rows the peer never wrote.",
	},
	{
		Table: "custody_unsettled_rows",
		Why: "The identities of the rows of the batches above, keyed on the " +
			"event log's own (time, id) so every count that leaves a batch in " +
			"flight out seeks it from the row it counts. Rows THIS node wrote " +
			"and has not heard back about, so it goes where custody_unsettled " +
			"goes.",
	},
	{
		Table: "custody_settled",
		Why: "The custody batches this node has SETTLED, so a redelivery of one " +
			"writes nothing: its kept rows stay counted, and a copy the fleet " +
			"keeps elsewhere is not written back. A fact about what this node " +
			"wrote and heard, swept with its event log.",
	},
	{
		Table: "usage_rederive",
		Why: "Which of this node's own days a custody settle changed since its " +
			"usage publisher last derived them: a batch settled as kept makes " +
			"rows count on whatever day they fall, and only this node derives " +
			"its days. What the fleet agrees on is the day it then publishes, " +
			"which is the replicated usage domain's; a peer's copy would name " +
			"days of rows the peer does not hold.",
	},
	{
		Table: "usage_day_windows",
		Why: "The instants this node's usage publisher first cut each of its " +
			"days on, so a day derived again after the company's clock moved " +
			"counts the instants its first derivation did. Only this node " +
			"derives its days; what the fleet agrees on is the record it " +
			"publishes under each label, and a peer's copy would describe cuts " +
			"of rows the peer does not hold.",
	},
	{
		Table: "usage_republished",
		Why: "The usage log's generation on every data node as this node's " +
			"usage publisher last republished every day it holds under, so a " +
			"peer's reanchor seen once — on the first beat after a restart " +
			"included — is answered once. Only this node publishes its days; " +
			"which reanchors it has answered is a fact about its own publisher.",
	},
	{
		Table: "usage_owed",
		Why: "The usage records this node's rows hold and the usage log lost, or " +
			"a snapshot is about to replace, until this node has put them back on " +
			"the log. What the fleet agrees on is the record it then publishes; " +
			"which ones it still has to is its own.",
	},
	{
		Table: "usage_saved",
		Why: "Which rows this node last looked through for those records: a " +
			"fact about its own file, as usage_republished is.",
	},
	{
		Table: "usage_start",
		Why: "Which start of this node writes its rows now, whether a check has said " +
			"which life of the file it belongs to, and the edition its usage days last " +
			"went out under: what this one file is, which a copy of it is not.",
	},
	{
		Table: "usage_lives",
		Why: "Which usage days each start's rows count in. Only this node derives " +
			"them; what the fleet agrees on is the days it publishes.",
	},
	{
		Table: "usage_watermark",
		Why: "The oldest of this node's own days its usage publisher has not " +
			"confirmed published whole, which its next start derives again — " +
			"the tail of the day the node stopped in. Only this node derives its " +
			"days, from rows only it holds.",
	},
	{
		Table: "crewlet_event_parties",
		Why:   "The party index over the rows above, and it goes where they go.",
	},
	{
		Table: "crewlet_spend_days",
		Why: "Each spend record's tokens per day they were charged in, an index " +
			"over the event log's spend rows, and it goes where they go.",
	},
	{
		Table: "crewlet_turn_origins",
		Why: "What started each turn, an index over the event log's turn-start " +
			"rows, and it goes where they go.",
	},
	{
		Table: "alarm_standing",
		Why: "The alarm instances this node's tracker has up, kept so its first " +
			"evaluation after a restart diffs against them rather than raising " +
			"every standing alarm again. Each node evaluates its own alarms.",
	},
	{
		Table: "node_last_start",
		Why: "This node's release and the settings of its own file as its last " +
			"start found them, so the next one can say what is not what it was. " +
			"Each node runs its own build on its own file; what the company reads " +
			"is the node_changed record this one publishes of what moved.",
	},
	{
		Table: "harness_release_seen",
		Why: "Each release a harness's runs reported on this node, so that its " +
			"first run on another is noticed. What a box runs is what is " +
			"installed where this node keeps its boxes, which is no other node's.",
	},
	{
		Table: "mcp_instance_down",
		Why: "When each tool server instance this node holds stopped serving, " +
			"read back so an outage keeps its start across a restart. Each " +
			"node runs and dates its own instances.",
	},
	{
		Table: "llm_sign_in_window",
		Why: "The newest reading of each sign-in's limit windows this node's " +
			"calls heard, read back at an apply so an LLM fleet balances on what " +
			"its members last reported. Each node hears its own calls.",
	},
	{
		Table: "scheduled_runs",
		Why: "This node's audit row for the fires it ran. The half the FLEET " +
			"has to agree on — 'may I start this fire' — is in coordination, " +
			"and the split is argued at internal/schedule/sharedclaim.go: it " +
			"used to be here alone, and a duty moving between nodes gave the " +
			"new holder an empty ledger, so every company got two standups.",
	},

	// -----------------------------------------------------------------
	// A local cache of something coordination already decides. The
	// authority is elsewhere; the row here is for history and for reading
	// without a round trip.
	// -----------------------------------------------------------------
	{
		Table: "company_config",
		Why: "The revision payloads this node has seen, kept for its history, " +
			"its diffs and its revert targets. WHICH revision is current is " +
			"the activation pointer in coordination — that half moved out in " +
			"migration 0010 precisely because each node was reading its own " +
			"row and drawing a fleet of one. The local write is best effort.",
	},

	// -----------------------------------------------------------------
	// A per-node OBSERVATION about shared infrastructure. Two nodes
	// legitimately hold different answers, which is what makes a shared
	// copy wrong rather than merely unnecessary.
	// -----------------------------------------------------------------
	{
		Table: "stream_identity",
		Why: "What this node last saw of each stream's identity, which is how " +
			"it detects a recreated stream. Two nodes can legitimately have " +
			"seen different generations, so a shared value would destroy the " +
			"comparison this exists to make.",
	},
	{
		Table: "statelog_adoption",
		Why: "This node's own progress through adopting a replicated estate " +
			"file. It describes a local file operation and means nothing on " +
			"a peer.",
	},
	{
		Table: "statelog_diverged",
		Why: "This node's own finding that a log diverged from ITS rows — " +
			"no log derives it and a peer's rows are not the ones it is about, " +
			"and it has to outlive both a restart and the log losing the " +
			"record it was found by. Not replicated, because an adoption " +
			"replaces that file at exactly the moment the finding has to be " +
			"judged against the file that replaced it.",
	},
	{
		Table: "statelog_peer_shown",
		Why: "What THIS node last read of a peer's row that it refuses a log " +
			"over or that can't be read any more, for a start beside that row. " +
			"What it judges by it is its own rows, and has to outlive the " +
			"replicated file.",
	},
	{
		Table: "statelog_read_to",
		Why: "How far THIS node ever read each log, which it holds its rows " +
			"to once its replicated file was lost or replaced: beside that " +
			"file, or it would go with what it speaks for.",
	},

	{
		Table: "fleet_keys",
		Why: "The fleet's own keys as THIS node last read them, sealed. Which " +
			"there are is coordination's to say; what a node sealed has to " +
			"open while its own disk is there, whatever became of the store.",
	},

	// -----------------------------------------------------------------
	// An index over rows that live in the other estate. Derived, droppable
	// and rebuilt locally, so every node maintains its own.
	// -----------------------------------------------------------------
	{
		Table: "chat_docs",
		Why: "The chat keyword index's document side, and it is this node's " +
			"for the same reason kb_docs is: it is derived from replicated " +
			"rows by a local walk, so a peer's copy buys nothing a rebuild " +
			"does not.",
	},
	{
		Table: "chat_postings",
		Why:   "The inverted list over the documents above, and it goes where they go.",
	},
	{
		Table: "chat_index_state",
		Why: "How far THIS node has indexed the chat log and followed its " +
			"erasures, and whether it is dropping its index to rebuild it. A " +
			"watermark is a fact about one node's progress — two nodes are " +
			"legitimately at different positions — so an agreed value would " +
			"destroy the comparison it exists to make, and a rebuild is this " +
			"node's answer to its own estate being replaced.",
	},
	{
		Table: "chat_index_rooms",
		Why: "Each room's share of the chat index — its documents and their " +
			"tokens — which a search sums over the rooms it searches. It " +
			"describes the index this node actually holds, a walk behind or " +
			"ahead of a peer's, so the statistics a score reads have to be " +
			"the ones of the postings it reads.",
	},
	{
		Table: "chat_index_speakers",
		Why: "The number this node's index files each speaker's documents " +
			"under, given in the order its own walk met them, so another " +
			"node's numbers name other speakers.",
	},
	{
		Table: "chat_index_writers",
		Why: "How many of each room's indexed documents each speaker wrote, " +
			"and between which numbers: this node's own numbers, of the " +
			"documents this node holds.",
	},
	{
		Table: "chat_index_terms",
		Why: "How many of each room's indexed documents carry each term — the " +
			"document frequency a chat search sums over the rooms it " +
			"searches. Derived from this node's own postings and moved with " +
			"them, so it goes where they go.",
	},
	{
		Table: "change_docs",
		Why: "The index of Gitlet changes' words, derived from replicated rows by this node's own " +
			"walk; a peer's copy buys nothing a rebuild does not.",
	},
	{
		Table: "change_postings",
		Why:   "The inverted list over those documents; it goes where they go.",
	},
	{
		Table: "change_index_state",
		Why: "How far THIS node has walked the changes, where its first build began and how far back it " +
			"has reached, and the newest snapshot of them its index was decided from, which a read " +
			"compares with its own; a fact about one node's progress.",
	},
	{
		Table: "kb_docs",
		Why: "The lexical search index's document side, built asynchronously " +
			"behind replicated rows and droppable wholesale when the analyzer " +
			"changes. Rebuilding it is a local walk, so a peer's copy buys " +
			"nothing and a stale one would be worse than none.",
	},
	{
		Table: "kb_postings",
		Why: "The inverted list behind the documents above. Same lifecycle: " +
			"derived from replicated rows, rebuilt locally, never agreed on.",
	},
	{
		Table: "kb_terms",
		Why: "How many of those documents hold each term, moved by the " +
			"transaction that writes them, so it goes where they go.",
	},
	{
		Table: "kb_corpus",
		Why: "How many documents those are and how long they are together, moved " +
			"by the transaction that writes them, so it goes where they go.",
	},
	{
		Table: "page_links",
		Why: "The backlinks: which indexed page or task body carries which " +
			"page's address. Derived by the lexical indexer from the text it " +
			"already reads, cascading from the document row, rebuilt by the " +
			"same local walk — so, like the index, never agreed on.",
	},
}

// THE NODE ESTATE'S ANSWERS AND THE PUBLISHED PAGE ARE THE SAME LIST.
//
// docs/concepts/architecture.md § "Where state lives" is what an operator
// reads to find where a fact is kept, and its first table enumerates this
// estate by hand, which goes stale on the first table somebody adds. This is
// the guard, in the idiom of internal/events/categorydoc_test.go, failing both
// ways.
//
// The node estate only, deliberately: the page describes the REPLICATED estate
// by family, because sixty rows would be a schema dump. A new replicated table
// can arrive unnamed there; internal/storegate's applier gate covers it
// instead, failing a write unless its author says why.
func TestTheArchitecturePageNamesEveryNodeTable(t *testing.T) {
	t.Parallel()

	page := estatePage(t)
	node, replicated := storetest.Tables(t, store.EstateNode), storetest.Tables(t, store.EstateReplicated)

	names := make([]string, 0, len(node))
	for name := range node {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if !strings.Contains(page, "`"+name+"`") {
			t.Errorf("%s is a table in this node's own file and %s does not "+
				"name it — an operator looking for where their data lives has "+
				"no way to learn it exists, and nothing else in the tree tells "+
				"them", name, estateDoc)
		}
	}

	// The other direction, over the names the section carries that look
	// like one of ours. A name the page keeps after its table is dropped is
	// a row pointing at nothing, which reads exactly like a live one.
	for _, name := range backtickedTableNames(page) {
		if node[name] || replicated[name] {
			continue
		}
		t.Errorf("%s names `%s` as a table this node holds, and neither "+
			"estate declares it any more — the row points at nothing",
			estateDoc, name)
	}
}

// estateDoc is the operator-facing map of where each fact is kept.
const estateDoc = "docs/concepts/architecture.md"

// The section, and the two subsections inside it that are about the STORE.
const (
	estateHeading  = "## 5. Where state lives"
	storeSubsector = "**This node alone — the store.**"
	kvSubsector    = "**The whole company — coordination KV.**"
)

// estatePage reads the part of that section that describes the two database
// files, and stops where the coordination estate begins.
//
// NOT THE WHOLE FILE, and not even the whole section. The rest of the page
// names tables in prose for other reasons, so a whole-file read would accept a
// table mentioned anywhere as a table placed somewhere. And the section's own
// last two subsections are about the coordination KV and the streams, whose
// BUCKETS are named `crewlet_leases`, `crewlet_epochs`, `crewlet_ledger` and so
// on — names that look exactly like this engine's tables and are not tables at
// all. Reading past that boundary made the reverse direction report twenty
// buckets as dropped tables.
func estatePage(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(sourcetree.Root(t), filepath.FromSlash(estateDoc)))
	if err != nil {
		t.Fatalf("read %s: %v", estateDoc, err)
	}
	page := string(body)
	start := strings.Index(page, estateHeading)
	if start < 0 {
		t.Fatalf("%s no longer has a %q section, so this guard is reading "+
			"nothing and would pass whatever the page said", estateDoc, estateHeading)
	}
	rest := page[start+len(estateHeading):]
	from := strings.Index(rest, storeSubsector)
	if from < 0 {
		t.Fatalf("%s's %q section no longer opens the store's own tables with "+
			"%q, so this guard cannot find them", estateDoc, estateHeading, storeSubsector)
	}
	rest = rest[from:]
	to := strings.Index(rest, kvSubsector)
	if to < 0 {
		t.Fatalf("%s's %q section no longer reaches %q, so this guard would "+
			"read the coordination buckets as tables", estateDoc, estateHeading, kvSubsector)
	}
	return rest[:to]
}

// backtickedTableNames is every `snake_case` name the section carries that
// could be one of this engine's tables.
//
// Splitting on the backtick puts the SPANS BETWEEN a pair at odd indices, so
// those are the code spans and everything else is prose.
func backtickedTableNames(page string) []string {
	var out []string
	spans := strings.Split(page, "`")
	for i := 1; i < len(spans); i += 2 {
		name := strings.TrimSpace(spans[i])
		if !isTableish(name) || slices.Contains(out, name) {
			continue
		}
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// isTableish reports whether a backticked token could be one of this engine's
// table names: lower-case, underscore-separated, and carrying one of the
// prefixes the two schemas actually use.
//
// PREFIXES RATHER THAN A SHAPE TEST, because `store_dir`, `node_id` and
// `search_shard` are all lower-case snake_case and none of them is a table.
// Keyed on the prefix, the false-positive set is empty and the false-negative
// set is a table whose name starts with something new — which the FIRST
// direction of this test catches, since that table is in the schema.
func isTableish(s string) bool {
	for _, prefix := range []string{
		"crewlet_", "agent_", "tracker_", "pages_", "kb_", "statelog_",
		"conversation_", "scheduled_",
		"chat_", "company_", "secret_", "stream_",
	} {
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}

// EVERY TABLE BELONGS TO EXACTLY ONE ESTATE.
//
// A node's own file and its replicated estate carry two migration sequences, and
// nothing stops a table name being declared in both — at which point every rule
// above it is meaningless: a statement naming that table is in neither estate
// and in both, and a reader tracing a row has two places to look.
func TestNoTableIsDeclaredInBothEstates(t *testing.T) {
	t.Parallel()
	node, replicated := storetest.Tables(t, store.EstateNode), storetest.Tables(t, store.EstateReplicated)
	var shared []string
	for name := range node {
		if replicated[name] {
			shared = append(shared, name)
		}
	}
	slices.Sort(shared)
	if len(shared) > 0 {
		t.Errorf("declared in both estates: %v — a table lives in one file, "+
			"or a reader tracing a row has two places to look", shared)
	}
}
