package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/shellword"
)

// loginHolder is a box a login is seeded into ([Spec.CredentialFiles]). A launch
// that continues in one has it hold what the launch signs in by
// ([Coordinator.settleLogin]): on an error of either method the box is not
// continued in. What the last job refreshed is written back before any login is
// taken out, and where that fails nothing is.
type loginHolder interface {
	// TellLogins has the box tell handing of each login it is about to be given, or to
	// have taken out ([Spec.Handing]), as the box a launch makes or takes does from the
	// start.
	TellLogins(handing Handing)

	// DropLogin takes out every login the box was seeded with, and every one at a
	// path of kept, a harness's login paths, each by its rule.
	DropLogin(ctx context.Context, kept map[string]harnessprofile.FileRule) (droppedLogin, error)

	// HoldLogin has the box hold the login that is files, none for no files, by
	// rules. One the box was seeded with stays while it is still that login
	// ([loginCurrent]): the box may have refreshed it. Any other is taken out and
	// files' seeded. A login no record names stays, and nothing is seeded beside it
	// ([droppedLogin.keptOut]), but where another says the last job was signed in
	// otherwise: then what is at kept's paths was that job's.
	HoldLogin(ctx context.Context, files map[string]string, rules, kept map[string]harnessprofile.FileRule,
		another bool) (droppedLogin, error)

	// HoldSeeded is HoldLogin of a box whose setup steps just ran: what they did to
	// the login it was seeded with is judged as the next launch in the box would. One
	// that could be given none of files is left as it is, and that answered
	// ([droppedLogin.keptOut]).
	HoldSeeded(ctx context.Context, files map[string]string, rules, kept map[string]harnessprofile.FileRule) (droppedLogin, error)

	// LoginBrought is what the login the box holds came with at rel.
	LoginBrought(rel string) harnessprofile.Brought

	// LoginGiven reports whether the box was given a login: a file of one was
	// written into it, not only named, as an entry's nobody signed in to is, and
	// not kept out of it or failed.
	LoginGiven() bool

	// LoginsElsewhere is what the box holds of its logins, and may, but at their paths
	// ([boxCopy]), or why that cannot be known.
	LoginsElsewhere() ([][]byte, error)
}

// launchSeeded reports whether req's launch put its entry's login into box, which
// signs its job in there ([RunRequest.SeededLogin], [PointAsk.SeededLogin]).
func launchSeeded(req LaunchRequest, box Sandbox) bool {
	holder, holds := Inner(box).(loginHolder)
	return holds && len(req.Spec.CredentialFiles) > 0 && holder.LoginGiven()
}

// givenLogin is [loginHolder.LoginGiven] by a box's record: a file that was not
// there to write has no digest.
func givenLogin(seeded map[string]seededCredential) bool {
	for _, rec := range seeded {
		if rec.Seed != "" {
			return true
		}
	}
	return false
}

// LoginGiven implements [loginHolder].
func (b *directBox) LoginGiven() bool { return givenLogin(b.credentials) }

// LoginGiven implements [loginHolder].
func (b *containerBox) LoginGiven() bool { return givenLogin(b.credentials) }

// loginsElsewhere is [loginHolder.LoginsElsewhere] by a box's record.
func (l boxLayout) loginsElsewhere(seeded map[string]seededCredential) ([][]byte, error) {
	held, err := l.copies(seeded, func(string, *unplacedLoginError) {}) // said as the box's login goes
	if err != nil {
		return nil, fmt.Errorf("sandbox: opening box %s's home: %w", l.id, err)
	}
	var found [][]byte
	for _, rel := range slices.Sorted(maps.Keys(held)) {
		file := held[rel].elsewhere()
		switch {
		case file == nil:
		case file.err != nil:
			return nil, file.unread(rel)
		default:
			found = append(found, file.content)
		}
	}
	left, err := l.leftLogins()
	if err != nil {
		return nil, err
	}
	marked, err := l.contents(left)
	if err != nil {
		return nil, fmt.Errorf("sandbox: box %s: %w", l.id, err)
	}
	return append(found, marked...), nil
}

// LoginsElsewhere implements [loginHolder].
func (b *directBox) LoginsElsewhere() ([][]byte, error) {
	return b.layout.loginsElsewhere(b.credentials)
}

// LoginsElsewhere implements [loginHolder].
func (b *containerBox) LoginsElsewhere() ([][]byte, error) {
	return b.layout.loginsElsewhere(b.credentials)
}

// droppedLogin is what a box's logins held as they were taken out of it, for the
// scrub of the job that continues there ([Coordinator.sealHanded]): the session it
// resumes may name a token that is now in neither the box nor the shared login.
type droppedLogin struct {
	values []string
	// copies is what a copy of the login held that went from where the login lay before,
	// the login itself staying ([boxLayout.stillAt]).
	copies []string
	// unread is why a file taken out could not be read, so the values are short.
	unread error
	// unrecorded is each file taken out that no record of the box's names.
	unrecorded []string
	// keptOut is the file for which the launch's login was not put in, a login the
	// engine did not write or a path out of the box: the job is not signed in by its
	// entry's. "" for none.
	keptOut string
	// shut is each path whose login is in yet, since setup steps left it so the box's user
	// can neither change nor remove it.
	shut map[string]shutLogin
}

// shutLogin is a login that cannot be taken out: why, and whether it is the one the box
// was given, which no setup step wrote.
type shutLogin struct {
	why   error
	given bool
}

// changed reports whether a login was taken out of the box.
func (d droppedLogin) changed() bool {
	return len(d.values) > 0 || d.unread != nil || len(d.unrecorded) > 0
}

// settleLogin has box, the one req's turn ran in last, hold a login only as this
// launch signs in: its entry's ([loginHolder.HoldLogin]), or none where its agent
// signs in itself ([Given.NoLogin]). Every login goes then, a file the harness made
// of the entry's key among them; those at the harness's own paths are left where
// the job before was not signed in by the entry either, since they are the agent's.
// WHOSE A FILE IS GOES BY THE SIGN-IN, not the entry's name: one entry signed in
// anew is another, and two entries on one login are the same.
func (c *Coordinator) settleLogin(ctx context.Context, req LaunchRequest, prior PriorBox, box Sandbox) (droppedLogin, error) {
	holder, holds := Inner(box).(loginHolder)
	if !holds {
		return droppedLogin{}, nil
	}
	holder.TellLogins(req.Spec.Handing)
	switch {
	case req.given.NoLogin && prior.SignInID == NoSignIn:
		return holder.DropLogin(ctx, nil)
	case req.given.NoLogin:
		return holder.DropLogin(ctx, req.Spec.LoginPaths)
	}
	another := prior.SignInID != "" && prior.SignInID != NoSignIn && prior.SignInID != req.given.SignInID
	return holder.HoldLogin(ctx, req.Spec.CredentialFiles, req.Spec.CredentialRules, req.Spec.LoginPaths, another)
}

// settleAddresses holds box, ready but for its job, to THE ADDRESS THE LAUNCH'S SIGN-IN
// WAS CONFIGURED WITH, in every cell. stepped is a box its setup steps ran in just now,
// which may have written the harness's files, and whose login was seeded before them.
//
// THE LOGIN'S FILE ALONE, since a harness may be started before the job, to say where it
// compacts a session ([Coordinator.sendsWhole]): its settings and the run's environment are
// judged right before the job ([Coordinator.holdToAddresses], [fitEnvironment]).
func (c *Coordinator) settleAddresses(ctx context.Context, req LaunchRequest, box Sandbox, stepped bool) (droppedLogin, error) {
	var dropped droppedLogin
	holder, holds := Inner(box).(loginHolder)
	if holds && stepped {
		var err error
		if dropped, err = holder.HoldSeeded(ctx, req.Spec.CredentialFiles, req.Spec.CredentialRules, req.Spec.LoginPaths); err != nil {
			return dropped, err
		}
	}
	req.Spec.AddressFiles = nil
	return dropped, c.holdToAddresses(ctx, req, box, nil)
}

