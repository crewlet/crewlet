// How this package WRITES a coordination bucket, under the package doc's
// "Every conditional write is DECIDED by the leader" and "A write across a
// link waits as long as its bytes take to cross". The leader refuses a
// compare-and-set on a comparison (10071) or, while an earlier write to the
// subject is in flight, without one (10164); the client maps both to one
// mismatch (internal/jsinflight's package doc has the server source). So every
// handle is [settled] once, where it is opened ([Open], [OpenFleet],
// [OpenEpochs]), never per call site, which no single in-process server would
// show forgotten: its conditional writes go through [jsinflight.Decide], one
// still undecided ends as [jsinflight.Undecided] (UNKNOWN, never a lost race),
// and so [isWrongLastSequence] matches 10071 alone. Every value is held to
// the class its bucket declares for its key where it is opened ([holding]).

package kv

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsinflight"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/objstore"
)

// settledBucket is a bucket handle whose conditional writes the leader decides
// and whose watches are its own ([settledBucket.Watch]). Everything else is
// the client's handle, unchanged.
type settledBucket struct {
	jetstream.KeyValue

	// js is the client the bucket was opened on, whose DefaultTimeout — the
	// request term — a write whose caller set no deadline waits.
	js jetstream.JetStream

	// pace is the slowest the connection may carry a mebibyte of a write,
	// or of a read's reply: the object store's floor across a link, none in
	// process ([Reach]).
	pace time.Duration

	// holding is the bucket's key classes, declared where it is opened: what
	// each key's value may be, and how its reads wait for it.
	holding holding

	// timing is how the bucket's stream is asked for its metadata: its
	// topology's, across a link where the connection crosses one
	// ([jsapi.Across]). A metadata write waits its AskTerm, never the request
	// term a loaded member outlasts (#2468), and a watch's consumer is asked
	// for as one its maker alone reads ([settledBucket.watch]).
	timing jsprovision.Timing

	// said is what the log is told of the bucket once.
	said *said

	// proof is where its stream ended a moment ago, which every read by key is
	// held to ([leaderReader.last]), by its leader's word or by what this node
	// wrote to it ([settledBucket.settle]).
	//
	// said and proof are THE BUCKET'S, whichever connection a handle asks
	// over ([settledBucket.over]): a write over one is read over another.
	proof *jsapi.Proof
}

// said is one log line each for a bucket's listings that read every key by
// itself ([answerUnder]) and its reads that nothing proves
// ([leaderReader.proven]).
type said struct{ wholly, unproven sync.Once }

// reply is how long a class's leader reads wait for a reply beyond the read
// term (internal/jsapi's Leader).
type reply int

const (
	// replyTerm is the read term alone: a reply of a few KiB crosses any
	// link inside it ([coord.SmallValueBytes]).
	replyTerm reply = iota
	// replyDeciding adds the reply's crossing at the class's bound and none
	// of its handling (jsapi's Leader.Deciding): the class's reads decide
	// writes a caller waits on.
	replyDeciding
	// replyCarrying adds the reply's arrival, handling and crossing at the
	// class's bound (jsapi's Leader.Carrying): no writer waits on its reads.
	replyCarrying
)

// class is a kind of value a bucket holds: the most one may be and how its
// reads wait.
type class struct {
	bound int
	reply reply
}

// sized is the value size a read or a delivery of the class is given time
// for beyond the term: none for [replyTerm], else its bound.
func (c class) sized() int {
	if c.reply == replyTerm {
		return 0
	}
	return c.bound
}

// keyClass is one class and the keys it holds: a filter in the key's
// vocabulary ("body.>"), never the bucket's subject.
type keyClass struct {
	keys  string
	class class
}

// holding is a bucket's key classes, declared where it is opened: the first
// whose keys match a key is its class, and rest is every other key's, the one
// class of a bucket that declares no other, and in one that does a small
// value no key the store writes reaches (TestFleetContract). It
// bounds every write ([settledBucket.carriedBack]) and times every read
// ([leaderReader.leaderFor]), pass and watch ([settledBucket.quiet]). Per
// bucket, never per key name: one name means different things in different
// buckets.
type holding struct {
	classes []keyClass
	rest    class
}

// of is key's class.
func (h holding) of(key string) class {
	for _, k := range h.classes {
		if server.SubjectMatchesFilter(key, k.keys) {
			return k.class
		}
	}
	return h.rest
}

// same reports whether h and o declare the same classes in the same order.
func (h holding) same(o holding) bool {
	return h.rest == o.rest && slices.Equal(h.classes, o.classes)
}

