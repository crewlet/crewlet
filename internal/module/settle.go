package module

import (
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/words"
)

// half is whose values a place may name. The zero value is nobody's, so a
// spot that forgot to say has only the places of its own.
type half int

const (
	noHalf half = iota

	// baseHalf is the company's half of the module's own definition, for one of its
	// products. It stands wherever the company's own may, so it comes before that.
	baseHalf
	companyHalf
	agentHalf
)

// String is the half's name, which is also its scope in a place and the auth
// its requests go out as unless they say otherwise.
func (h half) String() string {
	return map[half]string{baseHalf: "base", companyHalf: "company", agentHalf: "agent"}[h]
}

// spot is where a template stands, and so what may fill it.
type spot struct {
	half half

	// secrets says that a secret may stand here. Everywhere else one is
	// refused, so that where a module uses one is read off its definition.
	secrets bool

	// signs says that something is signed under it, so nothing but a secret may
	// stand here.
	signs bool

	// boxed says that it ends in an agent's box, where only that agent's
	// own secrets go.
	boxed bool

	// shown says that a person reads it, in a form before it is saved.
	shown bool

	// host says that it is part of a host.
	host bool

	// brought says that the front of the host may be what the vendor said to the program:
	// only a link is drawn there, and no request goes to it. It is where the agents are and
	// not which one an agent is, so nothing here is the engine's own word for one.
	brought bool

	// optional says that what it stands in is left out where there is no
	// value for it, so an option may lack one of the others' further values.
	optional bool

	// rests says that an option may lack one of the others' further values here too, since
	// what it stands in is then never used: [reader.settleOutgoing] holds that.
	rests bool

	// alone says the same of a template that is this place and nothing else.
	alone bool

	// many says that such a template may be a list.
	many bool

	// body says that it is a value of a JSON body, where a template that is one place
	// may be an object.
	body bool

	// header says that it stands in a request's headers.
	header bool

	// agentName says that it must be a setting holding an agent.
	agentName bool

	// signer is the pair ([Make.Pair]) whose private half may sign here. It may stand
	// nowhere else.
	signer Make

	// identity says that it is a name a vendor trusts, which only the definition and the
	// company's own answers may make up.
	identity bool

	// hosted says that it may name what stands at a label of the request's host ([Host]).
	hosted bool

	// headers says that it may name one of a delivery's headers.
	headers bool

	// own are the places only this spot has.
	own []string

	// args is a tool's argument by name, nil for one it does not have. Nil
	// itself where there is no tool.
	args func(name string) *Arg

	// auth is the auth it stands in, empty elsewhere.
	auth string

	// spends is what is fetched with the request it stands in, whose own secret that uses
	// up may stand here. Nil elsewhere.
	spends *Issued
}

// use is one place in one template, held until every value is known. only
// says that the template is this place and nothing else, and asked that whoever
// sends it learns first whether there is a value.
type use struct {
	at          at
	place       string
	only, asked bool
	spot        spot
}

// outgoing is one request or tool server, and what it goes out as. person says that
// somebody's browser is sent there instead, which may be where a page is.
//
// to is at with the address's own line, and zero where at has it.
type outgoing struct {
	at, to  at
	half    half
	as      string
	host    string
	request *Request
	person  bool
}

// served is what one of the vendor's own servers rests on.
type served struct {
	at   at
	only *Only
}

// fill is a kept value something brings. A handshake's has no half of its own: it is that of
// each address the webhook has.
type fill struct {
	at     at
	half   half
	name   string
	secret bool
}

// successor is where a request says what it uses up ([Issued.Next]).
type successor struct {
	at     at
	issued *Issued
}

// halves are those the value is kept in.
func (f fill) halves(w *Webhook) []half {
	if f.half != noHalf || w == nil {
		return []half{f.half}
	}
	out := make([]half, len(w.Addresses))
	for i, a := range w.Addresses {
		out[i] = a.half()
	}
	return out
}

// answered is an event's answer, held until the tools are known.
type answered struct {
	at     at
	answer *Answer
}

// held is one value a place can name.
type held struct {
	at      at
	setting *Setting
	keep    *Keep
	used    bool
	filled  int

	// spentBy is what the setting is used up for, nil for one that works more than once,
	// and spent says that the request for it is filled with it.
	spentBy *Issued
	spent   bool

	// short are the further values that some of a choice's options were refused for
	// lacking, so that each is said once, however many places name it.
	short map[string]bool
}

func (h *held) secret() bool {
	return h.setting != nil && h.setting.Kind == SettingSecret || h.keep != nil && h.keep.Secret
}

// pair is the form of a kept key that is two halves ([Make.Pair]), empty for all else.
func (h *held) pair() Make {
	if h.keep == nil || !h.keep.Make.Pair() {
		return ""
	}
	return h.keep.Make
}

// mayLack reports a value that may not be there: one a person may leave out or need not
// sign in for, or is asked for under another answer alone, or a part that not every such
// text has. A toggle that is asked is on or off.
func (h *held) mayLack(further string) bool {
	s := h.setting
	return s != nil && (s.Only != nil || s.Optional && s.Kind != SettingToggle || s.MayLack(further)) ||
		h.keep != nil && (h.keep.SignIn != nil && h.keep.SignIn.Optional ||
			h.keep.Shape != nil && further != "" && h.keep.Shape.mayLack(further))
}

