package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/words"
)

// A CHANGE OF WHAT THE WHOLE FLEET HAS ONE VALUE OF IS ONE RECORD WRITTEN ONCE, by whichever node takes the request: no
// file changes and no node restarts. The duty goes on from there (fleetsettings.go) and waits for what isn't there yet, as
// a server that is still to join. So what is refused here is what takes something from a node that goes by it, and never
// what can't be done at this moment, which is said beforehand and by the settings afterwards.

// FleetSettings is what the whole fleet has one value of, as an operator reads and changes it.
type FleetSettings struct{ e *Engine }

// FleetSettings is them as this node reaches them.
func (e *Engine) FleetSettings() *FleetSettings { return &FleetSettings{e: e} }

// FleetSettingsSaid is what the fleet is to have, and how far its streams have come to it.
type FleetSettingsSaid struct {
	// Tag is what a change made from this names ([FleetSettingsChange.Base]): every change makes it another one.
	Tag string
	// By is who changed them last and At when, both zero where nobody ever has.
	By string
	At time.Time
	// Settings is each of them, by path.
	Settings map[string]FleetSettingSaid
	// Files is where the company's files are, which some of them say.
	Files FilesSaid
}

// FleetSettingSaid is one of them. Those that say where the company's files are ([config.OfFiles]) are about no stream: Is is what the
// store has that new files go into, and the rest what [FilesSaid] says of all of them.
type FleetSettingSaid struct {
	// Value is what the fleet is to have, null where nobody has set it: each stream then stays as it is.
	Value any `json:"value"`
	// Looked is whether a node has looked at the streams it is about yet: nothing below is known until one has. Is is what
	// the one furthest from the value has, or where nobody set it, the least that one has, null where none says. Streams is
	// how many there are, and Done how many of them have the value, as far as that is known, or else what Is says.
	Looked  bool            `json:"looked"`
	Is      json.RawMessage `json:"is"`
	Streams int             `json:"streams"`
	Done    int             `json:"done"`
	// Met is whether every one of them has what is set now.
	Met bool `json:"met"`
	// Since is when one more of them last came to have it, null where nothing is left to come. Waits is what the rest
	// wait for, "" while they are on their way, and HoldsMore whether that is for them to hold less than they do, which
	// needs nobody.
	Since     *time.Time `json:"since"`
	Waits     string     `json:"waits"`
	HoldsMore bool       `json:"holds_more"`
}

// FleetSettingsChange is a change of them, as somebody asks for it.
type FleetSettingsChange struct {
	// Patch is a JSON merge patch (RFC 7396) in the shape of a node's settings file. A null has nobody say it any more.
	Patch json.RawMessage
	// Base is the tag of what was read ([FleetSettingsSaid.Tag]), "" for whatever is set now.
	Base string
	// Check is to judge the change as it would be judged, and do nothing.
	Check bool
	// Trusted is whether whoever asks may change what only a person changes ([config.SettingRule]).
	Trusted bool
	// By is who asks.
	By iam.Actor
}

// FleetSettingsChanged is what comes of one.
type FleetSettingsChanged struct {
	// Moves is each setting that comes to hold something else. With none of them nothing is written.
	Moves []config.SettingMove
	// Deletes is what goes for good by it, in a sentence, "" for nothing.
	Deletes string
	// Files is what becomes of the company's files by it, in sentences, "" where it doesn't say where they are.
	Files string
	// Warnings is what else it brings with it.
	Warnings []config.CheckedWarning
	// Tag names what is set from then on.
	Tag string
}

// foreseen is what a change of one setting brings: what goes for good by it, in a sentence, and what else somebody should
// know beforehand.
type foreseen struct {
	deletes string
	warns   []string
}

var (
	// ErrFleetSettingsUnread is what the fleet has set, or what a change of it is judged by, that couldn't be read. Nothing
	// was changed.
	ErrFleetSettingsUnread = errors.New("engine: the fleet's settings couldn't be read")

	// ErrFleetSettingsUnanswered is a change whose write nobody answered, so that it may have been made.
	ErrFleetSettingsUnanswered = errors.New("engine: whether the fleet's settings were changed isn't known")

	// ErrFleetSettingsMoved is a change of settings that aren't what they were when they were read.
	ErrFleetSettingsMoved = errors.New("engine: somebody else has changed the fleet's settings since")
)