// holdToAddresses comments each address for a key the launch brings, but the launch's own, out
// of the files box's harness may read over its environment, its login's and its settings
// ([Spec.AddressFiles]), through whatever links each is kept behind ([HomeFiles]). One that
// cannot be read or put right ENDS THE LAUNCH. So does one in SETTINGS LINKED IN FROM OUTSIDE
// THE HOME, which are a person's and stay as they are ([WhySignInAddress]): a change would
// reach every other program that reads the file.
//
// BY THE FILES AND THE VALUES THE JOB STARTS WITH, so right before it: the launch writes files
// anew once it read their credentials last ([givenRenewal.forJob]). The poll's refresh writes
// none that says an address: its files are one credential whole.
func (c *Coordinator) holdToAddresses(ctx context.Context, req LaunchRequest, box Sandbox, runner Runner) error {
	beside := map[string]bool{} // The variables of keys that stay beside the launch's.
	for passes := 0; passes <= settlePasses; passes++ {
		if passes == settlePasses {
			if err := takeOutAll(ctx, req, box); err != nil {
				return err
			}
		}
		anew, err := c.settleFiles(ctx, req, box, runner, beside)
		if err != nil {
			return err
		}
		if !anew {
			keysBeside(ctx, box, slices.Sorted(maps.Keys(beside)))
			return takeBackWritten(ctx, req, box, launchedBy(req, box))
		}
	}
	return Because(WhySignInAddress, fmt.Errorf("sandbox: the settings and the login file of the harness in box %s still "+
		"change what they say after %d passes, the last with every setting out of them that may name a key or an address, so "+
		"the engine can't tell where the run would sign in: have nothing in the box write %s while a launch goes on",
		box.ID(), settlePasses+1, settledPaths(req.Spec)))
}

// settlePasses is how many passes holdToAddresses makes over a harness's files that each take
// out no more than has to go. ONE THAT GOES MAY BRING ANOTHER TO LIGHT, a step a pass, and a
// box's files can be written to do that for as long as one likes: so past these every setting
// goes that may name a key or an address ([takeOutAll]). A person's own that hang together
// are settled in two or three.
const settlePasses = 4

// keysBeside says that names, variables of the seat's environment or a shell profile, hold
// keys of a provider whose key the launch brings: NO LINE OF A FILE SETS THEM, so they stay.
func keysBeside(ctx context.Context, box Sandbox, names []string) {
	if len(names) > 0 {
		log.WarnContext(ctx, "sandbox_sign_in_key_beside", "sandbox_id", box.ID(), "variables", names,
			"detail", "the seat's environment or a shell profile sets another key of a provider the run's entry signs in to, and "+
				"the harness may sign that provider's calls in with any key it has for it: take it out, or, to sign in by it "+
				"alone, set it under the name of the entry's own variable")
	}
}

// takeOutAll comments out of req's files in box EVERY SETTING THAT MAY SAY WHO SIGNS A CALL OR
// WHERE ONE GOES, but the launch's own ([harnessprofile.AddressRule.LessAll]), and says so.
func takeOutAll(ctx context.Context, req LaunchRequest, box Sandbox) error {
	by := launchedBy(req, box)
	for _, rule := range append(slices.Clone(req.Spec.AddressFiles), loginRules(req.Spec)...) {
		if !rule.Concerns(by) {
			continue
		}
		names, err := rewriteIn(ctx, box, rule.Path, addressFile, (*HomeFiles).WriteWithin, func(content []byte) ([]byte, []string, error) {
			rest, taken, lessErr := rule.LessAll(content, by)
			return rest, taken.Settings(), Because(WhySignInAddress, lessErr)
		})
		if err != nil {
			return settingsStay(fmt.Errorf("sandbox: the settings of %q in box %s lead from one to another in more steps than a "+
				"launch follows, and the engine could not comment them out; take %s out of it, and set the address at the entry "+
				"(providers.llm: its env or its login's file): %w", rule.Path, box.ID(), rule.Named(), err))
		}
		takenOut(ctx, log, box.ID(), rule.Path, names, "the settings of this file of the harness's led from one to another in "+
			"more steps than a launch follows, so each of these is commented out in it, a person's own too: every one that "+
			"may name a key or an address. A line stays so until its mark is taken away; write the ones you need with no "+
			"reference to another")
	}
	return nil
}

// settledPaths names each file holdToAddresses goes over.
func settledPaths(spec Spec) string {
	paths := slices.Collect(maps.Keys(spec.LoginPaths))
	for _, rule := range spec.AddressFiles {
		paths = append(paths, rule.Path)
	}
	slices.Sort(paths)
	return strings.Join(slices.Compact(paths), ", ")
}

// settleFiles is one pass of holdToAddresses over box's files.
// WHAT IT LEAVES IS JUDGED ONCE MORE, and anew says another pass is due: by that, more is to
// change, or a line it commented out of a `.env` file has another read that was not
// ([harnessprofile.ReadsAnew]), which the box is asked about first. beside takes the keys that
// stay beside the launch's, on every pass: an address may show once its line has gone, or
// only until then.
func (c *Coordinator) settleFiles(ctx context.Context, req LaunchRequest, box Sandbox, runner Runner, beside map[string]bool) (anew bool, err error) {
	holder, holds := Inner(box).(loginHolder)
	left := map[string][]byte{} // what the pass leaves in each file, by its path
	reads := func(rel string, before, after []byte) {
		left[rel] = after
		anew = anew || strings.HasSuffix(rel, ".env") && harnessprofile.ReadsAnew(before, after)
	}
	var judged []func() bool
	for _, rel := range slices.Sorted(maps.Keys(req.Spec.LoginPaths)) {
		rule := req.Spec.LoginPaths[rel]
		var brought, addresses []string
		for _, key := range req.given.EntryVars {
			if at := rule.AddressesOf(key); len(at) > 0 {
				brought, addresses = append(brought, key), append(addresses, at...)
			}
		}
		if len(brought) == 0 {
			continue
		}
		var own []string
		if holds {
			was := holder.LoginBrought(rel)
			own = append(slices.Sorted(maps.Keys(was.Addresses)), was.Keys...)
		}
		names, takeErr := takeOutAddresses(ctx, box, rel, rule, brought, own, reads)
		if takeErr != nil {
			slices.Sort(addresses)
			at := strings.Join(slices.Compact(addresses), ", ")
			if why, known := WhyOf(takeErr); known && why == WhySignInAddress {
				return false, fmt.Errorf("sandbox: %q in box %s may set an address for the sign-in the run's entry brings, "+
					"and what it holds can't be judged as the harness reads it: put that right in the file; set %s at the "+
					"entry (providers.llm: its env or its login's file): %w", rel, box.ID(), at, takeErr)
			}
			return false, fmt.Errorf("sandbox: %q in box %s may set an address for the sign-in the run's entry brings, "+
				"and the engine could not read it or comment that out: something in the box, such as a setup step, made "+
				"it, or a directory on its way, one the box's user cannot read and write. Have the setup steps leave it "+
				"a file that user can read and write, or a link to one, or remove it; set %s at the entry "+
				"(providers.llm: its env or its login's file): %w", rel, box.ID(), at, takeErr)
		}
		addressTakenOut(ctx, log, box.ID(), rel, names)
		judged = append(judged, func() bool {
			rest, _, restErr := rule.LessAddresses(left[rel], brought, own)
			return restErr == nil && bytes.Equal(rest, left[rel])
		})
	}
	by := launchedBy(req, box)
	rules := slices.DeleteFunc(slices.Clone(req.Spec.AddressFiles), func(rule harnessprofile.AddressRule) bool { return !rule.Concerns(by) })
	if holds && len(rules) > 0 {
		if by.Values, err = keyValues(ctx, box, holder, req.Spec.LoginPaths); err != nil {
			return false, err
		}
	}
	if len(rules) > 0 {
		rules = append(rules, loginRules(req.Spec)...)
	}
	between, err := namesBetween(ctx, box, runner, rules, by)
	if err != nil {
		return false, err
	}
	if len(rules) > 0 && !rules[0].BringsAddress(by) { // Else fitEnvironment, which asks the shell of an empty home too.
		for _, name := range rules[0].Beside(by, between) {
			beside[name] = true
		}
	}
	for _, rule := range rules {
		var settled harnessprofile.Settled
		_, err := rewriteIn(ctx, box, rule.Path, addressFile, (*HomeFiles).WriteWithin, func(content []byte) ([]byte, []string, error) {
			var settleErr error
			settled, settleErr = rule.Settle(content, by, between)
			reads(rule.Path, content, settled.Content)
			return settled.Content, nil, Because(WhySignInAddress, settleErr)
		})
		var outside *outsideHomeError
		switch {
		case err != nil && settled.LeftOnly: // The run's own start takes that out, or says that it stays.
		case errors.As(err, &outside):
			return false, Because(WhySignInAddress, fmt.Errorf("sandbox: %q in box %s is a link to a file outside the "+
				"box's home, which the engine leaves as it is, and %s: %w", rule.Path, box.ID(), outsideNeeds(settled), err))
		case err != nil && len(settled.Written) > 0:
			return false, settingsStay(fmt.Errorf("sandbox: %q in box %s could not be changed by the engine, and %s: %w",
				rule.Path, box.ID(), outsideNeeds(settled), err))
		case err != nil:
			return false, settingsStay(fmt.Errorf("sandbox: %q in box %s may name another address for the sign-in the run's "+
				"launch brings, or its provider with no address, and it could not be read or put right; write it as plain "+
				"YAML, or take %s out of it, and set the address at the entry (providers.llm: its env or its login's file): %w",
				rule.Path, box.ID(), rule.Named(), err))
		}
		takenOut(ctx, log, box.ID(), rule.Path, settled.TakenOut.Settings(), "each of these settings of the harness's is "+
			"commented out in the file, as a line of it there says too: "+reasonsOf(settled.TakenOut)+". A line stays so until "+
			"its mark is taken away. The address of a sign-in is set at its entry (providers.llm: its login's file or its env); "+
			"to keep another, "+endpointsOwnKey)
		if len(settled.Written) > 0 {
			log.InfoContext(ctx, "sandbox_sign_in_address_written", "sandbox_id", box.ID(), "file", rule.Path, "settings", settled.Written,
				"detail", "settings of the harness's name a provider whose key and address the run's launch brings, and no "+
					"address beside it, so the launch wrote its own there, or the provider's usual one beside a key of a "+
					"person's own; one that brings none takes it back")
		}
	}
	if anew {
		return true, nil
	}
	stands := &harnessprofile.AddressNames{IDs: between.IDs, Homes: between.Homes, Release: between.Release, Own: between.Own, Shell: between.Shell, Has: between.Has}
	contents := make([][]byte, len(rules))
	for i, rule := range rules {
		contents[i] = left[rule.Path]
	}
	stands.Gather(rules, contents, by)
	for i, rule := range rules {
		settled, err := rule.Settle(contents[i], by, stands)
		anew = anew || err != nil || !bytes.Equal(settled.Content, contents[i])
	}
	return anew || slices.ContainsFunc(judged, func(stays func() bool) bool { return !stays() }), nil
}