// parts are the values of a credential that is several, nil for any other.
func (h *held) parts() []Kept {
	if h.keep == nil || h.keep.Issued == nil {
		return nil
	}
	return h.keep.Issued.Parts
}

// hasFurther reports a credential with a part of that name, a key with a public half of
// it, a text or a kept value whose pattern has a group of it, an address where it is
// [addressHost], or a choice whose options have a further value of it: every one, or some of
// them where the spot can do without.
func (h *held) hasFurther(name string, some bool) bool {
	switch {
	case h.setting != nil && h.setting.Kind == SettingURL:
		return name == addressHost
	case h.setting != nil && h.setting.Kind == SettingText:
		return slices.Contains(h.setting.parts(), name)
	case h.pair() != "":
		return slices.Contains(h.pair().Publics(), name)
	case h.keep != nil && h.keep.Shape != nil:
		return slices.Contains(h.keep.Shape.parts(), name)
	case h.setting == nil || h.setting.Kind != SettingChoice:
		return slices.ContainsFunc(h.parts(), func(p Kept) bool { return p.Name == name })
	}
	has := 0
	for _, o := range h.setting.Options {
		if _, ok := o.with(name); ok {
			has++
		}
	}
	return has == len(h.setting.Options) || some && has > 0
}

// engineOwn are an agent's values every module may name without declaring
// them: its handle, its name in the company, and its handle cut short ([Short]).
var engineOwn = []string{"handle", "name", "short"}

// settle holds the definition together: what one part names, another
// declares, and what a part declares, another uses.
//
// THE SECOND HALF IS A RULE FOR THE PERSON WHO INSTALLS IT. The page shows
// what a module asks for, so a secret nothing uses, or a host nothing is sent
// to, is refused rather than shown as something the module needs. A program may
// use every host and every way to sign there is, and is told each answer but the
// secrets, so of a module with one only an idle secret is seen here.
func (r *reader) settle(d *Definition) {
	values := r.values
	r.levelPlaces = d.levelPlaces()
	perAgent, byFile := map[string]bool{}, map[string]bool{}
	for _, o := range r.outgoing {
		byFile[o.as] = true
	}
	for _, u := range r.uses {
		// A SIGNATURE ONLY THE PROGRAM USES may rest on a value a person can leave
		// out: the program is told whether there is one, and a request it makes
		// without is refused to it by the value's name.
		u.asked = u.spot.auth != "" && !byFile[u.spot.auth]
		r.settleUse(u, values)
		if u.spot.auth != "" && strings.HasPrefix(u.place, agentHalf.String()+".") {
			perAgent[u.spot.auth] = true
		}
	}
	r.settleRuns(d, values[companyHalf])
	r.settleProgram(d)
	r.settleOutgoing(d, perAgent)
	r.settleLabels(d)
	r.settleWords()
	r.settleSignIn(d)
	r.settleServed(values)
	r.settleTools(d)
	r.settleSpend(d)
	r.settleProbes(d, values)
	r.settlePages(d, values)
	r.settleJobs(d)
	r.settleAtlas(d)
	r.settleIssued(values)
	r.settleNext(values)
	r.settleWebhook(d, values)
	r.settlePeople(d)
	r.settleFills(d, values)
	r.settleAccess(d)
	r.settleRevoke(d, values)
	r.settleGit(d)
}

// declareAll indexes every value a place of d can name, a product's base's among them.
func (r *reader) declareAll(d *Definition) {
	r.values = map[half]map[string]*held{companyHalf: r.declare(companyHalf, &d.Company), agentHalf: {}}
	if d.Agent != nil {
		r.given = d.Agent.Access
		r.values[agentHalf] = r.declare(agentHalf, &d.Agent.Party)
	}
	if r.base != nil {
		r.values[baseHalf] = r.base.values[companyHalf]
	}
}

// settleIdle refuses what d asks for or keeps and nothing uses, once every definition
// that can use it is settled.
func (r *reader) settleIdle(d *Definition) {
	for _, h := range []half{companyHalf, agentHalf} {
		for _, v := range r.values[h] {
			switch {
			case d.Program != nil && !v.secret():
				// The program is told it.
			case v.setting != nil && !v.used:
				v.at.fail("is asked for, and nothing uses it")
			case v.keep != nil && !v.used && v.keep.SignIn != nil:
				v.at.fail("is signed in for, and nothing goes out with it: name it in an auth, as {%s.%s}", h, v.keep.Name)
			case v.keep != nil && !v.used && v.keep.Label == "":
				v.at.fail("is kept, and nothing uses it: give it a label if it is only to be shown")
			}
		}
	}
}

