package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/backoff"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/schedule"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/words"
)

// WHAT THE WHOLE FLEET HAS ONE VALUE OF (coord.FleetSettings) IS BROUGHT ABOUT BY ONE NODE AT A TIME, while the
// company works (ADR-3988). Each look takes what the fleet is to have and what every stream has, as its leader says
// it now, and writes the difference. Nothing that a stream doesn't say itself has to outlive a look, so a holder that
// dies in the middle is followed by one that goes on from there, and a change is taken back by another change.

// fleetSettingsDutyName is the fleet singleton that brings it about, on the `worker:{duty}` lease
// ([Engine.workerDuty]). Two who write at once write the same.
const fleetSettingsDutyName = "fleet-settings"

const (
	// fleetSettingsLook is how often every node looks while nothing is on its way. A change of the settings ends the
	// wait, so this is how long a stream stays wrong that somebody else changed.
	fleetSettingsLook = 30 * time.Second

	// fleetSettingsStep is how often the holder looks while something is, and fleetSettingsQuiet how long nothing may
	// have come nearer before it looks as often as ever, and the next stream is begun. A copy that is being made comes
	// nearer at every look, though one of 100 GB takes a quarter of an hour on a gigabit link.
	fleetSettingsStep  = time.Second
	fleetSettingsQuiet = time.Minute

	// fleetSettingsPass bounds one look and what it writes to half the lease it is made under, the last fleetSettingsKeep
	// of it for the record of how that went: a broker that nobody leads answers no question about its streams, while the
	// record, a stream of its own, may well have its leader. fleetSettingsWrite bounds one write: a broker that says
	// nothing for so long is asked again at the next look.
	fleetSettingsPass  = 45 * time.Second
	fleetSettingsKeep  = 10 * time.Second
	fleetSettingsWrite = 20 * time.Second

	// fleetSettingsDutyTTL is three looks, the ratio every singleton here uses. The holder renews it as often as it looks
	// while nothing is on its way, and no more often while something is: a look that begins on the oldest claim it goes
	// by ends a quarter of a minute before that lapses.
	fleetSettingsDutyTTL = 3 * fleetSettingsLook
)

// streamSettings is the broker, as this duty needs it: declared here by its caller and satisfied by the JetStream
// queue.
type streamSettings interface {
	// CopiesSet is told on every node, whoever has the duty: what a node takes for a proof that it reaches the others
	// turns on how many copies there are.
	CopiesSet(copies int)
	FleetStreams(ctx context.Context) ([]jetstream.FleetStream, error)
	SetStreamCopies(ctx context.Context, name string, copies int, left bool) error
	SetStreamSure(ctx context.Context, name string, copies int, left bool) error
	SetStreamAge(ctx context.Context, name string, age time.Duration, left bool) error
	SetStreamSize(ctx context.Context, name string, bytes uint64, left bool) error
}

// The settings of every stream, by the path that a node's file gives each at. Those of one alone are [fleetSizes].
const (
	fleetCopies   = "stream.replicas"
	fleetEventAge = "stream.event_retention_hours"
)

// fleetSetting is one of the settings as the streams carry it, its values counted in whole units: copies, nanoseconds or
// bytes.
type fleetSetting struct {
	path string
	// gives is what a node's file, or the fleet's settings laid over an empty one, has of it: 0 where it says nothing.
	gives func(*config.Bootstrap) int64
	// about reports whether it is about the stream s. asks is what s is to have of it, by its own configuration, and has
	// what it has: another number of copies is asked for at once, and there once they are made.
	about     func(s seenStream) bool
	asks, has func(s seenStream) int64
	// own is what a server's own copy has of it, nil where the stream's has says it all.
	own func(c shortcopy.Copy) int64
	// set writes it, left being whether the stream has a mark that nobody lifts ([seenStream.left]).
	set func(ctx context.Context, b streamSettings, stream string, to int64, left bool) error
	// spells is a value as a node's file gives it. By that, says is what a stream keeps, in a sentence's words, types how
	// somebody gives it to `crewlet fleet set`, and lacks whether one that has has doesn't do what a node's own file asks for.
	spells      func(int64) float64
	says, types func(float64) string
	lacks       func(file, has float64) bool
	// byCopy marks one whose change has the members make whole copies. One stream then changes at a time, the smallest
	// first, and the next once every member that runs has all of the one before.
	byCopy bool
	// most marks a size: how much a stream may hold to be given to where that is less than it has. One that holds more stays as
	// it is until it holds less, and one is given more only where each of its servers has the room.
	most func(to int64) uint64
	// judge is what whoever asks for to of it should know beforehand, by how the fleet is now, or an error where that would take
	// something from a node that goes by it (fleetsettingschange.go).
	judge func(s *FleetSettings, ctx context.Context, now streamsNow, of fleetSetting, to int64) (foreseen, error)
}

// hinders is why stream can't have to of s yet by what the broker's servers say of themselves, "" where nothing keeps it from that.
func (s fleetSetting) hinders(servers *brokerMembers, stream jetstream.FleetStream, to int64) string {
	switch {
	case s.byCopy:
		return servers.hinders(stream, int(to))
	case s.most != nil:
		return cmp.Or(servers.refuses(stream, false, ""), servers.tight(stream, to))
	}
	return servers.refuses(stream, false, "")
}