// stillAsks is nil while whoever sent the request of ctx would be let in now, else an [*auth.Ended]. EVERY NODE IS WAITED FOR
// FIRST, for up to [filesCheckWait] as it tries another bucket, and whoever is signed out meanwhile would still move the
// company's files.
func stillAsks(ctx context.Context) error {
	if ended := auth.StillLetIn(ctx); ended != nil {
		return ended
	}
	return nil
}

// CopiesRestedOn is a change to fewer copies of each stream than a node that runs goes by.
type CopiesRestedOn struct {
	// Nodes is who does, by id, and Copies what the one that goes by the most needs.
	Nodes  []string
	Copies int
}

func (c *CopiesRestedOn) Error() string {
	return "engine: the fleet's settings aren't changed: " + c.Why()
}

// need is that beside what the streams lack, as a sentence goes on.
func (c *CopiesRestedOn) need() string {
	return fmt.Sprintf("nothing new can read them meanwhile: %s%s by %d copies (`stream.sync`)", words.AndMore(c.Nodes, namesSaid),
		oneOr(c.Nodes, " goes", " go"), c.Copies)
}

// Why is who goes by how many, in a sentence's words.
func (c *CopiesRestedOn) Why() string {
	return fmt.Sprintf("%s%s a write before it is on the disk (`stream.sync`), which loses nothing only while each stream is "+
		"kept in at least %d copies", words.AndMore(c.Nodes, namesSaid), oneOr(c.Nodes, " acknowledges", " acknowledge"), c.Copies)
}

// Said is what the fleet is to have now, and how far it has come.
//
// HOW FAR IS READ FIRST: a change made between the two is then one that nobody has looked at yet, as it is.
func (s *FleetSettings) Said(ctx context.Context) (FleetSettingsSaid, error) {
	state, _, err := s.e.backends.Fleet.FleetSettingsState(ctx)
	if err != nil {
		return FleetSettingsSaid{}, fmt.Errorf("%w: %w", ErrFleetSettingsUnread, err)
	}
	files, err := s.files(ctx)
	if err != nil {
		return FleetSettingsSaid{}, err
	}
	set, given, err := s.set(ctx)
	if err != nil {
		return FleetSettingsSaid{}, err
	}
	out := FleetSettingsSaid{Tag: fleetTag(set), By: set.By, At: set.At, Files: files.said(set, given)}
	out.Settings = files.settings(given, out.Files)
	values := given.Values()
	for _, setting := range fleetSettingTable() {
		at, looked := state.Settings[setting.path]
		said := FleetSettingSaid{Value: values[setting.path], Looked: looked, Is: at.Is, Streams: at.Streams, Done: at.Done,
			Met: at.Done == at.Streams, Waits: at.Waits, HoldsMore: at.HoldsMore}
		if !at.Since.IsZero() {
			said.Since = &at.Since
		}
		switch {
		case said.Value == nil:
			said.Met = true
		case state.Of != set.Version:
			said.Done, said.Met, said.Since, said.HoldsMore = 0, false, nil, false
			said.Waits = notTakenUp + "`workers` does"
		}
		out.Settings[setting.path] = said
	}
	return out, nil
}

// notTakenUp is what a change waits for that no node has looked at yet, up to what the one runs that does.
const notTakenUp = "no node has taken this up yet: one that runs "

// set is the record of what people set, and what that gives.
func (s *FleetSettings) set(ctx context.Context) (coord.FleetSettings, config.FleetSettings, error) {
	set, _, err := s.e.backends.Fleet.FleetSettings(ctx)
	if err != nil {
		return set, config.FleetSettings{}, fmt.Errorf("%w: %w", ErrFleetSettingsUnread, err)
	}
	given, err := config.ReadFleetSettings(set.Settings)
	if err != nil {
		err = fmt.Errorf("%w: %w", ErrFleetSettingsUnread, err)
	}
	return set, given, err
}

// fleetTag is the tag of set, "0" where nobody ever set anything.
func fleetTag(set coord.FleetSettings) string { return strconv.FormatUint(set.Version, 10) }

