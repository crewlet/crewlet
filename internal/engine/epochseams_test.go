package engine_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/artifactdata"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/estate"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/host"
	"github.com/crewlet/crewlet/internal/gitlet/query"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/search"
	"github.com/crewlet/crewlet/internal/worklet"
)

// seamClass is what a field a SERVING data node reads is, with respect to the
// company's configuration: the rule a node behind that configuration answers
// it under follows from the class, and only from the class.
type seamClass string

const (
	// seamGrant is an AUTHORIZATION judged from the serving node's
	// configuration — who may do something. Being asked last cannot make
	// one sound: a node behind would judge it by the chart the fleet
	// replaced, which may be the revision that revoked it. So a grant is
	// judged only where a node behind the configuration REFUSES it: by the
	// seamGate field beside it (unready, behind_config, or handed to the
	// repository's next committing node), and on a data node by the
	// operation's own op.judgesGrant declaration, held by
	// estate.TestEveryOperationThatJudgesAGrantIsDeclared, even asked last
	// (M3-O8's hard arm). The tracker's
	// permission checks read an authority the ASKING node forms.
	seamGrant seamClass = "grant"

	// seamValue is a value or a routing read from the serving node's
	// epoch — a person a people field names, a lead a wake falls back to, a
	// size limit. A stale one arises anyway (a handle removed just after the
	// write), so a node behind the configuration is asked LAST
	// ([estate.Backend.Current]) and answers when no current data node does.
	seamValue seamClass = "value"

	// seamGate is the predicate itself: whether this node serves the
	// company's configuration.
	seamGate seamClass = "gate"

	// seamNone reads no configuration: the log, the store, the clock, the
	// node's identity, its metrics — or a half whose own reads are
	// classified on the options it was built from.
	seamNone seamClass = "none"
)

func (c seamClass) valid() bool {
	return slices.Contains([]seamClass{seamGrant, seamValue, seamGate, seamNone}, c)
}

// servingSeams is every struct a serving data node's decide reads through:
// the tracker writer's deps, the estate's backend, the serving node's seams,
// and the options each [estate.Backend] half is BUILT from, since that is
// where what the half reads is decided — a Backend row naming only its half
// would miss a field added behind it. (The tracker's reader, the link index
// and the usage reader take what they read as arguments, which their Backend
// rows name.) A GITLET node's query and host options are here too: it judges a
// seat's read and builds a seat's write from its own epoch's chart, the same
// question a serving decide's grant is.
var servingSeams = []reflect.Type{
	reflect.TypeFor[worklet.WriterDeps](),
	reflect.TypeFor[estate.Backend](),
	reflect.TypeFor[estate.ServerSeams](),
	reflect.TypeFor[gitlet.CommitterOptions](),
	reflect.TypeFor[gitlet.ChangeWriterOptions](),
	reflect.TypeFor[gitlet.ChecksWriterOptions](),
	reflect.TypeFor[gitlet.StoreOptions](),
	reflect.TypeFor[gitlet.ReaderOptions](),
	reflect.TypeFor[query.Options](),
	reflect.TypeFor[host.Options](),
	reflect.TypeFor[doclet.SearcherOptions](),
	reflect.TypeFor[doclet.ReaderOptions](),
	reflect.TypeFor[doclet.Options](),
	reflect.TypeFor[iamdomain.ReaderOptions](),
	reflect.TypeFor[artifactsdomain.ReaderOptions](),
	reflect.TypeFor[artifactsdomain.WriterDeps](),
	reflect.TypeFor[artifactdata.ReaderOptions](),
	reflect.TypeFor[artifactdata.WriterDeps](),
	reflect.TypeFor[chatlet.Options](),
	reflect.TypeFor[chatlet.ReaderOptions](),
	reflect.TypeFor[emaildomain.Options](),
	reflect.TypeFor[search.ChatIndexer](),
	reflect.TypeFor[search.ChangeIndexer](),
	reflect.TypeFor[engine.ItemRanker](),
	reflect.TypeFor[search.FanOut](),
}