// most is the largest class a key under the filter keys may hold: a literal
// key's own, else the largest of rest and every class whose keys a key under
// the filter could match.
func (h holding) most(keys string) class {
	if server.IsValidLiteralSubject(keys) {
		return h.of(keys)
	}
	most := h.rest
	for _, k := range h.classes {
		if server.SubjectsCollide(keys, k.keys) && k.class.sized() > most.sized() {
			most = k.class
		}
	}
	return most
}

var (
	// runValue is a sandbox run's record or part, budgeted to
	// [coord.MaxValueBytes] (internal/sandbox's RowBytes), whose reads decide
	// the run's changes.
	runValue = class{bound: coord.MaxValueBytes, reply: replyDeciding}
	// pointerClass is the activation pointer, held to [coord.MaxPointerBytes]
	// so every probe's read of it keeps the term.
	pointerClass = class{bound: coord.MaxPointerBytes, reply: replyTerm}
	// bodyClass is the activation's body, the company document sealed, held
	// to [coord.MaxValueBytes]; no writer waits on its reads.
	bodyClass = class{bound: coord.MaxValueBytes, reply: replyCarrying}

	// runsHolding is the runs bucket's: a run's record and each of its parts,
	// and a minted session's claim beside them, a session id, a turn and a
	// job ([coord.MaxSessionClaimPartBytes]) read at the term, never timed as
	// a run's value. Each part is a class of its own, so no key of another
	// family under a turn's shape is taken for one. No key the store writes
	// falls to the rest.
	runsHolding = holding{classes: append([]keyClass{
		{keys: coord.DocumentFilter(coord.SessionClaimClass), class: smallValue},
		{keys: runRecordKeys, class: runValue},
	}, runPartClasses()...), rest: smallValue}
	// configHolding is the config bucket's: the pointer, and the bodies it
	// names. No key the store writes falls to the rest.
	configHolding = holding{classes: []keyClass{
		{keys: activationKey, class: pointerClass},
		{keys: coord.DocumentFilter(coord.BodyClass), class: bodyClass},
	}, rest: smallValue}

	// THE SMALL BUCKETS (ADR-0175, "Every other bucket holds small values"):
	// every key a record of a few fields, each bounded where it is written,
	// read at the term. internal/coord/kv's widest-record test counts each.

	// counterHolding is the rate windows', the counter windows' and the token
	// counters' buckets: a window's count, or a counter's slot per period, a
	// label period.At cuts, a count and an instant.
	counterHolding = holding{rest: smallValue}
	// claimHolding is the delivery claims', the spend claims', the issuer's
	// notices', the delivery memory's, the operation-id rebases' and the event
	// custody's buckets: a claim or a record of one to three instants, and
	// custody's keeper, a node's id. A spend claim is a ttl under a key of at
	// most 83 bytes escaped, one per trip within coord.MaxSpendClaimTTL: about
	// 256 bytes stored with its subject and headers, so a thousand setup links
	// an hour hold under 1.2 MB, inside the 768 MiB the harness pending bucket
	// leaves the others ([coord.HarnessPendingMaxBytes]).
	claimHolding = holding{rest: smallValue}
	// issuerCheckHolding is the issuer checks' bucket's: a sealed token
	// ([coord.MaxIssuerCheckSealed]) and an instant, and the last pass's instant.
	issuerCheckHolding = holding{classes: []keyClass{
		{keys: coord.DocumentFilter(coord.IssuerCheckClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.IssuerPassClass), class: smallValue},
	}, rest: smallValue}
	// firesHolding is the scheduled fires' bucket's: the mark of how far they
	// are settled, which names every schedule and whose read decides a tick, and
	// the claims. No key the store writes falls to the rest.
	firesHolding = holding{classes: []keyClass{
		{keys: fireMarkKey, class: class{bound: coord.MaxFireMarkBytes, reply: replyDeciding}},
		{keys: fireClaimKeys, class: smallValue},
	}, rest: smallValue}
	// ledgerHolding is the completion ledger's: a completion's detail
	// ([coord.MaxLedgerDetailBytes]) and instant, a seen-through mark
	// ([coord.MaxSeenMarkBytes]), or a seat's runs that are over
	// ([coord.MaxRunsOver] of them, 5,237 bytes).
	ledgerHolding = holding{rest: smallValue}
	// applyStatusHolding is the config-apply status bucket's: a node's three
	// revisions and status ([coord.MaxApplyNameBytes]) and its error, cut to
	// [coord.MaxApplyErrorLength], 12 KB were every byte of it escaped.
	applyStatusHolding = holding{rest: smallValue}
	// chatterHolding is the thread follows' and the seat mailboxes' buckets: a
	// seat handle ([iam.MaxLogin]), a reason word
	// ([coord.MaxFollowReasonBytes]) and instants.
	chatterHolding = holding{rest: smallValue}
	// meetsHolding is the meets bucket's: a meet's record, which names no
	// words, at most coord.MaxMeetParticipants seats each at its bounds.
	meetsHolding = holding{rest: smallValue}
	// objectsHolding is the objects bucket's: the collector's and the trash
	// reaper's reports, each cut to fit.
	objectsHolding = holding{rest: smallValue}
	// leaseHolding is the seat and presence leases' bucket's and the duties':
	// a lease's record, three names at [coord.MaxLeaseNameBytes], a claim's
	// UUID and a Meta at [coord.MaxLeaseMetaBytes], 11,242 bytes at its widest.
	leaseHolding = holding{rest: smallValue}
	// epochsHolding is the epochs bucket's: a resource, its fencing epoch and
	// its preferred node, two names at [coord.MaxLeaseNameBytes].
	epochsHolding = holding{rest: smallValue}

	// The positions register's classes, each at the bound its writer holds
	// a record to (ADR-0175, "The positions register declares its classes"):
	// deciding where a read decides a write somebody waits on, carrying where
	// none does, and a small value read at the term.
	mcpListingValue    = class{bound: coord.MaxMCPListingBytes, reply: replyCarrying}
	mcpDefinitionValue = class{bound: coord.MaxMCPDefinitionBytes, reply: replyCarrying}
	mcpCheckValue      = class{bound: coord.MaxMCPCheckBytes, reply: replyDeciding}
	accessReviewValue  = class{bound: coord.MaxAccessReviewBytes, reply: replyDeciding}
	seatAccessValue    = class{bound: coord.MaxSeatAccessBytes, reply: replyDeciding}
	homeBoardValue     = class{bound: coord.MaxHomeBoardRecordBytes, reply: replyDeciding}
	instructionsValue  = class{bound: coord.MaxAssistantInstructionsRecordBytes, reply: replyDeciding}
	modelCheckValue    = class{bound: coord.MaxModelCheckBytes, reply: replyDeciding}
	oauthGrantValue    = class{bound: coord.MaxOAuthGrantBytes, reply: replyDeciding}
	oauthSignInValue   = class{bound: coord.MaxOAuthSignInBytes, reply: replyDeciding}
	grantRequestValue  = class{bound: coord.MaxGrantRequestBytes, reply: replyTerm}
	usageTotalsValue   = class{bound: coord.MaxUsageTotalsBytes, reply: replyDeciding}
	nodesAwayValue     = class{bound: coord.MaxNodesAwayBytes, reply: replyDeciding}
	smallValue         = class{bound: coord.SmallValueBytes, reply: replyTerm}

	// positionsHolding is the positions register's: a class for every key
	// family it holds, each record's widest within its bound. Every class a
	// boot waits on (a node's row, a floor) is small, read at the term, so no
	// boot window moves; its read of the nodes away has a window of its own.
	// No key the store writes falls to the rest.
	positionsHolding = holding{classes: []keyClass{
		{keys: coord.DocumentFilter(coord.MCPListingClass), class: mcpListingValue},
		{keys: coord.DocumentFilter(coord.MCPDefinitionClass), class: mcpDefinitionValue},
		{keys: coord.DocumentFilter(coord.MCPCheckClass), class: mcpCheckValue},
		{keys: coord.DocumentFilter(coord.AccessReviewClass), class: accessReviewValue},
		{keys: coord.DocumentFilter(coord.SeatAccessClass), class: seatAccessValue},
		{keys: coord.DocumentFilter(coord.HomeBoardClass), class: homeBoardValue},
		{keys: coord.DocumentFilter(coord.AssistantInstructionsClass), class: instructionsValue},
		{keys: coord.DocumentFilter(coord.ModelCheckClass), class: modelCheckValue},
		{keys: coord.DocumentFilter(coord.MCPGrantClass), class: oauthGrantValue},
		{keys: coord.DocumentFilter(coord.IntegrationGrantClass), class: oauthGrantValue},
		{keys: coord.DocumentFilter(coord.MCPSignInClass), class: oauthSignInValue},
		{keys: coord.DocumentFilter(coord.IntegrationSignInClass), class: oauthSignInValue},
		{keys: coord.DocumentFilter(coord.GrantRequestClass), class: grantRequestValue},
		{keys: coord.DocumentFilter(coord.AtlasWakeClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.WatchRunClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.DeviceSignInClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.PositionClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.HoldClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.FloorClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.BackupPointClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.NodeRemovalClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.CaptureStampClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.RecordReadsClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.ClockClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.FeedMarkClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.SeatPauseClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.BoxReadingClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.BoxUseClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.BoxMeterClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.BoxHomeMeterClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.KeptHomeClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.ConversationHoldClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.ModelRetryClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.MCPAcceptedClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.RepoConfigTrustClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.MCPRestartClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.SSHTestClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.IssueReportClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.InsightRecordClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.PlatformMailClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.PushDeviceClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.PushToldClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.CompanyExportClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.OperatorLimitsClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.EmailStopClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.RestoreOverClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.NodesAwayClass), class: nodesAwayValue},
		{keys: coord.DocumentFilter(coord.FleetSettingsClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.FleetSettingsStateClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.FleetKeyClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.ObjectBackendsClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.ObjectBackendsStandClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.FilesMoveClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.CollectorMarksClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.UsageTotalsClass), class: usageTotalsValue},
	}, rest: smallValue}

	// The uploads bucket's classes (ADR-0175, "The uploads bucket declares
	// its classes"): every read of each decides a compare-and-set a caller
	// waits on. No other key is written there.
	uploadLedgerValue = class{bound: coord.MaxUploadLedgerBytes, reply: replyDeciding}
	uploadRecordValue = class{bound: coord.MaxUploadRecordBytes, reply: replyDeciding}
	saveLedgerValue   = class{bound: coord.MaxSaveLedgerBytes, reply: replyDeciding}

	// uploadsHolding is the uploads bucket's: the three classes. No key the
	// store writes falls to the rest.
	uploadsHolding = holding{classes: []keyClass{
		{keys: coord.UploadLedgerKey, class: uploadLedgerValue},
		{keys: coord.DocumentFilter(coord.UploadRecordClass), class: uploadRecordValue},
		{keys: coord.DocumentFilter(coord.SaveLedgerClass), class: saveLedgerValue},
	}, rest: smallValue}

	// chatReadValue is a seat's chat read record (ADR-0175, "The chat reads
	// bucket declares its class"), whose every read decides a flush a person
	// waits on.
	chatReadValue = class{bound: coord.MaxChatReadBytes, reply: replyDeciding}

	// chatReadsHolding is the chat reads bucket's: the record. No key the
	// store writes falls to the rest.
	chatReadsHolding = holding{classes: []keyClass{
		{keys: coord.DocumentFilter(coord.ChatReadClass), class: chatReadValue},
	}, rest: smallValue}

	// harnessPendingValue is a waiting capture of a seat's harness memory
	// (ADR-0175, "The harness pending bucket declares its class"), head and
	// body: a drain a launch waits on reads it whole.
	harnessPendingValue = class{bound: coord.MaxHarnessPendingBytes, reply: replyDeciding}

	// harnessPendingHolding is the harness pending bucket's: the captures. No
	// key the store writes falls to the rest.
	harnessPendingHolding = holding{classes: []keyClass{
		{keys: coord.DocumentFilter(coord.HarnessPendingClass), class: harnessPendingValue},
	}, rest: smallValue}

	// secretValue is a credential's record (ADR-0175, "The secrets bucket
	// declares its class"), whose reads decide the writes of a put, a
	// create, a rekey and a grant's renewal.
	secretValue = class{bound: coord.MaxSecretRecordBytes, reply: replyDeciding}

	// secretsHolding is the secrets bucket's: every key a credential's
	// record, one per name.
	secretsHolding = holding{rest: secretValue}

	// The atlas buckets' classes (ADR-0175, "The atlas buckets declare their
	// classes"): a source's standing, whose read decides a person's ask for
	// a read, and its misses, read by the collect duty alone, no caller
	// waiting.
	atlasStandingValue = class{bound: coord.MaxAtlasSourceStandingBytes, reply: replyDeciding}
	atlasMissesValue   = class{bound: coord.MaxAtlasSourceMissesBytes, reply: replyCarrying}

	// atlasSourcesHolding is the atlas sources bucket's: the two classes. No
	// key the store writes falls to the rest.
	atlasSourcesHolding = holding{classes: []keyClass{
		{keys: coord.DocumentFilter(coord.AtlasSourceStandingClass), class: atlasStandingValue},
		{keys: coord.DocumentFilter(coord.AtlasSourceMissesClass), class: atlasMissesValue},
	}, rest: smallValue}
	// atlasSmallHolding is the refresh asks' bucket's and the code scans':
	// every key an ask of about 800 bytes, or a standing of at most about
	// 14 KB, each a few counts, instants and a cut error read at the term.
	atlasSmallHolding = holding{rest: smallValue}

	// integrationFindingsValue is a surface's findings (ADR-0175, "The
	// integrations bucket declares its classes"), on which no reader decides
	// a write; its status is a smallValue, read at the term by every reader
	// that decides one, the duty's tick, a turn's atlas and the beat.
	integrationFindingsValue = class{bound: coord.MaxIntegrationFindingsBytes, reply: replyCarrying}

	// integrationsHolding is the integrations bucket's: the status and the
	// findings. No key the store writes falls to the rest.
	integrationsHolding = holding{classes: []keyClass{
		{keys: coord.DocumentFilter(coord.IntegrationStatusClass), class: smallValue},
		{keys: coord.DocumentFilter(coord.IntegrationFindingsClass), class: integrationFindingsValue},
	}, rest: smallValue}

	// nodeStatusRowValue is one row of a node's status (ADR-0175, "The node
	// status bucket declares its classes"), read at the term by every alarm,
	// page and atlas read of the rows.
	nodeStatusRowValue = class{bound: coord.MaxNodeStatusRowBytes, reply: replyTerm}

	// nodeStatusHolding is the node status bucket's: a row of each class
	// ([coord.NodeStatusClasses]), and the rest, which no writer writes, small.
	nodeStatusHolding = holding{classes: nodeStatusKeys(), rest: smallValue}
)

