package try

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/notify"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/words"
)

// Delivery is one delivery of the app's, as somebody recorded it.
type Delivery struct {
	Raw []byte

	// Of is the module or the product that it is for, empty where one alone takes deliveries.
	Of string

	// Accounts are HANDLE=ID, the account that each agent has at the app. A second one of an
	// agent is what its account goes by there, as a mention has it.
	Accounts []string

	// To is the agent whose own address it came to, empty for the company's.
	To  string
	Set []string // NAME=VALUE

	// Program is what looks up the rest of an event that the module's program has to, nil for
	// nothing.
	Program *Program
}

// Show writes what the engine makes of r. Its error is one of the file, the arguments or
// the recording, and says what to change.
func (r Delivery) Show(ctx context.Context, w io.Writer, d *module.Definition) error {
	d, err := listening(d, r.Of)
	if err != nil {
		return err
	}
	hook := d.Webhook
	set, err := Read(d, r.Set)
	if err != nil {
		return err
	}
	agents, order, err := accounts(r.Accounts)
	if err != nil {
		return err
	}
	switch _, known := agents[r.To]; {
	case !hook.Has(module.AddressOf(r.To)) && r.To == "":
		return fmt.Errorf("%s sends to an address of each agent and to none of the company's: say whose it came to with -to HANDLE", d.Title)
	case !hook.Has(module.AddressOf(r.To)):
		return fmt.Errorf("-to %s: %s has no address for each agent, only the company's", r.To, d.Title)
	case r.To != "" && !known:
		agents[r.To], order = notify.Account{}, append(order, r.To)
	}
	recorded, get, err := deliveryOf(r.Raw)
	if err != nil {
		return fmt.Errorf("the recorded delivery: %w", err)
	}
	doc := recorded.Bare(hook.Proof)
	if !get {
		if doc, err = recorded.Doc(hook.Proof); err != nil {
			return fmt.Errorf("the recorded delivery: %w", err)
		}
	}
	proven := proof(hook, recorded, r.To)
	if shown := handshake(w, hook, doc, proven, r.To); shown {
		return nil
	}
	if get {
		return errors.New("the recorded delivery is no POST and answers to none of webhook.handshakes, so a node answers it as an address there is not")
	}
	event, ok := deliver.Find(hook, doc)
	if !ok {
		fmt.Fprintf(w, "%s\n\nIt is none of webhook.events, so it wakes nobody.\n\n%s\n", proven, unshownDelivery(d))
		return nil
	}
	var up looked
	if hook.Events[event].Fetch != "" {
		if r.Program == nil {
			return fmt.Errorf("it is webhook.events[%d], %q, of which the module's program looks up the rest, so its file can't say "+
				"whom it wakes: build the program, record what the app answers it, and name the folder with -answers DIR. "+
				"Or run it with %s", event, hook.Events[event].Did, Kit)
		}
		if up, err = set.lookUp(ctx, r.Program, event, recorded); err != nil {
			return err
		}
		doc.Fetched = up.fetched
	} else if r.Program != nil {
		return fmt.Errorf("it is webhook.events[%d], %q, of which the program looks nothing up: leave -answers out", event, hook.Events[event].Did)
	}
	c, err := newCompany(d, set, agents, order, up)
	if err != nil {
		return err
	}
	return c.show(ctx, w, event, doc, recorded, proven, r.To)
}

// looked is what the module's program made of an event that leaves something out.
type looked struct {
	fetched any
	refused string
	player  *player
}

// lookUp has the program look up what the event leaves out, as a node does.
func (s *Settings) lookUp(ctx context.Context, of *Program, event int, d deliver.Delivery) (looked, error) {
	caller, err := s.caller()
	if err != nil {
		return looked{}, err
	}
	asker, p, err := s.asker(of, caller, "")
	if err != nil {
		return looked{}, err
	}
	fetched, err := asker.Fetch(ctx, event, d)
	if wrong := p.wrong(err); wrong != nil {
		return looked{}, wrong
	}
	if no, refused := errors.AsType[*ask.Refused](err); refused {
		return looked{refused: no.Said, player: p}, nil
	}
	return looked{fetched: fetched, player: p}, err
}

// write says what was looked up, and how that went.
func (l looked) write(w io.Writer, set *Settings) {
	if l.player == nil {
		return
	}
	l.player.writeAsked(w)
	if l.refused != "" {
		fmt.Fprintf(w, "It refuses, so the event goes by what the delivery says: %s\n", l.refused)
	}
	set.writeUntold(w)
	fmt.Fprintln(w)
}

