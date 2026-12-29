package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/accessreview"
	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/agent/colleague"
	"github.com/crewlet/crewlet/internal/agent/skills"
	"github.com/crewlet/crewlet/internal/alarmwake"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/atlaswake"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/authz/orgchart"
	"github.com/crewlet/crewlet/internal/changefeed"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/emailwake"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/cache"
	"github.com/crewlet/crewlet/internal/gitlet/checkrun"
	gitletcompact "github.com/crewlet/crewlet/internal/gitlet/compact"
	gitlethome "github.com/crewlet/crewlet/internal/gitlet/home"
	"github.com/crewlet/crewlet/internal/gitlet/host"
	"github.com/crewlet/crewlet/internal/gitlet/mirror"
	"github.com/crewlet/crewlet/internal/gitlet/query"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/references"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/statelog/metrics"
	"github.com/crewlet/crewlet/internal/worklet"
)

// The native backends, wired: the half of this node's durable state only a
// company can say anything about. The core is the other half (core.go; package
// doc, "The core runtime"); a node without `data` runs neither and reaches both
// through a data node (remote.go).
//
// The apply loops, the indexer and the change feeds are per-NODE: they follow a
// LOG, and rebuilding them on an apply would restart every applier and re-run a
// boot reconcile on every config edit. The parsers, prompts and tool wiring are
// per-EPOCH, because they read the org chart.

// Seat acquisition waits on ESTABLISHMENT ([Engine.StateLogHydrated]): a seat
// whose tracker is not established would act on "there is no such task" by
// filing a duplicate or abandoning work. /ready deliberately does not wait: lag
// alone never sheds a node. The gate is per DOMAIN
// ([statelog.Domain.GatesSeatAdmission]), since a compacted domain's gap is a
// coverage number, not a fault (ADR-0079).

// native holds this node's native-backend runtime: the tracker's, the
// knowledge base's and chat's read and write sides over the core's logs,
// Gitlet's write side and git surface over the code log, the lexical index and
// chat's own, and the change feeds.
//
// EVERY FIELD IS WRITTEN ONCE, by [Engine.startNative], before the struct is
// published to [Engine.native], so no mutex; the wait group carries its own
// synchronisation. IT HOLDS NO LOG: the logs are the core's; only which
// WRITERS and READERS exist over them is the company's to say. A node without
// `data` runs [remoteNative] instead.
type native struct {
	// built is the native-backend choices of the company that started this
	// runtime, which people, seat admission and the skills are served by until
	// restart ([Engine.halvesAtStart]); an activation that says otherwise is told
	// so ([Engine.sayBackendSwitches]). Gitlet's parts alone are built by them.
	built builtWith

	// indexer keeps the lexical search index behind this node's applied pages
	// and tasks.
	indexer *search.Indexer

	// writer is the tracker's write authority, pages the wiki's and chat the
	// company's own rooms'.
	writer *worklet.Writer
	pages  *doclet.Store
	chat   *chatlet.Store

	// trackerLog is the tracker log's clock beside writer, which the duty's
	// one-sided repair ages an edge's broker instant on (ADR-0210).
	trackerLog worklet.LogClock

	// trackerReader, pageReader and chatReader are Worklet's, Doclet's and
	// Chatlet's read paths. They and the writers above are there on every data
	// node, WHATEVER THE COMPANY USES, so none says that it uses the service: ask
	// [Engine.usedHalves]. A company that moved off Worklet still holds file rows
	// that the object store's passes read ([native.objectEstates]).
	trackerReader *worklet.Reader
	pageReader    *doclet.Reader
	chatReader    *chatlet.Reader

	// codeReader is the code log's rows as every reader reads them, set on every
	// published runtime: its pack rows are the object store's to keep from the
	// first push.
	codeReader *gitlet.Reader

	// codeStore and committer are Gitlet's WRITE side (the lifecycle store the
	// repositories' reconcile and retention write through, and the committer a
	// push is decided by), built only where the company set `code.backend:
	// gitlet` ([builtWith.runsCode]), and handed out only through
	// [Engine.writeSide], so a node in a maintenance mode decides nothing. The
	// committer is also READ by each alarm evaluation, field by field in
	// [Engine.codeReading], where the producers gate finds each field written.
	// changeWriter, checksWriter and marks are its siblings: the writers of
	// changes' conversations, repositories' checks and persons' code inbox
	// marks, each on its own subject.
	codeStore    *gitlet.Store
	committer    *gitlet.Committer
	changeWriter *gitlet.ChangeWriter
	checksWriter *gitlet.ChecksWriter
	marks        *gitlet.Marks

	// gitletHost is this node's git surface (internal/gitlet/host), built only
	// where the company set `code.backend: gitlet` AND this node has the gitlet
	// role ([Engine.hostsGit]). Read per request through [Engine.GitletHost] and,
	// as the writing half of the git half, [Engine.localGit] ([gitHalf]); never
	// captured.
	gitletHost *host.Server

	// gitReads is this node's server-side reads of a repository by object id
	// (internal/gitlet/query), built beside gitletHost over the same cache and
	// pool, nil where it is: the reading half of the git half ([gitHalf]),
	// reached through [Engine.localGit]. Gitlet's stop stops it first, before
	// the cache ([native.stopGitletHost]).
	gitReads *query.Server

	// mergePreviews is this node's merge previews (internal/gitlet/home's
	// Previews), built beside gitReads over the same cache, pool and share, nil
	// where it is: the third part of the git half ([gitHalf]). Gitlet's stop
	// stops it with gitReads, before the cache.
	mergePreviews *gitlethome.Previews

	// gitCache is the cache gitletHost serves from, built and stopped with it
	// and nil where it is: held only to be READ by each alarm evaluation
	// ([Engine.codeReading]).
	gitCache *cache.Cache

	// gitletMemory is how this node divided its memory for Gitlet, which each
	// alarm evaluation reads beside gitCache. Zero where gitCache is nil.
	gitletMemory gitletMemory

	// compactor merges the packs of the repositories this node maintains and
	// publishes their layers (internal/gitlet/compact), built with gitletHost,
	// started by [Engine.startNativeDuties], stopped in Gitlet's one bounded
	// stop. A CONCRETE type, because the alarm reading's producers gate follows
	// a call only through one ([Engine.codeReading]).
	compactor *gitletcompact.Compactor

	// home is the change work of the repositories this node is home to
	// (internal/gitlet/home), built and started with gitletHost and the
	// compactor; stopped in Gitlet's one bounded stop, before the compactor.
	home *gitlethome.Loop

	// mirrors is the imports and pull mirrors of the repositories this node is
	// home to (internal/gitlet/mirror), a worker of home built with it; stopped
	// after home, so no turn starts an attempt it would not wait for.
	mirrors *mirror.Mirrors

	// checkRunner claims and runs the company's queued checks in boxes of this
	// node's sandbox catalogue (internal/gitlet/checkrun), built with gitletHost
	// and started with home, nil where they are or where this node sets no
	// CREWLET_BOX_GIT_URL; stopped FIRST in Gitlet's one bounded stop. A
	// concrete type, as the compactor is.
	checkRunner *checkrun.Runner

	// gitCacheSize is how this node sized gitCache, which [Engine.warnTiers]
	// compares with each epoch's repository limit. Zero with no host.
	gitCacheSize codeCacheSize

	// gitletHostStop is the one bounded stop the teardown and the shutdown
	// share ([native.stopGitletHost]).
	gitletHostStop boundedStop

	// withdrawCodeStatus withdraws this node as an answerer of Gitlet's status
	// (codestatus.go), registered beside gitletHost; Gitlet's stop runs it first.
	withdrawCodeStatus queue.Unsubscribe
	// withdrawCodeSearch withdraws this node as an answerer of the code search
	// scatter (codesearch.go).
	withdrawCodeSearch queue.Unsubscribe
	// withdrawCodeRepair withdraws this node as an answerer of the fleet's ask
	// to repair its damaged copies (coderepair.go).
	withdrawCodeRepair queue.Unsubscribe

	// chatIndex is the chat corpus's own keyword index, separate from
	// [native.indexer] for ADR-0071's reason: chat is in neither half of the
	// knowledge corpus.
	chatIndex *search.ChatIndexer

	// changeIndex is this node's index of Gitlet changes' words (ADR-0156),
	// built where the company hosts code: first newest first, then walked forward.
	changeIndex *search.ChangeIndexer

	// searcher is Doclet's answer to the knowledge seam.
	searcher *doclet.Searcher

	// itemSearch is the tracker's own ranked search over the SAME index and
	// fan-out (worksearch.go), its own field so a caller holding one verb cannot
	// reach the other's corpus.
	itemSearch *worklet.Searcher

	// stopSlices withdraws this node as an answerer for the fleet's search
	// fan-out. Nil with no queue to serve on.
	stopSlices queue.Unsubscribe

	// feeds is the change feeds this node started, stored once at start and read
	// by every alarm evaluation ([native.feedsReading]). Nil before then, and in
	// a mode that publishes nothing.
	feeds atomic.Pointer[[]*changefeed.Feed]

	// run is the context every goroutine this half started runs under, and stop
	// ends it. HELD, not re-derived: a goroutine registered on done but started
	// under the CALLER's context would never be ended by stop, which would then
	// block for ever.
	run  context.Context
	stop context.CancelFunc
	done sync.WaitGroup
}

// errNoCore is what the native halves refuse to start without on a data node:
// every one of their writers and readers is over one of the core's logs.
var errNoCore = errors.New("engine: Worklet, Doclet and Chatlet run over the " +
	"core runtime's state log, and this engine has not started one")