// nodeStatusKeys is every class of the node status bucket's rows, each held as
// a row of it is.
func nodeStatusKeys() []keyClass {
	out := make([]keyClass, 0, len(coord.NodeStatusClasses))
	for _, class := range coord.NodeStatusClasses {
		out = append(out, keyClass{keys: coord.DocumentFilter(string(class)), class: nodeStatusRowValue})
	}
	return out
}

// quiet is how long a watch over keys may go without a delivery
// before it is presumed stalled: [jsapi.PassIdle], and the RAW crossing of the
// largest value a key under keys may hold at the bucket's pace (a delivery
// carries a value as stored, never base64), behind the protocol line
// [jsapi.Sending] counts. 185 s for a run's value across a link; 5 s in
// process and for a class read at the term.
func (b settledBucket) quiet(keys string) time.Duration {
	sized := b.holding.most(keys).sized()
	if sized == 0 {
		return jsapi.PassIdle
	}
	return jsapi.PassIdle + jsapi.Sending(sized+kvHeaderBytes, b.pace)
}

// quietUnder is [settledBucket.quiet] of a watch over several filters: the
// widest's, since any of their values may be the one still crossing.
func (b settledBucket) quietUnder(keys []string) time.Duration {
	var quiet time.Duration
	for _, k := range keys {
		quiet = max(quiet, b.quiet(k))
	}
	return quiet
}

