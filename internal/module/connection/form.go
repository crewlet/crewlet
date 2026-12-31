package connection

import (
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/vendortext"
	"github.com/crewlet/crewlet/internal/words"
)

// ModuleField is the hidden field that says which module a connection is of, and
// BaseField and ProductField, in its place for a module's product, say the connection it
// rests on and which product it is of. The form writes them with every save, so what asks
// the company nothing is connected too. No setting can have such a name, which holds a dot.
const (
	ModuleField  = "connection.module"
	BaseField    = "connection.base"
	ProductField = "connection.product"
)

// RedirectField is the row that says where the vendor sends people back to who signed in
// there, which an app they sign in as has to know. Named as [ModuleField] is.
const RedirectField = "connection.redirect"

// kinds is the box each kind of setting is asked in.
var kinds = map[module.SettingKind]setup.Kind{
	module.SettingText: setup.KindText, module.SettingSecret: setup.KindSecret, module.SettingURL: setup.KindURL,
	module.SettingEmail: setup.KindEmail, module.SettingChoice: setup.KindChoice,
	module.SettingToggle: setup.KindToggle, module.SettingAgent: setup.KindHandle, module.SettingList: setup.KindText,
}

// OnField is the hidden field of an agent's form that turns the agent on: who
// gives it what it signs in with means it to be. Named as [ModuleField] is.
const OnField = "connection.enabled"

// Requirements is what the module asks of agent, or of the company where none
// is named, with what is answered now. read may be nil, which says nothing of
// whether a variable is set.
func (c *Connection) Requirements(agent string, read Lookup) []setup.Requirement {
	out := c.hidden(agent)
	party, half := c.party(agent)
	answers := c.saved
	if agent != "" {
		answers = c.agents()[agent].answers
	}
	wording := c.wording(agent, read)
	checked := c.checked(agent)
	tests := c.tested(agent, checked)
	for i := range party.Settings {
		s := &party.Settings[i]
		if s.Run != nil {
			out = append(out, c.toRun(s, provedWith(s, checked, tests), wording, read))
		}
		r := setup.Requirement{
			Field: s.Name, Label: s.Label, Kind: kinds[s.Kind], ConfigPath: c.path("settings", s.Name),
			Connect: !s.Optional || s.None != "" || c.Module.RunsFrom(s), Required: !s.Optional && s.Default == "" && s.Kind != module.SettingToggle,
			Default: s.Default, Example: s.Example, Hint: wording(s.Hint), More: wording(s.More),
			Judge: func(value string) string { return c.judge(party, s, value) },
		}
		if s.Kind == module.SettingToggle {
			// A form opens a switch with no default as on.
			r.Default = strconv.FormatBool(s.Default == "true")
		}
		if s.None != "" {
			// The company's agents follow it, as whoever serves the form knows them.
			r.Default, r.Choices = module.NoAgent, []setup.Choice{{Value: module.NoAgent, Label: s.None}}
		}
		if s.Units != "" {
			held, not := s.OfUnits(c.unitsName)
			r.Hint, r.Required = unitsHint(s, held, not), r.Required && held == nil
		}
		if s.Shape != nil {
			r.Format = s.Shape.Says
			if s.Kind != module.SettingList { // a list's shape is each line's
				r.Pattern = s.Shape.InBrowser()
			}
		}
		if s.Run != nil {
			r.PrintedBy = s.Run.Key
		}
		if s.Only != nil {
			r.AskedWhen = &setup.Gate{Field: s.Only.Setting, In: s.Only.Is}
		}
		if r.Required {
			r.Blocks = integration.FindingCredentialMissing
			if s.Run != nil {
				r.Blocks = integration.FindingApprovalRequired
			}
		}
		for _, o := range s.Options {
			choice := setup.Choice{Value: o.Value, Label: o.Label, Hint: o.Note, With: map[string]string{}}
			for _, w := range o.With {
				choice.With[w.Name] = w.Value
			}
			r.Choices = append(r.Choices, choice)
		}
		switch {
		case s.Kind == module.SettingList:
			r.Shape = setup.ShapeLines
		case c.signs(half + s.Name):
			r.Shape = setup.ShapePEM
		}
		answer := answers[s.Name]
		if s.Kind == module.SettingSecret {
			r.SecretName = c.SecretName(s.Name, agent)
			if agent == "" {
				r.SentTo = c.addresses()
			}
			if agent != "" {
				// NOTHING IN THE DOCUMENT SAYS IT IS THERE, so the store does.
				r.SealedOnly, answer = true, nil
				if read != nil {
					if _, there := c.stored(read, agent, half+s.Name); there {
						answer = "${" + r.SecretName + "}"
					}
				}
			}
			r.CheckNote = "Nothing proves it before it is used."
			if c.proves(half + s.Name) {
				r.CheckNote = c.Module.Title + " proves it with the first event it sends."
			}
		}
		r.Present, r.Resolved, r.Stored = held(s, answer, read)
		testable(&r, checked, tests)
		if party.Spent(s.Name) {
			r.CheckNote = "It works once, so a test would use it up. Crewlet tries it when you save."
		}
		if agent == "" {
			id, secret := c.asApp(s.Name)
			if id {
				out = append(out, setup.Requirement{
					Field: RedirectField, Label: "Redirect URI", Kind: setup.KindRedirect, Connect: r.Connect,
					Hint: vendortext.Plain("Add it to the OAuth client that you make at " + c.Module.Title + "."),
				})
			}
			if secret && !r.Checkable {
				r.CheckNote = "Signing in proves it."
			}
		}
		out = append(out, r)
	}
	if k := c.Module.SignIn(); agent == "" && k != nil {
		// THE ENGINE HOLDS IT, and no form does: whether somebody signed in is what a
		// look finds, so it keeps nothing else here waiting ([setup.Kind.AtVendor]).
		r := setup.Requirement{
			Field: k.Name, Label: k.Label, Kind: setup.KindConsent, Connect: !k.SignIn.Optional,
			Required: !k.SignIn.Optional, Hint: wording(k.SignIn.Hint),
		}
		if read != nil {
			if first, _ := c.beforeSignIn(read); first != "" {
				r.Before = first + " first"
			}
		}
		out = append(out, r)
	}
	return out
}