// declare indexes one half's values by name.
func (r *reader) declare(h half, p *Party) map[string]*held {
	out := map[string]*held{}
	add := func(name string, v held) {
		v.at = r.named[h.String()+"."+name]
		switch {
		case h == agentHalf && slices.Contains(engineOwn, name):
			v.at.fail("is a name the engine fills itself, with the agent's own")
		case out[name] != nil:
			v.at.fail("is the name of a setting already")
		case h == agentHalf && r.given != nil && (name == givenPermissions && r.given.Permissions != nil || name == givenScope && r.given.Scope != nil):
			v.at.fail("is a name the engine fills itself, with what the agent was given under access")
		}
		out[name] = &v
	}
	for i := range p.Settings {
		add(p.Settings[i].Name, held{setting: &p.Settings[i]})
	}
	for i := range p.Keeps {
		add(p.Keeps[i].Name, held{keep: &p.Keeps[i]})
	}
	for _, k := range p.Keeps {
		if !k.Issued.Spends() {
			continue
		}
		if v := out[k.Issued.Next.Name]; v != nil && v.setting != nil && v.secret() && v.spentBy == nil {
			v.spentBy = k.Issued
		}
	}
	for i := range p.Settings {
		only := p.Settings[i].Only
		if only == nil {
			continue
		}
		here := out[p.Settings[i].Name].at
		on := slices.IndexFunc(p.Settings[:i], func(s Setting) bool { return s.Name == only.Setting })
		if on < 0 {
			here.fail("is asked only under %q, which is no setting before it", only.Setting)
			continue
		}
		out[only.Setting].used = true
		if why := p.Settings[on].never(only.Is); why != "" {
			here.fail("is asked only under %s", why)
		}
	}
	return out
}

// never is which of these answers s never has, in words, and empty where it can have each.
func (s *Setting) never(answers []string) string {
	switch {
	case s.Kind == SettingToggle:
		if slices.ContainsFunc(answers, func(v string) bool { return v != "true" && v != "false" }) {
			return fmt.Sprintf("an answer %q does not have: it is true or false", s.Name)
		}
	case s.Kind != SettingChoice:
		return fmt.Sprintf("%q, which is neither a choice nor a toggle", s.Name)
	case slices.ContainsFunc(answers, func(v string) bool { return !s.has(v) }):
		return fmt.Sprintf("an answer that is none of %q's options", s.Name)
	}
	return ""
}

// settleServed holds what the vendor's servers rest on to the settings there are. AN
// ADDRESS IS ONE OF THEM HERE, which it is not for another setting: a form would have to
// tell one address from another while it is typed.
func (r *reader) settleServed(values map[half]map[string]*held) {
	for _, s := range r.served {
		of, name, _ := strings.Cut(s.only.Setting, ".")
		var v *held
		for h, all := range values {
			if h.String() == of {
				v = all[name]
			}
		}
		if v == nil || v.setting == nil {
			s.at.fail("rests on %q, which is no setting: name one as company.<name> or agent.<name>%s", s.only.Setting,
				map[bool]string{true: ", or the module's own as base.<name>"}[r.base != nil])
			continue
		}
		v.used = true
		if v.setting.Kind != SettingURL {
			if why := v.setting.never(s.only.Is); why != "" {
				s.at.fail("rests on %s", why)
			}
			continue
		}
		for i, answer := range s.only.Is {
			address, err := base(answer)
			if err != nil {
				s.at.fail("rests on %q, which %s", answer, err)
			}
			s.only.Is[i] = address
		}
	}
}

// noSecret is what is wrong with a place that something is signed under.
const noSecret = "is {%s}, which is no secret, and a signature under what anybody can read proves nothing"

// notWho is what is wrong with a value in the name that a certificate is for. An agent's
// name in the company is one: two agents may have the same.
const notWho = "names {%s}, and who signs in is said by the definition, the company's settings and the agent's own handle " +
	"({agent.handle}, {agent.short}) alone: whoever else chose a part of it could be another agent"