func unshownDelivery(d *module.Definition) string {
	return "Not shown: whether " + at(d) + " sends it like this today, and whether the address gets it."
}

// listening is the definition that takes the delivery: d or one of its products, by its name
// where several do. ONE IS NEVER TAKEN FOR ANOTHER, whose proof and events are not its own.
func listening(d *module.Definition, name string) (*module.Definition, error) {
	var of []*module.Definition
	var has []string
	for _, one := range append([]*module.Definition{d}, d.Products...) {
		if one.Webhook != nil {
			of, has = append(of, one), append(has, one.Name)
		}
	}
	i := slices.Index(has, name)
	switch {
	case len(of) == 0:
		return nil, fmt.Errorf("%s has no webhook, so nothing is delivered to it", d.Title)
	case name == "" && len(of) == 1:
		return of[0], nil
	case name == "":
		return nil, fmt.Errorf("%s has several that take deliveries: name %s before -delivery", d.Title, words.Or(said(has)))
	case i < 0:
		return nil, fmt.Errorf("%s has nothing called %s that takes deliveries. It has %s", d.Title, name, words.And(said(has)))
	}
	return of[i], nil
}

func accounts(given []string) (map[string]notify.Account, []string, error) {
	out, order := map[string]notify.Account{}, []string(nil)
	for _, one := range given {
		handle, id, ok := strings.Cut(one, "=")
		if !ok || handle == "" || id == "" || org.Slugify(handle) != handle {
			return nil, nil, fmt.Errorf("-account %s: write it as HANDLE=ID, an agent's handle and its account's id at the app, such as ada=u-81", one)
		}
		had, known := out[handle]
		if !known {
			order = append(order, handle)
		}
		out[handle] = notify.Account{IDs: append(had.IDs, id), Name: id}
	}
	return out, order, nil
}

// proof is what can be said of whose delivery it is: no, or that only the secret can say.
// NEVER A YES, since nothing here has a secret.
func proof(hook *module.Webhook, d deliver.Delivery, to string) string {
	signed, err := deliver.Fault(hook.Proof, d)
	if err != nil {
		return "Proven: no, " + strings.TrimPrefix(err.Error(), deliver.ErrUnproven.Error()+": ") +
			".\nA node refuses it. This is what it makes of one that is proven:"
	}
	said := fmt.Sprintf("Proven: can't be told without %s. %s is there.", hook.Proof.Secret[module.AddressOf(to)], where(hook.Proof))
	if !signed.At.IsZero() {
		said += fmt.Sprintf(" It says that it was signed at %s, and a node takes it for %s from then.",
			signed.At.UTC().Format(time.RFC3339), lasting(signed.Within))
	}
	return said
}

func lasting(d time.Duration) string {
	if d%time.Minute != 0 {
		return words.Count(int(d/time.Second), "second", "seconds")
	}
	return words.Count(int(d/time.Minute), "minute", "minutes")
}

// where is the name of what proves a delivery, and never its value.
func where(p module.Proof) string {
	switch {
	case p.Query != "":
		return "The query value " + p.Query
	case p.Kind == module.ProofStandard:
		return "webhook-signature"
	}
	return p.Header
}

// handshake writes the answer to a delivery that only tries the address, and reports
// whether it is one.
func handshake(w io.Writer, hook *module.Webhook, doc module.Doc, proven, to string) bool {
	none := func(string) bool { return false }
	reply, unsigned := deliver.Handshake(hook, doc, false, none)
	answers := "The node answers"
	if !unsigned {
		answers = "Once that is told, the node answers"
		var ok bool
		if reply, ok = deliver.Handshake(hook, doc, true, none); !ok {
			return false
		}
	}
	if unsigned {
		proven = "Proven: not asked, since webhook.handshakes says that this one is answered unsigned."
	}
	value := reply.Value
	if reply.Keep != "" {
		value = "the secret it brings, which is kept as " + half(to) + "." + reply.Keep + " where none is held yet"
	}
	how := `as JSON under "` + reply.Key + `"`
	switch {
	case reply.Header != "":
		how = "in the header " + reply.Header
	case reply.Text:
		how = "as text"
	}
	fmt.Fprintf(w, "A handshake: it tries the address, and wakes nobody.\n%s\n%s %s: %s\n", proven, answers, how, value)
	return true
}

// half is whose secret a handshake at that address brings.
func half(to string) string {
	if to == "" {
		return "company"
	}
	return "agent"
}

