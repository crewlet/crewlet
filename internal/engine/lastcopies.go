package engine

import (
	"context"
	"maps"
	"slices"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/shortcopy"
	"github.com/crewlet/crewlet/internal/words"
)

// A COPY THAT THE NODE NO LONGER WRITES IS WRITTEN AGAIN ONLY FROM ITS NEXT START ON, which can cut it down
// to what the other members hold. So while one of them may be the last whole one, nothing goes that starts
// the node again by itself: no restart, no change of its settings, and no way back from one, as far as that
// is known. A STOP GOES, and says so: nothing starts the node after it but somebody who was told, and its
// store can be copied before, to be read afterwards.

// LastCopies is a node that isn't started again by itself, since its broker no longer writes some of its
// copies and those may be the last whole ones ([shortcopy.Last]).
type LastCopies struct {
	Node string `json:"node"`
	// Streams is how many streams it is said of: of those that are known to be the last ones alone,
	// where there is any.
	Streams int `json:"streams"`
	// Lacking is the members whose copies of them are known to lack messages, and Untold those of whose
	// it can't be told: none where the node's own are known to be the last ones. Down and New are those of
	// Untold that can still be told of: once they are started, and once they have been up for longer.
	Lacking []string `json:"lacking,omitempty"`
	Untold  []string `json:"untold,omitempty"`
	Down    []string `json:"down,omitempty"`
	New     []string `json:"new,omitempty"`
	// StoreDir is where the node keeps them.
	StoreDir string `json:"store_dir,omitempty"`

	// compared is how the others' compared as this was found, nil where they aren't at hand.
	compared *shortcopy.Others
}

// lastCopies is what is said of last, nil for none.
func (e *Engine) lastCopies(last []shortcopy.Last) *LastCopies {
	if len(last) == 0 {
		return nil
	}
	if known := slices.DeleteFunc(slices.Clone(last), func(l shortcopy.Last) bool { return len(l.Untold) > 0 }); len(known) > 0 {
		last = known
	}
	among := func(of func(shortcopy.Last) []string) []string {
		members := map[string]bool{}
		for _, l := range last {
			for _, member := range of(l) {
				members[member] = true
			}
		}
		return slices.Sorted(maps.Keys(members))
	}
	dir := ""
	if e.boot != nil {
		dir = e.boot.Stream.StoreDir
	}
	return &LastCopies{Node: e.id, Streams: len(last), StoreDir: dir,
		Lacking: among(func(l shortcopy.Last) []string { return l.Lacking }),
		Untold:  among(func(l shortcopy.Last) []string { return l.Untold }),
		Down:    among(func(l shortcopy.Last) []string { return l.Down }),
		New:     among(func(l shortcopy.Last) []string { return l.New })}
}

// Known is whether they are known to be the last whole ones.
func (l *LastCopies) Known() bool { return len(l.Untold) == 0 }

func (l *LastCopies) Error() string { return "engine: " + l.Why() }

// Why is what keeps the node, in a sentence's words.
func (l *LastCopies) Why() string {
	said := l.Node + " no longer writes its " + l.copies() + ", and " + l.are()
	if l.Known() {
		return said + ": " + l.those(l.Lacking) + " " + oneOf(l.Streams*len(l.Lacking), "lacks", "lack") + " messages"
	}
	return said + ": whether " + l.those(l.Untold) + " " + oneOf(l.Streams*len(l.Untold), "holds", "hold") + " as much can't be told"
}

// copies is what it is said of, and are what those are.
func (l *LastCopies) copies() string { return copiesSaid(l.Streams) }

func (l *LastCopies) are() string {
	return lastSaid(coord.LastCopies{Streams: l.Streams, Known: l.Known()})
}

// those is the copies on members beside this node's.
func (l *LastCopies) those(members []string) string {
	return oneOf(l.Streams*len(members), "the one on ", "those on ") + words.AndMore(members, namesSaid)
}

func oneOf(n int, one, more string) string {
	if n == 1 {
		return one
	}
	return more
}

func copiesSaid(streams int) string {
	return oneOf(streams, "copy", "copies") + " of " + words.Count(streams, "stream", "streams")
}

func lastSaid(l coord.LastCopies) string {
	if l.Known {
		return oneOf(l.Streams, "it is the last whole one", "they are the last whole ones")
	}
	return oneOf(l.Streams, "it may be the last whole one", "they may be the last whole ones")
}

// Restarts is what comes of a restart, which what makes, as a sentence that follows [LastCopies.Why].
func (l *LastCopies) Restarts(what string) string {
	return what + " would start " + oneOf(l.Streams, "it", "them") + " again at once"
}