func (r *reader) settleUse(u use, values map[half]map[string]*held) {
	if slices.Contains(u.spot.own, u.place) {
		return
	}
	scope, name, _ := strings.Cut(u.place, ".")
	switch {
	case scope == "args" && u.spot.args != nil:
		if arg := u.spot.args(name); arg == nil {
			u.at.fail("names {%s}, which is none of its arguments", u.place)
		} else {
			u.settleAbsent(arg.Optional, arg.Kind == ArgList)
		}
		return
	case scope == "header" && u.spot.headers && name != "":
		return
	case scope == hostLabel && u.spot.hosted:
		if !r.labels[name] {
			u.at.fail("names {%s}, and no entry of hosts has %q under where", u.place, name)
		}
		return
	case scope == requestWord && u.spot.auth != "":
		i := slices.IndexFunc(r.words, func(w requestPlace) bool { return w.auth == u.spot.auth && w.name == name })
		switch {
		case i < 0:
			u.at.fail("names {%s}, and the auth has no %q under where", u.place, name)
			return
		case u.spot.identity:
			u.at.fail(notWho, u.place)
		case u.spot.signs:
			u.at.fail(noSecret, u.place)
		}
		r.words[i].used = true
		return
	case u.spot.identity && scope == agentHalf.String() && !slices.Contains([]string{"handle", "short"}, name):
		u.at.fail(notWho, u.place)
		return
	case scope == agentHalf.String() && u.spot.half == agentHalf && !u.spot.brought && slices.Contains(engineOwn, name):
		if u.spot.signs {
			u.at.fail(noSecret, u.place)
		}
		return
	}
	name, further, isFurther := strings.Cut(name, ".")
	var v *held
	for h, of := range values {
		if h.String() == scope && u.spot.half >= h {
			v = of[name]
		}
	}
	if v == nil && !u.spot.shown && u.spot.half == agentHalf && scope == agentHalf.String() && r.settleGiven(u, name, further) {
		return
	}
	if v == nil && u.spot.shown && u.spot.half == agentHalf && scope == agentHalf.String() && slices.Contains(r.levelPlaces, name) {
		return
	}
	if v != nil && isFurther && r.refusedFurther(u, v, further) {
		return
	}
	if v == nil || isFurther && !v.hasFurther(further, u.spot.optional || u.spot.rests) {
		u.at.fail("names {%s}, which nothing here fills%s", u.place, known(u, values))
		return
	}
	v.used = true
	secret := v.secret() && (v.pair() == "" || !isFurther)
	switch {
	case !isFurther && len(v.parts()) > 0:
		u.at.fail("names {%s}, which is several values: name one, as {%s.%s}", u.place, u.place, v.parts()[0].Name)
	case v.spentBy != nil && v.spentBy != u.spot.spends:
		u.at.fail("holds {%s}, which works once: only the request that uses it up holds it, and not in its address", u.place)
	case secret && v.pair() != u.spot.signer && (v.pair() != "" || u.spot.signer == MakeAuthority):
		u.at.fail("%s", unlike(u, v))
	case u.spot.identity && v.setting == nil:
		u.at.fail(notWho, u.place)
	case secret && !u.spot.secrets && v.spentBy == nil:
		u.at.fail("holds {%s}, a secret, where one may not stand: sign the request with an auth", u.place)
	case u.spot.signs && !secret:
		u.at.fail(noSecret, u.place)
	case secret && u.spot.boxed && scope != agentHalf.String():
		u.at.fail("puts {%s} in an agent's box, and only an agent's own secret goes there", u.place)
	case u.spot.shown && (v.setting == nil || isFurther && v.setting.Kind != SettingChoice):
		u.at.fail("names {%s}, which is no setting: the words of a form know its answers alone", u.place)
	case u.spot.agentName && (v.setting == nil || v.setting.Kind != SettingAgent):
		u.at.fail("names {%s}, which is no setting of the kind agent", u.place)
	case u.spot.host:
		r.settleHost(u, v)
	default:
		v.spent = v.spentBy != nil
		u.settleAbsent(v.mayLack(further), v.setting != nil && v.setting.Kind == SettingList)
	}
}

// refusedFurther reports a further value of a setting where the fault is the setting's and
// not the place's, which it then says there, once: some options of a choice lack it. A
// setting of no kind was refused for that already.
func (r *reader) refusedFurther(u use, v *held, further string) bool {
	if v.setting == nil || v.setting.Kind != "" && v.setting.Kind != SettingChoice {
		return false
	}
	var without []string
	for _, o := range v.setting.Options {
		if _, ok := o.with(further); !ok {
			without = append(without, o.Value)
		}
	}
	some := len(without) > 0 && len(without) < len(v.setting.Options) && !u.spot.optional && !u.spot.rests
	if v.setting.Kind != "" && !some {
		return false
	}
	v.used = true
	if some && !v.short[further] {
		if v.short == nil {
			v.short = map[string]bool{}
		}
		v.short[further] = true
		v.at.fail("has no %s under with for %s, and the other options do: {%s} needs one of each", further, words.And(without), u.place)
	}
	return true
}

// unlike is what is wrong with a secret that stands where another kind signs, or with half
// of a pair where no key signs.
func unlike(u use, v *held) string {
	uses := map[Make]string{MakeES256: "the key of a jwt whose algorithm is ES256", MakeAuthority: "what a certificate under sigv4 is made by"}
	if made := v.pair(); made != "" {
		return fmt.Sprintf("holds {%s}, a key that only signs, which is never sent: it stands as %s, and {%s.%s} is what may be shown",
			u.place, uses[made], u.place, made.Publics()[0])
	}
	return fmt.Sprintf("names {%s}, which is no certificate authority: write make: %s where one is kept", u.place, MakeAuthority)
}

// The places a request may name of what an agent was given: its permissions as an object
// and its scope as a list. `agent.scope.<part>` is the group of that name in the scope's
// pattern, of each entry, and `agent.scope.first` the entry that a person named first, for
// what takes a single one: a tool's default project.
const (
	givenPermissions = "permissions"
	givenScope       = "scope"
	firstOfScope     = "first"
)