// passQuiet is [jsapi.Pass.Quiet] of a pass over keys: [settledBucket.quietUnder],
// and in process the crossing between two members of a value read past the
// term, which a pass finds out about ([jsapi.PassQuiet]) and a watch can't.
func (b settledBucket) passQuiet(keys []string) time.Duration {
	quiet := jsapi.PassIdle
	for _, k := range keys {
		if sized := b.holding.most(k).sized(); sized > 0 {
			quiet = max(quiet, jsapi.PassQuiet(sized+kvHeaderBytes, b.pace))
		}
	}
	return quiet
}

// Reach is how a node's connection reaches the coordination buckets' streams,
// which decides how long a write's bytes are given to cross ([settledBucket]).
// The opener STATES it (the engine, by its broker's kind), since nothing here
// can see how a connection was made, and the zero value is refused: a link
// taken to cross nothing holds a large write to the request term alone and
// fails it as an outage mid-crossing.
type Reach string

const (
	// InProcess is the node's own member, in its own process: a write
	// crosses nothing, and waits the request term alone.
	InProcess Reach = "in_process"

	// AcrossLink is a leaf's link to its members, or a dial to an external
	// cluster: a write crosses the link the node's leases and events ride,
	// which the engine allows to be as slow as the object store's floor.
	AcrossLink Reach = "across_link"
)