// fleetSettingTable is every setting of the kind, those config.RuleOf calls [config.SettingFleet]. A function, as the sizes
// come of the register, whose entries reach what reads this.
func fleetSettingTable() []fleetSetting { return slices.Concat(streamwideSettings, fleetSizes()) }

// streamwideSettings are those that every stream has, or every one that keeps the company's events.
var streamwideSettings = []fleetSetting{
	{
		path:  fleetCopies,
		gives: func(b *config.Bootstrap) int64 { return int64(b.Stream.Replicas) },
		about: func(seenStream) bool { return true },
		asks:  func(s seenStream) int64 { return int64(s.Copies) },
		has:   func(s seenStream) int64 { return int64(s.copies()) },
		set: func(ctx context.Context, b streamSettings, stream string, to int64, left bool) error {
			return b.SetStreamCopies(ctx, stream, int(to), left)
		},
		spells: func(copies int64) float64 { return float64(copies) },
		says:   func(copies float64) string { return words.Count(int(copies), "copy", "copies") },
		types:  spelled,
		// More of them than a file asks for harms nobody, and what a node that joined late says is no reason for fewer.
		lacks:  func(file, has float64) bool { return has < file },
		byCopy: true,
		judge:  (*FleetSettings).judgeCopies,
	},
	{
		path:  fleetEventAge,
		gives: func(b *config.Bootstrap) int64 { return int64(b.Stream.EventRetention()) },
		about: func(s seenStream) bool { return s.Events },
		asks:  func(s seenStream) int64 { return int64(s.Age) },
		has:   func(s seenStream) int64 { return int64(s.Age) },
		own:   func(c shortcopy.Copy) int64 { return int64(c.MaxAge) },
		set: func(ctx context.Context, b streamSettings, stream string, to int64, left bool) error {
			return b.SetStreamAge(ctx, stream, time.Duration(to), left)
		},
		// To the billionth of an hour: 0.7 of one is no whole number of nanoseconds.
		spells: func(age int64) float64 { return math.Round(time.Duration(age).Hours()*1e9) / 1e9 },
		says:   func(hours float64) string { return hoursSaid(hours) + " of events" },
		types:  spelled,
		lacks:  func(file, has float64) bool { return has != file },
		judge:  (*FleetSettings).judgeEventAge,
	},
}

// spelled is a value as a node's file has it.
func spelled(value float64) string { return strconv.FormatFloat(value, 'f', -1, 64) }

func hoursSaid(hours float64) string {
	if hours == 1 {
		return "1 hour"
	}
	return spelled(hours) + " hours"
}

// said is what a stream keeps by to, in a sentence's words.
func (s fleetSetting) said(to int64) string { return s.says(s.spells(to)) }

// seenStream is a stream as the holder last had an answer about it.
type seenStream struct {
	jetstream.FleetStream
	// read is whether there ever was one.
	read bool
	// full is how many of its copies hold all of it, and lacking which of the others are on members that run
	// ([brokerMembers.copiesOf]).
	full    int
	lacking []lackingCopy
	// own is what each of its servers that runs has of it ([brokerMembers.own]), as each takes a change for itself, and wrote
	// when this node last changed it.
	own   map[string]ownCopy
	wrote time.Time
	// nearer is when it last came nearer to the copies that it is to have, or where came says that nobody saw it do so
	// yet, when this node first had an answer about it. least is the fewest messages that each member has lacked since the
	// broker's last step.
	nearer time.Time
	came   bool
	least  map[string]uint64
	// marked is since when each look has seen the mark of a refill on it, zero without one.
	marked time.Time
}

// left reports whether the mark on it is one that nobody lifts ([jetstream.ErrCopyTakenAnew]): a refill lowers a stream
// for seconds, and its leader puts back within half a minute what one left.
func (s seenStream) left(now time.Time) bool {
	return !s.marked.IsZero() && now.Sub(s.marked) >= fleetSettingsQuiet
}

// short reports whether it asks for more copies than it has servers, with none on its way to it: one that it had is gone for good.
func (s seenStream) short() bool { return !s.Moving && s.Placed < s.Copies }

// closed is the servers that are to have a copy of it and haven't opened one, though none is being made.
func (s seenStream) closed() (servers []string) {
	if s.Moving || s.Filling() {
		return nil
	}
	for _, server := range slices.Sorted(maps.Keys(s.own)) {
		if !s.own[server].open {
			servers = append(servers, server)
		}
	}
	return servers
}

// copies is how many of them there are: while more are being made, those there surely are.
func (s seenStream) copies() int {
	if s.Filling() {
		return min(s.Has, s.Sure)
	}
	return s.Has - len(s.closed())
}

// onItsWay reports whether more of its copies come without anybody's return. One that lacks but those of members that are
// away waits for these, and one that came no nearer for [fleetSettingsQuiet] may never: it was lost with its server, or that no
// longer writes its copy. Neither holds the others up.
func (s seenStream) onItsWay(now time.Time) bool {
	return (s.Moving || s.Filling()) && (len(s.Away) == 0 || len(s.lacking) > 0) && now.Sub(s.nearer) < fleetSettingsQuiet
}