// startNative opens this node's native backends, once per process, over the
// core runtime [Engine.startCore] already published.
//
// ONCE, by whichever meets the node's first company: [New], or the apply
// handing a node that booted without one its first ([Engine.startNativeFor]).
// The halves follow the fleet's logs, not a revision. It neither waits for
// hydration ([Engine.StateLogHydrated]) nor applies the chart
// ([Engine.followCompany] does).
//
// A NODE WITHOUT `data` builds none of it ([Engine.startRemote]). The store and
// the fleet are not nil-checked: [New] refuses a Backends without either.
func (e *Engine) startNative(ctx context.Context, boot *config.Bootstrap, c *Company) error {
	// WHAT IT HAS THIS NODE RUN BESIDE THE ENGINE, before any line is sized from
	// that: Gitlet's reserve and the runtime's limit read them.
	e.holdCompanyWork(boot, c.Config)
	// A NODE WITHOUT `data` answers its seats' tools through a node that does.
	if !HoldsEstate(boot) {
		if err := e.limitMemory(boot, nil); err != nil {
			return err
		}
		return e.startRemote(c)
	}
	core := e.core.Load()
	if core == nil || core.log == nil {
		return errNoCore
	}
	// WHAT THIS COMPANY USES, as ONE READING kept on the runtime: whether Gitlet is
	// built below derives from it, and every later activation is compared against
	// it ([Engine.sayBackendSwitches]).
	built := builtFrom(c.Config)
	nodeID, sl := core.nodeID, core.log

	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	n := &native{run: runCtx, stop: cancel, built: built}
	// ONE FAILURE PATH FOR EVERYTHING BELOW, armed before the first thing that
	// outlives this call. A bare `cancel()` would not withdraw a slice answerer
	// (the queue registers with [context.WithoutCancel]), and a retry would run
	// two.
	started := false
	defer func() {
		if !started {
			n.shutdown(ctx)
		}
	}()

	var err error
	var git *gitletMemory // what git holds outside the process, where it serves Gitlet
	// WORKLET, DOCLET AND CHATLET ON EVERY COMPANY, whatever its settings say: each
	// is a reader and a writer over a log that this node runs anyway, and an apply
	// that turns one on finds it there.
	if err = n.openWorklet(e, core); err != nil {
		return err
	}
	// THE CODE LOG'S ROWS, UNCONDITIONALLY: every data node runs the code log,
	// and its pack bundles are kept, audited and backed up from here.
	{
		running := sl.Domain(gitlet.Domain{}.Name())
		if running == nil {
			return fmt.Errorf("engine: this node runs no code domain, so its rows " +
				"have no reader — the domain is in the register and its stream " +
				"failed to come up")
		}
		// A typed nil would read as an index that is there, so words is set only where one is.
		var words gitlet.ChangeWords
		if built.runsCode() {
			n.changeIndex = search.NewChangeIndexer(e.backends.Store, e.domainEstate(), gitlet.Domain{})
			words = n.changeIndex
		}
		// THE CURRENT EPOCH'S LIMITS, read per call: an import chunks its pushes
		// by what a push is held to now.
		if n.codeReader, err = gitlet.NewReader(gitlet.ReaderOptions{Log: running.reader, Limits: e.codeLimits,
			Now:         e.now,
			Roster:      e.codeRoster,
			ChangeWords: words}); err != nil {
			return fmt.Errorf("engine: code reader: %w", err)
		}
		// GITLET'S WRITE SIDE, only where a push may be decided.
		if built.runsCode() {
			if n.codeStore, err = gitlet.NewStore(gitlet.StoreOptions{
				Publisher: running.publisher, DB: sl.estate().Reader(), NodeID: nodeID,
				// A TOOL'S LIFECYCLE REQUEST is judged by the committer's own chart
				// per request, held to its code.scratch, and decided nowhere on a
				// node behind the configuration (Reconciler.Admits through
				// SetAdmits). A push mirror set as a person's seat is held to the
				// person using Gitlet (turnRequesters, ADR-0110).
				SeatRules: e.codeSeatRules, Current: e.admits, Policy: e.codeLifecyclePolicy,
				People: turnRequesters{engine: e},
			}); err != nil {
				return fmt.Errorf("engine: code store: %w", err)
			}
			var publisher gitlet.Publisher = running.publisher
			if e.committerPublisher != nil {
				publisher = e.committerPublisher(publisher)
			}
			if n.committer, err = gitlet.NewCommitter(gitlet.CommitterOptions{
				Publisher: publisher, DB: sl.estate().Reader(), NodeID: nodeID,
				// THE DECIDING NODE'S EPOCH, read per decision, so a moved limit
				// holds at once on every committer; the chart and calendar a
				// seat's push is judged by come from it too.
				Limits: e.codeLimits, Retention: e.codeDeletedRetention, SeatRules: e.codeSeatRules,
				// THE POSTURE GATE: a node behind the configuration decides no
				// seat's push (Reconciler.Admits through SetAdmits).
				Current: e.admits,
				// THE EVENT STREAM a landed merge or opened change is announced
				// on, once, naming each seat by the agent id its day is counted under.
				Events: e.codeEvents(), AgentIDs: e.codeAgentID,
				Metrics: e.metrics, Logger: logging.Get("gitlet"),
			}); err != nil {
				return fmt.Errorf("engine: code committer: %w", err)
			}
			// ITS SIBLING, answering a change's conversation, with the same chart,
			// gate, retention and events. A person an ask names is asked only where
			// they use Gitlet (turnRequesters, ADR-0109, ADR-0110).
			if n.changeWriter, err = gitlet.NewChangeWriter(gitlet.ChangeWriterOptions{
				Publisher: running.publisher, DB: sl.estate().Reader(), NodeID: nodeID,
				Retention: e.codeDeletedRetention, SeatRules: e.codeSeatRules, Current: e.admits,
				Events: e.codeEvents(), AgentIDs: e.codeAgentID, People: turnRequesters{engine: e},
				Metrics: e.metrics, Logger: logging.Get("gitlet"),
			}); err != nil {
				return fmt.Errorf("engine: code change writer: %w", err)
			}
			// THE REPOSITORIES' CHECKS WRITER: an applied ending is announced once,
			// from here.
			if n.checksWriter, err = gitlet.NewChecksWriter(gitlet.ChecksWriterOptions{
				Publisher: running.publisher, DB: sl.estate().Reader(), NodeID: nodeID,
				Retention: e.codeDeletedRetention, SeatRules: e.codeSeatRules, Current: e.admits,
				Events: e.codeEvents(), AgentIDs: e.codeAgentID, Metrics: e.metrics, Logger: logging.Get("gitlet"),
			}); err != nil {
				return fmt.Errorf("engine: code checks writer: %w", err)
			}
			// THE CODE INBOX MARKS WRITER: a mark is the person's own, so it needs
			// no chart and no posture gate.
			if n.marks, err = gitlet.NewMarks(gitlet.MarksOptions{
				Publisher: running.publisher, DB: sl.estate().Reader(), NodeID: nodeID,
			}); err != nil {
				return fmt.Errorf("engine: code marks writer: %w", err)
			}
		}
		// ITS GIT SURFACE, on a node with the gitlet role, inside this function's
		// failure path, whose shutdown stops it first.
		if e.hostsGit(built) {
			var parts gitletHostParts
			if parts, err = e.buildGitletHost(ctx, nodeID, boot, running); err != nil {
				return err
			}
			n.gitletHost, n.gitReads, n.gitCache, n.gitCacheSize = parts.host, parts.reads, parts.cache,
				parts.size
			n.mergePreviews = parts.previews
			n.compactor, n.home, n.mirrors, n.checkRunner = parts.compactor, parts.home, parts.mirrors, parts.checks
			n.withdrawCodeStatus, n.withdrawCodeSearch = parts.withdrawStatus, parts.withdrawSearch
			n.withdrawCodeRepair = parts.withdrawRepair
			git, n.gitletMemory = &parts.memory, parts.memory
		}
	}
	// THE RUNTIME'S MEMORY LIMIT, by what git holds where it serves Gitlet.
	if err = e.limitMemory(boot, git); err != nil {
		return err
	}
	// THE LEXICAL INDEX COVERS BOTH CORPORA, and of the two only what the company
	// uses ([Engine.indexed]). It derives backlinks from the same bodies
	// ([search.Backlinks]).
	n.indexer = search.NewIndexer(e.backends.Store, e.domainEstate()).
		WithUse(e.indexed).WithLinks(doclet.Links)
	// EVERY SCAN ASKS ITS COPIES' VERDICT FIRST, this node's range and every
	// peer's slice alike (ADR-0079): a copy out of service is counted missing,
	// never answered from.
	copies := e.copies()
	// THE TRACKER'S OWN SEARCH, with its own fan-out: neither verb's corpus
	// filter can widen into the other's. It is handed out only where the company
	// uses Worklet ([WorkSearcher]). The buckets are divided among the data nodes
	// ([Engine.dataRoster]): only a node holding the estate holds an index.
	n.itemSearch = worklet.NewSearcher(e.domainEstate(), itemRanker{
		index: n.indexer,
		fan: &search.FanOut{
			Self:   nodeID,
			Local:  search.NodeScanner{Index: n.indexer, Copies: copies},
			Peers:  e.searchPeers(),
			Roster: e.dataRoster,
			Corpus: n.indexer.Corpus,
			Report: e.reportSearch,
			Enter:  e.enterSearch,
		},
	})
	// THIS NODE ANSWERS FOR ITS PEERS: every node with an index answers, whether
	// or not anybody on it searches.
	if e.backends.Queue != nil {
		n.stopSlices, err = search.ServeSlices(runCtx, e.backends.Queue, nodeID,
			search.NodeScanner{Index: n.indexer, Copies: copies}, n.indexer.Corpus, e.answerBudget)
		if err != nil {
			return fmt.Errorf("engine: serve search slices: %w", err)
		}
	}

	if err = n.openDoclet(e, core, copies); err != nil {
		return err
	}
	if err = n.openChatlet(e, core); err != nil {
		return err
	}

	// PUBLISHED, whole: every field is written before the store, so readers load
	// it without a lock.
	e.native.Store(n)
	// THE HALF IS THE ENGINE'S FROM HERE: [Engine.stopNative] ends it. Its object
	// collector is NOT started here: it appends, which maintenance mode forbids
	// ([Engine.startNativeCollector]).
	started = true
	// THE INDEXES' LOOPS, once the runtime is PUBLISHED: their first pass asks which
	// services it serves ([Engine.indexed]). No projector loop: every native backend
	// is a state-log domain applied by the core's own apply loop.
	n.done.Add(1)
	go func() {
		defer n.done.Done()
		n.indexer.Run(runCtx)
	}()
	// THE CHAT INDEX'S OWN LOOP: the two walks differ ([search.ChatIndexer.Run]).
	n.done.Add(1)
	go func() {
		defer n.done.Done()
		n.chatIndex.Run(runCtx)
	}()
	if n.changeIndex != nil {
		n.done.Add(1)
		go func() {
			defer n.done.Done()
			n.changeIndex.Run(runCtx)
		}()
	}
	log.InfoContext(ctx, "native_backends_started",
		"tracker", built.runsTracker(), "knowledge", built.runsWiki(), "chat", built.runsChat(),
		"code", built.runsCode(), "git", n.gitletHost != nil)
	return nil
}

// openWorklet, openDoclet and openChatlet give the runtime a service's reader and
// writer over its log, whether the company uses the service or not. Worklet's file
// rows are read whatever it uses: by the collector, its audit and `crewlet objects
// migrate`.
func (n *native) openWorklet(e *Engine, core *core) (err error) {
	running := core.log.Domain(worklet.Domain{}.Name())
	if running == nil {
		return fmt.Errorf("engine: this node runs no tracker domain, so " +
			"neither Worklet nor the object store's passes have its rows to " +
			"read; the domain is in the register and its stream failed to come up")
	}
	// THROUGH THE DOMAIN'S OWN READ AUTHORITY, so a level asked for is a level
	// served; THE SEATS' LIVE FACTS, read per call through the seam the API
	// installs ([Engine.UsePostures]).
	if n.trackerReader, err = worklet.NewReader(
		core.log.estate().Reader(), running.reader, livePostures{engine: e}); err != nil {
		return fmt.Errorf("engine: Worklet reader: %w", err)
	}
	n.writer, err = worklet.NewWriter(worklet.WriterDeps{
		Publisher: running.publisher,
		DB:        core.log.estate().Reader(),
		Claims:    e.backends.Coord,
		NodeID:    core.nodeID,
		// THE CHART, read PER CALL: a wake's fallback recipient is the project's
		// lead, which no row carries (the applier may not read an org).
		Leads: liveLeads{engine: e},
		// THE CHART AGAIN, for a people custom field: resolved against the
		// EPOCH's roster at write, so no applier reads an org.
		World: liveSeats{engine: e},
		// THE COMPANY'S CLOCK, read per call: a date's instant is stored as its
		// day on this clock (ADR-0018).
		Zone: e.Zone,
		// THE FLEET'S TIME a departed seat's open work is judged on.
		Fleet: e.FleetTime(),
		// THE NODE'S OWN WRITER ACTS AS THE SYSTEM; every surface derives its
		// own with Writer.As. Only housekeeping acts as the system, so it is
		// never mistaken for somebody's decision.
		Actor:     core.nodeID,
		ActorKind: worklet.AuthorSystem,
	})
	if err != nil {
		return fmt.Errorf("engine: Worklet writer: %w", err)
	}
	n.trackerLog = running.log
	return nil
}

func (n *native) openDoclet(e *Engine, core *core, copies search.Copies) (err error) {
	running := core.log.Domain(doclet.Domain{}.Name())
	if running == nil {
		return fmt.Errorf("engine: this node runs no pages domain, so " +
			"Doclet has nowhere to write; the domain is in the register and " +
			"its stream failed to come up")
	}
	if n.pages, err = doclet.NewStore(doclet.Options{
		Publisher: running.publisher, DB: core.log.estate().Reader(),
		// LIVE off the epoch: `knowledge.skills_container`, `root_space` and
		// every `space:` are Tier B, and this store is built once per node.
		Reserved: func() doclet.Reserved {
			return reservedContainers(e.Company())
		},
	}); err != nil {
		return fmt.Errorf("engine: pages store: %w", err)
	}
	if n.pageReader, err = doclet.NewReader(doclet.ReaderOptions{
		Log: running.reader,
	}); err != nil {
		return fmt.Errorf("engine: pages reader: %w", err)
	}
	// LIVE off the epoch, as the store's Reserved above.
	n.searcher = doclet.NewSearcher(doclet.SearcherOptions{
		Index: n.indexer, SkillsContainer: e.skillsContainer,
		Node:   core.nodeID,
		Peers:  e.searchPeers(),
		Roster: e.dataRoster,
		Report: e.reportSearch,
		Enter:  e.enterSearch,
		Copies: copies,
	})
	return nil
}

func (n *native) openChatlet(e *Engine, core *core) (err error) {
	running := core.log.Domain(chatlet.Domain{}.Name())
	if running == nil {
		return fmt.Errorf("engine: this node runs no chat domain, so the " +
			"company's own rooms have nowhere to write — the domain is in " +
			"the register and its stream failed to come up")
	}
	if n.chat, err = chatlet.NewStore(chatlet.Options{
		Publisher: running.publisher, DB: core.log.estate().Reader(),
		// THE CHART, READ PER CALL: who a message wakes is resolved at WRITE
		// time, and a captured chart would go on waking a seat that left.
		Roster: liveRoster{engine: e},
		// THE VISIBILITY A CREATE NAMING NONE GETS: founder policy, LIVE off the
		// epoch, as Doclet's Reserved: captured, a company that made its rooms
		// private would go on getting public ones until a restart.
		DefaultPrivate: func() bool {
			current := e.Company()
			return current != nil && current.Config != nil && current.Config.Chat.Chatlet.DefaultPrivate()
		},
	}); err != nil {
		return fmt.Errorf("engine: chat store: %w", err)
	}
	if n.chatReader, err = chatlet.NewReader(chatlet.ReaderOptions{
		Log: running.reader, Committed: running.runner.Committed,
	}); err != nil {
		return fmt.Errorf("engine: chat reader: %w", err)
	}
	// THE KEYWORD INDEX OVER THE ROOMS, which reads nothing while the company
	// does not use Chatlet ([Engine.indexed]).
	n.chatIndex = search.NewChatIndexer(e.backends.Store, e.domainEstate()).
		WithUse(func() bool { return e.indexed(chatlet.Source) })
	return nil
}

