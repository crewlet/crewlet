package module

import (
	"net/url"
	"slices"
	"time"
)

// Chat is how the app is the chat that people and the company's agents talk in. Where a
// message stands there is its event's to say ([Event.Chat]).
type Chat struct {
	// Status shows that an agent works on an answer, nil for an app that shows nothing.
	Status *ChatStatus

	// Thread is that the program hands over what was said in a thread, which an agent is
	// shown beside the message that woke it.
	Thread bool

	// Messages is the address of a message's page, by its `{message}` as the address has it
	// and the `{channel}` that it is in. Only links are drawn by it.
	Messages Template
}

// The places of a message's address.
const (
	placeRoom    = "channel"
	placeMessage = "message"
)

// Forms are how links to the messages are drawn, and base is what all their addresses begin
// with, as an agent's own values have it. None for a file without their address, or before
// the values that it names are there. NOBODY WRITES A MESSAGE BY A NAME, so one is called by
// where it is.
func (c *Chat) Forms(values Values) (base string, forms []Form) {
	base, forms = pageForms(c.Messages, values, "")
	u, err := url.Parse(base)
	if len(forms) == 0 || err != nil {
		return "", nil
	}
	forms[0].Shown = "Message in " + u.Host
	return base, forms
}

// ChatStatus is what the app shows while an agent works on an answer: requests of the
// agent's own, for the channel and the thread that the answer goes to.
type ChatStatus struct {
	// Set raises it, and is sent again after each Every for as long as the agent works.
	Every time.Duration
	Set   Request

	// Clear takes it away, and is nil for an app that does so by itself: when the answer
	// is there, or after a while.
	Clear *Request
}

// The places of a status's requests, beside the agent's own.
const (
	placeChannel = "args.channel"
	placeThread  = "args.thread"
	placeWords   = "args.text"
)

// StatusArgs is what stands in them: the channel and the thread that the answer goes to,
// and what the agent is doing, in words.
func StatusArgs(channel, thread, text string) map[string]any {
	return map[string]any{"channel": channel, "thread": thread, "text": text}
}

// Words reports whether it shows words, and not only that somebody is at work.
func (s *ChatStatus) Words() bool { return slices.Contains(s.Set.Places(), placeWords) }

// ChatPlace is where in the chat a message stands.
//
// THE ENGINE MAKES THE CONVERSATION OF IT ([deliver.Place]), and the file writes no
// [Event.About] beside it: a thread is one, begun by the message that it is under; but a
// direct message's whole channel is one, and so is every channel of an app that has no
// threads.
//
// WHAT STANDS THERE IS ITS WRITER'S WORDS. A run at work on the conversation is handed them
// as such, where it is told of any other event as something that happened; and of an edit
// too, whose text is [Event.Whole].
type ChatPlace struct {
	Channel Value

	// Message is the id that the app's own requests name it by, a reply under it included.
	Message Value

	// Thread is the id of the message that it is a reply under, and zero for an app that
	// has no threads.
	Thread Value

	// Direct says that only those it is written to can read it.
	Direct bool
}

// The bounds of [ChatStatus.Every]. No app shows a status for less than some seconds, and
// one that is sent every five minutes tells nobody that the work goes on.
const (
	minStatusEvery = 3 * time.Second
	maxStatusEvery = 5 * time.Minute
)

func (a at) chat() *Chat {
	c := &Chat{}
	a.object(keys{
		"status": func(v at) { c.Status = v.chatStatus() },
		"messages": func(v at) {
			c.Messages = v.ownPage("message", spot{half: agentHalf, brought: true}, placeMessage, placeRoom)
		},
		"thread": func(v at) {
			v.object(keys{"by": func(v at) { oneOf(v, Bys) }}, "by")
			v.asks()
			// WHOSE EACH MESSAGE IS decides what the agent is told that it said itself.
			v.r.accounts = append(v.r.accounts, v)
			v.r.threads = append(v.r.threads, v)
			c.Thread = true
		},
	})
	a.r.chat = a
	return c
}

func (a at) chatStatus() *ChatStatus {
	s := &ChatStatus{}
	places := []string{placeChannel, placeThread}
	a.object(keys{
		"every": func(v at) { s.Every = v.span(minStatusEvery, maxStatusEvery) },
		"set":   func(v at) { s.Set = v.statusRequest(append(slices.Clone(places), placeWords)) },
		"clear": func(v at) {
			r := v.statusRequest(places)
			s.Clear = &r
		},
	}, "every", "set")
	return s
}

// statusRequest is one of a status's requests, with these places in it.
func (a at) statusRequest(own []string) Request {
	var r Request
	a.object(a.requestKeys(&r, spot{half: agentHalf, own: own}))
	a.request(&r, agentHalf)
	if slices.Contains(r.Places(), placeThread) {
		a.r.threads = append(a.r.threads, a)
	}
	return r
}

func (a at) chatPlace() *ChatPlace {
	p := &ChatPlace{}
	a.object(keys{
		"channel": func(v at) { p.Channel = v.value() },
		"message": func(v at) { p.Message = v.value() },
		"thread":  func(v at) { p.Thread = v.value() },
		"direct":  func(v at) { p.Direct = v.flag() },
	}, "channel", "message")
	a.r.messages = append(a.r.messages, a)
	return p
}

// settleChat holds the job to the events that say where a message stands, and those to it.
func (r *reader) settleChat(d *Definition) {
	if d.Jobs.Chat == nil {
		for _, a := range r.messages {
			a.fail("says where a message stands in a chat, and the module is none: add jobs.chat")
		}
		return
	}
	if len(r.messages) == 0 {
		r.chat.fail("is a chat, and no event is a message there: add chat to those of webhook.events that are, " +
			"which says where each stands")
		return
	}
	if slices.ContainsFunc(d.Webhook.Events, func(e Event) bool { return e.Chat != nil && !e.Chat.Thread.IsZero() }) {
		return
	}
	for _, a := range r.threads {
		a.fail("is about a thread, and no event says which one its message is in: add thread to the chat of those that do")
	}
}