// since has s say when it last came nearer, last being what it was: the broker went a step on, or a member lacks less of it than
// ever since that. One that keeps up with a stream in use lacks a message now and then, and comes no nearer by having it.
func (s *seenStream) since(last seenStream, now time.Time) {
	s.nearer, s.came, s.least = last.nearer, last.came, last.least
	if stepped := s.Copies != last.Copies || s.Sure != last.Sure || s.Placed != last.Placed || s.Has != last.Has ||
		s.Moving != last.Moving; stepped || !last.read {
		s.nearer, s.came, s.least = now, last.read, map[string]uint64{}
	}
	for _, on := range s.lacking {
		least, known := s.least[on.node]
		if !known || on.lacks < least {
			s.least[on.node] = on.lacks
		}
		if known && on.lacks < least {
			s.nearer, s.came = now, true
		}
	}
}

// fleetSettingsDuty is this node's part in it: the duty while it holds it, and what it has to say of its own file.
type fleetSettingsDuty struct {
	claim   schedule.DutyFunc // nil on a node with no fleet, which always holds it
	claimed time.Time         // when it last asked, by this machine's clock
	records coord.FleetSettingsRecords
	streams streamSettings
	// ask is what the broker's servers say of their stores ([FleetBroker.members]), rests who of the nodes that run goes by more
	// copies of each stream than so many ([FleetSettings.restsOnCopies]), and audit puts a change of the settings on record.
	ask   func(ctx context.Context, streams []jetstream.FleetStream, copies int) (*brokerMembers, error)
	rests func(ctx context.Context, copies int) (*CopiesRestedOn, []string, error)
	audit func(ctx context.Context, change types.FleetSettingsChanged)
	node  string
	now   func() time.Time // the fleet's time

	// seen is every stream there is, by name, nil while this node doesn't hold the duty. said is what the servers
	// answered at this look, and unsaid why they couldn't be asked: neither where no copy is to be made or given up.
	seen   map[string]seenStream
	said   *brokerMembers
	unsaid error
	// resting is who keeps the streams from asking for as few copies as they have servers ([fleetSettingsDuty.fits]), nil for nobody.
	resting *CopiesRestedOn

	raises *fleetSettingsRaises

	heard       chan struct{}
	loop, watch *loop
}

// fleetSettingsRaises is what this node's alarms have to say of the fleet's settings, as of its last look.
type fleetSettingsRaises struct {
	mu sync.Mutex
	// want is what the fleet is to have, nil until a look read it, and is how far it has come. held is whether this node
	// brings it about, whose word alone the first alarm goes by.
	want *config.Bootstrap
	is   coord.FleetSettingsState
	held bool
	// has is what somebody set for the fleet, as want has it.
	has config.FleetSettings
}

// saw keeps what a look found.
func (r *fleetSettingsRaises) saw(want fleetWanted, is coord.FleetSettingsState, held bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.has, r.want, r.is, r.held = want.given, want.over, is, held
}

// set is what somebody set for the whole fleet, as this node saw it last.
func (r *fleetSettingsRaises) set() config.FleetSettings {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.has
}

// read fills the alarm reading at now with it, for a node whose own file is own.
func (r *fleetSettingsRaises) read(own *config.Bootstrap, now time.Time, out *statelog.Reading) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.want == nil {
		return
	}
	for _, s := range fleetSettingTable() {
		at := r.is.Settings[s.path]
		if to := s.gives(r.want); to > 0 {
			if r.held && at.Done < at.Streams && !at.HoldsMore {
				out.FleetSettingsWaiting = append(out.FleetSettingsWaiting, statelog.FleetSettingWaits{Path: s.path, Want: s.said(to),
					Streams: at.Streams, Done: at.Done, For: max(now.Sub(at.Since), 0), Waits: at.Waits})
			}
			continue
		}
		file := s.spells(s.gives(own))
		var has *float64
		if err := json.Unmarshal(at.Is, &has); err != nil || has == nil || file == 0 || !s.lacks(file, *has) {
			continue
		}
		out.FleetSettingsNotSet = append(out.FleetSettingsNotSet, statelog.FleetSettingNotSet{Path: s.path, File: s.says(file),
			Has: s.says(*has), With: at.Done, Streams: at.Streams, Set: s.path + "=" + s.types(file)})
	}
}

// startFleetSettings looks from now on, on every node: only one that may hold the duty writes anything.
func (e *Engine) startFleetSettings(ctx context.Context) {
	if e.backends == nil || e.backends.Fleet == nil {
		return
	}
	streams, ok := e.backends.Queue.(streamSettings)
	if !ok {
		return
	}
	f := &fleetSettingsDuty{claim: e.workerDuty(fleetSettingsDutyName, fleetSettingsDutyTTL), records: e.backends.Fleet,
		streams: streams, ask: e.FleetBroker().members, rests: e.FleetSettings().restsOnCopies,
		audit: func(ctx context.Context, change types.FleetSettingsChanged) {
			operator.Audit(ctx, e.backends.Queue, types.NewFleetSettingsChanged(change))
		},
		node: e.id, now: func() time.Time { return coord.CutAt(e.FleetTime()) },
		raises: &e.fleetSettingsRaised, heard: make(chan struct{}, 1)}
	said := ""
	f.loop = startLoop(ctx, f.wait, func(ctx context.Context) time.Duration {
		next, err := f.look(ctx)
		if ctx.Err() == nil {
			said = sayFailing(ctx, said, err, "fleet_settings_not_looked_at", "fleet_settings_looked_at_again",
				"the streams stay as they are until a node can look")
		}
		return next
	})
	attempt := 0
	f.watch = startLoop(ctx, sleep, func(ctx context.Context) time.Duration {
		attempt++
		if f.hear(ctx) {
			attempt = 1
		}
		return backoff.Doubling(attempt, seatPauseRewatchBase, seatPauseRewatchCeiling)
	})
	e.fleetSettings = f
}