// objectEstates is every domain of this runtime whose rows may name objects,
// as the object store's passes read them: the tracker's (a project's file row)
// and the code log's (a push's pack); [objectEstatesFor] adds the core's
// artifacts log. Chat's rows only LINK a file and pages carry their bodies
// whole. Empty only on a zero runtime.
//
// WHATEVER BACKENDS THE COMPANY CHOSE ([native.trackerReader]): the collector
// starts only with every declared table's estate. The engine's tests build the
// sources from this list against internal/objstore/references, so a table
// declared in a new domain fails the build rather than leaving the passes
// unstarted in production.
func (n *native) objectEstates() []collect.Estate {
	if n.trackerReader == nil {
		// A ZERO RUNTIME holds no domain's rows; a collector over one is refused
		// by name ([Engine.startCollectorOver]).
		return nil
	}
	estates := []collect.Estate{worklet.ObjectEstate{Reader: n.trackerReader}}
	if n.codeReader != nil {
		estates = append(estates, gitlet.ObjectEstate{Reader: n.codeReader})
	}
	return estates
}

// startNativeFor brings the native halves up for the first company an APPLY
// hands a node that is not running them (booted with none, then `PUT
// /config`), reporting whether it did. It runs BEFORE the tools are equipped
// and the inbound edge started, which read these halves, and AFTER the revision
// is BUILT. The loops [New] starts beside the halves start here too. Every
// company starts it, even one running no half natively.
//
// A later refusal of the apply does NOT take the halves down: they follow the
// fleet's logs, so the retry finds them up. A revision changing which halves
// run takes effect on restart ([Engine.sayBackendSwitches]).
func (e *Engine) startNativeFor(ctx context.Context, c *Company) (bool, error) {
	if e.native.Load() != nil || e.remote.Load() != nil || c == nil {
		return false, nil
	}
	// THE INBOUND EDGE'S MAILBOX BEFORE THE FEEDS publish onto it
	// ([Engine.ensureInboundMailbox]) and before the halves start, so a refusal
	// leaves nothing up for the retry to skip past.
	if e.mode.Publishes() {
		if err := e.ensureInboundMailbox(ctx); err != nil {
			return false, err
		}
	}
	if err := e.startNative(ctx, e.boot, c); err != nil {
		return false, err
	}
	if e.mode.Publishes() {
		e.startNativeDuties(ctx)
		e.startNativeCollector(ctx)
		e.startNativeFeeds(ctx)
	}
	return true, nil
}

// startNativeCollector starts the object store's collector duty on this data
// node: it deletes objects no row names and audits what the store has lost,
// over every domain a declared table names ([objectEstatesFor]), whatever
// backends the company chose. A runtime it cannot start over is logged as
// `object_collector_not_started`. ONE CALL FOR BOTH CALLERS, [New] and
// [Engine.startNativeFor].
//
// Both reach it only past their publish gate: every pass PINS the estate with a
// barrier append, which a maintenance mode forbids ([statelog.RefuseMaintenance]),
// and without which it would collect against an end nobody established.
func (e *Engine) startNativeCollector(ctx context.Context) {
	if err := e.startCollectorOver(ctx, e.native.Load()); err != nil {
		log.WarnContext(ctx, "object_collector_not_started", "error", err)
	}
}

// startCollectorOver starts the collector over n's estates and the core's
// artifacts, assistant, executor and email estates ([objectEstatesFor]), and
// answers why it did not.
//
// A RUNTIME THAT OFFERS NO ESTATE IS REFUSED, NEVER SKIPPED: every published
// runtime offers one per declaring domain, so none is a wiring mistake, and
// [collect.Sources] refuses it by name. Only a node with no native half (n nil)
// starts none without a word.
func (e *Engine) startCollectorOver(ctx context.Context, n *native) error {
	if n == nil {
		return nil
	}
	refs, err := collect.Sources(references.All, objectEstatesFor(n, e.ArtifactsReader(),
		e.AssistantReader(), e.ExecutorReader(), e.EmailLogReader())...)
	if err != nil {
		return err
	}
	return e.startObjectCollector(ctx, refs)
}

// startNativeDuties arms the native half's fleet-singleton duties: the trash
// reaper ([Engine.startTrashReaper]), chat's horizon
// ([Engine.startChatRetention]) and, where the half hosts code, the purge of
// deleted repositories ([Engine.startCodeRetention]); and, where it serves git,
// this node's own COMPACTOR and HOME'S CHANGE WORK, which no lease decides. ONE
// CALL FOR BOTH CALLERS, [New] and [Engine.startNativeFor]. The core's duties
// are [Engine.startCoreDuties]'.
func (e *Engine) startNativeDuties(ctx context.Context) {
	c, n := e.core.Load(), e.native.Load()
	if n == nil || c == nil {
		return
	}
	e.startTrashReaper(ctx)
	// THE CHAT DOMAIN'S HORIZON: retention cannot be a per-node sweep (each clock
	// would delete a different set of replicated messages).
	e.startChatRetention(ctx)
	// GITLET'S PURGE: without it a repository removed from code.repos keeps its
	// name and packs for ever.
	e.startCodeRetention(ctx, c.nodeID, n)
	// THE COMPACTOR, built unstarted by [Engine.buildGitletHost]. Its three loops
	// start HERE because both callers reach this only once the runtime is
	// PUBLISHED (an earlier pass found its listing unserved) and the mode
	// PUBLISHES (each loop writes objects and appends records). Its stop is
	// [native.stopGitletHost].
	if n.compactor != nil {
		n.compactor.Start()
	}
	// THE HOME'S CHANGE WORK, for the compactor's two reasons: its first pass
	// reads the published runtime, and every turn asks a writer for records.
	if n.home != nil {
		n.home.Start()
	}
	// THE CHECK RUNNER, for the same two reasons.
	if n.checkRunner != nil {
		n.checkRunner.Start()
	}
}

// stopNative ends this node's native halves. Nil-safe: a node that has met no
// company has none.
func (e *Engine) stopNative(ctx context.Context) { e.native.Load().shutdown(ctx) }

// shutdown ends everything this half started and WAITS for it.
//
// ONE IMPLEMENTATION for [Engine.stopNative] and [Engine.startNative]'s failure
// path: a half-built runtime leaks what a built one does (a broker answerer is
// a claim on buckets peers count on). Nil-safe. IT DOES NOT STOP THE LOGS,
// which are the core's ([Engine.stopCore], after).
//
// ctx is taken for its VALUES (the teardown's trace) and stripped with
// [context.WithoutCancel]: the withdrawal calls the broker, and the caller's
// context and this runtime's own ([native.stop]) are routinely dead.
func (n *native) shutdown(ctx context.Context) {
	if n == nil {
		return
	}
	if n.stopSlices != nil {
		// FIRST, before an answerer can be cancelled mid-scan: withdrawing costs a
		// coordinator one missing assignment, where a registration outliving the
		// scan costs it a silent empty slice counted as answered.
		_ = n.stopSlices(context.WithoutCancel(ctx))
	}
	// GITLET'S GIT SURFACE, THEN THE COMMITTER, BEFORE THE LOG THEY PUBLISH ON.
	// The teardown already stopped both ([Engine.stopGitletHost],
	// [Engine.stopCommitter]); these are the failure path's, and a second stop
	// costs nothing ([native.stopGitletHost]).
	n.stopGitletHost(ctx)
	n.stopCommitter(ctx)
	n.stop()
	n.done.Wait()
}

// NativeStarted reports whether this node has brought its native halves up (met
// its first company): its own on a data node, the halves it reaches through a
// data node ([remoteNative]) otherwise.
//
// MONOTONIC: false until published and never false again, so a caller reading
// this FIRST and a half's accessor AFTER cannot mistake "not up yet" for "not
// configured". The API's live sources rely on that: a half not up answers 503,
// one the company does not run answers as an absent route.
func (e *Engine) NativeStarted() bool {
	return e.native.Load() != nil || e.remote.Load() != nil
}

// halves is which of the engine's own services this node serves the company with, as
// one reading of its runtime ([Engine.halvesAtStart], [Engine.usedHalves]).
type halves struct {
	// tracker, wiki and chat are Worklet, Doclet and Chatlet, however this node
	// reaches them. All false with no native runtime yet, and where the company
	// uses none.
	tracker, wiki, chat bool
	// code says the company hosts its repositories in the engine and this
	// runtime was built to serve them. Counted by the built choice, not a
	// reader, because the code log's reader exists whatever the company hosts.
	code bool
	// own is this data node's own runtime, for a reader needing more than which
	// halves run ([OperatorNative], [Engine.skillSource]); nil on a node without
	// `data` or running none. Taken in the same reading as the halves, so the
	// two never describe different runtimes.
	own *native
}

// any reports a company that runs at least one of Worklet, Doclet and Chatlet
// natively. Gitlet is not counted: seat admission and serviceability wait on
// the three halves' copies.
func (h halves) any() bool { return h.tracker || h.wiki || h.chat }

// usedHalves is which services this node serves c with: those c's settings use, and until the
// restart only those it was started with ([Engine.halvesAtStart]). THE ANSWER TO "DOES THE
// COMPANY USE IT", for an agent's tools and for all that the engine does in a service by
// itself: every node holds every service, so holding one says nothing.
func (e *Engine) usedHalves(c *Company) halves {
	if c == nil || c.Config == nil {
		return halves{}
	}
	run, uses := e.halvesAtStart(), builtFrom(c.Config)
	run.tracker = run.tracker && uses.runsTracker()
	run.wiki = run.wiki && uses.runsWiki()
	run.chat = run.chat && uses.runsChat()
	run.code = run.code && uses.runsCode()
	return run
}

// halvesAtStart is which services the company used WHEN THIS NODE'S RUNTIME STARTED, whatever
// it uses now: what people read and write through the operator's seams, seat admission
// ([Engine.StateLogHydrated], [Engine.serviceable]) and the skills ([Engine.skillSource]) go
// by it until the restart (backendswitch.go). Anything else asks [Engine.usedHalves].
//
// The two pointers are never both set: a node builds one runtime or the other
// once per process.
func (e *Engine) halvesAtStart() halves {
	built, runs := e.runtimeBuilt()
	if !runs {
		return halves{}
	}
	return halves{tracker: built.runsTracker(), wiki: built.runsWiki(), chat: built.runsChat(),
		code: built.runsCode(), own: e.native.Load()}
}

// agentHalves is which of Worklet, Doclet and Chatlet an agent of c works in on this node:
// what c uses, on a node that writes. THE ONE DERIVATION of its tools ([Engine.workDeps],
// [Engine.pageDeps], [Engine.chatDeps]), of what its prompt says of the chat
// ([Company.RunnerFor]) and of the post a decision of its may promise
// ([liveChannels.ChatOf]).
//
// NOT [Engine.halvesAtStart], which people read by until the restart: an agent of a company
// that left Chatlet would go on writing where nobody looks.
func (e *Engine) agentHalves(c *Company) (tracker, wiki, chat bool) {
	return e.writers(e.usedHalves(c))
}

// indexed reports whether this node's indexes follow the service that source's documents are
// of ([search.SourceTask], [search.SourcePage] or [chatlet.Source]): one the company uses,
// and until the restart one that people still search ([Engine.halvesAtStart]).
func (e *Engine) indexed(source string) bool {
	served, uses := e.halvesAtStart(), builtWith{}
	if c := e.Company(); c != nil && c.Config != nil {
		uses = builtFrom(c.Config)
	}
	switch source {
	case string(search.SourceTask):
		return served.tracker || uses.runsTracker()
	case string(search.SourcePage):
		return served.wiki || uses.runsWiki()
	case chatlet.Source:
		return served.chat || uses.runsChat()
	}
	return false
}

// usedTracker is this data node's own copy of Worklet, for what the engine does there by
// itself: nil where the company does not use it, and w nil also in a mode that publishes
// nothing. EVERY DUTY ASKS AT EVERY PASS: one that asked only whether the node holds Worklet
// would go on telling agents of tasks that they can't open.
func (e *Engine) usedTracker() (r *worklet.Reader, w *worklet.Writer) {
	if !e.usedHalves(e.Company()).tracker {
		return nil, nil
	}
	return e.Tracker(), e.TrackerWriter()
}