// company is one of the agents that an author names, and nobody else.
type company struct {
	d       *module.Definition
	set     *Settings
	reg     *notify.Registry
	parser  notify.Parser
	prompts notify.Prompts
	order   []string
	of      map[string]notify.Account
	up      looked
}

func newCompany(d *module.Definition, set *Settings, agents map[string]notify.Account, order []string, up looked) (*company, error) {
	o := &org.Organization{Name: "try", PeopleApps: map[string]org.PeopleApp{
		d.Name: {Title: d.Title, IgnoreCase: d.People != nil && d.People.IgnoreCase}}}
	for _, handle := range order {
		o.Roles = append(o.Roles, &org.Role{Name: handle, DeclaredHandle: handle})
	}
	o.Normalize()
	fleet := coordmemory.NewFleet()
	parser, prompt, err := notify.NewModule(notify.ModuleOptions{
		Connection: d.Name, Definition: d, Setting: set.text, Follows: fleet, Counter: fleet, Claims: fleet, Org: o,
		Fetch: func(context.Context, int, deliver.Delivery) (any, string, error) {
			return up.fetched, up.refused, nil
		},
	})
	if err != nil {
		return nil, err
	}
	c := &company{d: d, set: set, reg: notify.NewRegistry(o, func(string) (string, bool) { return "", false }), parser: parser,
		prompts: notify.NewPrompts(prompt), order: order, of: agents, up: up}
	c.reg.SetAccounts(notify.Accounts{d.Name: agents})
	return c, nil
}

func (c *company) show(ctx context.Context, w io.Writer, event int, doc module.Doc, recorded deliver.Delivery, proven, to string) error {
	reading, _ := deliver.Read(c.d.Webhook, doc)
	agents, _ := c.reg.AgentsOn(c.d.Name)
	knows := deliver.Company{Agents: agents, Addressee: to,
		Account: func(id string) string { return c.reg.AccountID(c.d.Name, id) },
		Setting: func(place string) (string, bool) {
			v, ok, err := c.set.text(ctx, place)
			return v, ok && err == nil
		}}
	wakes := reading.Wakes(knows)
	routed, err := c.parser.Parse(ctx, kept(recorded, c.d, to), c.reg)
	if err != nil {
		return err
	}

	id := cmp.Or(reading.ID, "none, so its bytes tell it from a repeat")
	fmt.Fprintf(w, "webhook.events[%d]: %s\n  id %s\n", event, reading.Event.Did, id)
	for _, f := range []struct{ name, value string }{
		{"about", reading.About}, {"by", reading.By}, {"title", reading.Title}, {"link", reading.Link}, {"writer", reading.Writer},
	} {
		if f.value != "" {
			fmt.Fprintf(w, "  %s %s\n", f.name, f.value)
		}
	}
	if !reading.At.IsZero() {
		fmt.Fprintf(w, "  at %s\n", reading.At.UTC().Format(time.RFC3339))
	}
	fmt.Fprintf(w, "%s\n\n", proven)
	c.up.write(w, c.set)

	var message string
	woken := map[string]bool{}
	for _, r := range routed {
		i := slices.IndexFunc(wakes, func(w deliver.Wake) bool { return w.Handle == r.To.Handle })
		party, ok := c.reg.ByHandle(r.To.Handle)
		if !ok || i < 0 {
			return fmt.Errorf("%s is woken and is none of the agents that were given", r.To.Handle) // Never, while both ask [deliver].
		}
		woken[r.To.Handle] = true
		if may, reason := notify.Deliverable(c.prompts, c.reg, r.Inbound, party); !may {
			why := string(reason)
			if reason == notify.ReasonSelfAction {
				why = fmt.Sprintf("account %s acted, which is %s, and the event has no tell_author", reading.By, party.Handle)
			}
			fmt.Fprintf(w, "Doesn't wake %s: %s\n", party.Handle, why)
			continue
		}
		why := ""
		if wakes[i].Because != "" {
			why = fmt.Sprintf(": %q", wakes[i].Because)
		}
		fmt.Fprintf(w, "Wakes %s%s, since %s\n", party.Handle, why, c.since(wakes[i], reading, knows, party.Handle))
		if message == "" {
			message = c.message(r, party)
		}
	}
	for _, handle := range c.order {
		if !woken[handle] {
			fmt.Fprintf(w, "Doesn't wake %s: %s\n", handle, c.whyNot(handle, to))
		}
	}
	if len(c.order) == 0 {
		fmt.Fprintln(w, "Wakes nobody, since no agent was given: add -account HANDLE=ID for each")
	}
	for _, line := range beyond(reading, knows) {
		fmt.Fprintln(w, line)
	}
	named := unnamed(reading, knows)
	for _, place := range named {
		fmt.Fprintf(w, "Nobody is woken by {%s}, which has no value here: add -set %s=HANDLE\n", place, place)
	}
	for _, place := range c.set.lacking() {
		if !slices.Contains(named, place) {
			fmt.Fprintf(w, "%s has no value here: add -set %s=VALUE\n", place, place)
		}
	}
	if message != "" {
		fmt.Fprintf(w, "\nThe agent reads:\n%s\n", message)
	}
	fmt.Fprintf(w, "\n%s\n", unshownDelivery(c.d))
	if c.up.player != nil {
		c.up.player.writeFiles(w)
	}
	return nil
}