// Valid reports whether r is a reach this package knows.
func (r Reach) Valid() bool { return r == InProcess || r == AcrossLink }

// pace is the slowest a connection reaching the buckets as r may carry a
// mebibyte: the object store's floor across a link, none in process.
func (r Reach) pace() time.Duration {
	if r == AcrossLink {
		return objstore.MiBPace
	}
	return 0
}

// valueCrossing is how long a CHANGE of a run's value at [coord.MaxValueBytes]
// takes to cross as r: the leader read its decision is taken on
// ([Reach.readCrossing]) plus [jsapi.WriteSends] [sendCrossing]s of the value
// under [longestRunKey], what [settledBucket.budget] gives such a write beyond
// the request term. None in process; coord.MaxValueCrossing is this across a
// link, and a test holds the two equal.
//
// THE READ TOO: a change is a read-decide-write ([FleetStore.MutateSandboxRun])
// whose reply crosses the same link, a third larger than the value. Built from
// the store's own rules, never a copy, so a send more or a byte of header
// cannot part them silently.
func (r Reach) valueCrossing() time.Duration {
	return r.readCrossing() + jsapi.WriteSends*sendCrossing(longestRunKey, coord.MaxValueBytes, r.pace())
}

// readCrossing is how long a leader's reply to a read of a value at
// [coord.MaxValueBytes] takes to cross as r: the value and [kvHeaderBytes],
// base64-encoded (internal/jsapi's Crossing), at r's pace, none in process;
// coord.MaxValueReadCrossing across a link, which a test holds equal.
// It is exactly what such a read gets beyond the read term ([leaderReader.leaderFor]):
// the reply's handling is CPU the read term covers off the race detector
// (internal/jsapi's Leader.Deciding).
func (r Reach) readCrossing() time.Duration {
	return jsapi.Crossing(coord.MaxValueBytes+kvHeaderBytes, r.pace())
}

