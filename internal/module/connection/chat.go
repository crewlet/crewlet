package connection

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
)

var log = logging.Get("module.connection")

// Chat is a connection to an app that people talk on, whether or not the company named it as
// its chat: the engine shows there that an agent works
// ([notify.StatusPoster]), and reads there what was said before ([notify.ThreadReader]).
//
// NOTHING OF IT FAILS A TURN. What goes wrong costs the indicator, or a look back, which
// the agent is then told to take itself.
type Chat struct {
	of   *Connection
	with ChatOptions
}

var (
	_ notify.StatusPoster = (*Chat)(nil)
	_ notify.ThreadReader = (*Chat)(nil)
)

// Messages are how links to the messages of an app that people talk on are drawn
// ([module.Chat.Forms]), and none for any other. WHERE THEY ARE MAY BE WHAT THE APP SAID TO AN
// AGENT, and two agents may be in two workspaces: each place counts once.
func (c *Connection) Messages(read Lookup) (base string, forms []module.Form) {
	if c.Module.Jobs.Chat == nil {
		return "", nil
	}
	for _, agent := range slices.Sorted(maps.Keys(c.agents())) {
		at, own := c.Module.Jobs.Chat.Forms(c.values(read, agent))
		base = cmp.Or(base, at)
		for _, form := range own {
			if !slices.Contains(forms, form) {
				forms = append(forms, form)
			}
		}
	}
	return base, forms
}

// ChatOptions is what a [Chat] sends and reads with.
type ChatOptions struct {
	Sender *call.Caller
	Asker  *ask.Asker // nil for a module without a program

	// Agents is who each agent of the company's is at the connection, and false until this
	// node has read it.
	Agents func() ([]deliver.Agent, bool)

	// Email says that the company has email, by which people outside it give its agents work.
	Email bool
}

// NewChat is the chat that c is a connection to, whose module does that job
// ([module.Jobs]).
func NewChat(c *Connection, with ChatOptions) *Chat { return &Chat{of: c, with: with} }

// Of is the connection.
func (c *Chat) Of() *Connection { return c.of }

func (c *Chat) job() *module.Chat { return c.of.Module.Jobs.Chat }

// Shows reports whether the app shows that an agent works.
func (c *Chat) Shows() bool { return c.job().Status != nil }

// Reads reports whether the program hands over what was said in a thread.
func (c *Chat) Reads() bool { return c.job().Thread }

// StatusBackend is what the connection's events say they came by ([notify.TransportField]).
func (c *Chat) StatusBackend() string { return c.of.Name }

// ThreadBackend is the same.
func (c *Chat) ThreadBackend() string { return c.of.Name }

// SupportsStatusText implements [notify.StatusPoster].
func (c *Chat) SupportsStatusText() bool { return c.job().Status.Words() }

// StatusRefresh implements [notify.StatusPoster].
func (c *Chat) StatusRefresh() time.Duration { return c.job().Status.Every }

// AddressRule is the one of every module's events: the file says who waits for an answer.
func (c *Chat) AddressRule() notify.AddressRule { return notify.ModuleAddress() }

// SetStatus implements [notify.StatusPoster].
func (c *Chat) SetStatus(ctx context.Context, post notify.StatusPost) bool {
	return c.send(ctx, &c.job().Status.Set, post.Handle, module.StatusArgs(post.Channel, post.Thread, post.Text))
}

// ClearStatus implements [notify.StatusPoster]. Where the file has no request for it, the
// app takes the indicator away by itself.
func (c *Chat) ClearStatus(ctx context.Context, handle, channel, thread string) bool {
	r := c.job().Status.Clear
	return r == nil || c.send(ctx, r, handle, module.StatusArgs(channel, thread, ""))
}

func (c *Chat) send(ctx context.Context, r *module.Request, agent string, args map[string]any) bool {
	_, err := c.with.Sender.Send(ctx, r, call.For{Agent: agent, Args: args})
	if err != nil {
		log.DebugContext(ctx, "module_status_unsent", "connection", c.of.Name, "handle", agent, "error", err)
	}
	return err == nil
}

// ReadThread implements [notify.ThreadReader], as the agent that was woken in the thread.
//
// WHAT ANOTHER OF THE COMPANY'S AGENTS WROTE THERE SAYS NOTHING OF WHOM FOR, in a company with
// email ([notify.Message.WorkingForUntold]): an outsider's words may be in it, which the app doesn't know.
func (c *Chat) ReadThread(ctx context.Context, handle, channel, root string) (notify.Transcript, bool) {
	own, another, known := c.accounts(handle)
	if !known {
		// UNREAD, or the agent would be shown its own words as somebody else's.
		return notify.Transcript{}, false
	}
	answer, err := c.with.Asker.ChatThread(ctx, handle, channel, root)
	if err != nil {
		log.DebugContext(ctx, "module_thread_unread", "connection", c.of.Name, "handle", handle, "error", err)
		return notify.Transcript{}, false
	}
	// THE MESSAGE THAT THE OTHERS ARE UNDER COMES FIRST, and keeps its place where the app
	// has it no longer: it is what the thread is about ([notify.ThreadReader]).
	first := notify.Message{}
	var rest []notify.Message
	for _, m := range answer.Messages {
		said := notify.Message{ID: m.ID, SenderID: m.By, SenderName: m.Name, Text: body(m), Own: own(m.By),
			WorkingForUntold: c.with.Email && another(m.By)}
		switch {
		case m.ID == root:
			first = said
		case said.Text != "":
			rest = append(rest, said)
		}
	}
	out := notify.Transcript{Older: answer.Older, StoppedShort: answer.Short}
	if first.ID != "" || len(rest) > 0 {
		out.Messages = append([]notify.Message{first}, rest...)
	}
	return out, true
}

// accounts tells by which of the accounts in a thread the agent wrote itself, and by which another of
// the company's agents did. It is false until this node has read who it is there.
func (c *Chat) accounts(handle string) (own, another func(account string) bool, known bool) {
	agents, read := c.with.Agents()
	i := slices.IndexFunc(agents, func(a deliver.Agent) bool { return a.Handle == handle })
	if !read || i < 0 || len(agents[i].IDs) == 0 {
		return nil, nil, false
	}
	people := c.of.Module.KnowsPeople()
	as := org.PeopleApp{IgnoreCase: people != nil && people.IgnoreCase}
	own = func(account string) bool { return slices.Contains(agents[i].IDs, as.Fold(account)) }
	another = func(account string) bool {
		return !own(account) && slices.ContainsFunc(agents, func(a deliver.Agent) bool {
			return slices.Contains(a.IDs, as.Fold(account))
		})
	}
	return own, another, true
}

// body is what m says, with the files that came with it by their names: a turn cannot open
// them here, and has to know that they are there.
func body(m ask.ChatMessage) string {
	if len(m.Files) == 0 {
		return m.Text
	}
	files := "(shared file: " + strings.Join(m.Files, ", ") + ")"
	if strings.TrimSpace(m.Text) == "" {
		return files
	}
	return m.Text + " " + files
}