// addresses are the company's settings that name a host the module's requests go to. A program
// may send any of the company's credentials to each of them, so none is told apart here.
func (c *Connection) addresses() []string {
	var out []string
	for _, s := range c.Module.Company.Settings {
		if s.Kind == module.SettingURL && c.goesTo("company."+s.Name) {
			out = append(out, s.Name)
		}
	}
	return out
}

// goesTo reports whether the module's requests go to a host that place names.
func (c *Connection) goesTo(place string) bool {
	return slices.ContainsFunc(c.Module.Hosts, func(h module.Host) bool { return slices.Contains(h.Places(), place) })
}

// KeysAt is the handle of each agent with a secret of its own stored here that goes to the
// address in a setting of at's, sorted. at is c itself or the connection that c rests on. One
// that is turned off is among them, since what it had is ended at that address.
func (c *Connection) KeysAt(at *Connection, setting string, read Lookup) []string {
	place := "company." + setting
	if at.Name != c.Name {
		place = "base." + setting
	}
	if !c.goesTo(place) {
		return nil
	}
	var secrets []string
	for _, s := range (vendor{c}).forAgents().Settings {
		if s.Kind == module.SettingSecret {
			secrets = append(secrets, s.Name)
		}
	}
	for _, k := range (vendor{c}).forAgents().Keeps {
		if k.Secret && k.Stored() {
			secrets = append(secrets, k.Name)
		}
	}
	var out []string
	for handle := range c.agents() {
		if slices.ContainsFunc(secrets, func(name string) bool {
			held, _ := read(c.SecretName(name, handle))
			return held != ""
		}) {
			out = append(out, handle)
		}
	}
	slices.Sort(out)
	return out
}

// unitsHint says what a list is while it is empty ([module.Setting.Units]): held, and which
// of the units' names are not among it.
func unitsHint(s *module.Setting, held []any, not []string) vendortext.Text {
	says := "Left empty: the " + string(s.Units) + "s your units name"
	if len(held) == 0 {
		says += ". None names one yet."
	} else {
		all := make([]string, len(held))
		for i := range held {
			all[i], _ = held[i].(string)
		}
		says += " (" + words.AndMore(all, 5) + ")."
	}
	if len(not) > 0 {
		says += " Without " + words.AndMore(not, 5) + ", since it has to be " + s.Shape.Says + "."
	}
	return vendortext.Text{{Text: says}}
}

