package engine

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	awsint "github.com/crewlet/crewlet/internal/aws"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/tools"
)

// launchReadBound is how long one launch waits for the credentials its box is
// given ([sandbox.LaunchRequest.Given]), whatever number it issues: the launch
// holds its box's share of the node's memory meanwhile. The longest bound an
// issuer gives ONE request of its own (AWS's and a module's, over Google's and GitHub's),
// so a vendor asked once is cut off no sooner than its own client would leave it; an
// issue of several requests, or one asked again, shares it. They are issued
// side by side, so a slow one takes no other's time. One not issued by then is
// withheld as not answered in time, and the launch goes on. A running box's files are
// refreshed within the same ([Engine.refreshTokenFiles]).
const launchReadBound = awsint.ClientTimeout

// launchValues is how one launch reads its seat's values: the seat's
// resolution, with what the seat may no longer have hidden from it, and what
// the values that resolve to nothing are waiting for.
type launchValues struct {
	env  *config.Resolver
	mint *seatMint

	// declared is the layers the launch's environment resolves ([declaredEnv]).
	declared map[string]declaredLayer

	// names is every variable the launch reads ([launchNames]).
	names map[string]bool
}

// issued is every variable the launch reads that an integration issues, or
// would, to what it issued: "" for none.
func (v launchValues) issued() map[string]string {
	if v.mint == nil {
		return nil
	}
	out := map[string]string{}
	for t := v.mint.token; t != nil; t = t.next {
		if v.names[t.name] {
			out[t.name] = v.env.Lookup(t.name)
		}
	}
	return out
}

// minted is what of issued an integration itself issued, by variable: not a value the
// company holds under the same name, which answers where the integration issues none.
func (v launchValues) minted() map[string]string {
	out := map[string]string{}
	for name, value := range v.issued() {
		if v.mint.issuedAs(name, value) {
			out[name] = value
		}
	}
	return out
}

// withdrawn is each issued variable of files the seat does not have as v was read, by
// its vendor's clear no or the company's ([issuedNow]).
func (v launchValues) withdrawn(files []issuedFile) map[string]bool {
	out := map[string]bool{}
	for _, f := range files {
		for _, name := range f.names {
			value, answered := issuedNow(v.env, v.mint, name)
			out[name] = answered && value == ""
		}
	}
	return out
}

// issuedFilesNow is files as the box is told of them ([sandbox.Given.IssuedFiles]), each
// kept but where no names a variable in it.
func issuedFilesNow(files []issuedFile, no map[string]bool) map[string]bool {
	var out map[string]bool
	for _, f := range files {
		gone := slices.ContainsFunc(f.names, func(name string) bool { return no[name] })
		for _, p := range f.paths {
			if out == nil {
				out = map[string]bool{}
			}
			out[p] = !gone
		}
	}
	return out
}

// launchValues is a launch of seat under c, read right before its box is made,
// when the company running is now; declared is the layers its environment
// resolves ([declaredEnv], [Engine.agentSignInNow]).
//
// WHICH NAMES IS c'S TO SAY, the company the rest of the launch was built from,
// or its instructions would name a server its box lacks. WHAT EACH HOLDS IS THE
// RUNNING COMPANY'S: a token is issued as that company connects the seat, and a
// variable the seat no longer reads under it was withdrawn, and is withheld.
// ISSUED HERE, side by side within [launchReadBound], so every later read finds
// them settled.
func (e *Engine) launchValues(ctx context.Context, c, now *Company, seat *org.Role, settings *org.RoleSandbox,
	defaults []sandbox.SetupStep, boxDefaults []seataccess.BoxDefault,
	declared map[string]declaredLayer) launchValues {

	if c == nil {
		return launchValues{env: e.resolver(), declared: declared}
	}
	names := launchNames(c, seat, settings, defaults, boxDefaults, declared)
	env, mint := e.launchMint(ctx, c, now, seat, names)
	if mint.withdrawn != nil {
		// ANSWERED WITH NOTHING, in front of every source: a value the store or
		// the environment still holds under the name is not the seat's either.
		env = env.Trying(mint.withdrawn)
	}
	return launchValues{env: env, mint: mint, declared: declared, names: names}
}