// Tracker is this node's OWN copy's tracker read side, or nil on a node without
// one: what its router answers from while the copy serves. A surface reads through
// [OperatorWork], which falls back to a peer's copy. IT SAYS NOTHING OF WHAT THE
// COMPANY USES, as none of the accessors below does: see [Engine.usedTracker].
func (e *Engine) Tracker() *worklet.Reader {
	n := e.native.Load()
	if n == nil {
		return nil
	}
	return n.trackerReader
}

// TrackerWriter is this node's tracker write side, or nil (also in a
// maintenance mode; see [Engine.writeSide]).
func (e *Engine) TrackerWriter() *worklet.Writer { return e.writeSide().tracker }

// Pages is this node's OWN copy's knowledge read side, or nil — see
// [Engine.Tracker]; a surface reads through [OperatorPages].
func (e *Engine) Pages() *doclet.Reader {
	n := e.native.Load()
	if n == nil {
		return nil
	}
	return n.pageReader
}

// PagesStore is this node's knowledge write side, or nil (also in a
// maintenance mode; see [Engine.writeSide]).
func (e *Engine) PagesStore() *doclet.Store { return e.writeSide().pages }

// Chat is this node's OWN copy's chat read side, or nil — see
// [Engine.Tracker]; a surface reads through [OperatorChat].
func (e *Engine) Chat() *chatlet.Reader {
	n := e.native.Load()
	if n == nil {
		return nil
	}
	return n.chatReader
}

// ChatStore is this node's chat write side, or nil (also in a maintenance
// mode; see [Engine.writeSide]). A surface writes through [OperatorChatWriter].
func (e *Engine) ChatStore() *chatlet.Store {
	return e.writeSide().chat
}

// ChatIndex is this node's OWN chat keyword index, or nil, which its router
// answers a chat search from. A surface searches through [OperatorChatSearch].
func (e *Engine) ChatIndex() *search.ChatIndexer {
	n := e.native.Load()
	if n == nil {
		return nil
	}
	return n.chatIndex
}

// DocletSearcher is Doclet's knowledge searcher, or nil.
func (e *Engine) DocletSearcher() *doclet.Searcher {
	n := e.native.Load()
	if n == nil {
		return nil
	}
	return n.searcher
}

// startNativeFeeds starts the change feeds, per node.
//
// A FLEET-WIDE GROUP, not a duty: every data node pulls, so whichever gets a
// change first handles it and one node's lease flap stalls nothing. Started
// once, not per epoch (a feed follows a DOMAIN); with the native half, not the
// core, because a feed wakes seats, which a node that has met no company lacks.
func (e *Engine) startNativeFeeds(ctx context.Context) {
	n, c := e.native.Load(), e.core.Load()
	if n == nil || c == nil || c.log == nil {
		return
	}

	// IN THE REGISTER'S ORDER and through [Engine.feedFor], which holds each feed
	// to the group its domain declares (the consumer the trim waits on). A
	// mismatch gets no feed and an error naming it, rather than a trim that
	// silently waits for ever or for nothing.
	var started []*changefeed.Feed
	for _, domain := range registeredDomains() {
		running := c.log.Domain(domain.Name())
		if running == nil {
			continue
		}
		translator, opener, err := e.feedFor(running)
		if err != nil {
			log.ErrorContext(ctx, "changefeed_unavailable",
				"domain", domain.Name(), "error", err.Error())
			continue
		}
		if translator == nil {
			// THE DOMAIN DECLARES NO WAKE FEED, and no trim term either.
			continue
		}
		// THROUGH THE ONE DOOR every fleet-wide group passes ([Engine.joins]).
		if !e.joins(ctx, translator.Source().Group) {
			continue
		}
		// THE DEAD-LETTER STREAM keeps a handed-back record for an hour and the
		// start replays it through the ledger that accounts for every dropped
		// entry, so the alarm never counts one as a lost wake (feeddeadletters.go).
		feed, err := changefeed.New(changefeed.Options{
			Opener: opener, Publisher: e.backends.Queue,
			Claims: e.backends.Fleet, Translator: translator,
			Metrics: e.metrics, Objectives: e.objectives,
			DeadLetters: e.feedDeadLetters(),
		})
		if err != nil {
			log.ErrorContext(ctx, "changefeed_unavailable",
				"source", translator.Source().Name, "error", err.Error())
			continue
		}
		started = append(started, feed)
	}
	// PUBLISHED BEFORE ANY RUNS, so the alarm reading sees every feed, a failing
	// one included ([native.feedsReading]).
	n.feeds.Store(&started)
	for _, feed := range started {
		n.done.Add(1)
		go func() {
			defer n.done.Done()
			// THE NATIVE HALF'S OWN CONTEXT, joined by stopNative. Run returns only
			// then: a failing consumer reopens itself and reports its outage
			// ([changefeed.Feed.Outage]).
			//nolint:contextcheck // n.run is [context.WithoutCancel] of
			// the boot context: a feed started under the CALLER's would be one
			// [native.shutdown] can never end, and its wait would block for ever.
			feed.Run(n.run)
		}()
	}
}

// feedsReading is [native.feedsReading] over this node's native half; a node
// with no company reads no feed.
func (e *Engine) feedsReading(now time.Time, out *statelog.Reading) {
	e.native.Load().feedsReading(now, out)
}

// feedsReading fills the change feeds' half of an alarm reading: every feed
// this node started that is down, how long for and why.
//
// THIS NODE'S OWN FEEDS. A feed's group is the fleet's, so a peer's live feed
// still handles the records; the alarm names the node whose consumer is down,
// which on a single data node is every wake.
func (n *native) feedsReading(now time.Time, out *statelog.Reading) {
	if n == nil {
		return
	}
	feeds := n.feeds.Load()
	if feeds == nil {
		return
	}
	for _, feed := range *feeds {
		outage, down := feed.Outage()
		if !down {
			continue
		}
		out.FeedsDown = append(out.FeedsDown, statelog.FeedOutage{
			Source: outage.Source, For: now.Sub(outage.Since),
			Failures: outage.Failures, Cause: outage.Cause,
		})
	}
}

// declaredInboundSources is every source this BUILD's producers write an
// inbound delivery under, marked first-party (types.RawWebhook.FirstParty),
// whether or not the company uses it. [Engine.nativeParsers] routes exactly
// these on every node; the notification service defers a first-party delivery
// from any OTHER source to a newer peer (notify.DeferNewerSource).
func declaredInboundSources() []string {
	return []string{alarmwake.Source, accessreview.Source, atlaswake.Source, worklet.Source,
		doclet.Source, chatlet.Source, gitlet.Source, artifactsdomain.Source, emailwake.Source}
}

// nativeParsers is what the engine's own sources contribute to the inbound
// edge: the native backends' parsers, the alarms', the access reviews', the
// atlas's drift wakes' and the emails'.
//
// EVERY ONE ON EVERY NODE, whatever its runtime was built with: one group takes the
// fleet's deliveries, so what a peer's Chatlet says comes to a node that was built
// without it, which would acknowledge it unparsed and wake nobody. A parser reads the
// record's routing snapshot and the chart, never a row. A service that the company left
// still says what people write there until the nodes restart, and that wakes whom it names.
//
// PER EPOCH, unlike the rest of this file: a parser's one company-derived input
// is the org chart, which an apply changes ([Engine.reconcileNative]).
func (e *Engine) nativeParsers(c *Company) ([]notify.Parser, []notify.Prompt) {
	if c == nil {
		return nil, nil
	}
	// THE ALARMS' WAKES, on every node: routed by the chart's health grant alone
	// (orgchart.GrantedSeats).
	parsers := []notify.Parser{alarmwake.NewParser(alarmwake.ParserOptions{
		Granted: orgchart.GrantedSeats(c.Org, authz.SeatGrantHealth),
	})}
	prompts := []notify.Prompt{alarmwake.Prompt{}}
	// THE ACCESS REVIEWS, on every node: a review names its seat and reads only
	// the roster.
	parsers = append(parsers, accessreview.Parser{})
	prompts = append(prompts, accessreview.Prompt{})
	// THE ATLAS'S DRIFT WAKES, on every node: a wake names its seat.
	parsers = append(parsers, atlaswake.Parser{})
	prompts = append(prompts, atlaswake.Prompt{})
	// A COMMENT ON AN ARTIFACT, on every node: the record carries its writer's
	// routing.
	parsers = append(parsers, artifactsdomain.NewParser(artifactsdomain.ParserOptions{}))
	prompts = append(prompts, artifactsdomain.Prompt{})
	// AN EMAIL, on every node and with email off too: a wake says whose it is, and one
	// handed over right before a stop is still read.
	parsers = append(parsers, emailwake.Parser{})
	prompts = append(prompts, emailwake.Prompt{})
	// WORKLET'S: no lead map and no base URL. The WRITER resolved the routing at
	// commit; resolving at read time would name whoever holds the role later.
	parsers = append(parsers, worklet.NewParser(worklet.ParserOptions{}))
	prompts = append(prompts, worklet.Prompt{})
	// DOCLET'S: the base its links use, `api.external_url` ([Engine.publicBase]), and
	// the lead map where the company's spaces are Doclet's: elsewhere they are an
	// app's, whose own parser warns of one without a lead.
	pages := doclet.ParserOptions{BaseURL: e.publicBase(c)}
	if c.Config == nil || builtFrom(c.Config).runsWiki() {
		pages.Leads = containerLeads(c.Org)
	}
	parsers = append(parsers, doclet.NewParser(pages))
	prompts = append(prompts, doclet.Prompt{})
	// CHATLET'S: nothing to configure, as Worklet's: the `answerer` seat is resolved
	// at WRITE time and rides the record.
	parsers = append(parsers, chatlet.NewParser())
	// A CONSTRUCTOR, not `chatlet.Prompt{}`: this [notify.ChatPrompt] has
	// fields, and a zero value reads a DM as an ordinary room, landing a
	// person's consecutive messages in as many turns, silently.
	prompts = append(prompts, chatlet.NewPrompt())
	// GITLET'S: no lead map and no base URL, as Worklet's: the woken seat reads the
	// change with its code tools rather than a link.
	parsers = append(parsers, gitlet.NewParser(gitlet.ParserOptions{}))
	prompts = append(prompts, gitlet.Prompt{})
	return parsers, prompts
}

// reconcileNative brings the native runtime to a newly applied epoch: it says
// which of the epoch's choices wait for a restart, and swaps the native
// parsers. NOT the appliers, index, stores or feeds: they follow a LOG.
//
// No retirement branch: a native parser is registered whatever the company uses
// ([Engine.nativeParsers]).
//
// The chart's projects, knowledge containers and code.repos run in
// [Engine.followCompany] after the publish; running them here too would write
// them twice, once against a company not yet current.
func (e *Engine) reconcileNative(ctx context.Context, c *Company) {
	built, runs := e.runtimeBuilt()
	if !runs {
		return
	}
	// THE CHOICES THIS RUNTIME WAS NOT BUILT WITH, said once per activation.
	// FIRST, because a node with no edge (maintenance mode) still runs a runtime.
	e.sayBackendSwitches(ctx, built, c)
	e.swapNativeParsers(ctx, c)
}

// swapNativeParsers swaps the native parsers on this node's inbound edge for
// the epoch c's; a node with no edge does nothing. A boot-time parser would
// route the new revision's work by the old chart, waking a former lead.
func (e *Engine) swapNativeParsers(ctx context.Context, c *Company) {
	e.notify.mu.Lock()
	svc := e.notify.service
	e.notify.mu.Unlock()
	if svc == nil {
		return
	}
	parsers, prompts := e.nativeParsers(c)
	for i, parser := range parsers {
		if err := svc.Replace(parser, prompts[i]); err != nil {
			// THE PREVIOUS PARSER KEEPS RUNNING: a stale chart routes better than
			// none.
			log.ErrorContext(ctx, "native_reconcile_failed",
				"source", parser.Source(), "error", err.Error(),
				"detail", "the previous routing is still current")
		}
	}
}

// applyContainers makes the knowledge containers this company names exist: a
// page only NAMES its container, so without this every read that ENUMERATES
// them (`GET /containers`, the Knowledge rail) finds none.
//
// The keys are the chart's spaces (a unit's and a seat's own `space:`) plus the
// two RESERVED containers, tool skills and the org root, which the engine
// writes into and so must list.
//
// Stamped with the ACTIVATION and best effort, as [Engine.applyChart]; the
// store refuses a zero ([doclet.ErrNoActivation]) and writes nothing when the
// row already matches ([doclet.Store.EnsureContainer]). None for a company that
// keeps its pages elsewhere.
func (e *Engine) applyContainers(ctx context.Context, c *Company, run *followRun) {
	store := e.PagesStore()
	if store == nil || c == nil || c.Config == nil || !builtFrom(c.Config).runsWiki() || c.ActivatedAt.IsZero() {
		return
	}
	applyCompanyContainers(ctx, store, run, c)
}