// classified is every field of [servingSeams], by `<package>.<Type>.<Field>`,
// with its class and why.
var classified = map[string]struct {
	class seamClass
	why   string
}{
	"worklet.WriterDeps.Publisher": {seamNone, "the tracker log's write authority"},
	"worklet.WriterDeps.DB":        {seamNone, "the replicated rows a write decides from"},
	"worklet.WriterDeps.Claims":    {seamNone, "the fleet's leases, for the key counters"},
	"worklet.WriterDeps.Process":   {seamNone, "the process that takes the claims"},
	"worklet.WriterDeps.World": {seamValue, "a people field resolved to a handle, and a " +
		"project's default assignee checked, against the epoch's roster"},
	"worklet.WriterDeps.Actor":     {seamNone, "who writes, which the asker's credential states"},
	"worklet.WriterDeps.ActorKind": {seamNone, "what kind of party writes"},
	"worklet.WriterDeps.Leads": {seamValue, "the leads a create's, a purge's and a " +
		"dependency's wakes fall back to"},
	"worklet.WriterDeps.Now":   {seamNone, "the clock"},
	"worklet.WriterDeps.Fleet": {seamNone, "the fleet's time a departed seat's work is judged on"},
	"worklet.WriterDeps.Zone":  {seamValue, "the company's clock a date given as an instant is cut to a day by"},

	"estate.Backend.Tracker": {seamNone, "the copy's reader, over its rows and its log's read " +
		"authority alone; the units it renders are ServerSeams.Units"},
	"estate.Backend.Writer": {seamNone, "a tracker writer per actor, built over worklet.WriterDeps"},
	"estate.Backend.WorkSearch": {seamNone, "the item search over the copy's rows, ranked by " +
		"engine.itemRanker through a search.FanOut, whose reads are classified there"},
	"estate.Backend.Pages":      {seamNone, "the copy's page reader, built over doclet.ReaderOptions"},
	"estate.Backend.PageWriter": {seamNone, "the pages store, built over doclet.Options"},
	"estate.Backend.Knowledge": {seamNone, "the knowledge searcher, built over " +
		"doclet.SearcherOptions, whose reads are classified there; its scope is ServerSeams.Seat"},
	"estate.Backend.Backlinks": {seamNone, "the node's link index"},
	"estate.Backend.Usage":     {seamNone, "the usage rows"},
	"estate.Backend.Chat":      {seamNone, "the rooms' reader, built over chatlet.ReaderOptions"},
	"estate.Backend.ChatWriter": {seamNone, "the rooms' store, built over chatlet.Options, whose " +
		"reads are classified there"},
	"estate.Backend.ChatSearch": {seamNone, "the messages' keyword index, a search.ChatIndexer, " +
		"classified there"},
	"estate.Backend.Code": {seamNone, "the committer, the change writer, the checks writer, the reader " +
		"and the lifecycle store, built over gitlet.CommitterOptions, gitlet.ChangeWriterOptions, " +
		"gitlet.ChecksWriterOptions, gitlet.ReaderOptions and gitlet.StoreOptions"},
	"estate.Backend.Git": {seamNone, "the git half a git operation is answered from; what it reads " +
		"is classified on query.Options, which it is built over"},
	"estate.Backend.Identity": {seamNone, "the identity directory's reader, built over " +
		"iamdomain.ReaderOptions: who holds a login and each human seat, and the row a machine " +
		"token is checked against, read from the copy's rows; the chart and the Tier A token " +
		"list an answer is judged against, and whether a token is good, are the ASKING node's"},
	"estate.Backend.People": {seamNone, "the identity directory as the people pages read it, over " +
		"the copy's rows and the fleet's time; who may read one was decided at the asking node's door"},
	"estate.Backend.Ends": {seamNone, "the identity log's two ending writes, decided on the " +
		"copy's rows alone and only ever taking access away"},
	"estate.Backend.Opens": {seamNone, "the identity log's two writes a sign-in makes, which " +
		"give access: judged on the copy's rows in the record's own snapshot, the counters a " +
		"session opens at read there; whether the password and the code are right is the ASKING " +
		"node's"},
	"estate.Backend.Changes": {seamNone, "the people pages' changes, decided on the copy's rows " +
		"by the asking node's settings, and by no chart: a seat is taken as the rows bind it"},
	"estate.Backend.Artifacts": {seamNone, "the artifacts reader and writer, built over " +
		"artifactsdomain.ReaderOptions and artifactsdomain.WriterDeps; a caller's role on an " +
		"artifact is decided and stamped on the asking side"},
	"estate.Backend.ArtifactData": {seamNone, "the datastore's reader and writer, built over " +
		"artifactdata.ReaderOptions and artifactdata.WriterDeps; a write's authority is stamped " +
		"on the asking side"},
	"estate.Backend.Executor": {seamNone, "the executor sessions' reader and writer, built over " +
		"executordomain.WriterDeps, over the copy's rows and its log; a capture's budget and a retired " +
		"seat are stated by the asking node, which has already judged the fleet's revision"},
	"estate.Backend.Access": {seamNone, "the access log's reader and writer, built over " +
		"accessdomain.WriterDeps, over the copy's rows and its log; every record carries its whole " +
		"values from the asking node, which has already judged the fleet's revision"},
	"estate.Backend.Email": {seamNone, "the email log's reader and writer, built over " +
		"emaildomain.Options, whose reads are classified there"},
	"estate.Backend.Atlas": {seamNone, "the atlas log's reader, over the copy's rows and its " +
		"log, which reads no revision"},
	"estate.Backend.Advisor": {seamNone, "the advisor log's reader and writer, over the copy's rows " +
		"and its log, which read no revision"},
	"estate.Backend.Replaced": {seamNone, "whether the replicated file was opened again"},
	"estate.Backend.Reached":  {seamNone, "the applier's position"},
	"estate.Backend.Beyond":   {seamNone, "the end of the log the applier follows"},
	"estate.Backend.Answers":  {seamNone, "the copy's distance from its log"},
	"estate.Backend.Admits":   {seamNone, "the copy's establishment, for a seat's admission"},
	"estate.Backend.Current":  {seamGate, "whether this node serves the company's configuration"},
	"estate.Backend.verifiers": {seamNone, "the keys a machine token's narrowed answer is MAC'd " +
		"under, derived from the fleet's keys, never from the company's configuration"},
	"estate.Backend.pageBytes": {seamNone, "how much of a paged read one answer carries"},

	"estate.ServerSeams.Units": {seamValue, "the unit a tracker read renders"},
	"estate.ServerSeams.Leads": {seamValue, "the leads a dependency's wakes fall back to"},
	"estate.ServerSeams.Seat": {seamValue, "a searching seat's role and the org-wide scope " +
		"its knowledge search covers"},

	"gitlet.CommitterOptions.Publisher": {seamNone, "the code log's write authority"},
	"gitlet.CommitterOptions.DB":        {seamNone, "the replicated rows a batch's answers are read from"},
	"gitlet.CommitterOptions.NodeID":    {seamNone, "the deciding node"},
	"gitlet.CommitterOptions.Limits": {seamValue, "the size limits a push is decided under and a seat's " +
		"day's quota, a count: a push decided under a bound a revision then lowered leaves the same rows"},
	"gitlet.CommitterOptions.Retention": {seamValue, "the instant a repo_deleted refusal names"},
	"gitlet.CommitterOptions.SeatRules": {seamGrant, "the chart a seat's push is judged by — its grant, " +
		"its share of a repository outside its unit — and the calendar its day is counted on"},
	"gitlet.CommitterOptions.Current": {seamGate, "whether this node serves the company's configuration: " +
		"a seat's push behind it is handed to the repository's next committer, decided nowhere here"},
	"gitlet.CommitterOptions.Now": {seamNone, "the decide's clock"},
	"gitlet.CommitterOptions.Events": {seamNone, "the node's event stream an applied merge and an opened " +
		"change are announced on"},
	"gitlet.CommitterOptions.AgentIDs": {seamNone, "the agent id an opened change's announcement names its " +
		"owner by, read once its answer is handed back — no decide reads it, and no row it decides from"},
	"gitlet.CommitterOptions.Metrics": {seamNone, "the node's instruments"},
	"gitlet.CommitterOptions.Logger":  {seamNone, "where a failed batch is reported"},

	"gitlet.ChangeWriterOptions.Publisher": {seamNone, "the code log's write authority"},
	"gitlet.ChangeWriterOptions.DB":        {seamNone, "the replicated rows a write's answer is read from"},
	"gitlet.ChangeWriterOptions.NodeID":    {seamNone, "the deciding node"},
	"gitlet.ChangeWriterOptions.Retention": {seamValue, "the instant a repo_deleted refusal names"},
	"gitlet.ChangeWriterOptions.SeatRules": {seamGrant, "the chart a seat's write of a change's " +
		"conversation is judged by — whether it reads, reviews or maintains the repository — and every " +
		"reviewer an ask names, whoever asks: whether the seat may review it"},
	"gitlet.ChangeWriterOptions.Current": {seamGate, "whether this node serves the company's configuration: " +
		"a write the chart judges behind it is handed to the repository's next committing node, decided " +
		"nowhere here"},
	"gitlet.ChangeWriterOptions.People": {seamGrant, "whether the person holding a human reviewer's seat " +
		"uses Gitlet now (ADR-0110), read through the identity directory and the serving node's chart: " +
		"refused on a node behind the configuration by gitlet.ChangeWriterOptions.Current, as the seat " +
		"rules beside it are"},
	"gitlet.ChangeWriterOptions.Now":    {seamNone, "the decide's clock"},
	"gitlet.ChangeWriterOptions.Events": {seamNone, "the node's event stream a review it landed is announced on"},
	"gitlet.ChangeWriterOptions.AgentIDs": {seamNone, "the agent ids a review's announcement names its reviewer " +
		"and its change's owner by, read once its answer is handed back — no decide reads them"},
	"gitlet.ChangeWriterOptions.Metrics": {seamNone, "the node's instruments"},
	"gitlet.ChangeWriterOptions.Logger":  {seamNone, "where a failed write is reported"},

	"gitlet.ChecksWriterOptions.Publisher": {seamNone, "the code log's write authority"},
	"gitlet.ChecksWriterOptions.DB":        {seamNone, "the replicated rows a write's answer is read from"},
	"gitlet.ChecksWriterOptions.NodeID":    {seamNone, "the deciding node"},
	"gitlet.ChecksWriterOptions.Retention": {seamValue, "the instant a repo_deleted refusal names"},
	"gitlet.ChecksWriterOptions.SeatRules": {seamGrant, "the chart a seat's rerun is judged by — whether it " +
		"may write the repository, and whoever its turn works for"},
	"gitlet.ChecksWriterOptions.Current": {seamGate, "whether this node serves the company's configuration: " +
		"a seat's rerun behind it is handed to the repository's next committing node, decided nowhere here"},
	"gitlet.ChecksWriterOptions.Events": {seamNone, "the node's event stream an applied ending is announced on"},
	"gitlet.ChecksWriterOptions.AgentIDs": {seamNone, "the agent id an ending that fails a change's head names " +
		"the change's owner by in its announcement, read once its answer is handed back — no decide reads it"},
	"gitlet.ChecksWriterOptions.Now":     {seamNone, "the decide's clock"},
	"gitlet.ChecksWriterOptions.Metrics": {seamNone, "the node's instruments"},
	"gitlet.ChecksWriterOptions.Logger":  {seamNone, "where a failed write is reported"},

	"gitlet.StoreOptions.Publisher": {seamNone, "the code log's write authority"},
	"gitlet.StoreOptions.DB":        {seamNone, "the replicated rows a lifecycle write decides from"},
	"gitlet.StoreOptions.NodeID":    {seamNone, "the deciding node"},
	"gitlet.StoreOptions.Now":       {seamNone, "the clock"},
	"gitlet.StoreOptions.People": {seamGrant, "whether the person holding the human seat a push mirror " +
		"pushes as uses Gitlet now (ADR-0110), read through the identity directory and the serving " +
		"node's chart: refused there by gitlet.StoreOptions.Current and the estate's declaration on " +
		"code.lifecycle, as the seat rules beside it are"},
	"gitlet.StoreOptions.SeatRules": {seamGrant, "the chart a tool's lifecycle request is judged by: who " +
		"may create, rename, change, archive, delete, restore or protect a repository, a create's owner, " +
		"and what a seat may hold"},
	"gitlet.StoreOptions.Current": {seamGate, "whether this node serves the company's configuration: a " +
		"lifecycle request behind it is answered not serving, so the next data node decides it"},
	"gitlet.StoreOptions.Policy": {seamValue, "the epoch's code.scratch and the repository bound a create " +
		"is held to: a create decided under a cap a revision then lowered leaves a repository the next " +
		"create counts"},

	"gitlet.ReaderOptions.Log":    {seamNone, "the code log's read authority"},
	"gitlet.ReaderOptions.Limits": {seamValue, "the limits a repository's detail reports"},
	"gitlet.ReaderOptions.Roster": {seamGrant, "the chart a seat's read of a repository is " +
		"judged by: which repositories it lists, and whether it reads one"},
	"gitlet.ReaderOptions.Now": {seamNone, "the clock a change's routing dates the notices still kept " +
		"by"},
	"gitlet.ReaderOptions.ChangeWords": {seamNone, "this node's own index of changes' words, a " +
		"search.ChangeIndexer, classified there; every match is judged in the read's snapshot"},

	"query.Options.NodeID": {seamNone, "this node's name, which a refusal about the node names"},
	"query.Options.Cache": {seamNone, "the node's git cache, synced from the code log's rows like " +
		"any reader's"},
	"query.Options.Git":   {seamNone, "the node's git pool"},
	"query.Options.Share": {seamNone, "the node's seat git-work share of its read lane"},
	"query.Options.Resyncs": {seamNone, "the node's buckets of its seats' tools' re-syncs at the " +
		"code log's head, a fixed rate no revision moves: spent by a read, never configuration it reads"},
	"query.Options.Roster": {seamGrant, "the chart a seat's read of a repository by object id is " +
		"judged by on the Gitlet node that answers it"},
	"query.Options.Current": {seamGate, "whether this node serves the company's configuration: a " +
		"seat's read behind it is answered unready, behind_config, and judged nowhere here"},
	"query.Options.Fetched": {seamNone, "where a read the node answered of a visibility: unit " +
		"repository is recorded: the node's reads ledger, flushed into its own event log, which " +
		"no decide reads"},

	"host.Options.Cache": {seamNone, "the node's git cache, synced from the code log's rows like any " +
		"reader's"},
	"host.Options.Git":     {seamNone, "the node's git pool"},
	"host.Options.Estate":  {seamNone, "the code domain's rows and its committer, through the router"},
	"host.Options.Objects": {seamNone, "the object store a push's bundle is stored in"},
	"host.Options.Audit": {seamNone, "where a git push is recorded: the operator audit, which no " +
		"decide reads"},
	"host.Options.Fetched": {seamNone, "where a fetch of a visibility: unit repository is recorded: " +
		"the node's reads ledger"},
	"host.Options.Limits": {seamValue, "the size limits a push and an engine write are landed under: " +
		"a write landed under a bound a revision then lowered leaves the same rows"},
	"host.Options.DeletedRetention": {seamValue, "the instant a repo_deleted refusal names"},
	"host.Options.Roster": {seamGrant, "the chart a seat's engine write is judged by on the Gitlet " +
		"node that builds it, and a coding box's seat by the Gitlet node it dials"},
	"host.Options.Signer": {seamValue, "the epoch's names an engine-built commit carries: a seat's " +
		"role name and address and the identity domain — a revision renaming a seat just after " +
		"the write leaves the same commit — and the engine's committer a coding box's pack may " +
		"hold no new commit of, which a box judged against the domain a revision just replaced " +
		"shares with a box that pushed just before it"},
	"host.Options.Share": {seamNone, "the node's seat git-work share of its read lane"},
	"host.Options.Resyncs": {seamNone, "the node's buckets of its seats' tools' re-syncs at the " +
		"code log's head, the query server's own, a fixed rate no revision moves: spent by an engine " +
		"write's re-judgement, never configuration it reads"},
	"host.Options.Current": {seamGate, "whether this node serves the company's configuration: a " +
		"seat's write behind it is answered unready, behind_config, and built nowhere here, and a " +
		"coding box answered 503 behind_config"},
	"host.Options.Boxes": {seamNone, "a coding box's run tokens, the keyring's, and its run's rows, " +
		"coordination state; neither is an epoch's value — the box's grant reaches the epoch only " +
		"through Roster"},
	"host.Options.NodeID": {seamNone, "this node's name, which a proposal and a refusal name"},
	"host.Options.ExternalBase": {seamNone, "the deployment's address a change's link is printed on: " +
		"Tier A's api.external_url, fixed at boot, never an epoch's value"},
	"host.Options.Timing":  {seamNone, "the host's scaled waits"},
	"host.Options.Faults":  {seamNone, "the suite's fault script, nil in production"},
	"host.Options.Logger":  {seamNone, "where the host logs"},
	"host.Options.Metrics": {seamNone, "the node's instruments"},
	"host.Options.Now":     {seamNone, "the clock"},

	"doclet.SearcherOptions.Index":  {seamNone, "the node's lexical index"},
	"doclet.SearcherOptions.Node":   {seamNone, "this node's name in the fan-out's assignment table"},
	"doclet.SearcherOptions.Peers":  {seamNone, "the fleet half of the fan-out"},
	"doclet.SearcherOptions.Roster": {seamNone, "the live data nodes"},
	"doclet.SearcherOptions.Report": {seamNone, "the node's instruments"},
	"doclet.SearcherOptions.Enter":  {seamNone, "the count of scans in flight"},
	"doclet.SearcherOptions.SkillsContainer": {seamValue, "the tool-skills container every " +
		"result leaves out, read live from the epoch's knowledge.skills_container"},
	"doclet.SearcherOptions.Copies": {seamNone, "this node's verdict on the copies it scans"},

	"doclet.ReaderOptions.Log": {seamNone, "the pages log's read authority"},

	"doclet.Options.Publisher": {seamNone, "the pages log's write authority"},
	"doclet.Options.DB":        {seamNone, "the replicated rows a page write decides from"},
	"doclet.Options.Now":       {seamNone, "the clock an authored instant is stamped from"},
	"doclet.Options.Reserved": {seamValue, "the containers an agent's write is held back " +
		"from and the spaces a page may be created in, read from the epoch's knowledge " +
		"settings and chart: a write a stale reading admits is one that, sent a moment " +
		"before the revision, would have landed anyway"},

	"iamdomain.ReaderOptions.DB":      {seamNone, "the replicated rows an identity read answers from"},
	"iamdomain.ReaderOptions.Reached": {seamNone, "the applier's position"},
	"iamdomain.ReaderOptions.ReachedOn": {seamNone, "the applier's position and the creation " +
		"instant of the log it is on"},
	"iamdomain.ReaderOptions.Lag":   {seamNone, "the applier's distance from its log"},
	"iamdomain.ReaderOptions.Await": {seamNone, "the applier's wait for a position"},
	"iamdomain.ReaderOptions.Unread": {seamNone, "why the replicated file can't say where the " +
		"identity rows stand in their log"},

	"artifactsdomain.ReaderOptions.DB":  {seamNone, "the replicated rows an artifact read answers from"},
	"artifactsdomain.ReaderOptions.Log": {seamNone, "the artifacts log's read authority"},

	"artifactsdomain.WriterDeps.Publisher":  {seamNone, "the artifacts log's write authority"},
	"artifactsdomain.WriterDeps.DB":         {seamNone, "the replicated rows a write decides from"},
	"artifactsdomain.WriterDeps.Now":        {seamNone, "the clock"},
	"artifactsdomain.WriterDeps.Dependents": {seamNone, "the datastore a purge clears first"},
	"artifactsdomain.WriterDeps.SeatKind": {seamValue, "the kind a transfer records as its new " +
		"owner's, by the epoch's chart: a revision changing that seat's kind just after the " +
		"transfer leaves the same record"},

	"artifactdata.ReaderOptions.DB":  {seamNone, "the replicated rows a datastore read answers from"},
	"artifactdata.ReaderOptions.Log": {seamNone, "the datastore log's read authority"},

	"artifactdata.WriterDeps.Publisher": {seamNone, "the datastore log's write authority"},
	"artifactdata.WriterDeps.DB":        {seamNone, "the replicated rows a write's verdict is read from"},
	"artifactdata.WriterDeps.SeatExists": {seamValue, "whether a person column's value names a " +
		"seat of the epoch's chart: a seat removed just after the write leaves the same value"},
	"artifactdata.WriterDeps.Now":        {seamNone, "the clock"},
	"artifactdata.WriterDeps.Metrics":    {seamNone, "the node's instruments"},
	"artifactdata.WriterDeps.Objectives": {seamNone, "the node's objective meter"},

	"chatlet.Options.Publisher": {seamNone, "the chat log's write authority"},
	"chatlet.Options.DB":        {seamNone, "the replicated rows an answer no decision formed is read back from"},
	"chatlet.Options.Roster": {seamValue, "the epoch's chart a write resolves handles against: " +
		"whether a member added or a person mentioned is still a seat, the lead a unit's room " +
		"wakes, the seats an auto-join room takes in — a seat the revision then removes or " +
		"moves leaves the same rows a write sent a moment before it would have; who may write " +
		"in a room is its membership rows', never the chart's"},
	"chatlet.Options.Now": {seamNone, "the clock an authored instant is stamped from"},
	"chatlet.Options.DefaultPrivate": {seamValue, "the visibility a create that states none " +
		"resolves to, read live from the epoch's chat.chatlet.default_channel_private: a room " +
		"created under a default a revision then flipped is one its creator could have made by " +
		"stating it"},

	"chatlet.ReaderOptions.Log":       {seamNone, "the chat log's read authority"},
	"chatlet.ReaderOptions.Committed": {seamNone, "the applier's position"},

	"emaildomain.Options.Publisher": {seamNone, "the email log's write authority"},
	"emaildomain.Options.Reader":    {seamNone, "the email log's read authority"},
	"emaildomain.Options.Keys": {seamNone, "the two keys of the company's emails, from its secrets, " +
		"which never change while it runs"},
	"emaildomain.Options.MakeKeys": {seamNone, "the same two keys, made where the company has none"},
	"emaildomain.Options.Clock":    {seamNone, "the email log's own clock"},
	"emaildomain.Options.Limits": {seamValue, "the budgets, the domain, the time zone and the agents' " +
		"handles of the epoch: an email that a stale one lets in or out is one that, decided a " +
		"moment before the revision, would have been too"},
	"emaildomain.Options.Room": {seamNone, "how large the file store is and the operator's limit on " +
		"it, which the store and the coordination store say"},

	"search.ChatIndexer.db":          {seamNone, "the node's own file the index is kept in"},
	"search.ChatIndexer.estate":      {seamNone, "the replicated rows the index walks"},
	"search.ChatIndexer.pruneCursor": {seamNone, "how far the index's prune has walked"},
	"search.ChatIndexer.rebuild":     {seamNone, "whether the index must be built again"},
	"search.ChatIndexer.scan":        {seamNone, "how many of a word's postings one search reads"},
	"search.ChatIndexer.uses":        {seamNone, "whether the walk goes on, which no search asks"},

	"search.ChangeIndexer.db":         {seamNone, "the node's own file the index is kept in"},
	"search.ChangeIndexer.estate":     {seamNone, "the replicated rows the index walks"},
	"search.ChangeIndexer.code":       {seamNone, "the code domain whose applied prefix bounds the walks"},
	"search.ChangeIndexer.repoCursor": {seamNone, "how far the index's purge follower has walked"},
	"search.ChangeIndexer.rebuild":    {seamNone, "whether the index must be built again"},
	"search.ChangeIndexer.scan": {seamNone, "how many postings or documents of what drives one search " +
		"reads"},
	"search.ChangeIndexer.forward": {seamNone, "the description bytes the index's next forward batch takes"},
	"search.ChangeIndexer.back":    {seamNone, "the description bytes the index's next backward batch takes"},
	"search.ChangeIndexer.drop":    {seamNone, "how many documents the index's next purge drop step removes"},
	"search.ChangeIndexer.since":   {seamNone, "the clock the index's writes are timed by"},

	"engine.itemRanker.fan":   {seamNone, "the item search's fan-out, classified on search.FanOut"},
	"engine.itemRanker.index": {seamNone, "the node's lexical index"},

	"search.FanOut.Self":   {seamNone, "this node's name in the assignment table"},
	"search.FanOut.Local":  {seamNone, "this node's scan of its own index and copies"},
	"search.FanOut.Peers":  {seamNone, "the fleet half of the fan-out"},
	"search.FanOut.Roster": {seamNone, "the live data nodes"},
	"search.FanOut.Corpus": {seamNone, "how many documents this node's index holds"},
	"search.FanOut.Budget": {seamNone, "the wait for the peers' assignments"},
	"search.FanOut.Report": {seamNone, "the node's instruments"},
	"search.FanOut.Enter":  {seamNone, "the count of scans in flight"},
	"search.FanOut.passed": {seamNone, "the coordinator's memory of nodes that could not " +
		"cover a range"},
	"search.FanOut.now": {seamNone, "the clock that memory is timed by"},
}