// loginRules is the rule of each `.env` file spec's harness keeps its login in, one it reads
// as it does its settings ([harnessprofile.AddressRule.OfLogin]).
func loginRules(spec Spec) []harnessprofile.AddressRule {
	var rules []harnessprofile.AddressRule
	for _, rel := range slices.Sorted(maps.Keys(spec.LoginPaths)) {
		if strings.HasSuffix(rel, ".env") && len(spec.AddressFiles) > 0 {
			rules = append(rules, spec.AddressFiles[0].OfLogin(rel))
		}
	}
	return rules
}

// outsideNeeds is what settled would change in a file the engine leaves as it is, and what
// a person does there instead.
func outsideNeeds(settled harnessprofile.Settled) string {
	var needs []string
	if len(settled.TakenOut) > 0 {
		needs = append(needs, fmt.Sprintf("these settings of it can't stay: %s. Put each right in the file, set the address "+
			"at the entry (providers.llm: its env or its login's file), %s, or change the setup step so that it does not "+
			"link the file", reasonsOf(settled.TakenOut), endpointsOwnKey))
	}
	if len(settled.Written) > 0 {
		needs = append(needs, "it names a provider whose key and address the run's launch brings, and no address beside it: "+
			"write "+strings.Join(settled.Written, ", ")+" in it")
	}
	if len(needs) == 0 {
		return "it holds an address an earlier launch wrote, which this one takes back: take it out"
	}
	return strings.Join(needs, ". And ")
}

// reasonsOf is each of taken with why it is, in one line.
func reasonsOf(taken harnessprofile.AllTakenOut) string {
	said := make([]string, 0, len(taken))
	for _, one := range taken {
		said = append(said, one.String())
	}
	return strings.Join(said, "; ")
}

// takeBackWritten takes each address an earlier launch wrote out of the settings this one
// has no other business with, since the entry it stands in has no address once nothing
// sets its variable. A file that cannot be read or changed is as its setup step left it.
func takeBackWritten(ctx context.Context, req LaunchRequest, box Sandbox, by harnessprofile.Launched) error {
	for _, rule := range req.Spec.AddressFiles {
		if rule.Concerns(by) {
			continue
		}
		if _, err := rewriteIn(ctx, box, rule.Path, addressFile, (*HomeFiles).WriteWithin, func(content []byte) ([]byte, []string, error) {
			rest, err := rule.LessWritten(content, by, &harnessprofile.AddressNames{})
			return rest, nil, err
		}); err != nil {
			log.WarnContext(ctx, "sandbox_sign_in_address_left", "sandbox_id", box.ID(), "file", rule.Path, "error", err.Error(),
				"detail", "an address an earlier launch wrote into the harness's settings may still be there, and this "+
					"launch does not bring it")
		}
	}
	return ctx.Err()
}

// launchedBy is what req's launch signs its run in box with: its environment, and what the
// login files it brought hold. OF THE ENTRY'S VARIABLES ONLY A CREDENTIAL, by its name or
// its value ([harnessprofile.AddressRule.IsKey]): a person's own key may hold a short word
// that another of them is.
func launchedBy(req LaunchRequest, box Sandbox) harnessprofile.Launched {
	by := harnessprofile.Launched{Env: req.given.Env, Login: map[string]string{}}
	for _, name := range req.given.EntryVars {
		if redact.Contains(req.given.Env[name]) || slices.ContainsFunc(req.Spec.AddressFiles, func(rule harnessprofile.AddressRule) bool {
			return rule.IsKey(name)
		}) {
			by.Keys = append(by.Keys, name)
		}
	}
	if holder, holds := Inner(box).(loginHolder); holds {
		for rel := range req.Spec.LoginPaths {
			brought := holder.LoginBrought(rel)
			by.Keys = append(by.Keys, brought.Keys...)
			maps.Copy(by.Login, brought.Addresses)
		}
	}
	return by
}

// fitted is what [fitEnvironment] leaves to the run: [RunRequest.Held] and [RunRequest.Stated].
type fitted struct {
	held   map[string]string
	stated []harnessprofile.StatedSignIn
}

// fitEnvironment makes the run's environment fit what box's files say of who signs it in.
//
// THE ENTRY'S ADDRESS GOES WITH THE ENTRY'S KEY: where a person's own signs in to that provider
// instead, it is left out ([harnessprofile.AddressRule.Overridden]), but not one the seat sets.
// THE RUN'S PROVIDER IS NAMED ([Spec.Naming]) where the launch brings its key and its address
// and nobody names one ([harnessprofile.ProviderNaming.SaidIn]), a login's file included.
// AN ADDRESS THAT A SHELL PROFILE SETS is held to what a file's is, and held is what the run's
// wrapper sets after the profile ([RunRequest.Held]). A key of the launch's that the profile
// sets anew is left out with its address, so a profile that does so only where it is asked
// leaves the run with neither. WHAT IS LEFT OF THE LAUNCH'S is what the run's settings state
// ([harnessprofile.AddressRule.Stated]).
func fitEnvironment(ctx context.Context, req LaunchRequest, box Sandbox) (fit fitted, err error) {
	by := launchedBy(req, box)
	if !slices.ContainsFunc(req.Spec.AddressFiles, func(rule harnessprofile.AddressRule) bool { return rule.Concerns(by) }) {
		return fit, nil
	}
	files, err := NewHomeFiles(box, metaName)
	if err != nil {
		return fit, err
	}
	if holder, holds := Inner(box).(loginHolder); holds {
		if by.Values, err = keyValues(ctx, box, holder, req.Spec.LoginPaths); err != nil {
			return fit, err
		}
	}
	rules := append(slices.Clone(req.Spec.AddressFiles), loginRules(req.Spec)...)
	contents, said := make([][]byte, len(rules)), false
	for i, rule := range rules {
		content, readErr := addressFile(ctx, files, rule.Path)
		if readErr != nil && !loops(readErr) {
			return fit, settingsStay(fmt.Errorf("sandbox: %q in box %s may say where the run's model is called, and it could "+
				"not be read: %w", rule.Path, box.ID(), readErr))
		}
		contents[i], said = content, said || req.Spec.Naming.SaidIn(rule, content, by)
	}
	between := &harnessprofile.AddressNames{}
	between.Gather(rules, contents, by)
	if err = ownBetween(ctx, box, rules[0], rules[0].AsksKeys(by, between), rules[0].AsksAddresses(between), by, between); err != nil {
		return fit, err
	}
	if rules[0].BringsAddress(by) {
		keysBeside(ctx, box, rules[0].Beside(by, between))
	}
	brought := by.Keys
	by = rules[0].Knowing(by, between)
	left := slices.DeleteFunc(rules[0].Overridden(by, between), func(name string) bool {
		return !slices.Contains(req.given.EntryVars, name) || req.Spec.Env[name] == ""
	})
	if len(left) > 0 {
		by.Env = maps.Clone(by.Env) // What the seat was given stays as it is.
		for _, name := range left {
			delete(req.Spec.Env, name)
			delete(by.Env, name)
		}
		log.InfoContext(ctx, "sandbox_sign_in_address_left_out", "sandbox_id", box.ID(), "variables", left,
			"detail", "the harness's files, the seat's environment or a shell profile hold a key of their own for a provider whose key and "+
				"address the entry brings, so the entry's address is left out of the run's environment: set one beside that "+
				"key, or in role.sandbox.env, to choose where it goes")
	}
	for _, name := range brought { // Of which by has no more what the profile sets anew.
		if _, anew := between.Own[name]; anew {
			delete(req.Spec.Env, name)
		}
	}
	var moved []string
	fit.held, moved = rules[0].Held(by, between)
	fit.stated = rules[0].Stated(by)
	if len(moved) > 0 {
		log.WarnContext(ctx, "sandbox_sign_in_address_held", "sandbox_id", box.ID(), "variables", moved,
			"detail", "a shell profile of the box sets these addresses of a model provider the launch brings a key for, "+
				"or takes them away, so the run sets them again as its entry and role.sandbox.env do, or leaves them out where "+
				"neither names one: set an address there, or in the harness's .env with a key of your own and no key at the entry")
	}
	variable, provider := req.Spec.Naming.Of(by) // With its address left out, none is named by the entry's key.
	if said || variable == "" {
		return fit, nil
	}
	for _, rule := range rules {
		names, lessErr := rewriteIn(ctx, box, rule.Path, addressFile, (*HomeFiles).WriteWithin, func(content []byte) ([]byte, []string, error) {
			return req.Spec.Naming.LessAuto(rule, content)
		})
		if lessErr != nil {
			return fit, Because(WhySignInAddress, fmt.Errorf("sandbox: %q in box %s leaves the run's provider to the harness, where the "+
				"launch names one, and the engine could not comment that out; take %s out of it, or name the provider "+
				"there: %w", rule.Path, box.ID(), strings.Join(names, ", "), lessErr))
		}
		takenOut(ctx, log, box.ID(), rule.Path, names, "settings that leave the run's provider to the harness name "+
			"none, and the launch names one, so those lines are commented out in the file: name a provider there to choose it "+
			"yourself")
	}
	req.Spec.Env[variable] = provider
	log.InfoContext(ctx, "sandbox_provider_named", "sandbox_id", box.ID(), "variable", variable, "provider", provider,
		"detail", "the launch brings the key and the address of this provider, and nothing in the run's environment "+
			"or the harness's settings names another, so the launch names it")
	return fit, nil
}