// applyCompanyContainers is [Engine.applyContainers] over its one write, which
// notes a refusal for now in run ([pendingContainers]), so what it does with a
// refusal is tested without a store.
func applyCompanyContainers(ctx context.Context, writer containerWriter, run *followRun,
	c *Company) {

	store := pendingContainers{store: writer, run: run}
	var wrote []string
	for _, want := range chartContainers(c) {
		_, changed, err := store.EnsureContainer(ctx, c.ActivatedAt,
			want.Key, want.Name, want.Purpose)
		switch {
		case refusedForNow(err):
			// The step is pending, and says so once ([pendingStep]).
			continue
		case err != nil:
			// EVERY CONTAINER IS ATTEMPTED: one key's refusal must not leave the
			// rest unlistable.
			log.ErrorContext(ctx, "knowledge_container_not_applied",
				"container", want.Key, "error", err.Error(),
				"detail", "pages in it are readable by address and the "+
					"container will not appear in a listing; the next config "+
					"apply or restart retries it")
			continue
		}
		// ONLY WHAT WAS WRITTEN: naming unchanged rows would report an unedited
		// company as changed.
		if changed {
			wrote = append(wrote, want.Key)
		}
	}
	if len(wrote) > 0 {
		log.InfoContext(ctx, "knowledge_containers_applied", "containers", wrote)
	}
}

// containerWriter is the knowledge store's one write [applyCompanyContainers]
// makes, declared by its consumer.
type containerWriter interface {
	EnsureContainer(ctx context.Context, activatedAt time.Time, key, name, purpose string) (
		doclet.Container, bool, error)
}

// pendingContainers notes a container write's refusal for now in the step's
// run ([followRun.note]). The store mints a fresh operation per call, safe on
// the step's next run since a refusal for now appended nothing and the
// activation's stamp makes a second landing decide nothing
// ([doclet.Store.EnsureContainer]).
type pendingContainers struct {
	store containerWriter
	run   *followRun
}

func (r pendingContainers) EnsureContainer(ctx context.Context, activatedAt time.Time,
	key, name, purpose string) (doclet.Container, bool, error) {

	held, changed, err := r.store.EnsureContainer(ctx, activatedAt, key, name, purpose)
	return held, changed, r.run.note(err)
}

// chartContainer is one container as the company declares it.
type chartContainer struct {
	Key     string
	Name    string
	Purpose string
}

// chartContainers is every knowledge container this company names.
//
// DE-DUPLICATED ON THE KEY, FIRST DECLARATION WINS, for [chartProjects]'
// reason. The reserved two come LAST, so a unit's name on one of them (which
// the config loader refuses anyway) is not overwritten.
func chartContainers(c *Company) []chartContainer {
	if c == nil || c.Config == nil {
		return nil
	}
	var out []chartContainer
	seen := map[string]bool{}
	add := func(key, name, purpose string) {
		// THE ONE CANONICAL FORM ([doclet.ContainerKey]): a chart writing `eng`
		// or ` ENG` must not create a second container no page is in.
		key = doclet.ContainerKey(key)
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, chartContainer{Key: key, Name: name, Purpose: purpose})
	}
	if c.Org != nil {
		for unit := range c.Org.AllUnits() {
			add(unit.Space, unit.Name, unit.Purpose)
		}
		for role := range c.Org.AllRoles() {
			// A SEAT'S OWN SPACE takes the SEAT's name.
			add(role.Space, role.Name, "")
		}
	}
	add(c.Config.RootSpaceKey(), "Company", "What is true of the whole company.")
	add(c.Config.SkillsContainerKey(), "Tool skills",
		"Prompt fragments the engine injects into a phase. Excluded from knowledge search.")
	return out
}

// applyChart makes the projects this company's chart names exist.
//
// From the chart, not at the first write: a project created inside a create
// would give two nodes filing at once two projects and two ENG-1s. On every
// publish ([Engine.followCompany]), so a new `project:` key needs no restart;
// the decide writes nothing when the chart-owned fields match.
//
// Stamped with the ACTIVATION's instant ([worklet.Project.ChartEpoch]), never
// this node's clock, so a node applying an older revision late cannot walk
// newer names back. A refusal for now keeps the step pending ([pendingStep]);
// any other failure is LOGGED, not raised: the rest of the apply stands, and
// the next apply or boot retries. None for a company on another tracker.
func (e *Engine) applyChart(ctx context.Context, c *Company, run *followRun) {
	writer := e.TrackerWriter()
	if writer == nil || c == nil || c.Org == nil || c.Config == nil || !builtFrom(c.Config).runsTracker() ||
		c.ActivatedAt.IsZero() {
		return
	}
	applyCompanyChart(ctx, writer, run, c)
}

// applyCompanyChart is [Engine.applyChart] over its two writes, which note a
// refusal for now in run ([pendingChart]), so what it does with a refusal is
// tested without a tracker.
func applyCompanyChart(ctx context.Context, tracker chartWriter, run *followRun, c *Company) {
	writer := pendingChart{writer: tracker, run: run}
	// THE SEATS' ORDER FIRST, whatever the projects do: `sort=assignee` reads it
	// from the tracker's rows ([worklet.Writer.ApplyRoster]).
	ordered, err := writer.ApplyRoster(ctx, c.ActivatedAt, seatNames(c.Org))
	switch {
	case refusedForNow(err):
		// The step is pending, and says so once ([pendingStep]).
	case err != nil:
		log.ErrorContext(ctx, "tracker_roster_not_applied", "error", err.Error(),
			"detail", "work sorted by assignee keeps the order of the last chart "+
				"applied; the next config apply or restart retries it")
	case ordered:
		log.InfoContext(ctx, "tracker_roster_applied")
	}
	chart := chartProjects(c.Org)
	if len(chart) == 0 {
		return
	}
	wrote, err := writer.ApplyChart(ctx, c.ActivatedAt, chart)
	switch {
	case refusedForNow(err):
		// The step is pending ([pendingStep]); what it wrote is still news.
	case err != nil:
		log.ErrorContext(ctx, "tracker_chart_not_applied",
			"error", err.Error(), "wrote", wrote,
			"detail", "a project the chart names may not exist yet, and work "+
				"filed into it is refused until it does; the next config apply "+
				"or restart retries it")
		return
	}
	if len(wrote) > 0 {
		log.InfoContext(ctx, "tracker_chart_applied", "projects", wrote)
	}
}

// chartWriter is the tracker's two writes [applyCompanyChart] makes, declared
// by their consumer.
type chartWriter interface {
	ApplyRoster(ctx context.Context, activatedAt time.Time, names map[string]string) (bool, error)
	ApplyChart(ctx context.Context, activatedAt time.Time, chart []worklet.ChartProject) (
		[]string, error)
}

// pendingChart notes a refusal for now of the roster or of any project in the
// step's run ([followRun.note]). Each write mints a fresh operation per call,
// safe for [pendingContainers]' reason. The projects go again whole on the
// next run: ApplyChart joins every project's failure, and one written already
// decides nothing at the same activation ([worklet.Writer.ApplyChart]).
type pendingChart struct {
	writer chartWriter
	run    *followRun
}

func (r pendingChart) ApplyRoster(ctx context.Context, activatedAt time.Time,
	names map[string]string) (bool, error) {

	ordered, err := r.writer.ApplyRoster(ctx, activatedAt, names)
	return ordered, r.run.note(err)
}

func (r pendingChart) ApplyChart(ctx context.Context, activatedAt time.Time,
	chart []worklet.ChartProject) ([]string, error) {

	wrote, err := r.writer.ApplyChart(ctx, activatedAt, chart)
	return wrote, r.run.note(err)
}

// seatNames is every seat the chart holds, by handle, with its display name:
// what the seats' order is collated from.
func seatNames(o *org.Organization) map[string]string {
	out := map[string]string{}
	for role := range o.AllRoles() {
		out[role.Handle()] = role.Name
	}
	return out
}

// chartProjects is every project the org chart names, with the three fields
// the chart owns.
//
// DE-DUPLICATED ON THE KEY: two units may share a project, and one written
// twice in a pass would contend with itself at the broker and log a failure for
// a fine config. The FIRST declaration wins, as the lead does ([projectLeads]).
func chartProjects(o *org.Organization) []worklet.ChartProject {
	var out []worklet.ChartProject
	seen := map[string]bool{}
	add := func(key, name, purpose, unit string) {
		// NORMALIZED as every scope is ([org.NormalizeScope]): `eng` must not
		// create a project no board can find.
		key = org.NormalizeScope(key)
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, worklet.ChartProject{
			Key: key, Name: name, Purpose: purpose, Unit: unit,
		})
	}
	// THE UNIT COLUMN IS THE UNIT'S KEY, never its name: a task's filed unit is
	// never rewritten, so a name would strand every item the day the team is
	// renamed (what `id:` prevents). Readers resolve the key back to the current
	// name through the chart.
	for unit := range o.AllUnits() {
		add(unit.Project, unit.Name, unit.Purpose, unit.Key())
	}
	// A SEAT'S HOME UNIT THROUGH ONE INDEX ([org.Index.UnitFor]), built lazily:
	// [org.Organization.UnitFor] per seat on every apply would cost seats².
	var homes *org.Index
	for role := range o.AllRoles() {
		// EVERY seat: `Organization.Roles` holds only seats declared outside a
		// unit, so a nested seat naming its own project would get none.
		//
		// A ROLE'S OWN PROJECT takes the ROLE's name and its home unit.
		if org.NormalizeScope(role.Project) == "" {
			continue
		}
		if homes == nil {
			homes = o.Index()
		}
		var home string
		if unit := homes.UnitFor(role); unit != nil {
			home = unit.Key()
		}
		add(role.Project, role.Name, "", home)
	}
	return out
}

// projectLeads maps a tracker project to the handle that owns it.
//
// THROUGH [org.Organization.LeadsBy], where "who owns this scope" lives. An
// ambiguity is logged, not refused: only a DISAGREEMENT about the lead matters.
func projectLeads(o *org.Organization) map[string]string {
	if o == nil {
		return nil
	}
	leads, report := o.LeadsBy(org.ProjectScope)
	for _, unled := range report.Unled {
		// LOUD: an item naming nobody there routes to nobody, which looks like an
		// item nobody filed.
		log.Warn("work_project_has_no_lead", "unit", unled.Unit, "project", unled.Scope)
	}
	for _, conflict := range report.Ambiguous {
		log.Warn("work_project_lead_ambiguous", "project", conflict.Scope,
			"declared_by", conflict.DeclaredBy, "chose", conflict.Chose,
			"candidates", conflict.Candidates)
	}
	return leads
}

// containerLeads maps a knowledge container to the handle that owns it.
func containerLeads(o *org.Organization) doclet.Leads {
	if o == nil {
		return nil
	}
	leads, report := o.LeadsBy(org.SpaceScope)
	for _, unled := range report.Unled {
		log.Warn("pages_container_has_no_lead", "unit", unled.Unit, "container", unled.Scope)
	}
	for _, conflict := range report.Ambiguous {
		log.Warn("pages_container_lead_ambiguous", "container", conflict.Scope,
			"declared_by", conflict.DeclaredBy, "chose", conflict.Chose,
			"candidates", conflict.Candidates)
	}
	return doclet.Leads(leads)
}

// ProjectOfSeat is one seat's home project, from a chart.
//
// EXPORTED so the seat tools (a create's default) and the API
// (`preset=my_queue`) share one walk: a queue scoped to a different project
// than creates file into is undiagnosable from either screen.
func ProjectOfSeat(o *org.Organization, handle string) string {
	return scopeOfSeat(o, handle,
		func(u *org.Unit) string { return u.Project },
		func(r *org.Role) string { return r.Project })
}

// SpaceOfSeat is one seat's home space, from a chart: the container a page it
// writes naming none lands in. Exported as [ProjectOfSeat] is: the page tools
// default to it ([LiveSeatSpace]) and `GET /viewer` says it, so the Dashboard
// Assistant's preview names the space the write will use.
func SpaceOfSeat(o *org.Organization, handle string) string {
	return scopeOfSeat(o, handle,
		func(u *org.Unit) string { return u.Space },
		func(r *org.Role) string { return r.Space })
}