// Change judges c and has the fleet keep what it gives. Refused, it is a [*config.NodeSettingError], a
// [*SettingsInvalid], a [*PersonOnly], a [*CopiesRestedOn] or one of the errors above.
func (s *FleetSettings) Change(ctx context.Context, c FleetSettingsChange) (FleetSettingsChanged, error) {
	out := FleetSettingsChanged{Moves: []config.SettingMove{}, Warnings: []config.CheckedWarning{}}
	patch, ok := patchFrom(c.Patch)
	if !ok {
		return out, &SettingsInvalid{Problems: config.Problems(errors.New("a change of settings is a JSON object of them"))}
	}
	set, given, err := s.set(ctx)
	switch {
	case err != nil:
		return out, err
	case c.Base != "" && c.Base != fleetTag(set):
		return out, ErrFleetSettingsMoved
	}
	change, err := given.Change(patch)
	if own, are := errors.AsType[*config.NodeSettingError](err); are {
		return out, own
	}
	if err != nil {
		return out, &SettingsInvalid{Problems: config.Problems(err)}
	}
	if err = forPersons(change.Moves, c.Trusted); err != nil {
		return out, err
	}
	if out.Tag = fleetTag(set); len(change.Moves) == 0 {
		return out, nil
	}
	if err = s.judge(ctx, change, &out); err != nil {
		return out, err
	}
	if out.Moves = change.Moves; c.Check {
		return out, nil
	}
	text, err := change.Is.Text()
	if err != nil {
		return out, err
	}
	if err = stillAsks(ctx); err != nil {
		return out, err
	}
	kept, ok, err := s.e.backends.Fleet.SetFleetSettings(ctx, coord.FleetSettings{Settings: text, By: c.By.Name,
		ByKind: c.By.Kind, OperatorID: c.By.OperatorID, At: coord.CutAt(s.e.FleetTime()), Extra: set.Extra, Version: set.Version})
	switch {
	case errors.Is(err, coord.ErrInvalidFleetSettings):
		return out, err
	case err != nil:
		return out, fmt.Errorf("%w: %w", ErrFleetSettingsUnanswered, err)
	case !ok:
		return out, ErrFleetSettingsMoved
	}
	out.Tag = fleetTag(kept)
	return out, nil
}

// judge has out say what goes for good by change, what becomes of the company's files, and what else whoever asks for it should know
// beforehand.
func (s *FleetSettings) judge(ctx context.Context, change *config.FleetChange, out *FleetSettingsChanged) error {
	is, err := change.Is.Over(&config.Bootstrap{})
	if err != nil {
		return err
	}
	warns := func(path string, texts []string) {
		for _, text := range texts {
			out.Warnings = append(out.Warnings, config.CheckedWarning{Introduced: true, Warning: config.AdvisoryAt(path, text)})
		}
	}
	files, lacks, err := s.judgeFiles(ctx, change, is.Store.Objects.NatsMaxBytes)
	if err != nil {
		return err
	}
	out.Files = files
	warns(filesSetting, lacks)
	due := slices.DeleteFunc(fleetSettingTable(), func(setting fleetSetting) bool {
		moves := slices.ContainsFunc(change.Moves, func(m config.SettingMove) bool { return m.Path == setting.path })
		return !moves || setting.gives(is) == 0 // Which nobody has say anything any more, so that each stream stays as it is.
	})
	if len(due) == 0 {
		return nil
	}
	now := s.now(ctx, is.Stream.Replicas)
	if to, told, unread := change.Is.Files(); told && unread == nil {
		now.files = append(now.files, to)
	}
	// WHAT ONE LEAVES FREE IS THERE FOR ANOTHER, whichever comes first: the fleet goes on until each has what it is to have.
	slices.SortStableFunc(due, func(a, b fleetSetting) int { return cmp.Compare(now.takes(a, a.gives(is)), now.takes(b, b.gives(is))) })
	for _, setting := range due {
		said, err := setting.judge(s, ctx, now, setting, setting.gives(is))
		if err != nil {
			return err
		}
		if said.deletes != "" {
			out.Deletes = said.deletes
		}
		warns(setting.path, said.warns)
	}
	return nil
}