// settingsStay is err, of a file of the harness's settings, classed as a person's to clear
// where the box refused the file for what it is, which another launch meets again.
func settingsStay(err error) error {
	if linkRefused(err) {
		return Because(WhySignInAddress, err)
	}
	return err
}

// keyValues is what box's login files, each by its rule, set the keys they came with to: a
// setup step may have written one's value into the harness's settings.
func keyValues(ctx context.Context, box Sandbox, holder loginHolder, rules map[string]harnessprofile.FileRule) (map[string]string, error) {
	files, err := NewHomeFiles(box, metaName)
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	for _, rel := range slices.Sorted(maps.Keys(rules)) {
		keys := holder.LoginBrought(rel).Keys
		if len(keys) == 0 {
			continue
		}
		var content []byte
		if content, err = readerOf(rules[rel])(ctx, files, rel); err != nil {
			return nil, fmt.Errorf("sandbox: the login file %q in box %s could not be read for its keys: %w", rel, box.ID(), err)
		}
		var held map[string]string
		if held, err = rules[rel].KeyValues(content, keys); err != nil {
			return nil, fmt.Errorf("sandbox: the login file %q in box %s: %w", rel, box.ID(), err)
		}
		maps.Copy(values, held)
	}
	return values, nil
}

// namesBetween is what the files of rules name between them, with whose each name is that
// the profile does not know, asked of the box's own harness ([ProviderNamer]): a list of
// this build's would be behind at its next release. ONE THAT CANNOT SAY is no reason to
// end the launch: each such name is then held to the stricter reading. ONE NOBODY COULD ASK
// is ([ErrUnheard]). So it is asked where it calls a provider the launch gives no address
// ([homesBetween]).
func namesBetween(ctx context.Context, box Sandbox, runner Runner, rules []harnessprofile.AddressRule,
	by harnessprofile.Launched) (*harnessprofile.AddressNames, error) {
	between := &harnessprofile.AddressNames{}
	if len(rules) == 0 {
		return between, nil
	}
	files, err := NewHomeFiles(box, metaName)
	if err != nil {
		return nil, err
	}
	contents := make([][]byte, len(rules))
	for i, rule := range rules {
		var content []byte
		if content, err = addressFile(ctx, files, rule.Path); err != nil {
			return nil, settingsStay(fmt.Errorf("sandbox: %q in box %s may name another address for the sign-in the run's "+
				"launch brings, and it could not be read: %w", rule.Path, box.ID(), err))
		}
		contents[i] = content
	}
	between.Gather(rules, contents, by)
	if len(between.AsksNamed()) > 0 { // A name is known only by what it refers to.
		if err = ownBetween(ctx, box, rules[0], nil, rules[0].AsksAddresses(between), by, between); err != nil {
			return nil, err
		}
		rules[0].Knowing(by, between)
	}
	namer, names := runner.(ProviderNamer)
	if asks := between.Asks(); names && len(asks) > 0 {
		var ids map[string]string
		if ids, err = namer.ProviderIDs(ctx, box, asks); errors.Is(err, ErrUnheard) {
			return nil, neverAsked(box, err)
		} else if err != nil {
			log.InfoContext(ctx, "sandbox_provider_names_unknown", "sandbox_id", box.ID(), "error", err.Error(),
				"detail", "the harness in the box could not say which provider a name in its settings is, so an "+
					"address beside one stays only where the entry names it")
		}
		between.Answered(ids)
	}
	if names && rules[0].AsksRelease(by, between) {
		if between.Release, err = namer.HarnessRelease(ctx, box); errors.Is(err, ErrUnheard) {
			return nil, neverAsked(box, err)
		} else if err != nil {
			log.InfoContext(ctx, "sandbox_harness_release_unknown", "sandbox_id", box.ID(), "error", err.Error(),
				"detail", "the harness in the box did not say its release, so a key and its address in its settings that "+
					"stay from a release on are commented out, as on an older one")
		}
	}
	var asks, addresses []string
	for i, rule := range rules {
		if asks = append(asks, rule.AsksOwn(contents[i], by, between)...); len(bytes.TrimSpace(contents[i])) > 0 {
			asks, addresses = append(asks, rules[0].AsksKeys(by, between)...), rules[0].AsksAddresses(between)
		}
	}
	if err = ownBetween(ctx, box, rules[0], asks, addresses, by, between); err != nil {
		return nil, err
	}
	if names {
		if err = homesBetween(ctx, box, namer, rules, contents, by, between); err != nil {
			return nil, err
		}
	}
	return between, nil
}

// neverAsked is err, of a question nothing in box heard ([ErrUnheard]), as the launch's end: the
// next one would fare no better, and a mark stays in a person's file, so none may come of it.
func neverAsked(box Sandbox, err error) error {
	return fmt.Errorf("sandbox: the harness in box %s could not be asked about its settings: %w", box.ID(), err)
}

// ownBetween asks box's login shell what it has in each variable of names, a key's, and of
// addresses, for between: the harness starts in such a shell, and a profile may set one anew.
// A NAME RULE'S PROFILE DOESN'T KNOW IS COUNTED, not said: a setting may hold a key in its place.
func ownBetween(ctx context.Context, box Sandbox, rule harnessprofile.AddressRule, names, addresses []string,
	by harnessprofile.Launched, between *harnessprofile.AddressNames) error {
	if len(names) == 0 && len(addresses) == 0 {
		return nil
	}
	slices.Sort(names)
	names = slices.Compact(names)
	var err error
	if between.Own, between.Shell, between.Has, err = ownVariables(ctx, box, names, addresses, by); err != nil {
		if len(names) == 0 {
			names = by.Keys
		}
		known := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return !rule.KnowsVariable(name) })
		if others := len(names) - len(known); others > 0 {
			known = append(known, fmt.Sprintf("%d more that the harness's settings name", others))
		}
		return settingsStay(fmt.Errorf("sandbox: the run may sign in by %s, and the login shell of box %s did not say what it "+
			"has there: have its profile leave a shell that runs a command, or set them in the harness's login file: %w",
			strings.Join(known, ", "), box.ID(), err))
	}
	return nil
}