// Risk is why nobody is to have the node go by force past something else that holds it.
func (l *LastCopies) Risk() string {
	return "it no longer writes its " + l.copies() + ", and " + l.are()
}

// Hint is what to do about it.
//
// WHERE THE START OF A MEMBER THAT IS DOWN CAN TELL, THAT IS THE WHOLE OF IT, for it may show that nothing is
// lost. One whose own copy that start may cut down isn't named. The store is copied where no wait tells more,
// and for reading alone (docs/guides/deployment.md, The old blocks).
func (l *LastCopies) Hint() string {
	if waits := l.Waits(); waits != "" {
		return waits
	}
	return "what only " + l.Node + " holds can be lost as soon as it starts again. To be able to read it afterwards, stop " +
		l.Node + " and copy " + l.Store() + " before you start it. If the stop is refused, stop it where it runs"
}

// HintForChange is Hint for one who wanted to change the node's settings.
func (l *LastCopies) HintForChange() string {
	if waits := l.Waits(); waits != "" {
		return waits
	}
	return "stop " + l.Node + ", copy " + l.Store() + ", to be able to read afterwards what only it holds, start it, and " +
		"make the change then"
}

// Waits is what can still tell whether a copy elsewhere holds as much, and empty where nothing can.
func (l *LastCopies) Waits() string {
	switch {
	case len(l.Down) > 0:
		return "start " + words.AndMore(l.Down, namesSaid) + " and ask again once " + oneOr(l.Down, "it is", "they are") + " up"
	case len(l.New) > 0:
		return "ask again once " + words.AndMore(l.New, namesSaid) + oneOr(l.New, " has", " have") + " been up for two minutes"
	}
	return ""
}

// Store is the folder to copy.
func (l *LastCopies) Store() string {
	if l.StoreDir == "" {
		return "its stream.store_dir"
	}
	return "its stream.store_dir (" + l.StoreDir + ")"
}

// noted is l as the record of the nodes away has it.
func (l *LastCopies) noted() coord.LastCopies {
	if l == nil {
		return coord.LastCopies{}
	}
	return coord.LastCopies{Streams: l.Streams, Known: l.Known()}
}

// lastCopiesWarning is what whoever starts n's node has to know of its copies, in a sentence's words, and
// nothing where there is nothing to.
func lastCopiesWarning(n coord.NodeAway) string {
	if n.LastCopies.Streams == 0 {
		return ""
	}
	said := "it no longer writes its " + copiesSaid(n.LastCopies.Streams) + ", and " + lastSaid(n.LastCopies)
	if n.Reason != coord.AwayStop {
		return said + ". What only this node held can be lost with this start"
	}
	return said + ". What only this node holds can be lost as soon as it starts. To be able to read it afterwards, copy its " +
		"stream.store_dir before you start it"
}

// stopLeaves is what whoever starts this node after a stop has to know, told in the log as well where that
// isn't what was said before.
func (e *Engine) stopLeaves(ctx context.Context, before coord.LastCopies) coord.LastCopies {
	last := e.askLastCopies(ctx)
	if last != nil && last.noted() != before {
		log.WarnContext(ctx, "node_stop_leaves_last_copies", "node", e.id, "streams", last.Streams, "known", last.Known(),
			"detail", last.Why(), "hint", "what only this node holds can be lost as soon as it starts. To be able to read it "+
				"afterwards, copy "+last.Store()+" while it is stopped")
	}
	return last.noted()
}

// lastCopiesHeard is the broker's own last whole copies by what it heard of the others so far, declared here
// by its caller and satisfied by the JetStream queue ([jetstream.Queue.LastCopies]).
type lastCopiesHeard interface{ LastCopies() []shortcopy.Last }

// askLastCopies is [Engine.lastCopies] as the others answer now, nil where every copy here is written, and
// by what they said before where they can't be asked.
func (e *Engine) askLastCopies(ctx context.Context) *LastCopies {
	if !e.unwritten().any() {
		return nil
	}
	if b, ok := e.backends.Queue.(copyComparer); ok {
		if others, err := b.OthersLack(ctx); err == nil {
			last := e.lastCopies(others.Last)
			if last != nil {
				last.compared = &others
			}
			return last
		}
	}
	return e.heardLastCopies()
}

// heardLastCopies is askLastCopies with nobody asked.
func (e *Engine) heardLastCopies() *LastCopies {
	if b, ok := e.backends.Queue.(lastCopiesHeard); ok {
		return e.lastCopies(b.LastCopies())
	}
	return nil
}