// settleGiven holds a use of what an agent was given to where that can stand, and is
// false for a place that names nothing of it.
func (r *reader) settleGiven(u use, name, part string) bool {
	acc := r.given
	switch {
	case acc == nil:
		return false
	case name == givenPermissions && part == "" && acc.Permissions != nil:
		if !u.only || !u.spot.body {
			u.at.fail("names {%s}, an object, where one value goes: only a JSON body takes one, and alone", u.place)
		}
	case name == givenScope && acc.Scope != nil && part == firstOfScope:
		switch {
		case !acc.Scope.Required:
			u.at.fail("names {%s}, and an agent may name none: that takes a scope with required: true", u.place)
		case u.spot.signs:
			u.at.fail(noSecret, u.place)
		}
	case name == givenScope && acc.Scope != nil && (part == "" || acc.Scope.hasPart(part)):
		u.settleAbsent(!acc.Scope.Required, true)
	default:
		return false
	}
	return true
}

// settleAbsent refuses a value that may be absent, or be several, in a spot
// that needs one. Found here and not when a request is sent, so a definition
// does not work for one company and fail for the next.
func (u use) settleAbsent(mayLack, isList bool) {
	fine := u.spot.shown || u.spot.optional || u.asked || u.only && u.spot.alone
	switch {
	case mayLack && !fine:
		u.at.fail("names {%s}, which may have no value, where one is needed: always ask for it, or let it stand alone", u.place)
	case isList && (!u.only || !u.spot.many):
		u.at.fail("names {%s}, a list, where one value goes: only a query, a form and a body take one, and alone", u.place)
	}
}

// settleHost holds a setting inside a host to a closed choice, to one part of
// a name the definition finishes itself, or to a whole address a person gave.
// Anything else would let what is typed into a form decide where a company's
// keys are sent.
func (r *reader) settleHost(u use, v *held) {
	text := u.at.node.Value
	whole := text == "{"+u.place+"}" && u.place == valuePlace(u.place)
	switch {
	case u.spot.brought && v.keep != nil:
		// NOBODY READ IT before people press the link, so the file writes whose name it ends
		// in, two parts at least: `.example.com`, and not `.com`.
		if end := text[strings.LastIndex(text, "}")+1:]; !strings.HasPrefix(end, ".") || strings.Count(end, ".") < 2 {
			u.at.fail("names {%s}, which nobody of the company reads: write what the host's name ends in after it, as {%[1]s}.example.com", u.place)
		}
	case v.setting == nil:
		u.at.fail("names {%s}, which is no setting", u.place)
	case v.setting.Kind == SettingChoice:
		// The page that asks a person to agree shows the host with its place,
		// so an option may be part of a name and nothing that ends one.
		further := strings.TrimPrefix(u.place[len(valuePlace(u.place)):], ".")
		for _, o := range v.setting.Options {
			value, ok := o.Value, true
			if further != "" {
				value, ok = o.with(further)
			}
			if t, err := parseTemplate(strings.Replace(text, "{"+u.place+"}", value, 1)); ok && (err != nil || !isHost(t)) {
				u.at.fail("may hold %q, which is no part of a host", value)
			}
		}
	case v.setting.Kind == SettingURL && whole:
	case v.setting.Kind == SettingText && v.setting.Shape != nil && strings.Contains(text, "{"+u.place+"}."):
	default:
		u.at.fail("may hold a choice, a text with a shape that is followed by a dot, or one url setting alone")
	}
}

// known says what a place could have named, for the problem that it did not: the one value
// whose name was written without whose it is, or all there are.
func known(u use, values map[half]map[string]*held) string {
	if u.spot.args != nil && u.spot.args(u.place) != nil {
		return fmt.Sprintf(": an argument is written {args.%s}", u.place)
	}
	names := slices.Clone(u.spot.own)
	for h, of := range values {
		if u.spot.half < h {
			continue
		}
		for name, v := range of {
			own := h.String() + "." + name
			for _, p := range v.pair().Publics() {
				names = append(names, own+"."+p)
			}
			if v.secret() && (!u.spot.secrets || v.pair() != "" && v.pair() != u.spot.signer) {
				continue
			}
			for _, p := range v.parts() {
				names = append(names, own+"."+p.Name)
			}
			if len(v.parts()) == 0 {
				names = append(names, own)
			}
			if v.keep != nil {
				for _, p := range v.keep.Shape.parts() {
					names = append(names, own+"."+p)
				}
			}
			if v.setting == nil {
				continue
			}
			for _, p := range v.setting.parts() {
				names = append(names, own+"."+p)
			}
			if len(v.setting.Options) == 0 {
				continue
			}
			for _, w := range v.setting.Options[0].With {
				names = append(names, own+"."+w.Name)
			}
		}
	}
	if len(names) == 0 {
		return ""
	}
	slices.Sort(names)
	for _, name := range names {
		if _, rest, _ := strings.Cut(name, "."); rest == u.place {
			return fmt.Sprintf(": write {%s}", name)
		}
	}
	return ". What it may name is " + words.AndMore(names, 8)
}

// settleTools refuses a tool that nobody could be given while the connection
// has the module's own name, which most have.
func (r *reader) settleTools(d *Definition) {
	for i, t := range d.Tools {
		if room := MaxConnectionName(t.Name); len(d.Name) > room {
			r.tools[i].fail("is %s to an agent, which is too long beside a module called %s: give one of the two a shorter name",
				ToolName(d.Name, t.Name), d.Name)
		}
		if _, listed := d.level(t.From); t.From != "" && !listed {
			r.tools[i].fail("is from the level %q on, which is none of the levels under agent.access", t.From)
		}
	}
}