// message is what an agent is woken with, written out as [notify.Service] does.
func (c *company) message(r notify.Routed, to notify.Party) string {
	r.Metadata[notify.RecipientField], r.Fence = to.Handle, provenance.NewBoundary()
	return notify.Render(c.prompts.For(r.Source), r.Inbound, c.reg)
}

// kept is the delivery as a node queues it once it is proven.
func kept(d deliver.Delivery, of *module.Definition, to string) types.RawWebhook {
	public := d.Public(of.Webhook.Proof)
	out := types.RawWebhook{BodyRaw: d.Body, Headers: map[string]string{}, Query: map[string]string{}, Handle: to}
	for name, values := range public.Header {
		out.Headers[name] = strings.Join(values, ", ")
	}
	for name := range public.Query {
		out.Query[name] = public.Query.Get(name)
	}
	return out
}

// since is where the delivery names an agent, or what names it instead.
func (c *company) since(w deliver.Wake, r deliver.Reading, knows deliver.Company, handle string) string {
	a := r.Event.For[w.Entry]
	account := words.Or(said(c.of[handle].IDs))
	switch {
	case !a.Account.IsZero():
		for _, id := range r.Found(a, knows) {
			if slices.ContainsFunc(c.of[handle].IDs, func(has string) bool { return knows.Account(has) == id }) {
				return fmt.Sprintf("account %s is at %s", id, a.Account)
			}
		}
		return fmt.Sprintf("account %s is at %s", account, a.Account)
	case !a.Mention.IsZero():
		i := slices.IndexFunc(knows.Agents, func(g deliver.Agent) bool { return g.Handle == handle })
		return fmt.Sprintf("%s is mentioned at %s", words.Or(said(deliver.MentionsOf(a.As, knows.Agents[max(i, 0)], knows.Setting))), a.Mention)
	case !a.Agent.IsZero():
		return a.Agent.String() + " names " + handle
	case a.Addressee:
		return "it came to the address of " + handle
	}
	return "the file says so"
}

func (c *company) whyNot(handle, to string) string {
	if to != "" && to != handle {
		return "it came to the address of " + to
	}
	if ids := c.of[handle].IDs; len(ids) > 0 {
		return "the event's `for` finds " + words.Or(said(ids)) + " nowhere in it"
	}
	return "the event's `for` doesn't name " + handle + ", and no account of " + handle + " was given"
}

// unnamed are the settings that name an agent it wakes, and that nobody gave.
func unnamed(r deliver.Reading, knows deliver.Company) []string {
	var out []string
	for _, a := range r.Event.For {
		if a.Agent.IsZero() {
			continue
		}
		for _, place := range a.Agent.Places() {
			if _, ok := knows.Setting(place); !ok && !slices.Contains(out, place) {
				out = append(out, place)
			}
		}
	}
	return out
}

// beyond is whom it wakes in a company by what only a company has: who leads what, and who
// took part before.
func beyond(r deliver.Reading, knows deliver.Company) []string {
	var out []string
	for _, a := range r.Event.For {
		switch found := words.And(said(r.Found(a, knows))); {
		case !a.Project.IsZero() && found != "":
			out = append(out, fmt.Sprintf("In a company it may wake whoever leads the project %s, at %s", found, a.Project))
		case !a.Space.IsZero() && found != "":
			out = append(out, fmt.Sprintf("In a company it may wake whoever leads the page space %s, at %s", found, a.Space))
		case a.Followers:
			out = append(out, "In a company it wakes the agents that are in this conversation already")
		}
	}
	return out
}