// fleetSettingsReading fills the alarm reading with what this node has to say of the settings that the whole fleet has
// one value of.
func (e *Engine) fleetSettingsReading(now time.Time, out *statelog.Reading) {
	e.fleetSettingsRaised.read(e.boot, now, out)
}

// stopFleetSettings ends it, waiting out a look in flight. Nil-safe.
func (e *Engine) stopFleetSettings() {
	if f := e.fleetSettings; f != nil {
		f.watch.stop()
		f.loop.stop()
		e.fleetSettings = nil
	}
}

// wait is [sleep], ended early by a change of the settings.
func (f *fleetSettingsDuty) wait(ctx context.Context, d time.Duration) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	select {
	case <-ctx.Done():
	case <-f.heard:
	}
}

// hear wakes the loop at each change until the watch ends, reporting whether it ever gave a complete answer. A change it
// misses is found at the next look.
func (f *fleetSettingsDuty) hear(ctx context.Context) (current bool) {
	updates, err := f.records.WatchFleetSettings(ctx)
	if err != nil {
		return false
	}
	for u := range updates {
		current = current || u.Current
		f.wake()
	}
	return current
}

// wake has it look now. Nil-safe.
func (f *fleetSettingsDuty) wake() {
	if f == nil {
		return
	}
	select {
	case f.heard <- struct{}{}:
	default:
	}
}

// look takes one look, and answers when the next is due.
func (f *fleetSettingsDuty) look(ctx context.Context) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, fleetSettingsPass)
	defer cancel()
	want, err := f.wanted(ctx)
	if err != nil {
		return fleetSettingsLook, err
	}
	f.streams.CopiesSet(want.over.Stream.Replicas)
	state, _, err := f.records.FleetSettingsState(ctx)
	if err != nil {
		return fleetSettingsLook, fmt.Errorf("read how far the fleet's settings have come: %w", err)
	}
	held, err := f.holds(ctx)
	if err != nil || !held {
		f.seen = nil
		f.raises.saw(want, state, false)
		return fleetSettingsLook, err
	}
	onItsWay, state, err := f.bring(ctx, want, state)
	f.raises.saw(want, state, true)
	if err == nil && onItsWay {
		return fleetSettingsStep, nil
	}
	return fleetSettingsLook, err
}

// holds reports whether the duty is this node's, by a claim of now or of the last [fleetSettingsLook].
func (f *fleetSettingsDuty) holds(ctx context.Context) (bool, error) {
	if f.claim == nil || f.seen != nil && time.Since(f.claimed) < fleetSettingsLook {
		return true, nil
	}
	f.claimed = time.Now()
	return f.claim(ctx)
}

// fleetWanted is what the fleet is to have: its record, what that gives, and the same as a file that gives nothing else
// would have it.
type fleetWanted struct {
	record coord.FleetSettings
	given  config.FleetSettings
	over   *config.Bootstrap
}

// wanted reads it.
func (f *fleetSettingsDuty) wanted(ctx context.Context) (fleetWanted, error) {
	set, _, err := f.records.FleetSettings(ctx)
	if err != nil {
		return fleetWanted{}, fmt.Errorf("read what the fleet is to have: %w", err)
	}
	out := fleetWanted{record: set}
	if out.given, err = config.ReadFleetSettings(set.Settings); err != nil {
		return out, err
	}
	out.over, err = out.given.Over(&config.Bootstrap{})
	return out, err
}

// bring has the streams come nearer to want, and keeps how far they have, was being what the record says of it. It
// answers whether anything is on its way, and how far they are.
func (f *fleetSettingsDuty) bring(ctx context.Context, want fleetWanted, was coord.FleetSettingsState) (
	bool, coord.FleetSettingsState, error) {

	asks, cancel := context.WithTimeout(ctx, fleetSettingsPass-fleetSettingsKeep)
	defer cancel()
	now, onItsWay := f.now(), false
	is := coord.FleetSettingsState{Of: want.record.Version, Settings: map[string]coord.FleetSettingState{}, Node: f.node, At: now,
		Version: was.Version}
	streams, err := f.streams.FleetStreams(asks)
	if err != nil {
		is.Settings = unlistedSettings(want, was, now, err)
		kept, unkept := f.keep(ctx, was, is)
		return false, kept, errors.Join(err, unkept)
	}
	f.hearStores(asks, streams, want.over)
	f.take(streams)
	wrote, failed := f.remembers(asks, want)
	if wrote {
		return true, was, nil
	}
	uncounted := f.counts(asks)
	if uncounted == nil {
		uncounted = f.fits(asks, want.over.Stream.Replicas)
	}
	for _, s := range fleetSettingTable() {
		to := s.gives(want.over)
		at := f.stands(s, to)
		before, moves, waits, unanswered := was.Settings[s.path], false, "", uncounted
		if !s.byCopy || uncounted == nil { // Else the next write would wait as long.
			moves, waits, unanswered = f.carry(asks, s, to)
		}
		switch failed = errors.Join(failed, unanswered); {
		case unanswered != nil:
			waits = "the broker gives no answer: " + unanswered.Error()
		case !moves && waits == "":
			waits, at.HoldsMore = f.waitsFor(s, to)
		}
		if to > 0 && at.Done < at.Streams {
			at.Waits = coord.FitText(waits, coord.MaxFleetSettingWaitsBytes)
			at.Since = before.Since
			if was.Of != want.record.Version || at.Done > before.Done || before.Since.IsZero() || f.latest(s).Sub(before.Since) >= fleetSettingsQuiet {
				at.Since = now
			}
		}
		f.say(ctx, s, to, before, at)
		is.Settings[s.path], onItsWay = at, onItsWay || moves
	}
	is, err = f.keep(ctx, was, is)
	return onItsWay, is, errors.Join(failed, err)
}