// judgeCopies judges having to copies of each stream.
func (s *FleetSettings) judgeCopies(ctx context.Context, now streamsNow, of fleetSetting, to int64) (out foreseen, err error) {
	rests, unsaid, err := s.restsOnCopies(ctx, int(to))
	switch {
	case err != nil:
		return out, err
	case rests != nil:
		return out, rests
	}
	if len(unsaid) > 0 {
		out.warns = append(out.warns, syncUnsaid(unsaid))
	}
	switch run, there, known := s.brokerServers(ctx); {
	case known && there < int(to):
		out.warns = append(out.warns, fmt.Sprintf("the broker has %s, and a stream gets all of its copies or none, each on a server of "+
			"its own: every stream stays as it is until there are %d", words.Count(there, "server", "servers"), to))
	case known && run < int(to):
		out.warns = append(out.warns, fmt.Sprintf("the broker has %s, %d of them running: one that is away gets its copies once it is back",
			words.Count(there, "server", "servers"), run))
		fallthrough
	default:
		if hinders := now.hinders(of, to); hinders != "" {
			out.warns = append(out.warns, hinders)
		}
	}
	return out, nil
}

// syncUnsaid is that nodes haven't said whether they go by more copies than there would be, without its full stop.
func syncUnsaid(nodes []string) string {
	return fmt.Sprintf("%s%s said whether a write is on the disk there before it is acknowledged. Where it isn't (`stream.sync` is a "+
		"time), fewer than %d copies of each stream can lose one, so look at that first", words.AndMore(nodes, namesSaid),
		oneOr(nodes, " hasn't", " haven't"), config.SyncWindowCopies)
}

// streamsNow is what a change is judged by beforehand: what the fleet's streams have, none where this node's queue keeps none, and what
// the broker's servers say of themselves, or why nobody could tell the one or the other. files is the store that the change has the
// company's files be in, none where nobody says.
type streamsNow struct {
	streams        []jetstream.FleetStream
	servers        *brokerMembers
	unread, unsaid error
	files          []config.StoreObjects
}

// now is that, for a fleet that is to keep its streams in so many copies, 0 where nobody has said.
func (s *FleetSettings) now(ctx context.Context, copies int) (now streamsNow) {
	broker, is := s.e.backends.Queue.(streamSettings)
	if !is {
		return now
	}
	reads, cancel := context.WithTimeout(ctx, brokerReadWait)
	defer cancel()
	if now.streams, now.unread = broker.FleetStreams(reads); now.unread == nil {
		now.servers, now.unsaid = s.e.FleetBroker().members(ctx, now.streams, copies)
	}
	return now
}

// hinders is which streams can't have to of the setting yet by what the broker's servers hold, as far as that can be told beforehand,
// "" for none: the duty goes by what they do at the time ([fleetSettingsDuty.hinders]).
func (n streamsNow) hinders(of fleetSetting, to int64) string {
	due := slices.DeleteFunc(slices.Clone(n.streams), func(stream jetstream.FleetStream) bool {
		is := seenStream{FleetStream: stream, read: true, ahead: true}
		return stream.Unread != nil || !of.about(is) || of.asks(is) == to
	})
	switch {
	case n.unread != nil:
		return unheard(n.unread)
	case len(due) == 0:
		return ""
	case n.unsaid != nil:
		return unheard(n.unsaid)
	}
	slices.SortStableFunc(due, func(a, b jetstream.FleetStream) int { return cmp.Compare(a.Bytes, b.Bytes) })
	why := map[string]string{}
	for _, stream := range due {
		switch hinders := of.hinders(n.servers, stream, to); {
		case hinders != "":
			why[stream.Name] = hinders
		case of.byCopy:
			n.servers.gives(stream, int(to))
		case of.most != nil && !of.overfull(seenStream{FleetStream: stream}, to):
			n.servers.grown(stream, to)
		}
	}
	return cantKeep(why, of.said(to)+" yet")
}