// sendCrossing is how long ONE send of a write of a keyBytes key and a
// valueBytes value takes at pace: both plus [kvHeaderBytes], behind the
// protocol line [jsapi.Sending] counts; none at no pace. The one rule of a
// write's crossing, which [settledBucket.budget] and [Reach.valueCrossing]
// both apply.
func sendCrossing(keyBytes, valueBytes int, pace time.Duration) time.Duration {
	return jsapi.Sending(keyBytes+valueBytes+kvHeaderBytes, pace)
}

// checkReach refuses a configuration that does not say how its connection
// reaches the buckets, naming the field.
func checkReach(config string, r Reach) error {
	if !r.Valid() {
		return fmt.Errorf("coord/kv: %s.Reach %q is not a reach: say whether this node's "+
			"connection reaches the buckets in its own process (%q) or across a link — a "+
			"leaf's, or a dial to an external cluster (%q)", config, r, InProcess, AcrossLink)
	}
	return nil
}

// kvHeaderBytes is the most header a write carries beside key and value: a
// removal's operation, a purge's rollup, a conditional write's revision and a
// purge marker's age, each at its longest, and a run's standing at its widest
// ([standingHeader]). Every write is counted at the most: 342 bytes are
// milliseconds at the floor. "KV-Operation" and "PURGE" are the client's
// words, which it does not export.
var kvHeaderBytes = func() int {
	h := nats.Header{
		"KV-Operation":                      {"PURGE"},
		jetstream.MsgRollup:                 {jetstream.MsgRollupSubject},
		jetstream.ExpectedLastSubjSeqHeader: {strconv.FormatUint(math.MaxUint64, 10)},
		jetstream.MsgTTLHeader:              {time.Duration(math.MaxInt64).String()},
	}
	maps.Copy(h, standingHeader(&widestStanding))
	return (&nats.Msg{Header: h}).Size()
}()

// settled wraps a bucket this node has opened, its writes held to the pace
// its connection reaches it at and to the classes h declares, its metadata
// requests to the timing of a broker clustered or not. A handle already
// settled with h is returned as it is, so wrapping twice never doubles a
// retry.
func settled(js jetstream.JetStream, kv jetstream.KeyValue, reach Reach, clustered bool,
	h holding) settledBucket {

	// Every bucket declares its classes where it is opened, once; one that
	// does not, or a second declaration the handle would silently ignore, is
	// a wiring mistake no write or read should paper over.
	if h.rest.bound == 0 {
		panic(fmt.Sprintf("coord/kv: %s is settled with no holding declared", kv.Bucket()))
	}
	if b, done := kv.(settledBucket); done {
		if !b.holding.same(h) {
			panic(fmt.Sprintf("coord/kv: %s is settled again with a holding other than its own", kv.Bucket()))
		}
		return b
	}
	timing := jsprovision.Clustered(clustered).Timing()
	if reach == AcrossLink {
		timing = jsapi.Across(timing)
	}
	return settledBucket{KeyValue: kv, js: js, pace: reach.pace(), holding: h, timing: timing,
		said: new(said), proof: new(jsapi.Proof)}
}

// of is the bucket whose stream facts were read of, so that what is written to it is held against no
// other stream of its name ([jsapi.ProofOf]).
func (b settledBucket) of(facts bucketFacts) settledBucket {
	if facts.proof != nil {
		b.proof = facts.proof
	}
	return b
}

// over is the bucket through kv, a handle that js, another connection of this
// node's, opened on it.
func (b settledBucket) over(js jetstream.JetStream, kv jetstream.KeyValue) settledBucket {
	b.KeyValue, b.js = kv, js
	return b
}