// launchMint issues whatever of names an integration issues seat under now, the
// running company, or c where there is none: the seat's resolution, and what its
// values wait for, those of names it may no longer have among it.
func (e *Engine) launchMint(ctx context.Context, c, now *Company, seat *org.Role,
	names map[string]bool) (*config.Resolver, *seatMint) {

	holder := seat
	var withdrawn map[string]string
	var moved map[string]bool
	if now == nil || now.Org == nil || now == c {
		now = c
	} else {
		holder = now.Org.AgentSeatByHandle(seat.Handle())
		kept := e.namesNow(now, holder)
		moved = movedServers(c, now, seat, holder)
		for name := range names {
			if !kept[name] {
				if withdrawn == nil {
					withdrawn = map[string]string{}
				}
				withdrawn[name] = ""
			}
		}
	}
	bounded, cancel := context.WithTimeout(ctx, launchReadBound)
	defer cancel()
	env, tokens := e.seatResolver(bounded, now, holder, runTokenLife)
	tokens.issueAll(func(name string) bool {
		_, gone := withdrawn[name]
		return names[name] && !gone
	})
	return env, &seatMint{kinds: e.mintedFor(now, seat.Handle()), token: tokens,
		withdrawn: withdrawn, moved: moved}
}

// launchRenewal reads anew what of one launch's values an integration issues
// ([sandbox.Given.Renew]), everything else as the launch first read it. Asked by
// one goroutine at a time.
type launchRenewal struct {
	e    *Engine
	c    *Company
	seat *org.Role

	// first is the launch's own read, held every variable of it to its value as
	// last read, "" for none, and ends when each of those issued runs out.
	first launchValues
	held  map[string]string
	ends  map[string]time.Time
	// told is each whose refusal on no list has been said.
	told map[string]bool

	// files are the box's files with an issued credential in them
	// ([Engine.issuedFiles]), and no each variable the last answer to was that the seat
	// has it no longer.
	files []issuedFile
	no    map[string]bool

	// minted is each value of held its integration issued ([launchValues.minted]).
	minted map[string]string

	// given is what the box is given of values.
	given func(ctx context.Context, values launchValues) sandbox.Given
}

// renewalOf is the renewal of first, nil where nothing it reads is issued.
func (e *Engine) renewalOf(c *Company, seat *org.Role, first launchValues, files []issuedFile,
	no map[string]bool, given func(ctx context.Context, values launchValues) sandbox.Given) *launchRenewal {

	if len(first.issued()) == 0 {
		return nil
	}
	held := make(map[string]string, len(first.names))
	for name := range first.names {
		held[name] = first.env.Lookup(name)
	}
	r := &launchRenewal{e: e, c: c, seat: seat, first: first, held: held, ends: map[string]time.Time{},
		told: map[string]bool{}, files: files, no: no, minted: first.minted(), given: given}
	for name := range first.issued() {
		r.endsWith(first.mint, name)
	}
	return r
}

// expiryRoom is how far past its vendor's own expiry a credential nobody answered
// for still counts as good, this node's clock being the judge: one that runs ahead
// calls it over too early. Five minutes is far more than a clock NTP keeps is off,
// and errs to the cheap side: kept too long it costs calls that fail, dropped too
// early the run's access.
const expiryRoom = 5 * time.Minute

// read is [sandbox.Given.Renew].
//
// NO ANSWER AND A NO ARE TWO ANSWERS. The vendor's clear no
// ([seatIssuer.withdrawn]), and a variable the running company no longer issues
// or reads, is a credential the seat does not have: its old value goes no
// further, in any variable, file or server. Anything else (the vendor not
// reached, its answer cut off, a throttle, this read's own bound) is no answer,
// and leaves the value read before for as long as it is good.
func (r *launchRenewal) read(ctx context.Context) sandbox.Given {
	env, mint := r.e.launchMint(ctx, r.c, r.e.Company(), r.seat, r.first.names)
	var gone, unanswered []string
	for name := range r.first.issued() {
		value, answered := issuedNow(env, mint, name)
		end, ends := r.ends[name]
		if !answered {
			r.tellUnlisted(ctx, mint.token.link(name))
		}
		if !answered && (!ends || end.Add(expiryRoom).After(time.Now())) {
			unanswered = append(unanswered, name)
			continue
		}
		if value == "" && r.held[name] != "" {
			gone = append(gone, name)
		}
		if answered {
			r.no[name] = value == ""
		}
		r.held[name] = value
		if delete(r.minted, name); mint.issuedAs(name, value) {
			r.minted[name] = value
		}
		r.endsWith(mint, name)
	}
	slices.Sort(gone)
	slices.Sort(unanswered)
	attrs := []any{"seat", r.seat.Handle()}
	if gone != nil {
		log.WarnContext(ctx, "sandbox_credential_gone_as_box_started", append(attrs, "variables", gone,
			"detail", "the agent had these as its run was launched and no longer has them now that its box "+
				"runs, withdrawn or run out with nobody answering for them: the run goes on without them")...)
	}
	if unanswered != nil {
		log.InfoContext(ctx, "sandbox_credential_not_renewed", append(attrs, "variables", unanswered,
			"detail", "nobody answered for these now that the box runs: the run goes on with what was "+
				"issued as it was launched, if anything")...)
	}
	again := r.given(ctx, launchValues{env: env.Trying(r.held), mint: mint, declared: r.first.declared,
		names: r.first.names})
	again.IssuedFiles = issuedFilesNow(r.files, r.no)
	again.Minted = slices.Collect(maps.Values(r.minted))
	return again
}