// keyShapes is how the form's key of a text is made, for each key that may be in one.
var keyShapes = map[module.Make]setup.Shape{
	module.MakeES256: setup.ShapeES256Key, module.MakeAuthority: setup.ShapeCertificateAuthority,
}

// toRun is the row of a text that a person runs: that of the key it carries. THE KEY IS
// MADE AS THE FORM OPENS, before anything is saved, since the text can't be written
// without. It is sealed under the name a pass keeps it by ([Connection.make]), which then
// makes no other. The form has the text drawn ([Connection.Draw]), so none is here. proved
// is what the form says of its proof ([provedWith]).
func (c *Connection) toRun(of *module.Setting, proved string, wording func(vendortext.Text) vendortext.Text, read Lookup) setup.Requirement {
	run := of.Run
	_, keep := c.Module.Find("company." + run.Key)
	r := setup.Requirement{
		Field: run.Key, Label: run.Label, Kind: setup.KindSecret, ConfigPath: c.path("settings", run.Key),
		SecretName: c.SecretName(run.Key, ""), SealedOnly: true, Mintable: true, MintFirst: true, Shape: keyShapes[keep.Make],
		Connect: true, Required: true, Hint: wording(run.Hint), More: wording(run.More),
		CheckNote: proved, Blocks: integration.FindingCredentialMissing,
	}
	if read == nil {
		return r
	}
	if _, there := c.stored(read, "", "company."+run.Key); there {
		r.Present, r.Resolved, r.Stored = setup.Held("${"+r.SecretName+"}", read)
		r.Public = &setup.PublicView{Language: string(run.Language), DrawnFrom: run.From, Live: true}
	}
	return r
}

// provedWith says what shows that the text which answers s did its work: the last line that a
// script printed, and for a text that is only pasted whatever a Test is told that the text
// was not itself written from.
func provedWith(s *module.Setting, checked []*module.Setting, tests []trial) string {
	switch {
	case !slices.ContainsFunc(checked, func(o *module.Setting) bool { return o.Name == s.Name }):
		return "Nothing proves it before it is used."
	case len(tests) == 0:
		return "Crewlet tries it when you save."
	case s.Run.Language.Prints():
		return "It is tested with the last line that the script prints."
	}
	var with []words.Said
	for _, o := range checked {
		told := !o.Optional && o.Kind != module.SettingToggle && !slices.Contains(s.Run.From, o.Name) &&
			slices.ContainsFunc(tests, func(t trial) bool { return t.takes(o) })
		if told || o.Name == s.Name {
			with = append(with, words.Said("the "+(setup.Requirement{Field: o.Name, Label: o.Label}).Noun()))
		}
	}
	return "It is tested with " + words.And(with) + "."
}

// hidden is what a save of the form writes without asking: what the connection is to,
// or that the agent is on there.
func (c *Connection) hidden(agent string) []setup.Requirement {
	if agent != "" {
		r := setup.Requirement{Field: OnField, Label: "On", Kind: setup.KindToggle, ConfigPath: c.path("enabled"),
			Hidden: true, Default: "true"}
		r.Present, r.Resolved, r.Stored = setup.Toggle(c.On(agent))
		return []setup.Requirement{r}
	}
	says := func(field, label, key, value, what string) setup.Requirement {
		r := setup.Requirement{
			Field: field, Label: label, Kind: setup.KindText, ConfigPath: c.path(key),
			Connect: true, Hidden: true, Default: value,
			Judge: func(typed string) string {
				if typed != value {
					return "It has to be " + value + ", " + what + "."
				}
				return ""
			},
		}
		r.Present, r.Resolved = c.Made, &c.Made
		if c.Made {
			r.Stored = value
		}
		return r
	}
	if c.Base != nil {
		return []setup.Requirement{
			says(BaseField, "Rests on", "base", c.Base.Name, "the connection this form's product rests on"),
			says(ProductField, "Product", "product", c.Product, "the product this form is of"),
		}
	}
	return []setup.Requirement{says(ModuleField, "Module", "module", c.Installed, "the module this form is of")}
}