// requestPlace is a word that a program chooses for each request that goes out as an auth.
type requestPlace struct {
	at         at
	auth, name string
	used       bool
}

// settleWords refuses a word that a program would choose for nothing.
func (r *reader) settleWords() {
	for _, w := range r.words {
		if !w.used {
			w.at.fail("is chosen for each request and stands nowhere: name it in %s as {%s.%s}", w.auth, requestWord, w.name)
		}
	}
}

func (r *reader) settleOutgoing(d *Definition, perAgent map[string]bool) {
	usedAuth, usedHost := map[string]bool{}, map[string]bool{}
	var unlisted []string
	defer func() {
		if len(unlisted) > 0 {
			slices.Sort(unlisted)
			r.root.fail("needs \"hosts\", the list of where requests go: %s", words.And(slices.Compact(unlisted)))
		}
	}()
	for _, o := range r.outgoing {
		usedHost[o.host] = true
		listed := func(h Host) bool { return h.String() == o.host }
		switch {
		case o.host == "" || r.hostRefused || slices.ContainsFunc(d.Hosts, listed):
		case !o.person && !r.hostsSaid:
			unlisted = append(unlisted, o.host)
		case !o.person:
			to := o.at
			if o.to.node != nil {
				to = o.to
			}
			to.fail("goes to %s, which hosts does not list: add it there if it is the vendor's", o.host)
		case !slices.ContainsFunc(d.PageHosts(), listed):
			o.at.fail("sends somebody to %s, which hosts does not list and no page is at", o.host)
		}
		switch {
		case o.as == Nobody:
			continue
		case !slices.ContainsFunc(d.Auths, func(a Auth) bool { return a.Name == o.as }):
			o.at.fail("goes out as %q, and auth has none by that name: write as with %s", o.as, words.Or(append(authNames(d), Nobody)))
		case o.half == companyHalf && perAgent[o.as]:
			o.at.fail("is the company's, and goes out as %q, which signs with an agent's own", o.as)
		}
		usedAuth[o.as] = true
		if i := slices.IndexFunc(d.Auths, func(a Auth) bool { return a.Name == o.as }); i >= 0 {
			if names := d.Auths[i].HostLabels(); len(names) > 0 {
				o.at.fail("goes out as %q, which signs for {%s.%s}: a program chooses that, and this request's address is the file's", o.as, hostLabel, names[0])
			}
			if where := d.Auths[i].Where; len(where) > 0 {
				o.at.fail("goes out as %q, which signs for {%s.%s}: only a request of the program's says what that is", o.as, requestWord, where[0].Name)
			}
			if place := d.lacks(d.Auths[i].SigV4); place != "" && !strings.Contains(o.host, "{"+place+"}") {
				o.at.fail("goes out as %q, which signs for {%s}, and not every option has one: only a request whose host names that too does", o.as, place)
			}
			o.settleBody(d.Auths[i])
		}
	}
	for i, a := range d.Auths {
		if !usedAuth[a.Name] && d.Program == nil {
			r.auths[i].fail("signs nothing: no request goes out as it")
		}
	}
	for i, h := range d.Hosts {
		if !usedHost[h.String()] && d.Program == nil {
			r.hosts[i].fail("is a host no request goes to")
		}
		if d.comesTo(h) > maxComesTo {
			r.hosts[i].fail("comes to more than %d hosts, by what is chosen, and whoever installs it agrees to each: "+
				"name fewer choices in it", maxComesTo)
		}
	}
}

func authNames(d *Definition) []string {
	out := make([]string, 0, len(d.Auths)+1)
	for _, a := range d.Auths {
		out = append(out, a.Name)
	}
	return out
}

// lacks is the further value of a choice that s signs for and that not every option has.
func (d *Definition) lacks(s *SigV4) string {
	if s == nil {
		return ""
	}
	for _, place := range s.Region.Places() {
		further, isFurther := strings.CutPrefix(place, valuePlace(place)+".")
		if of, _ := d.Find(place); isFurther && of != nil && of.Kind == SettingChoice &&
			slices.ContainsFunc(of.Options, func(o Option) bool { _, has := o.with(further); return !has }) {
			return place
		}
	}
	return ""
}

// maxComesTo is the most hosts one entry may come to as its choices are
// answered. Each is written out for whoever installs the module, and a dozen
// choices in one host would come to more than a node can hold.
const maxComesTo = 64

// comesTo is how many ways there are to answer what decides h.
func (d *Definition) comesTo(h Host) int {
	ways, asked := 1, map[*Setting]bool{}
	for _, l := range h.Where {
		ways *= max(len(l.OneOf), 1)
	}
	var ask func(place string)
	ask = func(place string) {
		s, _ := d.Find(place)
		if s == nil || asked[s] || ways > maxComesTo {
			return
		}
		asked[s] = true
		if s.Only != nil {
			half, _, _ := strings.Cut(place, ".")
			ask(half + "." + s.Only.Setting)
		}
		switch s.Kind {
		case SettingToggle:
			ways *= 2
		case SettingChoice:
			ways *= len(s.Options)
		}
	}
	for _, place := range h.Places() {
		ask(place)
	}
	return ways
}