// tellUnlisted says, once a launch, the vendor's answer to t where it is a refusal
// on none of its issuer's lists: a vendor that words its clear no otherwise one day
// shows here, its credentials kept until they run out.
func (r *launchRenewal) tellUnlisted(ctx context.Context, t *seatToken) {
	said, passes := t.refusal()
	if said == "" || passes || r.told[t.name] {
		return
	}
	r.told[t.name] = true
	log.WarnContext(ctx, "sandbox_credential_refusal_unlisted", "seat", r.seat.Handle(), "variable", t.name,
		"answer", said, "detail", "the vendor refused this credential in no way known to withdraw it: the run "+
			"goes on with what was issued before, while that is good")
}

// endsWith notes when name's value, as mint issued it, runs out.
func (r *launchRenewal) endsWith(mint *seatMint, name string) {
	delete(r.ends, name)
	if issued, ok := mint.token.link(name).issued(); ok && !issued.ExpiresAt.IsZero() {
		r.ends[name] = issued.ExpiresAt
	}
}

// issuedNow is name's value over env and mint, a read made now, "" for a
// credential the seat does not have, and whether anybody answered.
func issuedNow(env *config.Resolver, mint *seatMint, name string) (value string, answered bool) {
	if mint.took(name) {
		return "", true
	}
	if t := mint.token.link(name); t != nil && t.issue != nil {
		if _, ok := t.Lookup(name); !ok && !t.withdrawn() {
			return "", false
		}
	}
	// NOT ISSUED, it is whatever else answers the name, as at the first read.
	return env.Lookup(name), true
}

// namesNow is [launchNames] of seat as c configures it, none for a seat c does
// not have.
func (e *Engine) namesNow(c *Company, seat *org.Role) map[string]bool {
	if seat == nil {
		return nil
	}
	return launchNames(c, seat, seat.Sandbox, c.defaultSetup(), e.boxDefaults(c.Config, seat.Handle()),
		e.declaredNow(c, seat))
}

// movedServers is each tool server of c that the running company, now, reaches
// otherwise or no longer has: at another url, by another command, or, for one
// the box runs, with other settings, holder's own among them (nil for a seat
// now does not have). A value of now's is never handed to the server c names.
func movedServers(c, now *Company, seat, holder *org.Role) map[string]bool {
	reached := func(c *Company, seat *org.Role) map[string][]string {
		out := make(map[string][]string, len(c.Config.MCPServers))
		for i := range c.Config.MCPServers {
			server := &c.Config.MCPServers[i]
			how := append([]string{string(server.Kind()), server.URL, server.Command}, server.Args...)
			if server.Kind() != config.TransportHTTP {
				env := maps.Clone(server.Env)
				if env == nil {
					env = map[string]string{}
				}
				if seat != nil {
					maps.Copy(env, seat.MCPEnv[server.Name])
				}
				for _, key := range slices.Sorted(maps.Keys(env)) {
					how = append(how, key+"="+env[key])
				}
			}
			out[server.Name] = how
		}
		return out
	}
	then, current := reached(c, seat), reached(now, holder)
	moved := map[string]bool{}
	for name, how := range then {
		if !slices.Equal(how, current[name]) {
			moved[name] = true
		}
	}
	return moved
}