// path is where the document holds a part of the connection.
func (c *Connection) path(of ...string) string {
	return "integrations." + c.Name + "." + strings.Join(of, ".")
}

// held is what the document holds for a setting, as the form shows it.
func held(s *module.Setting, v any, read Lookup) (present bool, resolves *bool, stored string) {
	switch v := v.(type) {
	case bool:
		return setup.Toggle(v)
	case []any:
		var lines []string
		for _, item := range v {
			if line, ok := item.(string); ok {
				lines = append(lines, line)
			}
		}
		return setup.Plain(strings.Join(lines, "\n"))
	case string:
		return setup.Held(v, read)
	}
	if s.Kind == module.SettingToggle {
		return setup.Toggle(s.Default == "true")
	}
	return setup.Plain("")
}

// typed is what a box holds, as the document would.
func typed(s *module.Setting, value string) any {
	switch s.Kind {
	case module.SettingToggle:
		on, _ := strconv.ParseBool(value)
		return on
	case module.SettingList:
		var out []any
		for _, line := range setup.Lines(value) {
			out = append(out, line)
		}
		return out
	default:
		return value
	}
}

// judge is the module's own rule for what is typed for s, which it asks of.
func (c *Connection) judge(of *module.Party, s *module.Setting, value string) string {
	for _, fault := range of.Judge(module.Answered{
		Values: map[string]any{s.Name: typed(s, value)}, Later: envref.Has, Agent: c.HasAgent,
	}) {
		return fault.Says + "."
	}
	return ""
}

// checked is every setting on the form that its check is made with, in order. It is none
// where the check goes out with whoever signs in, which nobody can before the form is saved.
func (c *Connection) checked(agent string) []*module.Setting {
	party, half := c.party(agent)
	needs := c.needs(party.Check)
	if k := c.needsSignIn(); agent == "" && k != nil && needs[half+k.Name] {
		return nil
	}
	var out []*module.Setting
	for i := range party.Settings {
		if s := &party.Settings[i]; needs[half+s.Name] {
			out = append(out, s)
		}
	}
	return out
}

// needs is every setting and kept value a check is made with, as a place names
// it: what its request names, what signs it, and what decides whether one of
// them is asked at all. A program is told every answer and may sign with any, so
// that is all but what only proves a delivery, or who asks somebody to sign in.
func (c *Connection) needs(check *module.Check) map[string]bool {
	needs := map[string]bool{}
	if check == nil {
		return needs
	}
	if check.Asks() {
		half, party := "company.", &c.Module.Company
		if check != party.Check {
			half, party = "agent.", vendor{c}.forAgents()
		}
		for _, s := range party.Settings {
			needs[half+s.Name] = !c.proves(half+s.Name) && !c.onlyAsks(half+s.Name)
		}
		for _, k := range party.Keeps {
			needs[half+k.Name] = true
		}
		return needs
	}
	var add func(places []string)
	request := func(r *module.Request) {
		add(r.Places())
		for i := range c.Module.Auths {
			if c.Module.Auths[i].Name == r.As {
				add(c.Module.Auths[i].Places())
			}
		}
	}
	add = func(places []string) {
		for _, place := range places {
			half, _, _ := strings.Cut(place, ".")
			if half == "base" {
				continue // another form's to ask, and nothing on this one fills it
			}
			half += "."
			switch s, keep := c.Module.Find(place); {
			case s != nil && !needs[half+s.Name]:
				needs[half+s.Name] = true
				if s.Only != nil {
					add([]string{half + s.Only.Setting})
				}
			case keep != nil && !needs[half+keep.Name]:
				needs[half+keep.Name] = true
				if keep.Issued != nil {
					request(&keep.Issued.Request)
				}
			}
		}
	}
	request(&check.Request)
	return needs
}

// trial is one Test of a form: the setting that carries it, and the answer to another
// setting under which it does, nil for always.
type trial struct {
	on   *module.Setting
	when *module.Only
}

// takes reports that s is asked for under an answer that t is the Test under.
func (t trial) takes(s *module.Setting) bool {
	return s.Only == nil || t.when != nil && s.Only.Setting == t.when.Setting &&
		slices.ContainsFunc(t.when.Is, func(answer string) bool { return slices.Contains(s.Only.Is, answer) })
}