// settleBody holds what an auth adds to a request to a place the request has
// for it, and to a name the request does not use itself.
func (o outgoing) settleBody(a Auth) {
	r := o.request
	switch adds := len(a.Form)+len(a.JSON) > 0; {
	case r == nil && adds:
		o.at.fail("goes out as %q, which adds to a request's body, and what a tool server is sent is the engine's own", a.Name)
	case r == nil:
	case adds && (r.Method == "GET" || r.Method == "HEAD"):
		o.at.fail("goes out as %q, which adds to a request's body, and a %s has none", a.Name, r.Method)
	case a.Form != nil && (r.JSON != nil || !r.Text.IsZero()), a.JSON != nil && (r.Form != nil || !r.Text.IsZero() || r.JSON != nil && r.JSON.kind != jsonObject):
		o.at.fail("goes out as %q, which adds to another kind of body than this one", a.Name)
	}
	if r == nil {
		return
	}
	names := func(fields []Field) (out []string) {
		for _, f := range fields {
			out = append(out, f.Name)
		}
		return out
	}
	var members []string
	if r.JSON != nil {
		for _, m := range r.JSON.members {
			members = append(members, m.name)
		}
	}
	for _, both := range []struct {
		added, own []string
		same       func(a, b string) bool
	}{
		{a.Writes(), names(r.Headers), strings.EqualFold},
		{names(a.Query), names(r.Query), equal},
		{names(a.Form), names(r.Form), equal},
		{names(a.JSON), members, equal},
	} {
		for _, name := range both.added {
			if slices.ContainsFunc(both.own, func(own string) bool { return both.same(own, name) }) {
				o.at.fail("writes %q itself, which %q adds", name, a.Name)
			}
		}
	}
}

func equal(a, b string) bool { return a == b }

// settleIssued refuses a credential fetched with itself, through however many
// others: no request could ever get the first one.
func (r *reader) settleIssued(values map[half]map[string]*held) {
	needs := map[string][]string{} // an auth, and the values that sign it
	for _, u := range r.uses {
		if u.spot.auth != "" {
			needs[u.spot.auth] = append(needs[u.spot.auth], valuePlace(u.place))
		}
	}
	for h, of := range values {
		for name, v := range of {
			if v.keep == nil || v.keep.Issued == nil || h == baseHalf {
				continue // the module's own file is held to this itself
			}
			self := h.String() + "." + name
			seen, next := map[string]bool{}, []string{v.keep.Issued.Request.As}
			for len(next) > 0 {
				auth := next[0]
				next = next[1:]
				if seen[auth] {
					continue
				}
				seen[auth] = true
				if slices.Contains(needs[auth], self) {
					v.at.fail("is fetched by a request that goes out as %q, which needs it already: name another auth, or write as: %s",
						v.keep.Issued.Request.As, Nobody)
					break
				}
				for _, place := range needs[auth] {
					scope, name, _ := strings.Cut(place, ".")
					for h, of := range values {
						if k := of[name]; h.String() == scope && h != baseHalf && k != nil && k.keep != nil && k.keep.Issued != nil {
							next = append(next, k.keep.Issued.Request.As)
						}
					}
				}
			}
		}
	}
}

// settleNext holds what works once to the one request that is filled with it, which so
// changes something. [reader.settleUse] keeps it out of everything else.
func (r *reader) settleNext(values map[half]map[string]*held) {
	for _, n := range r.successors {
		name := n.issued.Next.Name
		if name == "" {
			continue // said where it was read
		}
		switch v := values[companyHalf][name]; {
		case v == nil || v.setting == nil || !v.secret():
			n.at.fail("names %q, which is no secret setting of the company's", name)
		case v.spentBy != n.issued:
			n.at.fail("names %q, which another request uses up", name)
		case !v.spent:
			n.at.fail("names %q, and the request is not filled with it: write {company.%s} where the app takes it", name, name)
		case !n.issued.Request.Writes:
			n.at.fail("uses up %q, and a request that only reads is sent again when it fails: write writes: true", name)
		}
	}
}

// settleRevoke holds the end of what an agent signs in with to what there is to end.
func (r *reader) settleRevoke(d *Definition, values map[half]map[string]*held) {
	if !d.Revokes() {
		return
	}
	own := false
	for _, a := range d.Auths {
		if a.Name != d.Agent.Revoke.As {
			continue
		}
		for _, place := range a.Places() {
			scope, name, _ := strings.Cut(valuePlace(place), ".")
			v := values[agentHalf][name]
			switch {
			case scope != agentHalf.String() || v == nil || !v.secret():
			case v.setting == nil:
				r.revoke.fail("goes out as %q, which signs with %s, and only what a person pasted is ended", a.Name, place)
			default:
				own = true
			}
		}
	}
	switch {
	case d.Makes():
		r.revoke.fail("is for what a person pasted, and the program makes it here: it is asked for the change revoke")
	case !d.Agent.Revoke.Writes:
		r.revoke.fail("only reads, and ends nothing")
	case !own:
		r.revoke.fail("signs with no secret of the agent's, so it can't say which one to end: name an auth with as that has it")
	}
	if v := values[agentHalf][RetiredField]; v != nil {
		v.at.fail("is what the engine calls a secret that revoke still has to end: choose another name")
	}
}