// launchNames is every variable a launch of seat under c reads: its
// environment's (declared), its setup files', the integrations' and its box's own
// servers', each asked of the rule that resolves it, over a source that only
// notes what it is asked.
func launchNames(c *Company, seat *org.Role, settings *org.RoleSandbox, defaults []sandbox.SetupStep,
	boxDefaults []seataccess.BoxDefault, merged map[string]declaredLayer) map[string]bool {

	names := namesRead{}
	env := config.NewResolver(names)
	resolvedValues(env, merged)
	setup := boxSetup(defaults, settings)
	for _, step := range setup {
		for _, body := range step.Files {
			secrets.ReadContent(body, env.LookupOK)
		}
	}
	for _, d := range boxDefaults {
		if _, set := merged[d.Env]; d.File == nil && (!set || d.Credential) {
			d.Value.Fill(env.LookupOK)
		}
	}
	for _, d := range suppliedFiles(setup, boxDefaults) {
		d.File.Content.Fill(env.LookupOK)
		if d.File.Git != nil && d.File.Git.Name != nil {
			gitIdentity(d.File.Git, env.LookupOK)
		}
	}
	if settings == nil {
		return names
	}
	for _, name := range settings.MCP.Servers {
		for i := range c.Config.MCPServers {
			server := &c.Config.MCPServers[i]
			if server.Name == name && boxHolds(server, seat) == nil {
				// Only for the names it asks of env: its answer, over a source
				// holding nothing, is that all of them are missing.
				_, _ = resolveServer(server, seat.Handle(), "", seat.MCPEnv[name], env, nil)
			}
		}
	}
	return names
}

// namesRead is a [config.Source] holding nothing, which notes every name it is
// asked for.
type namesRead map[string]bool

// Lookup implements [config.Source].
func (n namesRead) Lookup(name string) (string, bool) {
	n[name] = true
	return "", false
}

// entryNow is the entry a launch of c on agent signs its run in with: agent as
// now, the RUNNING company, has it, its whole environment from that revision.
//
// ONE TAKEN OUT OR RE-ROUTED MEANWHILE ENDS THE LAUNCH before its box
// ([harness.Provider.SameEntry]): a new key belongs to a route this launch's
// model, login and session were not chosen for. Nothing is misconfigured, so no
// [sandbox.Why] classes it. NOT A RESUMED TURN'S RELAUNCH, which goes on under
// agent whole: failing past its record, it would end the run and a person's
// answer the turn holds, and a run refused on the old key is carried on under
// the entry as it is then ([Engine.signInReplaced]). A key of the agent's own
// whose VALUE alone was replaced is not seen: its settings read the same.
func entryNow(ctx context.Context, c, now *Company, agent *harness.Provider,
	resumed bool) (*harness.Provider, error) {

	if now == nil || now == c {
		return agent, nil
	}
	happened := "was taken out of the company's configuration"
	if now.Models != nil {
		if provider, ok := now.Models.Provider(agent.Key()); ok {
			entry, isHarness := provider.(*harness.Provider)
			if isHarness && agent.SameEntry(entry) {
				return entry, nil
			}
			happened = "was changed to another harness, sign-in or route"
		}
	}
	if !resumed {
		return nil, fmt.Errorf("the entry providers.llm.%s %s while the run waited to start: "+
			"its next attempt picks from the entries as they are now", agent.Key(), happened)
	}
	log.WarnContext(ctx, "sandbox_relaunch_on_a_replaced_entry", "provider_key", agent.Key(),
		"detail", "the entry "+happened+" while the resumed turn's next run waited to start; the run "+
			"starts on the entry as its turn had it, so what the turn holds is not lost")
	return agent, nil
}