// tested is what agent's form has its Test of, or the company's, of the settings
// checked that its check is made with: the last secret, since a person has
// everything typed by then. A secret a choice brings up is not always asked, so it
// has one only where every secret is such, and then each choice's last does, and
// [untold] has the choices that bring up none. A check made with no secret
// is tested with a setting by the same rule, and one that would use up a value nobody
// saved is tested nowhere.
//
// WHAT MAY BE LEFT OUT COMES LAST: a Test waits for its own field, and one that is told of
// an optional field could not be made before that is filled in too.
func (c *Connection) tested(agent string, checked []*module.Setting) []trial {
	party, _ := c.party(agent)
	if c.Module.UsesUp(party.Check) {
		return nil
	}
	needed := slices.DeleteFunc(slices.Clone(checked), func(s *module.Setting) bool {
		return s.Optional || s.Kind == module.SettingToggle
	})
	secrets := func(of []*module.Setting) []*module.Setting {
		return slices.DeleteFunc(slices.Clone(of), func(s *module.Setting) bool { return s.Kind != module.SettingSecret })
	}
	of := checked
	for _, better := range [][]*module.Setting{secrets(needed), needed, secrets(checked)} {
		if len(better) > 0 {
			of = better
			break
		}
	}
	var out []trial
	for _, s := range slices.Backward(of) {
		if s.Only == nil {
			return []trial{{on: s}}
		}
		if !slices.ContainsFunc(out, func(t trial) bool { return reflect.DeepEqual(t.when, s.Only) }) {
			out = append(out, trial{on: s, when: s.Only})
		}
	}
	return append(out, untold(party, needed, out)...)
}

// untold is the Test under each answer that brings up none of those in told, which all rest on
// one setting of party's: on the last of needed that is asked for under it. A name that is
// typed wrong is found out there too, with no secret to press it beside.
func untold(party *module.Party, needed []*module.Setting, told []trial) []trial {
	if len(told) == 0 || slices.ContainsFunc(told, func(t trial) bool { return t.when.Setting != told[0].when.Setting }) {
		return nil
	}
	by := slices.IndexFunc(party.Settings, func(s module.Setting) bool { return s.Name == told[0].when.Setting })
	if by < 0 {
		return nil
	}
	var out []trial
	for _, answer := range party.Settings[by].Answers() {
		if slices.ContainsFunc(told, func(t trial) bool { return slices.Contains(t.when.Is, answer) }) {
			continue
		}
		under := trial{when: &module.Only{Setting: told[0].when.Setting, Is: []string{answer}}}
		for _, s := range slices.Backward(needed) {
			if !under.takes(s) {
				continue
			}
			if at := slices.IndexFunc(out, func(t trial) bool { return t.on == s }); at >= 0 {
				out[at].when.Is = append(out[at].when.Is, answer)
			} else {
				under.on = s
				out = append(out, under)
			}
			break
		}
	}
	return out
}

// testable puts the check's Test on r where tests has it, with what else has to be
// typed first and, where r is asked for under more than the Test's answers, which those
// are. It says of another secret of the check what it is tested with. A form without a
// Test is tried by the pass after its save.
func testable(r *setup.Requirement, checked []*module.Setting, tests []trial) {
	i := slices.IndexFunc(checked, func(s *module.Setting) bool { return s.Name == r.Field })
	if i < 0 {
		return
	}
	if len(tests) == 0 && r.Kind == setup.KindSecret {
		r.CheckNote = "Crewlet tries it when you save."
	}
	for _, t := range tests {
		if t.on != checked[i] {
			if t.when != nil && !reflect.DeepEqual(t.when, checked[i].Only) {
				continue
			}
			if r.Kind == setup.KindSecret {
				r.CheckNote = "It is tested with the " + (setup.Requirement{Field: t.on.Name, Label: t.on.Label}).Noun() + "."
			}
			return
		}
		r.Checkable, r.CheckNote = true, ""
		if t.when != nil && !reflect.DeepEqual(t.when, t.on.Only) {
			r.CheckWhen = &setup.Gate{Field: t.when.Setting, In: t.when.Is}
		}
		for _, s := range checked {
			if s != t.on && !s.Optional && s.Kind != module.SettingToggle && t.takes(s) {
				r.CheckWith = append(r.CheckWith, s.Name)
			}
		}
		return
	}
}