// keep has the record say is, where it doesn't by was.
func (f *fleetSettingsDuty) keep(ctx context.Context, was, is coord.FleetSettingsState) (coord.FleetSettingsState, error) {
	same, err := saysTheSame(was, is)
	if same || err != nil {
		return was, err
	}
	kept, ok, err := f.records.SetFleetSettingsState(ctx, is)
	switch {
	case err != nil:
		return is, fmt.Errorf("keep how far the fleet's settings have come: %w", err)
	case ok:
		return kept, nil
	}
	return is, nil
}

// unlistedSettings is how far the settings are where the broker doesn't say which streams there are: as far as was says, and of a change
// that came since nobody knows any stream to have it.
func unlistedSettings(want fleetWanted, was coord.FleetSettingsState, now time.Time, why error) map[string]coord.FleetSettingState {
	out := map[string]coord.FleetSettingState{}
	for _, s := range fleetSettingTable() {
		at := was.Settings[s.path]
		switch asked := s.gives(want.over) > 0; {
		case !asked:
			at.Since, at.Waits = time.Time{}, ""
		case was.Of != want.record.Version:
			at.Streams, at.Done, at.Since = max(at.Streams, 1), 0, now
			fallthrough
		case at.Done < at.Streams:
			at.Waits = coord.FitText("the broker doesn't say which streams there are: "+why.Error(), coord.MaxFleetSettingWaitsBytes)
		}
		out[s.path] = at
	}
	return out
}

// hearStores asks the broker's servers what each holds, where the fleet is to have anything or a copy is being made: A SERVER
// MAY REFUSE A CHANGE THAT THE STREAM'S LEADER HAS, and one that was away when it came may do so once it is back.
func (f *fleetSettingsDuty) hearStores(ctx context.Context, streams []jetstream.FleetStream, want *config.Bootstrap) {
	f.said, f.unsaid, f.resting = nil, nil, nil
	if slices.ContainsFunc(fleetSettingTable(), func(s fleetSetting) bool { return s.gives(want) > 0 }) ||
		slices.ContainsFunc(streams, func(s jetstream.FleetStream) bool { return s.Moving || s.Filling() }) {
		f.said, f.unsaid = f.ask(ctx, streams, want.Stream.Replicas)
	}
}

// take is what the holder knows of the streams from now on. One that doesn't answer is as it last was: a server that
// restarts takes nothing back of what the fleet has come to.
func (f *fleetSettingsDuty) take(streams []jetstream.FleetStream) {
	was := f.seen
	f.seen = make(map[string]seenStream, len(streams))
	for _, s := range streams {
		last := was[s.Name]
		if s.Unread != nil {
			last.Name, last.Events, last.Unread = s.Name, s.Events, s.Unread
			f.seen[s.Name] = last
			continue
		}
		is := seenStream{FleetStream: s, read: true, own: last.own, wrote: last.wrote}
		if f.unsaid == nil { // Else nobody can tell that a copy lacks nothing.
			is.full, is.lacking = f.said.copiesOf(s)
			is.own = f.said.own(s, last.own)
		}
		if is.since(last, f.now()); s.Refilling {
			if is.marked = last.marked; is.marked.IsZero() {
				is.marked = f.now()
			}
		}
		f.seen[s.Name] = is
	}
}

// fleetSettingsAuthor is who set the fleet to what its streams had ([fleetSettingsDuty.remembers]), by the name that people read.
var fleetSettingsAuthor = iam.Actor{Name: "Crewlet", Kind: iam.ActorSystem}

// remembers sets the fleet to as many copies as its streams had, where one of them has lost a server for good and nobody ever said how
// many there are to be, and reports whether the next look has another record to go by.
//
// WHAT NOBODY SETS STAYS AS IT IS, and the streams are about to ask for less ([fleetSettingsDuty.fits]): nothing else would say then what
// they are to come back to.
func (f *fleetSettingsDuty) remembers(ctx context.Context, want fleetWanted) (bool, error) {
	had, short := 0, false
	for _, stream := range f.seen {
		had, short = max(had, stream.Copies), short || stream.short()
	}
	if !short || want.over.Stream.Replicas > 0 {
		return false, nil
	}
	change, err := want.given.Change(map[string]any{"stream": map[string]any{"replicas": had}})
	if err != nil {
		return false, err
	}
	set := want.record
	if set.Settings, err = change.Is.Text(); err != nil {
		return false, err
	}
	set.By, set.ByKind, set.OperatorID, set.At = fleetSettingsAuthor.Name, fleetSettingsAuthor.Kind, "", f.now()
	_, ok, err := f.records.SetFleetSettings(ctx, set)
	switch {
	case err != nil:
		return false, fmt.Errorf("set the fleet to the %d copies that its streams had: %w", had, err)
	case ok:
		log.WarnContext(ctx, "fleet_copies_remembered", "setting", fleetCopies, "is", had,
			"detail", "a server is gone for good, and the streams go on with as many copies as there are others until there is one more")
		f.audit(ctx, types.FleetSettingsChanged{ActorName: set.By, ActorKind: string(set.ByKind), Outcome: types.AuditApplied,
			Settings: []types.FleetSettingMove{{Name: fleetCopies, After: strconv.Itoa(had)}}})
	}
	return true, nil
}