// budget is the budget of a write of key and size bytes, a header's counted
// ([stated]). A KV write takes no publish options, so the client re-sends one
// nobody heard up to [jsapi.WriteSends] times in the ONE context it is handed,
// each crossing the link whole; every call waits the whole bound
// ([jsapi.Sends.Whole]), the request term and a crossing per send, so a resend
// after an in-flight answer gets nothing more. On an external broker the client
// checks no caller's deadline behind the connection's lock or in the socket, so
// a write waits behind each large one ahead on its connection
// (internal/queue/jetstream's externalWriteDeadline each); a hold rides its own
// (ADR-0174). [createKey], via the settled Update, is the one create; the
// client's conditions on a marker the sweep may remove and asks a replica
// (TestNothingCreatesThroughTheBucketHandleOrSweepsThroughTheClient).
func (b settledBucket) budget(key string, size int) *jsapi.Sends {
	return jsapi.Budget(b.js, sendCrossing(len(key), size, b.pace))
}

// carriedBack refuses a write of size bytes past the bound of key's class
// ([holding.of]) as [coord.ErrValueTooLarge]: a definite answer, never an
// outage, on every node alike since a value a member wrote is one a leaf
// reads, in the time its class gives. Only a refusal names the bucket, which
// a value that fits never asks the handle for.
func (b settledBucket) carriedBack(key string, size int) error {
	bound := b.holding.of(key).bound
	if size <= bound {
		return nil
	}
	return coord.HoldValue(b.Bucket()+"/"+key, size, bound)
}

// stated is what a write states in its message's headers beside its value, so
// the two land at one revision or not at all: a run's standing
// ([standingStated]) or a waiting capture's head ([headStated]).
type stated interface {
	// header is the headers to send, the message's own to change.
	header() nats.Header
	// counted is how many bytes of them the key's class holds beside the
	// value: none of a header whose widest [kvHeaderBytes] counts on every
	// write, the whole of any other, so no message outgrows what a leaf's
	// read carries back.
	counted() int
}

// Put writes a value whatever the key holds, held to what its leader's read
// carries back ([settledBucket.carriedBack]), waiting as long as its bytes
// take to cross ([settledBucket.budget]).
func (b settledBucket) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	if err := b.carriedBack(key, len(value)); err != nil {
		return 0, err
	}
	return b.settle(ctx, "put", key, len(value), func(ctx context.Context) (uint64, error) {
		return b.KeyValue.Put(ctx, key, value)
	})
}

// PutString is [settledBucket.Put] of a string, never the client's own,
// which would put it unbudgeted.
func (b settledBucket) PutString(ctx context.Context, key string, value string) (uint64, error) {
	return b.Put(ctx, key, []byte(value))
}

// Update writes a value only while the key is still at revision, SETTLED, held
// to what its leader's read carries back ([settledBucket.carriedBack]):
// [settledBucket.update] stating nothing beside it.
func (b settledBucket) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	return b.update(ctx, key, value, revision, nil)
}

// update is every conditional write of a value: ONE publish of the value and
// what it states beside it (nil: nothing) together, conditioned on revision, as
// the client's own Update publishes (nats.go jetstream/kv.go updateRevision).
// Only a [stated] header, whose bytes are counted, never any. The client's
// Update takes no header, and a second path beside it would part the two
// rules. Its refusal is mapped as the client maps it (kv.go
// mapRevisionMismatch).
func (b settledBucket) update(ctx context.Context, key string, value []byte, revision uint64,
	beside stated) (uint64, error) {

	return b.write(ctx, key, value, jetstream.WithExpectLastSequencePerSubject(revision), beside)
}

// updateWhile writes a value whatever the key holds, but only while of, another key of the bucket, is still at
// revision: [settledBucket.update] conditioned on the other. The condition names of's subject as the stream has it,
// which no client's API prefix is part of.
func (b settledBucket) updateWhile(ctx context.Context, key string, value []byte, of string, revision uint64) error {
	_, err := b.write(ctx, key, value,
		jetstream.WithExpectLastSequenceForSubject(revision, bucketSubjects(b)+of), nil)
	return err
}

// write is the one publish of [settledBucket.update] and [settledBucket.updateWhile], taken only as expect says.
func (b settledBucket) write(ctx context.Context, key string, value []byte, expect jetstream.PublishOpt,
	beside stated) (uint64, error) {

	size := len(value)
	if beside != nil {
		size += beside.counted()
	}
	if err := b.carriedBack(key, size); err != nil {
		return 0, err
	}
	if !validKey(key) {
		return 0, fmt.Errorf("coord/kv: update %q in %s: %w", key, b.Bucket(), jetstream.ErrInvalidKey)
	}
	subject, err := putSubject(b, key)
	if err != nil {
		return 0, err
	}
	return b.settle(ctx, "update", key, size, func(ctx context.Context) (uint64, error) {
		// A HEADER OF ITS OWN each attempt: the publish stamps its
		// expectation into the header it is handed.
		sent := nats.Header{}
		if beside != nil {
			sent = beside.header()
		}
		ack, sendErr := b.js.PublishMsg(ctx, &nats.Msg{Subject: subject, Header: sent, Data: value}, expect)
		if sendErr != nil {
			return 0, revisionMismatch(sendErr)
		}
		return ack.Sequence, nil
	})
}

