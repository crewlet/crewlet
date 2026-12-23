package pushduty

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/personpush"
	"github.com/crewlet/crewlet/internal/pushdevice"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/webpush"
	"github.com/crewlet/crewlet/internal/words"
)

const (
	// keptFor is how long a push service keeps a message for a device it cannot
	// reach: a phone switched off on Friday evening is told on Monday morning.
	keptFor = 72 * time.Hour

	// mostNamed is how many things a message about several names, and
	// maxNamedBytes how much of each title: a phone shows some four lines.
	mostNamed     = 3
	maxNamedBytes = 120

	day = 24 * time.Hour
)

// batch is what one device is told at a look, in the order it goes.
type batch struct {
	to       pushdevice.To
	messages []sending
}

// sending is one message to one device, and what it tells.
type sending struct {
	group  personpush.Group
	things []*thing

	says webpush.Notification
}

// outgoing is what each device is told at look l: the groups in the order they
// matter, each one's things one by one or, past [mostSingles], together.
func (p *person) outgoing(l look) []batch {
	var out []batch
	for _, to := range l.devices {
		b := batch{to: to}
		if !l.hold {
			for _, group := range personpush.Groups() {
				b.messages = append(b.messages, p.ofGroup(to, group, l.at)...)
			}
		}
		if ends, due := p.ending(to, l); due {
			b.messages = append(b.messages, ends)
		}
		if len(b.messages) > 0 {
			out = append(out, b)
		}
	}
	p.settle(sourceDevice, l.at)
	return out
}

// ofGroup is what a device is told of one group's things, within how many
// messages of it the device may still take.
func (p *person) ofGroup(to pushdevice.To, group personpush.Group, at time.Time) []sending {
	var owed []*thing
	for _, of := range p.things {
		for _, t := range of {
			// ONLY WHAT THIS LOOK SAW WAIT: one whose source did not answer may
			// have been settled since.
			if t.item.Group == group && t.left[to.ID] && t.look.Equal(at) {
				owed = append(owed, t)
			}
		}
	}
	room := p.room(sentTo{to.ID, group}, at)
	if len(owed) == 0 || room <= 0 {
		return nil
	}
	slices.SortFunc(owed, func(a, b *thing) int {
		return cmp.Or(a.came.Compare(b.came), cmp.Compare(a.item.Key(), b.item.Key()))
	})
	if len(owed) > min(room, mostSingles) {
		return []sending{{group: group, things: owed, says: together(group, owed)}}
	}
	var out []sending
	for _, t := range owed {
		out = append(out, sending{group: group, things: []*thing{t}, says: alone(t)})
	}
	return out
}

// alone is one thing as its own notification, which takes the place of what the
// device still shows of it.
func alone(t *thing) webpush.Notification {
	return webpush.Notification{Title: t.item.Title, Body: t.item.Text, Open: t.item.Open,
		Tag: string(t.item.Source) + ":" + t.entry, Again: true, At: t.item.At}
}

// together is several things of a group, oldest first, as one notification that
// names the newest of them.
func together(group personpush.Group, things []*thing) webpush.Notification {
	n := len(things)
	says := webpush.Notification{Open: "#/inbox", Tag: "group:" + string(group), Again: true}
	switch group {
	case personpush.GroupNeedsYou:
		says.Title = words.Count(n, "thing needs you", "things need you")
	case personpush.GroupMessages:
		says.Title = "New messages in " + words.Count(n, "place", "places")
		if !slices.ContainsFunc(things, func(t *thing) bool { return t.item.Source != personpush.SourceChat }) {
			// THE INBOX SHOWS NONE OF THE CHAT'S.
			says.Open = "#/chatlet"
		}
	default:
		says.Title = words.Count(n, "thing finished", "things finished")
	}
	var lines []string
	for i := n - 1; i >= 0 && len(lines) < mostNamed; i-- {
		lines = append(lines, textcut.Within(things[i].item.Title, maxNamedBytes))
	}
	if more := n - len(lines); more > 0 {
		lines = append(lines, fmt.Sprintf("and %d more", more))
	}
	says.Body = strings.Join(lines, "\n")
	return says
}

// ending is a device's own warning that its messages are about to end, due once
// its browser has not opened the dashboard for [warnUnseen]: somebody who reads
// them off a locked phone and answers on a laptop never opens it there, and
// would be told nothing more without a word.
func (p *person) ending(to pushdevice.To, l look) (sending, bool) {
	due := to.SeenAt.Add(warnUnseen)
	if due.After(l.at) {
		return sending{}, false
	}
	// COUNTED WHEN IT IS TOLD, which a do-not-disturb may put off by days.
	unseen, most := l.at.Sub(to.SeenAt)/day, pushdevice.MaxUnseen/day
	t := p.sight(personpush.Item{Source: sourceDevice, ID: to.ID, At: due,
		Title: "Notifications here are about to end",
		Text: fmt.Sprintf("This browser hasn't opened Crewlet for %d days, and after %d they stop. "+
			"Open it to keep them on.", unseen, most),
		Open: "#/inbox"}, l.at)
	if l.hold || p.known(t) {
		return sending{}, false
	}
	return sending{things: []*thing{t}, says: alone(t)}, true
}

// encode is what m says as its push service carries it, for a dashboard served
// at external.
func (m sending) encode(external string) (webpush.Message, error) {
	says := m.says
	says.Open = external + "/dashboard" + says.Open
	payload, err := says.Encode()
	if err != nil {
		return webpush.Message{}, err
	}
	return webpush.Message{Payload: payload, TTL: keptFor, About: says.Tag}, nil
}