// counts has each stream count for as many copies as hold all of it by now ([jsprovision.WholeCopies]), whoever asked for
// them, and whether or not anybody still does.
func (f *fleetSettingsDuty) counts(ctx context.Context) error {
	full := func(s seenStream) int { return min(s.full, s.Copies) }
	return f.settle(ctx, func(s seenStream) bool { return full(s) > s.Sure }, func(ctx context.Context, s *seenStream) error {
		if err := f.streams.SetStreamSure(ctx, s.Name, full(*s), s.left(f.now())); err != nil {
			return err
		}
		s.Sure, s.nearer, s.came = full(*s), f.now(), true
		return nil
	})
}

// fits has each stream ask for no more copies than it has servers, once the fleet is set to a number that it comes back to.
//
// ONE THAT ASKS FOR MORE TAKES NO NEW READER: the broker keeps what a reader has read in as many copies, and refuses it. So it would be
// after a server is gone for good, until the broker counts another one, which takes five minutes at least and may be never. NOTHING IS
// LOST BY IT: the same servers have the stream, and as many of them have to confirm a write. A node that goes by more copies
// ([CopiesRestedOn]) couldn't start again, though, so the streams stay as they are for it. A SERVER THAT JOINS BETWEEN THE LOOK AND THE WRITE is
// given a copy at once, and then this takes one off, so it goes by what any copy does that is taken back ([brokerMembers.keeps]).
func (f *fleetSettingsDuty) fits(ctx context.Context, set int) (err error) {
	fewest := math.MaxInt
	for _, stream := range f.seen {
		if stream.short() {
			fewest = min(fewest, stream.Placed)
		}
	}
	if set == 0 || fewest == math.MaxInt {
		return nil
	}
	if f.resting, _, err = f.rests(ctx, fewest); err != nil || f.resting != nil {
		return err
	}
	return f.settle(ctx, func(s seenStream) bool { return s.short() && f.unfit(s) == "" }, func(ctx context.Context, s *seenStream) error {
		if err := f.streams.SetStreamCopies(ctx, s.Name, s.Placed, s.left(f.now())); err != nil {
			return err
		}
		log.InfoContext(ctx, "fleet_stream_fitted", "stream", s.Name, "was", s.Copies, "is", s.Placed)
		s.Copies, s.Sure, s.Moving, s.nearer = s.Placed, min(s.Sure, s.Placed), true, f.now()
		return nil
	})
}

// unfit is why stream, which is short of a server, can't ask for as many copies as it has servers yet, "" where it can.
func (f *fleetSettingsDuty) unfit(stream seenStream) string {
	switch {
	case f.unsaid == nil:
		return f.said.keeps(stream.FleetStream, "", true)
	case len(stream.Unheard) == 0:
		return ""
	}
	return unheard(f.unsaid)
}

// settle has write change each stream that is due, which then says what the stream has. One that the broker refuses to change is passed
// over, and the first write that nobody answered ends it: the next one would wait as long.
func (f *fleetSettingsDuty) settle(ctx context.Context, due func(seenStream) bool, write func(context.Context, *seenStream) error) error {
	for _, name := range slices.Sorted(maps.Keys(f.seen)) {
		stream := f.seen[name]
		if stream.Unread != nil || !due(stream) || f.said.refuses(stream.FleetStream, false, "") != "" {
			continue
		}
		switch err := f.within(ctx, func(ctx context.Context) error { return write(ctx, &stream) }); {
		case err == nil:
			f.seen[name] = stream
		case errors.Is(err, jetstream.ErrNotFull) || errors.Is(err, jetstream.ErrCopyTakenAnew) || brokerRefuses(err) != "":
		default:
			return err
		}
	}
	return nil
}

// latest is when a stream whose copies are still being made was last seen to come nearer to having them, zero for a setting that
// has none made.
func (f *fleetSettingsDuty) latest(s fleetSetting) (at time.Time) {
	for _, stream := range f.seen {
		if s.byCopy && (stream.Moving || stream.Filling()) && stream.came && stream.nearer.After(at) {
			at = stream.nearer
		}
	}
	return at
}

// held is what stream has of s, by its leader's word and by that of each of its servers.
func (s fleetSetting) held(stream seenStream) []int64 {
	held := []int64{s.has(stream)}
	if s.own == nil {
		return held
	}
	for _, server := range slices.Sorted(maps.Keys(stream.own)) {
		if own := stream.own[server]; own.open {
			held = append(held, s.own(own.Copy))
		}
	}
	return held
}

// met reports whether the stream has to of s, on each of its servers that runs, and is to keep it. One that the broker only brings
// to other members has all of its copies meanwhile.
func (s fleetSetting) met(stream seenStream, to int64) bool {
	return stream.read && s.asks(stream) == to && len(stream.closed()) == 0 &&
		!slices.ContainsFunc(s.held(stream), func(is int64) bool { return is != to })
}