// ownAnswered ends [ownVariables]'s answer.
const ownAnswered = "crewlet-variables-asked"

// ownVariables is each of names, a key's variable, that a program box's login shell starts
// finds holding NONE OF THE KEYS BY BRINGS, and what the harness has in it there
// ([harnessprofile.Holding]); and each of addresses it finds holding another value than by
// gives it, with that value, and has whether each of those is set there, to nothing too. A KEY
// IS ANSWERED BY ITS NAME ALONE, never a value. Asked in a shell of its own, which has what
// the profile exports and no more, and against the launch's keys as the launch has them, by
// names of the question's own: the profile may have set the key's.
func ownVariables(ctx context.Context, box Sandbox, names, addresses []string, by harnessprofile.Launched) (
	own map[string]harnessprofile.Holding, moved map[string]string, has map[string]bool, err error) {
	env := maps.Clone(by.Env)
	if env == nil {
		env = map[string]string{}
	}
	var held []string
	for _, key := range by.Keys {
		for _, value := range []string{by.Env[key], by.Values[key]} {
			if value = strings.TrimSpace(value); value != "" {
				name := fmt.Sprintf("CREWLET_ASKED_%d", len(held))
				env[name], held = value, append(held, `*"$`+name+`"*`)
			}
		}
	}
	var ask strings.Builder
	for _, name := range names {
		ask.WriteString(`case "$` + name + `" in `)
		if len(held) > 0 {
			ask.WriteString(strings.Join(held, "|") + ") ;; ")
		}
		ask.WriteString("*) " + harnessprofile.AskHolding(name) + ";; esac\n")
	}
	if len(addresses) > 0 { // On one line each, a line's end within one no address's; an unset one's name alone.
		ask.WriteString("for n in " + strings.Join(addresses, " ") + `; do eval "v=\${$n+=\${$n}}"; ` +
			`printf '%s%s\n' "$n" "$(printf %s "$v" | tr '\n' ' ')"; done` + "\n")
	}
	res, err := box.Exec(ctx, BoundedInBox(shellword.Login("sh -c "+shellword.Quote(ask.String()+"echo "+ownAnswered)+" < /dev/null"),
		ControlTimeout), ExecOptions{Env: env, TimeoutSec: ControlTimeout.Seconds()})
	if err != nil {
		return nil, nil, nil, err
	}
	said, _ := shellword.LoginSaid(res.Stdout)
	said, _, answered := strings.Cut(said, ownAnswered+"\n")
	if !answered {
		return nil, nil, nil, fmt.Errorf("it gave no answer (exit %d)", res.ExitCode)
	}
	own, moved, has = map[string]harnessprofile.Holding{}, map[string]string{}, map[string]bool{}
	for line := range strings.Lines(said) {
		line = strings.TrimSpace(line)
		if name, value, set := strings.Cut(line, "="); slices.Contains(addresses, name) {
			has[name] = set
			if value = strings.TrimSpace(value); value != strings.TrimSpace(strings.ReplaceAll(by.Env[name], "\n", " ")) {
				moved[name] = value
			}
		} else if name, held, two := strings.Cut(line, " "); two && slices.Contains(names, name) {
			own[name] = harnessprofile.HoldingSaid(held)
		}
	}
	return own, moved, has, nil
}

// homesBetween asks the box's harness where it calls each provider the launch signs in and
// gives no address, so that a file that writes that very address out keeps it, and each one
// whose address is to be written in. ONLY WHERE contents NEED IT: the ask is a start of the
// harness.
func homesBetween(ctx context.Context, box Sandbox, namer ProviderNamer, rules []harnessprofile.AddressRule, contents [][]byte,
	by harnessprofile.Launched, between *harnessprofile.AddressNames) error {
	var asks []string
	for i, rule := range rules {
		asks = append(asks, rule.AsksUsual(contents[i], by, between)...)
		if own := rule.AsksHomes(by); len(own) > 0 {
			// A file that does not read ends the launch in its own words.
			if _, names, err := rule.LessAddress(contents[i], by, between); err == nil && len(names) > 0 {
				asks = append(asks, own...)
			}
		}
	}
	if len(asks) == 0 {
		return nil
	}
	slices.Sort(asks)
	var err error
	if between.Homes, err = namer.ProviderHomes(ctx, box, slices.Compact(asks)); errors.Is(err, ErrUnheard) {
		return neverAsked(box, err)
	} else if err != nil {
		log.InfoContext(ctx, "sandbox_provider_homes_unknown", "sandbox_id", box.ID(), "error", err.Error(),
			"detail", "the harness in the box could not say where it calls the providers of the run's keys, so an "+
				"address in its settings stays only where the entry names it")
	}
	return nil
}

// takeOutAddresses comments out each address of a key of brought in box's file at
// rel but the launch's own, answering their names.
func takeOutAddresses(ctx context.Context, box Sandbox, rel string, rule harnessprofile.FileRule, brought, own []string,
	reads func(rel string, before, after []byte)) ([]string, error) {
	return rewriteIn(ctx, box, rel, readerOf(rule), (*HomeFiles).WriteFile, func(content []byte) ([]byte, []string, error) {
		rest, names, err := rule.LessAddresses(content, brought, own)
		reads(rel, content, rest)
		return rest, names, Because(WhySignInAddress, err)
	})
}

// readsFile reads the file at rel of a home.
type readsFile func(ctx context.Context, files *HomeFiles, rel string) ([]byte, error)

// addressFile reads a file held to its launch's addresses, and NO MORE OF IT THAN SUCH A FILE
// MAY BE ([harnessprofile.MaxAddressFileBytes]).
func addressFile(ctx context.Context, files *HomeFiles, rel string) ([]byte, error) {
	read, err := files.ReadTail(ctx, rel, harnessprofile.MaxAddressFileBytes+1)
	if err != nil {
		return nil, err
	}
	if err = harnessprofile.Fits(read.Data); err != nil {
		return nil, Because(WhySignInAddress, err)
	}
	return read.Data, nil
}

// readerOf is how the login file of rule is read: as an [addressFile] where its harness keeps
// settings of that kind beside it.
func readerOf(rule harnessprofile.FileRule) readsFile {
	if rule.Pool != nil {
		return addressFile
	}
	return func(ctx context.Context, files *HomeFiles, rel string) ([]byte, error) {
		return files.ReadFile(ctx, rel)
	}
}

// rewriteIn writes by write what less makes of box's file at rel, read by read through whatever
// links the file is kept behind ([HomeFiles]), where that differs, answering what less
// names where the write failed too.
func rewriteIn(ctx context.Context, box Sandbox, rel string, read readsFile, write func(*HomeFiles, context.Context, string, []byte) error,
	less func([]byte) ([]byte, []string, error)) ([]string, error) {
	files, err := NewHomeFiles(box, metaName)
	if err != nil {
		return nil, err
	}
	content, err := read(ctx, files, rel)
	switch {
	case loops(err):
		return nil, nil // so the harness reads no address there either
	case err != nil:
		return nil, err
	}
	rest, names, err := less(content)
	if err != nil || bytes.Equal(rest, content) {
		return nil, err
	}
	return names, write(files, ctx, rel, rest)
}

// loops reports whether err says that a home file's links lead round to one another,
// where no process of the box opens a file either.
func loops(err error) bool {
	var refused *PathRefusedError
	return errors.As(err, &refused) && refused.Refusal == PathLoops
}

// Each step of a change of a box's login, as [boxLayout.loginStep] is told it.
const (
	loginPlaced        = "placed" // told each time a path is, the step before its open
	loginWrittenBack   = "written back"
	loginLessened      = "lessened" // a file's settings are worked out, and not yet written
	loginTakenOut      = "taken out"
	loginLeft          = "left" // each place it lay at is clean, or the box marked
	loginRecordRemoved = "record removed"
	loginRecorded      = "recorded"
	loginSeeded        = "seeded"
	loginKeptApart     = "kept apart"  // its box ended, and it waits ([boxLayout.keepApart])
	loginMovedApart    = "moved apart" // its files are beside its record
	loginLetGo         = "let go"      // it waits no more, and the rest is back in boxes/
)

func (l boxLayout) loginStepped(step string) {
	if l.loginStep != nil {
		l.loginStep(step)
	}
}