// settleGit refuses a sign-in that shows nothing of the agent's: whoever installs the
// module is told that each agent's git signs in as itself.
func (r *reader) settleGit(d *Definition) {
	if d.Agent == nil || d.Agent.Box.Git == nil {
		return
	}
	if t := d.Agent.Box.Git.Password; !t.IsZero() && !slices.ContainsFunc(t.Places(), d.Secret) {
		r.password.fail("holds no secret of the agent's, and git signs in as the agent")
	}
}

func (r *reader) settleWebhook(d *Definition, values map[half]map[string]*held) {
	for _, a := range r.fetched {
		a.fail("reads what the program fetched, and only an event has that: write body.fetched for a key of the message's own")
	}
	if len(r.accounts) > 0 && !d.SaysWho() {
		r.accounts[0].fail("names an account, and nothing says which one is an agent's: agent.check needs account")
	}
	if len(r.accounts) > 0 && d.SharedAccounts() {
		r.accounts[0].fail("names an account, and several agents may share one (agent.check.account): it would mean them all")
	}
	for _, a := range r.answers {
		i := slices.IndexFunc(d.Tools, func(t Tool) bool { return t.Name == a.answer.With })
		if i < 0 {
			a.at.fail("is made with %q, which is none of the module's tools", a.answer.With)
			continue
		}
		for _, g := range a.answer.Args {
			if !slices.ContainsFunc(d.Tools[i].Args, func(x Arg) bool { return x.Name == g.Name }) {
				a.at.fail("gives %q, which %s does not take", g.Name, a.answer.With)
			}
		}
	}
	if d.Webhook == nil {
		return
	}
	for _, a := range r.addressed {
		if !d.Webhook.Has(AddressAgent) {
			a.fail("needs an address per agent: write address: agent")
		}
	}
	if len(r.following) > 0 && !d.Webhook.WakesFollowers() {
		r.following[0].fail("says for how long whoever acted follows, and no event here has {followers: true}: nobody would hear of it")
	}
	for _, whose := range d.Webhook.Addresses {
		if place := d.Webhook.Proof.Secret[whose]; place != "" {
			r.settleProof(d, whose, place, values)
		}
	}
}

// settleProof holds what proves the deliveries to such an address to a secret of its own.
func (r *reader) settleProof(d *Definition, whose Address, place string, values map[half]map[string]*held) {
	proof := at{r: r, node: &yaml.Node{Line: r.proof.node.Line}, path: r.proof.path}
	scope, name, _ := strings.Cut(valuePlace(place), ".")
	of := whose.half()
	v := values[of][name]
	switch {
	case scope != of.String():
		proof.fail("is proven with {%s}, and an address per %s with a secret of the %s's own", place, of, of)
	case v != nil && v.keep != nil && (v.keep.Issued != nil || v.keep.SignIn != nil):
		proof.fail("is proven with {%s}, which ends and is fetched again: a webhook's secret is one that stays", place)
	case v != nil && v.keep != nil && v.keep.Make != "" && whose == AddressAgent && !d.Pasted(whose) && !d.Webhook.Registers(whose):
		// THE SECRET SAYS WHICH ACCOUNT CAME WITH A WEBHOOK (internal/module/connection),
		// and the engine's own is there before the vendor heard of one.
		proof.fail("is proven with {%s}, which the engine makes: where the webhook comes with the account that the program "+
			"makes, the program or a handshake brings the secret, and an account without it has no webhook. Write "+
			"register: {by: program} where the program can set the webhook up later too", place)
	}
}

// settleFills holds every kept value to exactly one thing that brings it.
func (r *reader) settleFills(d *Definition, values map[half]map[string]*held) {
	for _, f := range r.fills {
		for _, of := range f.halves(d.Webhook) {
			v := values[of][f.name]
			switch {
			case v == nil || v.keep == nil:
				f.at.fail("fills %q, which %s.keeps does not have", f.name, of)
				continue
			case v.keep.comes():
				f.at.fail("fills %q, which is made, issued or signed in for already", f.name)
			case v.secret() != f.secret:
				f.at.fail("%s", fmt.Sprintf(map[bool]string{
					true:  "brings %q, a secret: write secret: true where it is kept",
					false: "fills %q, a secret, from an answer anybody with the credential can read again",
				}[f.secret], f.name))
			}
			v.filled++
		}
	}
	for h, of := range values {
		for name, v := range of {
			if v.keep == nil || v.keep.comes() || h == baseHalf {
				continue
			}
			if v.keep.By == ByProgram {
				v.filled++
			}
			switch v.filled {
			case 0:
				v.at.fail("is kept, and nothing brings it: %s.check, a handshake or the program does", h)
			case 1:
			default:
				v.at.fail("is brought by %d things: %q can come from one", v.filled, name)
			}
		}
	}
}