// stands is how far the streams are from having to of s, 0 for what nobody asked for.
func (f *fleetSettingsDuty) stands(s fleetSetting, to int64) coord.FleetSettingState {
	var at coord.FleetSettingState
	var values []int64
	for _, stream := range f.seen {
		if !s.about(stream) {
			continue
		}
		at.Streams++
		if stream.read {
			values = append(values, s.held(stream)...)
		}
	}
	if len(values) == 0 {
		return at
	}
	is := slices.Min(values)
	if to > 0 {
		is = slices.MaxFunc(values, func(a, b int64) int { return cmp.Compare(max(a-to, to-a), max(b-to, to-b)) })
	} else {
		to = is
	}
	at.Is, _ = json.Marshal(s.spells(is)) // A number, which has no way to fail.
	for _, stream := range f.seen {
		if s.about(stream) && s.met(stream, to) {
			at.Done++
		}
	}
	return at
}

// carry writes what is due of s, and answers whether anything is on its way to have it, and what the broker refuses. It
// stops at the first write that nobody answered: the next one would wait as long.
func (f *fleetSettingsDuty) carry(ctx context.Context, s fleetSetting, to int64) (onItsWay bool, refused string, _ error) {
	due, busy := f.due(s, to)
	why := map[string]string{}
	for _, stream := range due {
		if hinders := f.hinders(s, stream, to); hinders != "" {
			why[stream.Name] = hinders
			continue
		}
		err := f.within(ctx, func(ctx context.Context) error { return s.set(ctx, f.streams, stream.Name, to, stream.left(f.now())) })
		switch {
		case err == nil:
			log.InfoContext(ctx, "fleet_setting_written", "setting", s.path, "stream", stream.Name,
				"was", s.said(s.asks(stream)), "is", s.said(to))
			busy, stream.wrote = true, f.now()
			switch {
			case s.byCopy:
				stream.Moving, stream.nearer, stream.came = true, stream.wrote, true
			case s.most != nil && uint64(to) > stream.MaxBytes: // What a smaller one leaves free is there once each server says so.
				f.said.grown(stream.FleetStream, to)
			}
			if f.seen[stream.Name] = stream; s.byCopy {
				return true, "", nil
			}
		case errors.Is(err, jetstream.ErrCopyTakenAnew):
			busy = true
		case brokerRefuses(err) != "":
			why[stream.Name] = brokerRefuses(err)
		default:
			return busy, "", err
		}
	}
	return busy, cantKeep(why, s.said(to)), nil
}

// cantKeep says which streams can't keep what is asked of them, by why each can't, "" for none.
func cantKeep(why map[string]string, asked string) string {
	names := slices.Sorted(maps.Keys(why))
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf("%s can't keep %s: %s", words.AndMore(names, 1), asked, why[names[0]])
}

// hinders is why stream can't have to of s yet by what the broker's servers hold, "" where nothing keeps it from that. Where none
// of them says, copies that were only asked for are taken back all the same, by the word of the stream's leader that it hears each server.
func (f *fleetSettingsDuty) hinders(s fleetSetting, stream seenStream, to int64) string {
	switch {
	case f.unsaid == nil:
		return s.hinders(f.said, stream.FleetStream, to)
	case s.byCopy && to <= s.asks(stream) && !givesUp(stream.FleetStream, int(to)) && len(stream.Unheard) == 0:
		return ""
	}
	return unheard(f.unsaid)
}

// unheard is that nobody can tell what the broker's servers hold, and why, "" where they said.
func unheard(why error) string {
	if why == nil {
		return ""
	}
	return "the broker's servers don't say what they hold: " + why.Error()
}

// within gives write its time.
func (f *fleetSettingsDuty) within(ctx context.Context, write func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, fleetSettingsWrite)
	defer cancel()
	return write(ctx)
}

// due is the streams that are to be written now for each to have to of s, in that order, and whether one is on its way
// already, by what it last answered: the election that a change of its copies may bring takes nothing back.
//
// ONE WHOSE COPIES ARE BEING MADE IS WRITTEN TO AT ONCE, whatever else is on its way: the broker takes another number at
// any time, and what somebody took back would else have to be made first.
func (f *fleetSettingsDuty) due(s fleetSetting, to int64) (due []seenStream, busy bool) {
	if to == 0 {
		return nil, false
	}
	for _, name := range slices.Sorted(maps.Keys(f.seen)) {
		stream := f.seen[name]
		if !s.about(stream) {
			continue
		}
		if s.byCopy {
			busy = busy || stream.onItsWay(f.now())
		}
		if stream.Unread == nil && (s.asks(stream) != to || f.again(s, stream, to)) && !s.overfull(stream, to) {
			due = append(due, stream)
		}
	}
	if !s.byCopy {
		return due, false
	}
	if busy {
		due = slices.DeleteFunc(due, func(stream seenStream) bool { return !stream.Moving && !stream.Filling() })
	}
	slices.SortStableFunc(due, func(a, b seenStream) int { return cmp.Compare(a.Bytes, b.Bytes) })
	return due, busy
}

// again is whether to is to be written to stream once more, which has it by its leader's word: one of its servers refused it for its
// own copy, and takes it once it can. ONCE A MINUTE is enough for that, and one that is only slow has it by then.
func (f *fleetSettingsDuty) again(s fleetSetting, stream seenStream, to int64) bool {
	return s.own != nil && f.now().Sub(stream.wrote) >= fleetSettingsQuiet &&
		slices.ContainsFunc(s.held(stream), func(is int64) bool { return is != to })
}