// proves reports that what comes to one of its addresses is proven with the setting at place.
func (c *Connection) proves(place string) bool {
	if c.Module.Webhook == nil {
		return false
	}
	for _, secret := range c.Module.Webhook.Proof.Secret {
		if secret == place {
			return true
		}
	}
	return false
}

// signs reports that the setting at place is a key file, which signs a token for
// each request.
func (c *Connection) signs(place string) bool {
	return slices.ContainsFunc(c.Module.Auths, func(a module.Auth) bool {
		return a.JWT != nil && a.JWT.Algorithm != module.HS256 && slices.Contains(a.JWT.Key.Places(), place)
	})
}

// Guide is what a person does before the company's form: at the vendor, and for a product
// first the setup of what it rests on, without which nothing of this works. It has no
// summary: the module's own is on the page that the form is part of.
func (c *Connection) Guide(read Lookup) setup.Guide {
	var g setup.Guide
	if c.Base != nil {
		title := c.Base.Module.Title
		g.Prepare = []setup.Step{{ID: "base", Title: "Set up " + title + " first", Where: setup.Here,
			Needs: integration.Kind(c.Base.Name),
			Text:  vendortext.Plain(c.Module.Title + " works with what " + title + " is set up with.")}}
	}
	g.Prepare = append(g.Prepare, c.Steps("", read)...)
	return g
}

// Steps is what a person does at the vendor before agent's form, or before the
// company's where none is named.
func (c *Connection) Steps(agent string, read Lookup) []setup.Step {
	party, _ := c.party(agent)
	return steps("setup", party.Steps, c.wording(agent, read))
}

// Announce is what a person does at the vendor for its events to arrive at
// agent's own address, or the company's ([Connection.Inbound]), which is once
// the connection is made: the address and what proves a delivery are the
// engine's to give.
func (c *Connection) Announce(agent string, read Lookup) []setup.Step {
	if c.Inbound(agent) == "" {
		return nil
	}
	return steps("webhook", c.Module.Webhook.Steps[module.AddressOf(agent)], c.wording(agent, read))
}

// Inbound is the path the connection's events arrive at: the company's, or
// agent's own where one is named. It is "" where the module has no such address.
func (c *Connection) Inbound(agent string) string {
	path := "/webhooks/" + c.Name
	if agent != "" {
		path += "/" + agent
	}
	if !c.Module.Webhook.Has(module.AddressOf(agent)) {
		return ""
	}
	return path
}

// Proven is whose addresses a delivery could be proven at now, by handle and "" for the
// company: those whose secret read has, in a form that proves something.
func (c *Connection) Proven(read Lookup) []string {
	hook := c.Module.Webhook
	var out []string
	try := func(agent string) {
		secret, held, err := c.Text(read, agent, hook.Proof.Secret[module.AddressOf(agent)])
		if err == nil && held && deliver.Usable(hook.Proof, secret) == nil {
			out = append(out, agent)
		}
	}
	if hook.Has(module.AddressCompany) {
		try("")
	}
	if hook.Has(module.AddressAgent) {
		for _, handle := range slices.Sorted(maps.Keys(c.agents())) {
			try(handle)
		}
	}
	return out
}

// Ingress is who keeps those addresses current at the vendor: the module's program, where
// it sees to each of them at every pass, or a person. Nobody else moves one that a person
// pasted, or that came with an agent's account and is registered by nobody since.
func (c *Connection) Ingress() integration.Ingress {
	hook := c.Module.Webhook
	switch {
	case hook == nil:
		return integration.IngressNone
	case slices.ContainsFunc(hook.Addresses, func(a module.Address) bool { return !hook.Registers(a) }):
		return integration.IngressOperator
	}
	return integration.IngressEngine
}

// Pasted is the path of [Connection.Inbound] where a person gives it to the vendor, and
// "" where the module's program does.
func (c *Connection) Pasted(agent string) string {
	if !c.Module.Pasted(module.AddressOf(agent)) {
		return ""
	}
	return c.Inbound(agent)
}

func steps(id string, texts []vendortext.Text, wording func(vendortext.Text) vendortext.Text) []setup.Step {
	var out []setup.Step
	for i, text := range texts {
		out = append(out, setup.Step{ID: id + "-" + strconv.Itoa(i+1), Text: wording(text)})
	}
	return out
}