// takes is how much more its stream may take where the setting is a size, less than 0 for less, and 0 for any other setting.
func (n streamsNow) takes(of fleetSetting, to int64) (more int64) {
	for _, stream := range n.streams {
		if is := (seenStream{FleetStream: stream, read: true, ahead: true}); of.most != nil && stream.Unread == nil && of.about(is) {
			more += to - of.has(is)
		}
	}
	return more
}

// restsOnCopies is who of the nodes that run goes by more copies of each stream than to, nil for nobody, and who hasn't said.
func (s *FleetSettings) restsOnCopies(ctx context.Context, to int) (*CopiesRestedOn, []string, error) {
	if to >= config.SyncWindowCopies {
		return nil, nil, nil
	}
	all, err := s.e.whereAll(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrFleetSettingsUnread, err)
	}
	needs, err := s.e.copiesNeeded(ctx, all)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrFleetSettingsUnread, err)
	}
	who, unsaid := needs.over(to, nil)
	return who, unsaid, nil
}

// copiesNeeded is in how many copies each node that runs has to have each stream kept ([config.Stream.RestsOnCopies]), by id, and
// [copiesUnsaid] for one that hasn't said: a node says it with its status, which one that started a moment ago hasn't written yet and
// one that is drained has no more.
type copiesNeeded map[string]int

const copiesUnsaid = -1

// copiesNeeded is that for the nodes of all.
func (e *Engine) copiesNeeded(ctx context.Context, all fleetWhere) (copiesNeeded, error) {
	records, err := e.backends.Fleet.NodeStatusRecords(ctx, coord.NodeStatusRead{})
	if err != nil {
		return nil, err
	}
	var held []coord.Lease
	for _, at := range all.nodes {
		if at.held != nil {
			held = append(held, *at.held)
		}
	}
	out, said := copiesNeeded{}, coord.LiveNodeStatuses(records, held)
	for node, at := range all.nodes {
		if status, known := said[node]; known {
			out[node] = status.Infra.RestsOnCopies
		} else if _, runs := at.engine(); runs {
			out[node] = copiesUnsaid
		}
	}
	return out, nil
}

// over is who of them needs more than to, nil for nobody, and who hasn't said. Those of goes count no more.
func (c copiesNeeded) over(to int, goes map[string]bool) (who *CopiesRestedOn, unsaid []string) {
	for _, node := range slices.Sorted(maps.Keys(c)) {
		switch needs := c[node]; {
		case goes[node]:
		case needs == copiesUnsaid:
			unsaid = append(unsaid, node)
		case needs > to:
			if who == nil {
				who = &CopiesRestedOn{}
			}
			who.Nodes, who.Copies = append(who.Nodes, node), max(who.Copies, needs)
		}
	}
	return who, unsaid
}

// brokerServers is how many of the broker's servers run, and how many there are, false where that can't be told: an external
// broker's are its owner's to count.
func (s *FleetSettings) brokerServers(ctx context.Context) (run, there int, known bool) {
	view, err := s.e.FleetBroker().List(ctx)
	switch {
	case err != nil || view.External:
		return 0, 0, false
	case view.Solo:
		return 1, 1, true
	case view.Group == nil:
		return 0, 0, false
	}
	for _, peer := range view.Group.Peers {
		if !peer.Offline {
			run++
		}
	}
	return run, len(view.Group.Peers), true
}

// judgeEventAge judges keeping the company's events for to nanoseconds.
//
// BY WHAT EACH STREAM HAS NOW, and the one that keeps them longest: what any of them holds beyond to goes. One that can't be read is
// taken for one that has something to lose.
func (*FleetSettings) judgeEventAge(_ context.Context, now streamsNow, of fleetSetting, to int64) (out foreseen, _ error) {
	age := time.Duration(to)
	if now.unread != nil || slices.ContainsFunc(now.streams, func(stream jetstream.FleetStream) bool {
		return stream.Events && (stream.Unread != nil || stream.Age == 0 || stream.Age > age)
	}) {
		out.deletes = "Events and dead letters older than " + hoursSaid(math.Round(age.Hours()*1e9)/1e9) +
			" are deleted at once, and nothing brings them back."
	}
	if hinders := now.hinders(of, to); hinders != "" {
		out.warns = append(out.warns, hinders)
	}
	return out, nil
}