// dropLogin takes out of the box at layout every login it was seeded with, and
// every one at a path of kept, by its record's rule or kept's. In this order: its
// logins' values read and told ([Spec.Handing]), what was refreshed written back, the files taken out, each place
// they lay at looked at ([boxLayout.leave]), and then their record removed. A box ended
// between any two writes back what its record says and nothing else: no login is put in
// it while the record names the last one.
//
// A path that leads out of the home is left alone ([boxLayout.loginPlace]). One in it
// that the engine cannot get at FAILS THE DROP, since the home may hold a login still:
// the box is not kept, nor continued in. But where stepped says that setup steps just
// ran, they left it so, and it stays theirs. Which file is the login's, and which goes
// beside it, is [boxLayout.copiesToDrop]'s to say.
func dropLogin(ctx context.Context, layout boxLayout, kept map[string]harnessprofile.FileRule, stepped bool) (droppedLogin, error) {
	if !stepped {
		if err := layout.unmarked(); err != nil {
			return droppedLogin{}, err
		}
	}
	seeded, err := seededLogins(layout)
	if err != nil {
		return droppedLogin{}, fmt.Errorf("sandbox: reading which login box %s was seeded with: %w", layout.id, err)
	}
	by := map[string]harnessprofile.FileRule{}
	maps.Copy(by, kept)
	for rel, rec := range seeded {
		by[rel] = rec.Rule
	}
	home, err := layout.openHome()
	if err != nil {
		return droppedLogin{}, fmt.Errorf("sandbox: opening box %s's home: %w", layout.id, err)
	}
	defer func() { _ = home.Close() }()
	places, err := layout.placed(home, slices.Sorted(maps.Keys(by)), !stepped)
	if err != nil {
		return droppedLogin{}, err
	}
	lessSettingsAlone(home, places, seeded, by)
	lay := maps.Clone(places)
	held, left, err := layout.copiesToDrop(ctx, home, places, seeded, stepped)
	if err != nil {
		return droppedLogin{}, err
	}
	dropped := readLogins(home, seeded, by, places, left)
	if err = layout.names(ctx, dropped.values, dropped.unread); err != nil {
		return droppedLogin{}, err
	}
	theirs := refreshed(seeded, held)
	if behind := layout.waitsFor(theirs); behind != nil {
		err = layout.writeBackAmong(ctx, home, theirs, held, behind) // the newest first, this box's or another's
	} else {
		err = errors.Join(collectCopies(ctx, layout, seeded, held)...)
	}
	if err != nil {
		return droppedLogin{}, fmt.Errorf("sandbox: box %s keeps its login: %w", layout.id, err)
	}
	layout.loginStepped(loginWrittenBack)
	shut := map[string]error{}
	whole, lessened, err := takeOutMixed(ctx, layout, home, places, seeded, by, stepped, shut)
	if err != nil {
		return droppedLogin{}, err
	}
	old, alsoLessened, err := takeOutMixed(ctx, layout, home, left, seeded, by, stepped, shut)
	if err != nil {
		return droppedLogin{}, err
	}
	if err = removeLoginFiles(layout, slices.Concat(whole, old), stepped, shut); err != nil {
		return droppedLogin{}, err
	}
	dropped.shut = map[string]shutLogin{}
	for rel, at := range places {
		if why := shut[at]; why != nil {
			content, present, readErr := readBoxFile(home, at)
			dropped.shut[rel] = shutLogin{why: why, given: readErr == nil && present && seeded[rel].Seed != "" &&
				seedDigest(by[rel], content) == seeded[rel].Seed}
		}
	}
	layout.loginStepped(loginTakenOut)
	done := slices.Concat(lessened, alsoLessened) // what those hold yet is another service's
	for _, rel := range slices.Sorted(maps.Keys(seeded)) {
		for _, was := range slices.Compact([]string{seeded[rel].At, lay[rel]}) {
			if err = layout.leave(home, rel, was, seeded[rel], done, stepped); err != nil {
				return droppedLogin{}, err
			}
		}
	}
	layout.loginStepped(loginLeft)
	if err = removeLoginRecord(layout); err != nil {
		return droppedLogin{}, err
	}
	layout.loginStepped(loginRecordRemoved)
	for _, rel := range dropped.unrecorded {
		localLog.Warn("local_sandbox_unrecorded_login_removed", "sandbox_id", layout.id, "file", rel,
			"detail", "the harness's login file held one the engine did not write, and the box's last job was "+
				"signed in by its entry, so it may be the entry's; if a setup step wrote it, have the step put "+
				"the agent's sign-in in role.sandbox.env instead, which every job of a box is handed")
	}
	return dropped, nil
}

// lessSettingsAlone drops from places each file no record names that holds settings
// and no login, as one a setup step wrote: it is no sign-in, so it stays.
func lessSettingsAlone(home *os.Root, places map[string]string, seeded map[string]seededCredential,
	rules map[string]harnessprofile.FileRule) {

	maps.DeleteFunc(places, func(rel, at string) bool {
		if _, recorded := seeded[rel]; recorded {
			return false
		}
		content, present, err := readBoxFile(home, at)
		return err == nil && present && !mayHoldLogin(rules[rel], content)
	})
}

// broughtTo is what the login at rel brought the box by seeded, its record; nil where
// it says nothing of that.
func broughtTo(seeded map[string]seededCredential, rel string) *harnessprofile.Brought {
	return seeded[rel].Brought
}

// takeOutMixed takes the login, and the settings it came with, out of each file at
// places that holds more ([harnessprofile.FileRule.Without]), and answers where those
// lie that are to go whole, every other and one that does not read in its format, and
// where those it took one out of. One whose place changed since, or that the box's user
// may not write, is an error, but where stepped left ([dropLogin]), the last in shut.
func takeOutMixed(ctx context.Context, layout boxLayout, home *os.Root, places map[string]string,
	seeded map[string]seededCredential, rules map[string]harnessprofile.FileRule, stepped bool, shut map[string]error,
) ([]string, []string, error) {

	var whole, lessened []string
	for _, rel := range slices.Sorted(maps.Keys(places)) {
		at := places[rel]
		content, present, err := readBoxFile(home, at)
		var rest []byte
		if err == nil && present {
			var others []string
			if rest, _, others, err = rules[rel].Without(content, broughtTo(seeded, rel)); err == nil {
				addressTakenOut(ctx, localLog, layout.id, rel, others)
			}
		}
		switch {
		case movedSince(err) && stepped:
			layout.saysUnplaced(rel, loginMoved(rel))
			continue
		case movedSince(err):
			return nil, nil, fmt.Errorf("sandbox: box %s keeps its login: %w", layout.id, loginMoved(rel))
		case err != nil || rest == nil:
			whole = append(whole, at)
			continue
		}
		layout.loginStepped(loginLessened)
		switch err = writeBoxFile(home, at, rest); {
		case movedSince(err) && stepped:
			layout.saysUnplaced(rel, loginMoved(rel))
		case holdsNoLogin(err) && stepped:
			shut[at] = err
		case err != nil:
			return nil, nil, refusedLogin(fmt.Errorf("sandbox: taking the login out of %s in box %s: %w", rel, layout.id, err))
		default:
			lessened = append(lessened, at)
		}
	}
	return whole, lessened, nil
}

// addressTakenOut says that names, each the address of a sign-in, were commented out
// in file, of the harness's in box, for none nothing: never a value, nor who
// wrote them, since the file may be a person's own behind a link.
func addressTakenOut(ctx context.Context, to *slog.Logger, box, file string, names []string) {
	takenOut(ctx, to, box, file, names, "a file of the harness's names another address for a sign-in the run's entry "+
		"brings, so those lines are commented out in it, with each other key of that provider's, since the harness may "+
		"use any of them; to use an address of your own, set it at the entry (providers.llm: its login's file or its env), "+
		"or, for a sign-in of the agent's own, in role.sandbox.env or the step's env")
}

// endpointsOwnKey is the way to keep a setting of the harness's that calls an endpoint of
// a person's own: a key the launch sees is that endpoint's.
const endpointsOwnKey = "give an endpoint of your own a key of its own, written out beside its address or in a " +
	"variable that the entry's env, role.sandbox.env or the harness's .env sets"

// takenOut says that names, settings of file by their places or variables the profile knows,
// were commented out in it, and in detail why and what keeps them; for none nothing.
func takenOut(ctx context.Context, to *slog.Logger, box, file string, names []string, detail string) {
	if len(names) > 0 {
		to.WarnContext(ctx, "sandbox_sign_in_address_taken_out", "sandbox_id", box, "file", file, "variables", names, "detail", detail)
	}
}