// revisionMismatch marks a leader's "wrong last sequence" refusal, decided or
// in flight, as [jetstream.ErrKeyRevisionMismatch], the client's own mapping
// of its Update's refusal, keeping the API error for [isWrongLastSequence].
func revisionMismatch(err error) error {
	var api *jetstream.APIError
	if errors.As(err, &api) && (api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence ||
		api.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant) {
		return fmt.Errorf("%w: %w", err, jetstream.ErrKeyRevisionMismatch)
	}
	return err
}

// atRevision is [jetstream.LastRevision] that a [settledBucket] can read back.
type atRevision struct {
	jetstream.KVDeleteOpt
	revision uint64
}

// lastRevision conditions a removal on the key being at revision still.
func lastRevision(revision uint64) jetstream.KVDeleteOpt {
	return atRevision{KVDeleteOpt: jetstream.LastRevision(revision), revision: revision}
}

// Delete leaves a delete marker; one conditioned on a revision ([lastRevision])
// is SETTLED.
func (b settledBucket) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	return b.mark(ctx, "delete", key, opts, nats.Header{server.KVOperation: {kvOperationDelete}})
}

// Purge leaves a purge marker and drops the key's history; one conditioned on
// a revision ([lastRevision]) is SETTLED.
func (b settledBucket) Purge(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	return b.mark(ctx, "purge", key, opts, nats.Header{
		server.KVOperation:  {string(server.KVOperationValuePurge)},
		jetstream.MsgRollup: {jetstream.MsgRollupSubject},
	})
}

// mark leaves a marker with header on key, published as the client's own
// removals are (nats.go jetstream/kv.go Delete). Those keep the revision it is
// stored at to themselves, and a read after it is held to that revision
// ([settledBucket.settle]). opts are [lastRevision] or none.
func (b settledBucket) mark(ctx context.Context, op, key string, opts []jetstream.KVDeleteOpt, header nats.Header) error {
	var after uint64
	for _, opt := range opts {
		at, ok := opt.(atRevision)
		if !ok {
			return fmt.Errorf("coord/kv: %s %q in %s: it takes lastRevision and no other option", op, key, b.Bucket())
		}
		after = at.revision
	}
	if !validKey(key) {
		return fmt.Errorf("coord/kv: %s %q in %s: %w", op, key, b.Bucket(), jetstream.ErrInvalidKey)
	}
	subject, err := putSubject(b, key)
	if err != nil {
		return err
	}
	_, err = b.settle(ctx, op, key, 0, func(ctx context.Context) (uint64, error) {
		// A HEADER OF ITS OWN each attempt, as in [settledBucket.update].
		msg := &nats.Msg{Subject: subject, Header: maps.Clone(header)}
		var still []jetstream.PublishOpt
		if after != 0 {
			still = append(still, jetstream.WithExpectLastSequencePerSubject(after))
		}
		ack, sendErr := b.js.PublishMsg(ctx, msg, still...)
		if sendErr != nil {
			return 0, revisionMismatch(sendErr)
		}
		return ack.Sequence, nil
	})
	return err
}

// settle runs EVERY write of a bucket's: of key and size bytes (none for a
// removal), until the stream leader DECIDES it, every attempt within the one
// whole bound [settledBucket.budget] fixed at the start, and answers the
// revision it is stored at. A write naming no revision is never answered in
// flight, so it runs once. op and key name an undecided write in its error.
//
// THE BUCKET'S PROOF IS TOLD, so that no read of this node's takes the key from
// before it: a write stored is held against each for a moment. One refused was
// overtaken by another's, and one with no answer may be stored at a revision
// nobody knows, so either ends what the reads go by.
func (b settledBucket) settle(ctx context.Context, op, key string, size int,
	write func(context.Context) (uint64, error)) (uint64, error) {

	var (
		revision uint64
		began    time.Time
	)
	sends := b.budget(key, size)
	err := jsinflight.Decide(ctx, sends, func(ctx context.Context) error {
		send, done := sends.Whole(ctx)
		defer done()
		began = time.Now()
		var sendErr error
		revision, sendErr = write(send)
		return sendErr
	})
	if err != nil {
		b.proof.End()
		var undecided *jsinflight.Undecided
		if errors.As(err, &undecided) {
			err = fmt.Errorf("coord/kv: %s %s in %s: %w", op, key, b.Bucket(), err)
		}
		return 0, err
	}
	b.proof.Wrote(revision, began)
	return revision, nil
}