// EVERY SEAM A SERVING DECIDE READS IS CLASSIFIED.
//
// A data node behind the company's configuration goes on serving, asked last
// ([estate.Backend.Current]). That is sound only while every seam a serving
// decide reads is a VALUE whose stale reading arises anyway: one judging a
// GRANT from the chart would be decided, as the last resort, against the
// revision that revoked it. A field added to these structs without a row fails
// here, as does a row naming a field that is gone. An embedded struct of the
// list is classified by its own rows rather than twice.
func TestEveryEpochSeamAServingDecideReadsIsClassified(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, typ := range servingSeams {
		for i := range typ.NumField() {
			field := typ.Field(i)
			if field.Anonymous && slices.Contains(servingSeams, field.Type) {
				continue
			}
			name := typ.String() + "." + field.Name
			seen[name] = true
			row, ok := classified[name]
			switch {
			case !ok:
				t.Errorf("%s is not classified: say whether a serving decide reads a grant, "+
					"a value or no configuration through it — a node behind the company's "+
					"configuration answers a value last and must refuse a grant", name)
			case !row.class.valid():
				t.Errorf("%s is classified %q, which is no class", name, row.class)
			case row.why == "":
				t.Errorf("%s is classified %s with no reason", name, row.class)
			}
		}
	}
	for name := range classified {
		if !seen[name] {
			t.Errorf("%s is classified and no serving seam has it — drop the row", name)
		}
	}
}