// scopeOfSeat is the project or container a seat files into: its own, else
// its unit's, else its nearest ancestor's.
//
// THE WALK IS UPWARD, so a seat in a team with no space writes in its
// department's. None anywhere returns empty and the tool refuses: a page filed
// where nobody chose is one nobody finds.
func scopeOfSeat(o *org.Organization, handle string, of func(*org.Unit) string,
	own func(*org.Role) string) string {
	if o == nil || handle == "" {
		return ""
	}
	for role := range o.AllRoles() {
		if role.Handle() != handle {
			continue
		}
		if scope := strings.TrimSpace(own(role)); scope != "" {
			return scope
		}
		break
	}
	for unit := range o.AllUnits() {
		for _, role := range unit.Roles {
			if role.Handle() != handle {
				continue
			}
			if scope := ancestorScope(o, unit, of); scope != "" {
				return scope
			}
			return ""
		}
	}
	return ""
}

// ancestorScope walks a unit and its ancestors for the first scope declared.
func ancestorScope(o *org.Organization, unit *org.Unit, of func(*org.Unit) string) string {
	for u := unit; u != nil; u = parentOf(o, u) {
		if scope := strings.TrimSpace(of(u)); scope != "" {
			return scope
		}
	}
	return ""
}

// parentOf finds a unit's parent, or nil at the top.
func parentOf(o *org.Organization, child *org.Unit) *org.Unit {
	for unit := range o.AllUnits() {
		for _, candidate := range unit.Children {
			if candidate == child {
				return unit
			}
		}
	}
	return nil
}

// skillDetector answers whether a page body is a tool skill, for the flag the
// pages applier derives.
type skillDetector struct{}

// IsSkill reports a body that parses as a tool skill.
//
// THROUGH THE SKILLS PACKAGE'S OWN ADMISSION TEST: a second heuristic would let
// a page be a skill to the applier and prose to the loader, silently.
func (skillDetector) IsSkill(body string) bool { return skills.IsSkill(body) }

// ---- what a seat's tools are given ------------------------------------- //

// workDeps is the tracker half of a seat's builtin surface, per epoch.
//
// Both halves nil omits every tracker tool, as on a company with a connected tracker: a tool
// against a tracker the company does not run would fail at the call.
func (e *Engine) workDeps(c *Company) builtin.WorkDeps {
	halves, ok := e.agentTracker(c)
	if !ok {
		return builtin.WorkDeps{}
	}
	return builtin.WorkDeps{
		Reader:       halves.reader,
		ArtifactLink: e.ArtifactLink,
		// ONE WRITER PER ACTOR: the party is the immutable seat the tool surface
		// bound, never anything a model can name; its provenance carries the
		// turn's write log ([builtin.Actor.Provenance]).
		Writer: func(actor builtin.Actor) builtin.WorkWriter {
			return halves.as(actor)
		},
		// THE PROJECT SETTINGS for every seat: declaring a tag is open to all, and
		// a create refuses an undeclared label. Other facets are authorized per
		// call.
		ProjectWriter: func(actor builtin.Actor) builtin.ProjectWriter {
			return halves.as(actor)
		},
		// THE DEPENDENCY SEQUENCE: two commits on two subjects, so it checks its
		// counterparties in the replicated estate first.
		Dependencies: func(actor builtin.Actor) builtin.WorkDepender {
			return halves.as(actor)
		},
		Merges: func(actor builtin.Actor) builtin.WorkMerger {
			return halves.as(actor)
		},
		// THE CROSS-PROJECT MOVE re-keys an item and its subtree.
		Moves: func(actor builtin.Actor) builtin.WorkMover {
			return halves.as(actor)
		},
		// THE WATCHES, where this node holds the tracker it writes them to, and
		// the fleet's time a watch's end is converted to as it is registered.
		Watches: e.workWatches(),
		Fleet:   e.FleetTime(),
		// THE PROJECT'S FILES: rows through the same halves, bytes through this
		// node's object client, which reaches the data nodes directly, never
		// through the estate service.
		Files: halves.files,
		FileWriter: func(actor builtin.Actor) builtin.FileWriter {
			return halves.as(actor)
		},
		Objects: e.ObjectStore(),
		// THE RANKED SEARCH reads, so it takes no actor. Nil where this node has no
		// index, and the tool is then not advertised.
		Search:   WorkSearcher(e),
		Mentions: seatMentions{org: c.Org},
		// THE ROSTER and the chart seams below are read PER CALL: a turn keeps the
		// tools it began with over an apply, so a captured chart would refuse a
		// colleague who joined and admit one who left.
		Grants:    e.GrantDesk(),
		ChangeRef: e.codeHosts.ChangeRef,
		Seats:     e.seatCorpus,
		Units:     liveUnits{engine: e},
		DefaultProject: func(handle string) string {
			return ProjectOfSeat(e.Company().Org, handle)
		},
		Leads:      liveLeads{engine: e},
		AskCrewlet: e.RunsAskCrewlet,
		// Where an asker may promise to report a decision: a captured chart would
		// admit a channel the company has since dropped.
		Channels: liveChannels{engine: e},
		Now:      func() time.Time { return time.Now().UTC() },
		// THE COMPANY'S CLOCK AS THIS EPOCH SETS IT (ADR-0018), deliberately not
		// per call: a turn pins its epoch, and resolving "due friday" on one clock
		// and overdue marks on the next mixes two companies.
		Zone:  c.Config.Location,
		Await: halves.await,
	}
}

// trackerWriter is everything a seat's tools write to the tracker through, as
// one party.
type trackerWriter interface {
	builtin.WorkWriter
	builtin.AskResolver
	builtin.ProjectWriter
	builtin.WorkDepender
	builtin.WorkMerger
	builtin.WorkMover
	builtin.FileWriter

	// RecordTurn is the one write the ENGINE makes as a seat rather than a
	// tool: a turn's spend onto its task. See [Engine.recordTurnSpend].
	RecordTurn(ctx context.Context, opID string, turn worklet.TurnRecord) (worklet.WriteResult, error)
}

// trackerSeams are the tracker halves a seat's tools are handed: this node's
// own reader and writer where it holds data, a data node's otherwise.
type trackerSeams struct {
	reader builtin.WorkReader
	files  builtin.FileReader
	as     func(builtin.Actor) trackerWriter
	await  func(ctx context.Context, at statelog.Position) error
}

// trackerUsedOrNot is this node's seams to Worklet, WHETHER THE COMPANY USES IT OR
// NOT: for a record that names a task of Worklet's by its id (a run's work item, a
// close that the merge queue owes), which is that task wherever the company works
// now. Whoever asks for an agent or a person asks [Engine.agentTracker] or
// [OperatorWork]. False before the runtime is up, and on a node that writes nothing.
//
// THE ROUTER'S, ON EVERY NODE, so a tool's reader and writer are the same kind
// of half: a read after a write waits on the node's floors ([estate.Session])
// whichever holder answers. A local reader beside a remote writer would read a
// copy that had not seen its own write.
func (e *Engine) trackerUsedOrNot() (trackerSeams, bool) {
	if !e.NativeStarted() || !e.mode.Publishes() {
		return trackerSeams{}, false
	}
	r := e.router
	return trackerSeams{
		reader: r.Work(),
		files:  r.Work(),
		as: func(actor builtin.Actor) trackerWriter {
			return r.WriterAs(remoteActor(actor))
		},
		// THE SESSION FLOOR IS THE WAIT: whichever holder answers the next read has
		// applied this far.
		await: r.Await,
	}, true
}

// agentTracker is [Engine.trackerUsedOrNot] where an agent of c works in Worklet
// ([Engine.agentHalves]), else false.
func (e *Engine) agentTracker(c *Company) (trackerSeams, bool) {
	if tracker, _, _ := e.agentHalves(c); !tracker {
		return trackerSeams{}, false
	}
	return e.trackerUsedOrNot()
}

// ChartUnits is an org chart as the tracker's unit seam.
//
// THE ONE IMPLEMENTATION: the tracker holds no org (nodes briefly on different
// epochs would write different rows), so a stored unit is resolved at READ time,
// and every surface rendering, filtering or writing one must reach the same
// answer. THROUGH [org.Organization.UnitByRef]: a stored unit carries its key,
// or its name where it has none, in any case, and both resolve.
func ChartUnits(o *org.Organization) worklet.Units { return chartUnits{org: o} }

type chartUnits struct{ org *org.Organization }

// ResolveUnit answers the unit a stored or typed reference names: its key, its
// name and its effective lead.
func (c chartUnits) ResolveUnit(ref string) (worklet.ChartUnit, bool) {
	if c.org == nil {
		return worklet.ChartUnit{}, false
	}
	unit := c.org.UnitByRef(ref)
	if unit == nil {
		return worklet.ChartUnit{}, false
	}
	lead := worklet.LeadRef{}
	// THE EFFECTIVE LEAD, inherited from an ancestor where this unit declares
	// none: `none` beside a unit whose parent has a lead would send a founder
	// looking for a gap that is not there. It resolves the handle `lead:` holds,
	// never one derived from the display name, which would miss every seat with
	// a declared handle.
	if role := c.org.EffectiveLead(unit); role != nil {
		lead.Handle = role.Handle()
		lead.Kind = worklet.AuthorAgent
		if role.IsHuman() {
			lead.Kind = worklet.AuthorHuman
		}
	}
	// A write stores the key ([org.Unit.Key]); a screen reads the name.
	return worklet.ChartUnit{Key: unit.Key(), Name: unit.Name, Lead: lead}, true
}

// liveUnits resolves against the epoch current when the tool RUNS.
type liveUnits struct{ engine *Engine }

func (l liveUnits) ResolveUnit(ref string) (worklet.ChartUnit, bool) {
	return ChartUnits(l.engine.Company().Org).ResolveUnit(ref)
}

// liveSeats resolves a people field's value to exactly one seat, against the
// CURRENT epoch, and answers its handle.
//
// EXACTLY ONE: an ambiguous spelling is answered as an unknown one, since a
// stored handle nobody has is silently missed by every filter on the field. A
// node holding no company names nobody. Per call, as every live seam here: the
// writer outlives a revision.
type liveSeats struct{ engine *Engine }

func (l liveSeats) ResolveSeat(ref string) (string, bool) {
	company := l.engine.Company()
	if company == nil || company.Org == nil {
		return "", false
	}
	found := colleague.Resolve(ref, builtin.Corpus(company.Org,
		l.engine.LookupSecret, l.engine.WithheldContacts()))
	if len(found) != 1 {
		return "", false
	}
	return found[0].Seat.Handle, true
}

// liveChannels is the company's chat and the chart's unit channels against the
// CURRENT epoch: the [builtin.ChannelDirectory] a decision's inform is checked
// through.
type liveChannels struct{ engine *Engine }

var _ builtin.ChannelDirectory = liveChannels{}

// ChatOf is the company's chat where a seat can post on it.
//
// BOTH HALVES, since each alone admits a promise nobody can keep: a chat the
// seat has no account on gives it no tools, and an account at a chat the company
// doesn't run is not where its people read. The account is the one that the seat
// was found to have there.
//
// THE ENGINE'S OWN CHAT NEEDS NO BOT: an agent seat of a Chatlet company posts
// as itself, under Chatlet's feed source, into a public unit room, on a node that
// writes there ([Engine.agentHalves]).
func (c liveChannels) ChatOf(handle string) string {
	company := c.engine.Company()
	if company == nil || company.Org == nil || company.Config == nil {
		return ""
	}
	seat := company.Org.SeatByHandle(handle)
	if seat == nil || seat.IsHuman() {
		return ""
	}
	if company.Config.ChatBackendFor() == config.ChatChatlet {
		if _, _, chat := c.engine.agentHalves(company); !chat {
			return ""
		}
		return chatlet.Source
	}
	on, _ := company.Config.VendorChat()
	conn, err := c.engine.connection(on.Name)
	if err != nil {
		return ""
	}
	able, _, err := conn.Able(c.engine.agentsOn(conn.Name), c.engine.LookupSecret)
	if err != nil || !slices.Contains(able, seat.Handle()) {
		return ""
	}
	return conn.Name
}

// UnitChannels is every channel a unit DECLARES, once each, in chart order.
//
// DECLARED rather than effective: an inherited channel is its ancestor's
// declaration, so the walk never lists one twice.
func (c liveChannels) UnitChannels() []string {
	company := c.engine.Company()
	if company == nil || company.Org == nil {
		return nil
	}
	var out []string
	for unit := range company.Org.AllUnits() {
		channel := strings.TrimSpace(unit.DeclaredChannel)
		if channel != "" && !slices.Contains(out, channel) {
			out = append(out, channel)
		}
	}
	return out
}

// liveRoster is chat's four-method view of the company, resolved against the
// epoch current when the WRITE runs. PER CALL, as every live seam here: a
// captured chart would publish a wake to a seat that has left.
//
// NO METHOD BLOCKS, as [chatlet.Roster] requires: each runs inside the decide's
// read transaction, so each is an in-memory chart walk reaching no broker,
// coordination store or model.
type liveRoster struct{ engine *Engine }