// readLogins is what the files at each of places in a box's home hold of a login, by
// rules, seeded being the box's record of the logins it was given.
func readLogins(home *os.Root, seeded map[string]seededCredential, rules map[string]harnessprofile.FileRule,
	places ...map[string]string) droppedLogin {

	var out droppedLogin
	for _, at := range places {
		for _, rel := range slices.Sorted(maps.Keys(at)) {
			content, present, err := readBoxFile(home, at[rel])
			if _, recorded := seeded[rel]; !recorded && (err != nil || present) {
				out.unrecorded = append(out.unrecorded, rel)
			}
			switch {
			case err != nil:
				out.unread = errors.Join(out.unread, fmt.Errorf("the login taken out of the box at %s could not be read: %w", rel, err))
			case present:
				// ONLY WHAT GOES of a mixed file: the rest stays in the box, and is no
				// secret to scrub a session of.
				if _, taken, _, takenErr := rules[rel].Without(content, broughtTo(seeded, rel)); takenErr == nil {
					content = taken
				}
				out.values = append(out.values, loginValuesOf(content)...)
			}
		}
	}
	return out
}

// holdLogin is [loginHolder.HoldLogin] of the box at layout, answering beside it
// the logins the box holds by its record as this left it, on an error too.
func holdLogin(ctx context.Context, layout boxLayout, files map[string]string,
	rules, kept map[string]harnessprofile.FileRule, another, stepped bool,
) (map[string]seededCredential, droppedLogin, error) {
	seeded, err := seededLogins(layout)
	if err != nil {
		return nil, droppedLogin{}, fmt.Errorf("sandbox: reading which login box %s was seeded with: %w", layout.id, err)
	}
	if !stepped {
		if err = layout.unmarked(); err != nil {
			return seeded, droppedLogin{}, err
		}
	}
	if len(files) > 0 {
		layout.beforeLogin(ctx) // what waits may be the login this launch is to sign in by
	}
	if !another && loginCurrent(ctx, layout, seeded, files) {
		copies, stillErr := layout.stillAt(ctx, seeded, stepped)
		return seeded, droppedLogin{copies: copies}, stillErr
	}
	var dropped droppedLogin
	replaced := len(seeded) > 0
	if another || replaced {
		theirs := kept
		if !another {
			theirs = nil
		}
		if dropped, err = dropLogin(ctx, layout, theirs, stepped); err != nil {
			return seeded, droppedLogin{}, err
		}
	}
	had := seeded
	seeded = nil
	if len(files) > 0 {
		seeded, dropped.keptOut, err = seedLoginless(ctx, layout, files, rules, kept, had, dropped.shut)
	}
	if err == nil && replaced && dropped.keptOut == "" && len(dropped.shut) == 0 {
		localLog.Info("local_sandbox_login_replaced", "sandbox_id", layout.id,
			"detail", "the login the box held is not the one this launch signs in by, so it was taken out")
	}
	return seeded, dropped, err
}

// stillAt records where the files of seeded lie as a launch goes on with them, since a
// setup step or the last run may have moved one behind a link: a harness that writes a
// file in the link's place leaves the one it led to, which only the record then names
// ([boxCopy]). So a place it names no more is settled first: a known copy there goes
// ([boxLayout.known]), its values answered, and anything else is [boxLayout.leave]'s.
func (l boxLayout) stillAt(ctx context.Context, seeded map[string]seededCredential, stepped bool) ([]string, error) {
	if len(seeded) == 0 {
		return nil, nil
	}
	home, err := l.openHome()
	if err != nil {
		return nil, fmt.Errorf("sandbox: opening box %s's home: %w", l.id, err)
	}
	defer func() { _ = home.Close() }()
	places := map[string]string{}
	for rel := range seeded {
		at, placeErr := l.loginPlace(home, rel)
		var unplaced *unplacedLoginError
		if errors.As(placeErr, &unplaced) {
			continue // ITS OLD PLACE STAYS ON RECORD, and the others' new ones go there
		} else if placeErr != nil {
			return nil, fmt.Errorf("sandbox: looking where box %s's login lies: %w", l.id, placeErr)
		}
		places[rel] = at
	}
	var gone []string
	moved, taken := map[string]string{}, slices.Collect(maps.Values(places))
	for _, rel := range slices.Sorted(maps.Keys(places)) {
		rec, done := seeded[rel], taken
		if rec.At == places[rel] {
			continue
		}
		c := l.copyOf(home, rel, places[rel], rec, taken)
		same, old := false, c.elsewhere()
		if old != nil {
			if same, err = l.known(ctx, home, *old, rec, c); err != nil && !stepped {
				return gone, err
			} else if err != nil {
				localLog.Info("local_sandbox_credential_unasked", "sandbox_id", l.id, "file", rel, "at", old.at,
					"error", err.Error(), "detail", "its old place stays on the box's record, and the box's keep asks again")
				continue
			}
		}
		if same {
			values, lessened, takeErr := takeOutCopy(ctx, l, home, rel, old.at, seeded, stepped)
			if takeErr != nil {
				return gone, takeErr
			}
			gone, done = append(gone, values...), slices.Concat(taken, lessened)
		}
		if err = l.leave(home, rel, rec.At, rec, done, stepped); err != nil {
			return gone, err
		}
		moved[rel] = places[rel]
	}
	if len(moved) == 0 {
		return nil, nil
	}
	l.loginStepped(loginLeft)
	nowAt(seeded, moved)
	if err = recordCredentialMap(l, seeded); err != nil {
		return gone, fmt.Errorf("sandbox: recording where box %s's login lies: %w", l.id, err)
	}
	return gone, nil
}

// takeOutCopy takes the copy of rel's login at at out of the box, as [dropLogin] does the
// login, and answers the values it held, and at where the file holds more and stays.
func takeOutCopy(ctx context.Context, layout boxLayout, home *os.Root, rel, at string,
	seeded map[string]seededCredential, stepped bool) (values, lessened []string, err error) {

	place, rules := map[string]string{rel: at}, map[string]harnessprofile.FileRule{rel: seeded[rel].Rule}
	read := readLogins(home, seeded, rules, place)
	values = read.values
	if err = layout.names(ctx, values, read.unread); err != nil {
		return nil, nil, err
	}
	shut := map[string]error{} // which the caller marks the box for ([boxLayout.leave])
	whole, lessened, err := takeOutMixed(ctx, layout, home, place, seeded, rules, stepped, shut)
	if err == nil {
		err = removeFiles(layout, home, whole, stepped, shut)
	}
	return values, lessened, err
}

// sourcesOf is the shared file each of seeded came from, by its path in the home.
func sourcesOf(seeded map[string]seededCredential) map[string]string {
	files := map[string]string{}
	for rel, rec := range seeded {
		files[rel] = rec.Source
	}
	return files
}

// loginCurrent reports whether the box at layout still holds the login that is
// files: it was seeded with those, the shared login is what it was then, and each
// file is one sign-in with the shared one still ([seededCredential.signsInAs]). A
// login file in other bytes counts as another even where it says the same: the
// shared one goes in then. A shared login that cannot be read leaves the box's
// copy, the only one there is to run on, where it is there.
func loginCurrent(ctx context.Context, layout boxLayout, seeded map[string]seededCredential,
	files map[string]string) bool {

	if !maps.EqualFunc(seeded, files, func(held seededCredential, source string) bool {
		return held.Source == source
	}) {
		return false
	}
	if len(files) == 0 {
		return true
	}
	home, err := layout.openHome()
	if err != nil {
		return false
	}
	defer func() { _ = home.Close() }()
	for _, login := range loginsOf(files) {
		var shared map[string][]byte
		unlock, err := hostbox.LockCredentials(ctx, login.dir)
		if err == nil {
			shared, err = hostbox.ReadCredentials(login.dir, login.names())
			unlock()
		}
		if err != nil {
			localLog.Warn("local_sandbox_credential_unread", "sandbox_id", layout.id, "dir", login.dir,
				"error", err.Error(), "detail", "the box goes on with the login its last job had")
		} else if !login.stillSeed(seeded, shared) {
			return false
		}
		for relative, source := range login.files {
			if seeded[relative].Seed == "" {
				continue
			}
			content, present, boxErr := layout.readLogin(home, relative)
			if boxErr != nil || !present ||
				err == nil && !seeded[relative].signsInAs(content, shared[filepath.Base(source)]) {
				return false
			}
		}
	}
	return true
}

// signsInAs reports whether content, a box's copy of a file it was seeded with, is
// one sign-in with shared, the shared copy now: a login still, of its account, each
// key at the address it came with ([harnessprofile.FileRule.SignsInAs]). Asked of a
// login to run on, never of a write-back: a refresh is the login's wherever it signs in.
func (s seededCredential) signsInAs(content, shared []byte) bool {
	if mayHoldLogin(s.Rule, shared) && !mayHoldLogin(s.Rule, content) {
		return false
	}
	return s.Rule.SignsInAs(content, shared, s.brought())
}