// wording is what the definition's texts say on agent's form, or on the
// company's. What the form itself asks stays there as `{name}`, which it fills
// as it is typed, with what a choice stands for (`{name.further}`) beside each of
// its choices. The rest that a text may name is known by now, as what a product rests
// on is, or is not answered yet and called what its own form calls it.
func (c *Connection) wording(agent string, read Lookup) func(vendortext.Text) vendortext.Text {
	value := func(place string, link bool) (string, bool) {
		half, name, _ := strings.Cut(place, ".")
		setting, _ := c.Module.Find(place)
		if agent == "" && half != "base" || half == "agent" && setting != nil {
			return "{" + name + "}", true
		}
		if said, of := c.Module.LevelWords(name, c.agents()[agent].want.Level); of && half == "agent" {
			return said, true
		}
		v, ok, err := c.Text(read, agent, place)
		switch {
		case link:
			// ONE PART OF THE ADDRESS, as the form has it of what is typed.
			// Dots alone would lead up from there.
			return strings.ReplaceAll(url.QueryEscape(v), "+", "%20"), ok && err == nil && strings.Trim(v, ".") != ""
		case ok && err == nil:
			return v, true
		case setting == nil:
			return "", false
		}
		noun := (setup.Requirement{Field: setting.Name, Label: setting.Label}).Noun()
		if half == "base" {
			return "the " + noun + " of " + c.Base.Module.Title, true
		}
		return "the company's " + noun, true
	}
	return func(text vendortext.Text) vendortext.Text { return module.Words(text, value) }
}

// Kept is a value the engine keeps for the connection that nobody typed.
type Kept struct {
	Label string `json:"label"`

	// Made says that the engine made it, for a person to paste at the vendor.
	Made bool `json:"made"`

	// Value is empty for a secret, which SecretName is the name of.
	Value string `json:"value,omitempty"`

	SecretName string `json:"secret_name"`
	Present    bool   `json:"present"`
}

// Sealed is the name of every value the engine keeps for agent, or for the company
// where none is named: what it made, and what its checks brought. They go with the
// connection, unlike what the company pasted. What the vendor issues is none of them: it
// is held in memory, or in the engine's own part of the store ([module.Space.Renewed]).
// Nor is a person's sign-in, which is given up as the connection goes.
func (c *Connection) Sealed(agent string) []string {
	party, _ := c.party(agent)
	var names []string
	for _, keep := range party.Keeps {
		if keep.Stored() {
			names = append(names, c.SecretName(keep.Name, agent))
		}
	}
	return names
}

// Left is what of those values stays, by name, when the connection goes and nothing is
// taken back at the vendor: works is what the vendor still takes, a secret that nobody
// is shown ([Connection.Kept]) among it, and found is what was only read or answered there.
func (c *Connection) Left(agent string, read Lookup) (works, found []string) {
	party, _ := c.party(agent)
	for _, keep := range party.Keeps {
		if !keep.Stored() {
			continue
		}
		name := c.SecretName(keep.Name, agent)
		switch value, _ := read(name); {
		case value == "":
		case keep.Secret || keep.Make != "":
			works = append(works, name)
		default:
			found = append(found, name)
		}
	}
	return works, found
}

// Kept is what of those values a person may want to see. A secret that the module's
// program tells the vendor is nobody's to paste.
func (c *Connection) Kept(agent string, read Lookup) []Kept {
	party, half := c.party(agent)
	var out []Kept
	for _, keep := range party.Keeps {
		if !keep.Stored() || c.proves(half+keep.Name) && c.Pasted(agent) == "" {
			continue
		}
		k := Kept{Label: keep.Label, Made: keep.Make != "", SecretName: c.SecretName(keep.Name, agent)}
		if k.Label == "" {
			k.Label = strings.ToUpper(keep.Name[:1]) + strings.ReplaceAll(keep.Name[1:], "_", " ")
		}
		if read != nil {
			k.Value, _ = read(k.SecretName)
		}
		k.Present = k.Value != ""
		if keep.Secret || k.Made {
			k.Value = ""
		}
		out = append(out, k)
	}
	return out
}