// Seat reports whether the company still has this handle, and whether it is a
// PERSON.
//
// BOTH FROM ONE LOOKUP: a missing handle is a wake nothing can run, and a
// person is addressable but never woken. [org.Organization.SeatByHandle], not
// the agent-only lookup, which would report every person as not employed.
func (l liveRoster) Seat(handle string) (exists, human bool) {
	company := l.engine.Company()
	if company == nil || company.Org == nil {
		return false, false
	}
	seat := company.Org.SeatByHandle(handle)
	if seat == nil {
		return false, false
	}
	return true, seat.IsHuman()
}

// Lead names the seat that answers for a unit's room, or empty.
//
// [unitRoomLead] against the CURRENT epoch, by [unitRoomOwner], the rule
// [applyChartRooms] staffs the room by, so an unstaffed room wakes no lead.
func (l liveRoster) Lead(unit, room string) string {
	company := l.engine.Company()
	if company == nil {
		return ""
	}
	return unitRoomLead(company.Org, unit, room)
}

// Senior names the most senior AGENT seat among handles, or empty:
// [seniorAgent] against the CURRENT epoch.
func (l liveRoster) Senior(handles []string) string {
	company := l.engine.Company()
	if company == nil {
		return ""
	}
	return seniorAgent(company.Org, handles)
}

// seniorAgent is who answers for a room made by hand: the most senior AGENT
// seat among its members' handles, by [org.Organization.Senior], or empty.
//
// IT IS WHAT [chatlet.Roster.Senior] ANSWERS, recorded as the room's answerer
// ([chatlet.ReasonAnswerer]). A PERSON IS NEVER IT (a person runs no turn), and
// a handle the chart no longer holds is never ranked.
func seniorAgent(chart *org.Organization, handles []string) string {
	if chart == nil || len(handles) == 0 {
		return ""
	}
	named := make(map[string]bool, len(handles))
	for _, h := range handles {
		named[h] = true
	}
	senior := chart.Senior(func(r *org.Role) bool {
		return !r.IsHuman() && named[r.Handle()]
	})
	if senior == nil {
		return ""
	}
	return senior.Handle()
}

// Seats is every seat handle of the CURRENT epoch's chart, people and agents
// alike: the company an auto-join room accounts for when it is turned on.
func (l liveRoster) Seats() []string {
	company := l.engine.Company()
	if company == nil || company.Org == nil {
		return nil
	}
	return chartSeats(company.Org)
}

// chartSeats is every seat handle an org chart holds.
func chartSeats(o *org.Organization) []string {
	var out []string
	for role := range o.AllRoles() {
		out = append(out, role.Handle())
	}
	return out
}

// UsePostures installs the seats' live facts every tracker read's item flow
// reads (ADR-0162): the live projection, which only a node serving the API
// folds. A node with none reads every flow without them, and each answer says
// so (`flow_live: false`).
//
// Installed rather than passed to [New], as [Engine.UseConfigWriter] is: the
// projection is built with the API, after the engine.
func (e *Engine) UsePostures(p worklet.Postures) { e.postures.Store(&p) }

// livePostures reads whatever [Engine.UsePostures] installed, per read.
type livePostures struct{ engine *Engine }

func (l livePostures) SeatPostures() worklet.Posture {
	if p := l.engine.postures.Load(); p != nil && *p != nil {
		return (*p).SeatPostures()
	}
	return worklet.Posture{}
}

// liveLeads resolves a wake's two fallbacks against the CURRENT epoch.
type liveLeads struct{ engine *Engine }

// ProjectLead is who hears about unassigned work in a project.
func (l liveLeads) ProjectLead(project string) string {
	if project == "" {
		return ""
	}
	return projectLeads(l.engine.Company().Org)[strings.ToUpper(project)]
}

// UnitLead is who hears about work routed to a unit, keyed as a row holds it
// ([UnitLeadOf]).
func (l liveLeads) UnitLead(unit string) string {
	return UnitLeadOf(l.engine.Company().Org, unit)
}

// UnitLeadOf is who hears about work routed to a unit, named by any spelling
// a row may hold for it.
//
// EVERY SPELLING, because a routing unit records what was true when written:
// the unit's key, or its name on a unit given no key. Matching `id` alone
// resolves no lead on a company whose units have no ids. THROUGH
// [org.Organization.UnitByRef], so the fold matches the one the chart claims
// keys under.
//
// A UNIT THAT EXISTS AND LEADS NOBODY answers empty, which differs from a unit
// nothing names; the resolver draws that line for every caller.
func UnitLeadOf(o *org.Organization, unit string) string {
	if o == nil {
		return ""
	}
	return leadOfUnit(o, o.UnitByRef(unit))
}

// leadOfUnit is the handle of the seat that leads a resolved unit, or empty for
// nil or a unit that leads nobody.
//
// ONE ANSWER TO "WHO ANSWERS FOR THIS TEAM", shared by the tracker's unit
// fallback and the chat room's ([unitRoomLead]), so a person posting in a unit's
// room addresses the lead an unassigned task there wakes.
func leadOfUnit(o *org.Organization, unit *org.Unit) string {
	if unit == nil {
		return ""
	}
	if lead := o.EffectiveLead(unit); lead != nil {
		return lead.Handle()
	}
	return ""
}

// seatCorpus is the roster a seat's tools read per call, AND WHAT THE PARTY
// REGISTRY WITHHOLDS NOW: a suspended person is left out, as an inbound message
// from them is left unattributed.
func (e *Engine) seatCorpus() []colleague.Seat {
	return builtin.Corpus(e.Company().Org, e.LookupSecret, e.WithheldContacts())
}

// pageDeps is the knowledge half, on the same terms.
func (e *Engine) pageDeps(c *Company) builtin.PageDeps {
	if _, wiki, _ := e.agentHalves(c); !wiki {
		return builtin.PageDeps{}
	}
	return builtin.PageDeps{
		Reader:           e.router.Pages(),
		Writer:           e.router.Pages(),
		Mentions:         seatMentions{org: c.Org},
		Seats:            e.seatCorpus,
		DefaultContainer: LiveSeatSpace(e),
		// Read off the CURRENT epoch, as the defaults are: a write into it needs
		// the admin a tool skill takes, and the store refuses a seat every write
		// there ([doclet.Reserved]).
		SkillsContainer: e.skillsContainer,
		Await:           e.router.Await,
	}
}

// LiveSkillsContainer is the tool-skills container off the CURRENT epoch, for
// the page tools a surface outside this package builds (the operator's
// assistant, the HTTP write surface), so a write into it needs the admin a tool
// skill takes wherever it arrives from. See [builtin.PageDeps.SkillPage].
func LiveSkillsContainer(e *Engine) func() string { return e.skillsContainer }

// LiveSeatCorpus is the roster a seat's tools read per call, for the page
// tools a surface outside this package builds ([builtin.PageDeps.Seats]).
func LiveSeatCorpus(e *Engine) func() []colleague.Seat { return e.seatCorpus }

// writers is which of the halves in run this node hands a WRITER for. THE ONE
// GATE for every surface writing the company's records through this node's
// router: a seat's tools ([Engine.agentHalves]), the operator's MCP and act
// transport, the purge, project files, and chat's erase, prune and retention
// ([OperatorWorkWriter], [OperatorPageWriter], [OperatorChatWriter]).
//
// NONE IN A MODE THAT PUBLISHES NOTHING, even without `data`: a routed write is
// one it starts (package doc, "Maintenance mode").
func (e *Engine) writers(run halves) (tracker, wiki, chat bool) {
	if !e.mode.Publishes() {
		return false, false, false
	}
	return run.tracker, run.wiki, run.chat
}

// chatDeps is the rooms half, on the same terms as the two above.
//
// NO ACTOR AND NO READ STATE, which tells a seat's deps from the operator
// surface's. No actor, so a write is attributed to the turn's own seat (a model
// that could name its author could speak as anybody); no read state, because a
// cursor is a PERSON's attention ([builtin.ChatDeps.ReadState]).
func (e *Engine) chatDeps(c *Company) builtin.ChatDeps {
	if _, _, chat := e.agentHalves(c); !chat {
		return builtin.ChatDeps{}
	}
	rooms := e.router.Chat()
	return builtin.ChatDeps{
		Reader: rooms,
		Writer: rooms,
		// THE WIKI'S INTERSECTION ([seatMentions]): a handle nobody holds is
		// dropped rather than becoming an undeliverable wake.
		Mentions: seatMentions{org: c.Org},
		// THE ROUTER'S SEARCH resolves the viewer's readable rooms on the serving
		// data node; a tool never hands in the visible set ([builtin.ChatSearcher]).
		Search: e.router.ChatSearch(),
		// THE SESSION FLOOR IS THE WAIT, as for the other halves.
		Await: e.router.Await,
	}
}

// chatUsedOrNot is this node's chat seams on [Engine.trackerUsedOrNot]'s terms: for
// the engine's own line in a conversation of Chatlet's and its mark on a message
// there, each named by the room it is in.
func (e *Engine) chatUsedOrNot() (estate.Chat, bool) {
	if !e.NativeStarted() || !e.mode.Publishes() {
		return estate.Chat{}, false
	}
	return e.router.Chat(), true
}

// ---- what the operator's surfaces are given ------------------------------ //

// OperatorWork is the tracker's read side as the operator's surfaces reach it
// (the dashboard, REST routes and the operator's MCP), or false where this
// company runs no Worklet here.
//
// THE ROUTER'S, ON EVERY NODE, as a seat's tools get it
// ([Engine.trackerUsedOrNot]), never this node's own copy read directly: a data
// node whose copy is out of service must answer its operator from a peer's
// copy, not from rows it would not vouch for.
func OperatorWork(e *Engine) (estate.Work, bool) {
	reads := OperatorNative(e)
	return reads.Work, reads.Tracker
}

// OperatorReads is every native read seam the operator's surfaces are handed
// (the tracker, the knowledge base and the ranked item search) as ONE READING
// of this node's runtime, because a surface takes all three for one answer and
// separate loads could straddle a runtime publish and mix two moments.
type OperatorReads struct {
	// Work is the tracker's read side, the router's; the zero facade where
	// Tracker is not set ([OperatorWork]'s rule).
	Work estate.Work
	// Pages is the knowledge base's read side, the router's, backlinks
	// included; the zero facade where Wiki is not set ([OperatorPages]' rule).
	Pages estate.Pages
	// Tracker and Wiki say which halves this company runs natively here.
	Tracker, Wiki bool
	// Search says the ranked item search is served, through Work: only where the
	// company uses Worklet, though every data node's index can rank tasks
	// ([WorkSearcher]).
	Search bool
}

// OperatorNative is [OperatorReads] for e at this instant, the one reading
// [OperatorWork], [OperatorPages] and [WorkSearcher] each view. Which halves
// run is [Engine.halvesAtStart]'s answer, so the operator is handed a half
// exactly where seat admission waits on it.
func OperatorNative(e *Engine) OperatorReads {
	if e.router == nil {
		return OperatorReads{}
	}
	run := e.halvesAtStart()
	out := OperatorReads{
		Tracker: run.tracker,
		Wiki:    run.wiki,
		// Every data node ranks the items, and any other node asks one.
		Search: run.tracker,
	}
	if out.Tracker {
		out.Work = e.router.Work()
	}
	if out.Wiki {
		out.Pages = e.router.Pages()
	}
	return out
}

// OperatorWorkWriter is the tracker's write side for those surfaces, acting as
// the party each call names, or false where this node hands out none
// ([Engine.writers]).
func OperatorWorkWriter(e *Engine) (func(estate.Actor) estate.WorkWriter, bool) {
	if tracker, _, _ := e.writers(e.halvesAtStart()); !tracker {
		return nil, false
	}
	return e.router.WriterAs, true
}

// OperatorWatches is the watch side for those surfaces, nil where they are handed no
// Worklet and where this node holds no copy of its own: watches are read and written
// on it, which the estate router does not route.
func OperatorWatches(e *Engine) func(builtin.Actor) builtin.WorkWatcher {
	if tracker, _, _ := e.writers(e.halvesAtStart()); !tracker {
		return nil
	}
	return e.workWatches()
}

// OperatorPages is the knowledge base's read side as the operator's surfaces
// reach it, through the router ([OperatorWork]'s reason), or false where this
// company runs no Doclet here. A page's backlinks ([estate.Pages.LinkedFrom])
// read the tracker's copy too, answered only where both serve.
func OperatorPages(e *Engine) (estate.Pages, bool) {
	reads := OperatorNative(e)
	return reads.Pages, reads.Wiki
}

// OperatorPageWriter is the knowledge base's write side for those surfaces, or
// false where this node hands out none ([Engine.writers]).
func OperatorPageWriter(e *Engine) (estate.Pages, bool) {
	if _, wiki, _ := e.writers(e.halvesAtStart()); !wiki {
		return estate.Pages{}, false
	}
	return e.router.Pages(), true
}