// seedLoginless seeds the login that is files into the box at layout, which has no
// record of one now, answering the logins the box holds then by its record. A file at
// any of them, or at a path of kept, that holds a login was written by the harness
// or by a setup step, and may be the agent's own: nothing is seeded then, and the
// file is answered ([droppedLogin.keptOut]). But at a path of had, the record taken
// out just now, what is left beside it is another service's key, and stays there,
// unless shut says why the login itself is in yet.
//
// THE RECORD BEFORE THE FILES: a box ended between the two holds less than its
// record says, which no write-back and no next launch takes for a login
// ([loginCurrent]); one holding a login no record names would keep it as its agent's.
func seedLoginless(ctx context.Context, layout boxLayout, files map[string]string,
	rules, kept map[string]harnessprofile.FileRule, had map[string]seededCredential, shut map[string]shutLogin,
) (map[string]seededCredential, string, error) {

	seeded, holds := map[string]seededCredential{}, false
	var seeds []loginSeed
	for _, login := range loginsOf(files) {
		seed, err := readLoginSeed(ctx, login, rules)
		if err != nil {
			return nil, "", fmt.Errorf("sandbox: seeding box %s with the login of %s: %w", layout.id, login.dir, err)
		}
		maps.Copy(seeded, seed.record)
		seeds, holds = append(seeds, seed), holds || seed.holds()
	}
	by := map[string]harnessprofile.FileRule{}
	maps.Copy(by, kept)
	for rel, rec := range seeded {
		by[rel] = rec.Rule
	}
	held, why, err := heldLoginFile(layout, by, had, shut)
	if err != nil {
		return nil, "", err
	}
	if held != "" {
		if !holds {
			return nil, "", nil // NO LOGIN WAS LEFT OUT: nobody has signed the entry in
		}
		detail := "the box holds a login there that the engine did not write, or the path leads to none it " +
			"may read, so the login of the launch's entry was not put in: the job signs in by what is there, or " +
			"by none; if a setup step wrote it, set the agent's sign-in in role.sandbox.env instead"
		if shut[held].given {
			detail = "the entry was signed in anew, and the job signs in by the login the box was given before: have " +
				"the setup steps leave its directory one the box's user can write, and the new one is put in"
		}
		localLog.Warn("local_sandbox_login_not_put_in", "sandbox_id", layout.id, "file", held, "reason", why, "detail", detail)
		return nil, held, nil
	}
	places, err := layout.takesLogin(files)
	var unplaced *unplacedLoginError
	if errors.As(err, &unplaced) { // made so since
		layout.saysUnplaced(unplaced.path, unplaced)
		return nil, unplaced.path, nil
	}
	if err != nil {
		return nil, "", fmt.Errorf("sandbox: looking where box %s's login goes: %w", layout.id, err)
	}
	for _, seed := range seeds {
		if err = layout.handed(ctx, seed); err != nil {
			return nil, "", err
		}
		nowAt(seed.record, places)
		maps.Copy(seeded, seed.record)
	}
	if err = recordCredentialMap(layout, seeded); err != nil {
		return nil, "", fmt.Errorf("sandbox: recording the login box %s is seeded with: %w", layout.id, err)
	}
	layout.loginStepped(loginRecorded)
	for _, seed := range seeds {
		err = seed.put(ctx, layout)
		if errors.As(err, &unplaced) {
			// WHOLE OR NOT AT ALL: what is in already goes again, its record with it.
			layout.saysUnplaced(unplaced.path, unplaced)
			if _, err = dropLogin(ctx, layout, nil, true); err != nil {
				return seeded, "", err
			}
			return nil, unplaced.path, nil
		}
		if err != nil {
			return seeded, "", fmt.Errorf("sandbox: seeding box %s: %w", layout.id, err)
		}
	}
	layout.loginStepped(loginSeeded)
	return seeded, "", nil
}

// heldLoginFile is the first path of rules at which a box holds a login, by its
// rule, and none of had but one of shut, or that lies nowhere in it or cannot be read,
// and why it is that; "" for none.
func heldLoginFile(layout boxLayout, rules map[string]harnessprofile.FileRule, had map[string]seededCredential,
	shut map[string]shutLogin) (rel, why string, err error) {

	home, err := layout.openHome()
	if err != nil {
		return "", "", fmt.Errorf("sandbox: opening box %s's home: %w", layout.id, err)
	}
	defer func() { _ = home.Close() }()
	for _, at := range slices.Sorted(maps.Keys(rules)) {
		if in, ok := shut[at]; ok && in.given {
			return at, "an older sign-in of this entry stays there, since its directory cannot be written: " + in.why.Error(), nil
		} else if ok {
			return at, "the login there cannot be taken out: " + in.why.Error(), nil
		}
		content, present, readErr := layout.readLogin(home, at)
		if readErr != nil {
			return at, readErr.Error(), nil // ONE THAT DOES NOT READ is none of the engine's to replace
		}
		if _, beside := had[at]; present && !beside && mayHoldLogin(rules[at], content) {
			return at, "it holds a login the engine did not write", nil
		}
	}
	return "", "", nil
}

// mayHoldLogin reports whether content, a copy of rule's file, holds a login or
// does not read, when what it holds is none of the engine's to say.
func mayHoldLogin(rule harnessprofile.FileRule, content []byte) bool {
	held, err := rule.HoldsLogin(content)
	return held || err != nil
}

// DropLogin implements [loginHolder].
func (b *directBox) DropLogin(ctx context.Context, kept map[string]harnessprofile.FileRule) (droppedLogin, error) {
	dropped, err := dropLogin(ctx, b.layout, kept, false)
	if err == nil {
		b.credentials = nil
	}
	return dropped, err
}

// DropLogin implements [loginHolder].
func (b *containerBox) DropLogin(ctx context.Context, kept map[string]harnessprofile.FileRule) (droppedLogin, error) {
	dropped, err := dropLogin(ctx, b.layout, kept, false)
	if err == nil {
		b.credentials = nil
	}
	return dropped, err
}

// TellLogins implements [loginHolder].
func (b *directBox) TellLogins(handing Handing) {
	b.layout.handing = handing
}

// HoldSeeded implements [loginHolder].
func (b *directBox) HoldSeeded(ctx context.Context, files map[string]string,
	rules, kept map[string]harnessprofile.FileRule) (dropped droppedLogin, err error) {
	if none, unseeded := unseededLogin(b.credentials, files); unseeded {
		return none, nil
	}
	b.credentials, dropped, err = holdLogin(ctx, b.layout, files, rules, kept, false, true)
	return dropped, err
}

// LoginBrought implements [loginHolder].
func (b *directBox) LoginBrought(rel string) harnessprofile.Brought {
	return b.credentials[rel].brought()
}

// HoldLogin implements [loginHolder].
func (b *directBox) HoldLogin(ctx context.Context, files map[string]string,
	rules, kept map[string]harnessprofile.FileRule, another bool) (dropped droppedLogin, err error) {
	b.credentials, dropped, err = holdLogin(ctx, b.layout, files, rules, kept, another, false)
	return dropped, err
}

// TellLogins implements [loginHolder].
func (b *containerBox) TellLogins(handing Handing) {
	b.layout.handing = handing
}

// HoldSeeded implements [loginHolder].
func (b *containerBox) HoldSeeded(ctx context.Context, files map[string]string,
	rules, kept map[string]harnessprofile.FileRule) (dropped droppedLogin, err error) {
	if none, unseeded := unseededLogin(b.credentials, files); unseeded {
		return none, nil
	}
	b.credentials, dropped, err = holdLogin(ctx, b.layout, files, rules, kept, false, true)
	return dropped, err
}

// LoginBrought implements [loginHolder].
func (b *containerBox) LoginBrought(rel string) harnessprofile.Brought {
	return b.credentials[rel].brought()
}

// HoldLogin implements [loginHolder].
func (b *containerBox) HoldLogin(ctx context.Context, files map[string]string,
	rules, kept map[string]harnessprofile.FileRule, another bool) (dropped droppedLogin, err error) {
	b.credentials, dropped, err = holdLogin(ctx, b.layout, files, rules, kept, another, false)
	return dropped, err
}

// unseededLogin is what a box that was given none of files, seeded being its record,
// answers for them: that they were kept out ([seedCredentials] said why), and whether
// that is so. A login nobody signed in to is on the record too.
func unseededLogin(seeded map[string]seededCredential, files map[string]string) (droppedLogin, bool) {
	if len(seeded) > 0 || len(files) == 0 {
		return droppedLogin{}, false
	}
	return droppedLogin{keptOut: slices.Min(slices.Collect(maps.Keys(files)))}, true
}