// launchGiven is what the box of a launch of seat on agent under c is given
// ([sandbox.LaunchRequest.Given]); surface is the seat's tools, which say how
// many the box's own servers list, and resumed is whether a resumed turn makes
// the launch ([entryNow]).
//
// A RUN ENVIRONMENT THAT DOES NOT RESOLVE IS SAID AND NOT REFUSED. This run is
// the turn's executor itself: refused, the phase fails and the turn with it
// (internal/agent/turn), so every message the seat could answer through its
// bridge would fail for a code-host token a pass may mint in a minute, the
// reason a seat's mailbox does not wait for a tool server held back for its
// credential (toolcredentials.go). The run starts without what is missing, and
// the line says why it is.
func (e *Engine) launchGiven(ctx context.Context, c *Company, seat *org.Role, agent *harness.Provider,
	surface *tools.Surface, resumed bool) (sandbox.Given, error) {

	// ONE RUNNING COMPANY FOR THE WHOLE READ, though an apply lands during it.
	now := e.Company()
	entry, err := entryNow(ctx, c, now, agent, resumed)
	if err != nil {
		return sandbox.Given{}, err
	}
	handle, settings := seat.Handle(), seatSandbox(c, seat.Handle())
	defaults, boxDefaults := c.catalogue.DefaultSetup(), e.boxDefaults(c.Config, seat.Handle())
	declared, err := e.agentSignInNow(ctx, c, now, seat, agent,
		declaredEnv(seat, settings, defaults, boxDefaults), resumed)
	if err != nil {
		return sandbox.Given{}, err
	}
	values := e.launchValues(ctx, c, now, seat, settings, defaults, boxDefaults, declared)

	// assembled is what the box is given of values but its servers.
	assembled := func(ctx context.Context, values launchValues) (runEnv, executorEnv, sandbox.Given) {
		own := e.runEnvironment(ctx, c, seat, settings, defaults, boxDefaults, values)
		run := newExecutorEnv(entry, own)
		// WHAT OF IT IS A CREDENTIAL, which only this side can tell.
		return own, run, sandbox.Given{Env: run.env, Setup: own.setup, Secrets: launchSecrets(entry, own, run.env)}
	}
	own, run, given := assembled(ctx, values)
	own.logGap(ctx, handle, "the run starts without them")
	own.logFacts(ctx, handle)
	own.logLeft(ctx, handle)
	if len(run.withheld) > 0 {
		log.WarnContext(ctx, "sandbox_credential_withheld", "seat", handle, "variables", run.withheld,
			"detail", "the run's harness signs in by these names, so the agent's own integration "+
				"credentials are not put there: run the seat's executor on an entry that signs in by another name")
	}
	signIn := string(entry.SignInID())
	if !run.signIn.entrys {
		signIn = sandbox.NoSignIn
	}
	if run.signIn.unsigned {
		log.WarnContext(ctx, "sandbox_run_not_signed_in", "seat", handle, "provider_key", entry.Key(),
			"variables", run.signIn.lacking, "detail", run.signIn.why)
	}
	run.signIn.logLeftOut(ctx, handle)
	// THE SEAT'S OWN SERVERS, which the bridge joins once the job has a name:
	// a scoped MCP server is a credential the box holds, and the bridge is the
	// seat's engine-side surface (its colleagues, its channels, its memory,
	// its submission).
	// scope is the servers a later read asks for: those the box has, and those only a
	// credential keeps from it. EVERY OTHER WAS SAID once and stays out.
	var scope *org.RoleSandbox
	asked := func(ctx context.Context, values launchValues) (map[string]sandbox.MCPServer, []*credentialMissing) {
		servers, withheld := e.boxServers(ctx, c, seat, scope, values)
		narrowed := *scope
		narrowed.MCP.Servers = slices.DeleteFunc(slices.Clone(scope.MCP.Servers), func(name string) bool {
			_, has := servers[name]
			return !has && !slices.ContainsFunc(withheld, func(m *credentialMissing) bool { return m.server == name })
		})
		scope = &narrowed
		return servers, withheld
	}
	if settings != nil {
		scope = settings
		var withheld []*credentialMissing
		given.MCPServers, withheld = asked(ctx, values)
		e.sayServersWithheld(ctx, seat, withheld)
	}
	given.OwnFolder = connection.BoxFolder
	given.HomePaths, given.MCPTools = run.homePaths, boxServersListed(surface, given.MCPServers)
	given.GitHosts = own.gitHosts
	// AND WHAT THE RUN SIGNS IN AS, of the entry whose credentials these are.
	given.SignInID, given.NoLogin, given.EntryVars = signIn, run.signIn.replacesLogin(), run.entryVars
	for _, value := range values.issued() {
		// AND EACH PART OF ONE THAT HAS SEVERAL, which is all a variable may hold of it.
		given.Issued = append(given.Issued, redact.HandedValue(value)...)
	}
	given.Minted = slices.Collect(maps.Values(values.minted()))
	files := e.issuedFiles(c, seat, boxSetup(defaults, settings))
	no := values.withdrawn(files)
	given.IssuedFiles = issuedFilesNow(files, no)
	servers := given.MCPServers
	if renewal := e.renewalOf(c, seat, values, files, no, func(ctx context.Context, values launchValues) sandbox.Given {
		_, _, again := assembled(ctx, values)
		if settings != nil {
			// ONLY A SERVER THE BOX WAS TO HAVE is said to be withheld now.
			var withheld []*credentialMissing
			again.MCPServers, withheld = asked(ctx, values)
			e.sayServersWithheld(ctx, seat, slices.DeleteFunc(withheld, func(m *credentialMissing) bool {
				_, had := servers[m.server]
				return !had
			}))
			servers = again.MCPServers
		}
		return again
	}); renewal != nil {
		given.Renew = renewal.read
	}
	return given, nil
}