// OperatorChat is chat's read side as the operator's surfaces reach it, through
// the router ([OperatorWork]'s reason), or false where the chat is not Chatlet.
func OperatorChat(e *Engine) (estate.Chat, bool) {
	if run := e.halvesAtStart(); !run.chat || e.router == nil {
		return estate.Chat{}, false
	}
	return e.router.Chat(), true
}

// OperatorChatWriter is chat's write side for those surfaces (the act
// transport's chat tools, erase, prune and a room's retention), or false where
// this node hands out none ([Engine.writers]).
func OperatorChatWriter(e *Engine) (estate.Chat, bool) {
	if _, _, chat := e.writers(e.halvesAtStart()); !chat {
		return estate.Chat{}, false
	}
	return e.router.Chat(), true
}

// OperatorChatSearch is the chat search those surfaces reach, through the
// router (the viewer's rooms resolved on the data node reading its index), or
// false where the chat is not Chatlet.
func OperatorChatSearch(e *Engine) (estate.ChatSearch, bool) {
	if run := e.halvesAtStart(); !run.chat || e.router == nil {
		return estate.ChatSearch{}, false
	}
	return e.router.ChatSearch(), true
}

// AwaitEstate raises the router's session floor to at ([estate.Router.Await]),
// so whichever holder answers this node's next read has applied that far. It
// returns at once; the wait is the next read's.
func (e *Engine) AwaitEstate(ctx context.Context, at statelog.Position) error {
	if e.router == nil {
		return nil
	}
	return e.router.Await(ctx, at)
}

// reservedContainers are the containers a seat's own writes are held back
// from, each under its own rule, and every container the company DECLARES (the
// only ones a page is created in); see [doclet.Reserved].
//
// THE DECLARED SPACES ARE [chartContainers]'s, the list the containers are made
// from on every apply; a second walk could refuse a page a space whose
// container exists, or create one in a space that has none.
//
// NOTHING IS DECLARED by a node running no company, the meaningful zero: every
// create is refused until there is a chart.
func reservedContainers(current *Company) doclet.Reserved {
	if current == nil || current.Config == nil {
		return doclet.Reserved{}
	}
	held := doclet.Reserved{
		Skills: strings.TrimSpace(current.Config.SkillsContainerKey()),
		Root:   strings.TrimSpace(current.Config.RootSpaceKey()),
	}
	for _, container := range chartContainers(current) {
		held.Declared = append(held.Declared, container.Key)
	}
	return held
}

// seatMentions resolves the handles a body names to the seats that exist.
//
// THE INTERSECTION IS THE WHOLE JOB. [notify.Mentions] is deliberately
// permissive (`@here`, `@all`, unknown handles); here a name that is not a seat
// is dropped, so no undeliverable notification is made.
type seatMentions struct{ org *org.Organization }

// LiveLeads and LiveUnits are the chart seams a surface outside this package
// needs, resolved PER CALL against the epoch current when the tool runs.
// Exported for the operator surface, which without them woke nobody on an
// unassigned task and showed every project teamless.
func LiveLeads(e *Engine) worklet.Leads { return liveLeads{engine: e} }

// LiveUnits is the tracker's unit seam over the engine's current chart.
func LiveUnits(e *Engine) worklet.Units { return liveUnits{engine: e} }

// LiveChannels is the chart's chat surfaces and unit channels, read per call,
// for a surface built once that outlives every apply (the person-facing tool
// catalogue, whose `decision.inform` refuses a nil directory).
func LiveChannels(e *Engine) builtin.ChannelDirectory { return liveChannels{engine: e} }

// LiveDefaultProject is [ProjectOfSeat] over the engine's CURRENT chart, read
// per call, for the surfaces an apply does not rebuild: the operator surface,
// whose `create_work_item` files a PERSON's work, and the dashboard's `viewer`.
// "" before any epoch, and for a seat whose team and every team above own no
// project: the tool refuses. ONE DERIVATION FOR BOTH, so the viewer never
// promises one project while the create files into another.
func LiveDefaultProject(e *Engine) func(handle string) string {
	return func(handle string) string {
		c := e.Company()
		if c == nil {
			return ""
		}
		return ProjectOfSeat(c.Org, handle)
	}
}

// Zone is the company's clock (ADR-0018) as the CURRENT epoch sets it, or UTC
// before any epoch is running.
//
// For the surfaces that OUTLIVE an epoch (the scheduler's loop, the operator's
// surface), so an apply moving the clock moves them on their next read. A seat's
// tools take the clock their turn pinned ([Engine.workDeps]).
func (e *Engine) Zone() *time.Location {
	c := e.Company()
	if c == nil {
		return time.UTC
	}
	return c.Config.Location()
}

// LiveSeatSpace is the container a page lands in when its write names none: the
// space of the writing seat's own team, or of the seat itself, read off the
// chart CURRENT at the call.
//
// Exported so the OPERATOR surface, where a person writes AS their seat
// ([iam.ActorFor]), uses this rule rather than a second copy. Keyed on the
// actor's handle, as [LiveDefaultProject] is: a credential bound to no seat
// matches none, so its write names a container or is refused, never filed
// somewhere guessed.
func LiveSeatSpace(e *Engine) func(handle string) string {
	return func(handle string) string {
		c := e.Company()
		if c == nil || handle == "" {
			return ""
		}
		return SpaceOfSeat(c.Org, handle)
	}
}

// LiveMentions resolves @-mentions against the chart CURRENT when the comment
// is written, rather than the one that built the caller. The seat path captures
// its org (a seat's tools are rebuilt on an apply); the operator surface is not,
// so it reads the engine per call. Exported so the OPERATOR MCP shares the rule.
func LiveMentions(e *Engine) builtin.MentionResolver {
	return liveMentions{engine: e}
}

type liveMentions struct{ engine *Engine }

func (m liveMentions) Mentions(text string) []string {
	c := m.engine.Company()
	if c == nil {
		return nil
	}
	return seatMentions{org: c.Org}.Mentions(text)
}

// Mentions returns the handles this text addresses that are seats here.
func (m seatMentions) Mentions(text string) []string {
	if m.org == nil {
		return nil
	}
	var out []string
	for _, name := range notify.Mentions(text) {
		// A HUMAN SEAT COUNTS: a person is notified through their declared
		// contact, so the lookup is over every seat.
		if m.org.SeatByHandle(name) != nil {
			out = append(out, name)
		}
	}
	return out
}

// nudgeSkills asks the skill sync to re-read the tool-skill container.
//
// A nudge, not a read: it runs from the pages applier's post-commit hook on the
// apply loop's goroutine, where a read would hold every later change behind a
// page walk; the node's one sync loop coalesces nudges.
//
// NAMED AS DOCLET'S, because the pages applier outlives an apply that moves the
// skills to a connected wiki, and the loop ignores a refresh from a backend its
// source is not on.
func (e *Engine) nudgeSkills() { e.skillSync.Announce(skillBackend(config.KnowledgeDoclet)) }

// walkRemoteSkills reads the tool-skill container through a data node, for a
// node that holds none.
//
// STALE, for [Engine.walkDocletSkills]' reason one hop further: the walk runs
// because a data node APPLIED the change, so the answering node is at or past
// this node's own writes' floor too.
func (e *Engine) walkRemoteSkills(ctx context.Context, container string) ([]skills.Page, error) {
	if e.remote.Load() == nil || e.router == nil {
		return nil, errors.New("engine: this node reaches no data node for its skills")
	}
	found, err := e.router.Pages().SkillPages(ctx, container,
		statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		return nil, err
	}
	out := make([]skills.Page, 0, len(found))
	for _, page := range found {
		out = append(out, skills.Page{
			ID: page.ID, Title: page.Title,
			Version: strconv.Itoa(page.Version), Text: page.Body,
		})
	}
	return out, nil
}

// walkDocletSkills reads the tool-skill container out of this node's own
// applied pages.
//
// It waits for hydration first: an early walk is a PARTIAL set, and the
// registry replaces wholesale, so it would silently delete every skill missed.
func (e *Engine) walkDocletSkills(ctx context.Context, container string) ([]skills.Page, error) {
	if !e.awaitHydration(ctx) {
		return nil, ctx.Err()
	}
	// STALE is the strongest level this walk could honestly name:
	// [Engine.nudgeSkills] runs from the applier's POST-COMMIT hook, so the
	// record that woke the loop is already in this node's committed prefix. The
	// causality is LOCAL; no barrier buys anything.
	found, err := e.native.Load().pageReader.SkillPages(ctx, container,
		statelog.Freshness{Level: statelog.ReadStale})
	if err != nil {
		return nil, err
	}
	out := make([]skills.Page, 0, len(found))
	for _, page := range found {
		out = append(out, skills.Page{
			ID: page.ID, Title: page.Title,
			Version: strconv.Itoa(page.Version), Text: page.Body,
		})
	}
	return out, nil
}

// awaitHydration blocks until this node's own applied rows have caught up,
// reporting false if ctx ended first.
func (e *Engine) awaitHydration(ctx context.Context) bool {
	ticker := time.NewTicker(hydrationPoll)
	defer ticker.Stop()
	for !e.StateLogHydrated(ctx) {
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
	return true
}

// hydrationPoll is how often the first skill read checks whether this node's
// copy has caught up. The wait is bounded by a boot reconcile (hundreds of
// milliseconds to minutes), so polling costs a handful of atomic reads, and a
// condition variable would be a second thing to keep correct for a
// once-per-process wait.
const hydrationPoll = 250 * time.Millisecond

// searchPeers is the fleet half of the knowledge search's fan-out.
//
// NIL WHEN THERE IS NO QUEUE, a legal deployment: an embedded engine holds the
// whole corpus and takes every bucket.
func (e *Engine) searchPeers() search.Peers {
	if e.backends == nil || e.backends.Queue == nil {
		return nil
	}
	return search.Broker{Queue: e.backends.Queue}
}

// liveNodes answers which nodes are in the fleet NOW.
//
// FROM THE LEASE VIEW, not the positions register: a position row outlives a
// node gone for hours, while a lease expires, and a dead node in the roster
// would cost every fanned answer a partial result.
//
// EVERY NODE, data or not: this is the fleet's SIZE, which the health envelope
// reports. A fan-out reads [Engine.dataRoster] instead.
func (e *Engine) liveNodes(ctx context.Context) ([]string, error) {
	if e.backends == nil || e.backends.Coord == nil {
		return nil, nil
	}
	leases, err := e.backends.Coord.ListLive(ctx, coord.ClassNode)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(leases))
	for _, lease := range leases {
		if profile, ok := placement.FromLease(lease); ok {
			out = append(out, profile.ID)
		}
	}
	return out, nil
}

// LiveNodes is how many nodes hold a presence lease now ([Engine.liveNodes]).
//
// AN ERROR IS A READ THAT DID NOT HAPPEN, never zero nodes: the health envelope
// leaves its count out rather than claim "0 nodes".
//
// THE CALLER BOUNDS IT: this key-iterating scan is not covered by the NATS
// client's per-API timeout. The health envelope hands it [ProbeReadBudget].
func (e *Engine) LiveNodes(ctx context.Context) (int, error) {
	if e.backends == nil || e.backends.Coord == nil {
		return 0, errors.New("engine: no coordination backend to read the fleet's presence from")
	}
	nodes, err := e.liveNodes(ctx)
	if err != nil {
		return 0, err
	}
	return len(nodes), nil
}

// reportSearch counts what one answer covered, and what its scan cost. Without
// it `search_slow` and `search_scoped` would be permanently silent, which looks
// like nothing wrong.
func (e *Engine) reportSearch(answer search.Answer, took time.Duration) {
	if e.metrics == nil {
		return
	}
	e.metrics.Observe(metrics.TrackerSearchScanDuration, took, nil)
	coverage := "complete"
	if answer.Partial() {
		coverage = "scoped"
	}
	e.metrics.Add(metrics.TrackerSearchAnswers, 1, metrics.Attrs{"coverage": coverage})
}

// enterSearch counts one scan in, and its return counts it out.
//
// The concurrency level no histogram can show: a duration histogram records
// what scans cost ([search.ScanBudget] is the target it is read against), not
// how many competed for the cores and the disk.
//
// SET RATHER THAN ADDED, on both edges, because it is a gauge: the day's peak
// is the busiest this node got.
func (e *Engine) enterSearch() func() {
	if e.metrics == nil {
		return func() {}
	}
	e.metrics.Set(metrics.TrackerSearchConcurrency,
		float64(e.searching.Add(1)), nil)
	return func() {
		e.metrics.Set(metrics.TrackerSearchConcurrency,
			float64(e.searching.Add(-1)), nil)
	}
}