// waitsFor is what a stream that isn't there yet waits for, "" for none: the broker refused nothing, and nothing is on its
// way. holdsMore is whether all it waits for is to hold less.
func (f *fleetSettingsDuty) waitsFor(s fleetSetting, to int64) (waits string, holdsMore bool) {
	if to == 0 {
		return "", false
	}
	var silent, short, full []string
	owed, refused, unfit, placed := map[string]int{}, map[string]string{}, map[string]string{}, 0
	type lackingOn struct {
		streams []string
		help    string
	}
	lacking := map[string]map[string]lackingOn{} // By why, on each server.
	lacks := func(on lackingCopy, stream string) {
		if lacking[on.why] == nil {
			lacking[on.why] = map[string]lackingOn{}
		}
		lacking[on.why][on.node] = lackingOn{streams: append(lacking[on.why][on.node].streams, stream), help: on.help}
	}
	for _, name := range slices.Sorted(maps.Keys(f.seen)) {
		stream := f.seen[name]
		switch {
		case !s.about(stream) || s.met(stream, to):
			continue
		case stream.Unread != nil:
			silent = append(silent, name)
			continue
		}
		overfull := s.overfull(stream, to)
		if overfull {
			full = append(full, name)
		}
		if why := s.hinders(f.said, stream.FleetStream, to); why != "" {
			refused[name] = why
		}
		for _, on := range stream.lacking {
			if s.byCopy || on.why == copyClosed {
				lacks(on, name)
			}
		}
		switch {
		case s.byCopy:
			for _, member := range stream.Away {
				owed[member]++
			}
			if stream.Placed < stream.Copies {
				short = append(short, name)
			}
			if stream.short() && f.unfit(stream) != "" {
				unfit[name], placed = f.unfit(stream), cmp.Or(placed, stream.Placed)
			}
		case !overfull:
			for server, own := range stream.own {
				if own.open && s.own(own.Copy) != to {
					lacks(lackingCopy{node: server, why: copyApart}, name)
				}
			}
		}
	}
	if len(silent) > 0 {
		return words.AndMore(silent, 1) + " can't be read: " + oneOr(silent, "its", "their") + " servers may be away", false
	}
	first := func(why string) string {
		of := slices.Sorted(maps.Keys(lacking[why]))
		if len(of) == 0 {
			return ""
		}
		on := lacking[why][of[0]]
		says := fmt.Sprintf("%s %s %s", of[0], why, words.AndMore(on.streams, 1))
		if on.help != "" {
			says += ": " + on.help
		}
		return says
	}
	if gone := cmp.Or(first(copyStopped), first(copyClosed)); gone != "" {
		return gone, false
	}
	if away := slices.Sorted(maps.Keys(owed)); len(away) > 0 {
		return fmt.Sprintf("%s is away, and gets its %s once it is back", away[0], words.Count(owed[away[0]], "copy", "copies")), false
	}
	unplaced := ""
	if len(short) > 0 {
		unplaced = "the broker has found no server for every copy of " + words.AndMore(short, 1)
		if f.resting != nil {
			unplaced += ", and " + f.resting.need()
		}
	}
	waits = cmp.Or(first(copyBehind), cantKeep(unfit, words.Count(placed, "copy", "copies")), unplaced, first(copyUnsaid), cantKeep(refused, s.said(to)), unheard(f.unsaid), first(copyApart))
	if waits != "" || len(full) == 0 {
		return waits, false
	}
	return fmt.Sprintf("%s holds too much, and comes down to that once it holds less than %s", words.AndMore(full, 1),
		objstore.SizeAbout(int64(s.most(to)))), true
}

// say logs what changed between two looks: what the setting waits for, and that every stream has it.
func (f *fleetSettingsDuty) say(ctx context.Context, s fleetSetting, to int64, was, is coord.FleetSettingState) {
	switch met := func(at coord.FleetSettingState) bool { return at.Done == at.Streams }; {
	case is.Waits != "" && is.Waits != was.Waits:
		level := slog.LevelWarn
		if is.HoldsMore {
			level = slog.LevelInfo
		}
		log.Log(ctx, level, "fleet_setting_waits", "setting", s.path, "wanted", s.said(to), "streams", is.Streams,
			"have_it", is.Done, "waits", is.Waits)
	case to > 0 && met(is) && !was.Since.IsZero():
		log.InfoContext(ctx, "fleet_setting_met", "setting", s.path, "is", s.said(to), "streams", is.Streams)
	}
}

// brokerRefuses is why the broker takes no such write, "" where err doesn't say that it refused one.
func brokerRefuses(err error) string {
	var said *natsjs.APIError
	switch {
	case !errors.As(err, &said) || jsprovision.Leaderless(err):
		return ""
	case jsprovision.Unplaceable(err):
		return "too few of the broker's servers run or have the room (" + said.Description + ")"
	case errors.Is(err, jetstream.ErrInsufficientStorage):
		return "the broker may store less than its streams could then take together: " + moreRoom
	case jsprovision.NoApplicableLimit(err):
		return "the broker's account has no limit for so many copies (" + said.Description + ")"
	}
	return said.Description
}

// saysTheSame reports whether two states differ in nothing but who wrote them, and when.
func saysTheSame(a, b coord.FleetSettingsState) (bool, error) {
	was, err := json.Marshal(a.Settings)
	if err != nil {
		return false, err
	}
	is, err := json.Marshal(b.Settings)
	return a.Of == b.Of && string(was) == string(is), err
}
