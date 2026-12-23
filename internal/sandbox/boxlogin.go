package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// loginHolder is a box a login is seeded into ([Spec.CredentialFiles]). A launch
// that continues in one has it hold what the launch signs in by
// ([Coordinator.settleLogin]): on an error of either method the box is not
// continued in. What the last job refreshed is written back before any login is
// taken out, and where that fails nothing is.
type loginHolder interface {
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

	// HoldSeeded is HoldLogin of a box just made, once its setup steps ran: what they
	// did to the login it was seeded with is judged as the next launch in the box
	// would. One seeded with none is left as it is.
	HoldSeeded(ctx context.Context, files map[string]string, rules, kept map[string]harnessprofile.FileRule) (droppedLogin, error)
}

// droppedLogin is what a box's logins held as they were taken out of it, for the
// scrub of the job that continues there ([Coordinator.sealHanded]): the session it
// resumes may name a token that is now in neither the box nor the shared login.
type droppedLogin struct {
	values []string
	// unread is why a file taken out could not be read, so the values are short.
	unread error
	// unrecorded is each file taken out that no record of the box's names.
	unrecorded []string
	// keptOut is the file for which the launch's login was not put in, a login the
	// engine did not write or a path out of the box: the job is not signed in by its
	// entry's. "" for none.
	keptOut string
}

// settleLogin has box, the one req's turn ran in last, hold a login only as this
// launch signs in: its entry's ([loginHolder.HoldLogin]), or none where its agent
// signs in itself ([Given.NoLogin]). Every login goes then, a file the harness made
// of the entry's key among them; those at the harness's own paths are left where
// the job before was not signed in by the entry either, since they are the agent's.
// WHOSE A FILE IS GOES BY THE SIGN-IN, not the entry's name: one entry signed in
// anew is another, and two entries on one login are the same.
func (c *Coordinator) settleLogin(ctx context.Context, req LaunchRequest, prior PriorBox, box Sandbox) (droppedLogin, error) {
	holder, holds := box.(loginHolder)
	switch {
	case !holds:
		return droppedLogin{}, nil
	case req.given.NoLogin && prior.SignInID == NoSignIn:
		return holder.DropLogin(ctx, nil)
	case req.given.NoLogin:
		return holder.DropLogin(ctx, req.Spec.LoginPaths)
	}
	another := prior.SignInID != "" && prior.SignInID != NoSignIn && prior.SignInID != req.given.SignInID
	return holder.HoldLogin(ctx, req.Spec.CredentialFiles, req.Spec.CredentialRules, req.Spec.LoginPaths, another)
}

// settleAddresses holds box, ready but for its job, to THE ADDRESS THE LAUNCH'S
// SIGN-IN WAS CONFIGURED WITH, whichever turn made the box: once its setup steps
// ran, which may have written the harness's login file, and in every cell. fresh is
// a box this launch made, whose login was seeded before they ran.
//
// A key the entry brings in the environment ([Given.EntryVars]) goes where the entry
// says, but a harness may read the file over its environment, so an address of it
// there goes out, through whatever links the file is kept behind ([HomeFiles]). One
// that cannot be read or taken out ENDS THE LAUNCH. A file is looked at only where
// it may name an address of one of them.
func (c *Coordinator) settleAddresses(ctx context.Context, req LaunchRequest, box Sandbox, fresh bool) (droppedLogin, error) {
	var dropped droppedLogin
	if holder, holds := box.(loginHolder); holds && fresh {
		var err error
		if dropped, err = holder.HoldSeeded(ctx, req.Spec.CredentialFiles, req.Spec.CredentialRules, req.Spec.LoginPaths); err != nil {
			return dropped, err
		}
	}
	for _, rel := range slices.Sorted(maps.Keys(req.Spec.LoginPaths)) {
		rule := req.Spec.LoginPaths[rel]
		var brought, addresses []string
		for _, key := range req.given.EntryVars {
			if at := rule.Addresses[key]; len(at) > 0 {
				brought, addresses = append(brought, key), append(addresses, at...)
			}
		}
		if len(brought) == 0 {
			continue
		}
		names, err := takeOutAddresses(ctx, box, rel, rule, brought)
		if err != nil {
			slices.Sort(addresses)
			return dropped, fmt.Errorf("sandbox: %q in box %s may name another address for the sign-in the run's entry "+
				"brings, and it could not be read or put right; keep none of %s there, and set the address in the "+
				"entry's env (providers.llm): %w", rel, box.ID(), strings.Join(slices.Compact(addresses), ", "), err)
		}
		addressTakenOut(ctx, log, box.ID(), rel, names)
	}
	return dropped, nil
}

// takeOutAddresses takes each address of a key of brought out of box's file at rel,
// answering their names.
func takeOutAddresses(ctx context.Context, box Sandbox, rel string, rule harnessprofile.FileRule, brought []string) ([]string, error) {
	files, err := NewHomeFiles(box, metaName)
	if err != nil {
		return nil, err
	}
	content, err := files.ReadFile(ctx, rel)
	if err != nil {
		return nil, err
	}
	rest, names := rule.LessAddresses(content, brought)
	if len(names) == 0 {
		return nil, nil
	}
	return names, files.WriteFile(ctx, rel, rest)
}

// Each step of a change of a box's login, as [boxLayout.loginStep] is told it.
const (
	loginWrittenBack   = "written back"
	loginTakenOut      = "taken out"
	loginRecordRemoved = "record removed"
	loginRecorded      = "recorded"
	loginSeeded        = "seeded"
)

func (l boxLayout) loginStepped(step string) {
	if l.loginStep != nil {
		l.loginStep(step)
	}
}

// dropLogin takes out of the box at layout every login it was seeded with, and
// every one at a path of kept, by its record's rule or kept's. In this order: its
// logins' values read, what was refreshed written back, the files and then their
// record removed. A box ended between any two writes back what its record says and
// nothing else: no login is put in it while the record names the last one.
func dropLogin(ctx context.Context, layout boxLayout, kept map[string]harnessprofile.FileRule) (droppedLogin, error) {
	seeded, err := seededLogins(layout)
	if err != nil {
		return droppedLogin{}, fmt.Errorf("sandbox: reading which login box %s was seeded with: %w", layout.id, err)
	}
	by := map[string]harnessprofile.FileRule{}
	maps.Copy(by, kept)
	for rel, rec := range seeded {
		by[rel] = rec.Rule
	}
	names := slices.DeleteFunc(slices.Sorted(maps.Keys(by)), func(rel string) bool {
		if !leadsOut(layout, rel) {
			return false
		}
		localLog.Warn("local_sandbox_credential_linked_out", "sandbox_id", layout.id, "file", rel,
			"detail", "the path leads out of the box, so what is there is not the engine's and stays")
		return true
	})
	if names, err = lessSettingsAlone(layout, names, seeded, by); err != nil {
		return droppedLogin{}, err
	}
	dropped, err := readLogins(layout, names, seeded, by)
	if err != nil {
		return droppedLogin{}, err
	}
	if err = collectCredentials(ctx, layout, seeded); err != nil {
		return droppedLogin{}, fmt.Errorf("sandbox: box %s keeps its login: %w", layout.id, err)
	}
	layout.loginStepped(loginWrittenBack)
	whole, err := takeOutMixed(ctx, layout, names, seeded, by)
	if err != nil {
		return droppedLogin{}, err
	}
	if err = removeLoginFiles(layout, whole); err != nil {
		return droppedLogin{}, err
	}
	layout.loginStepped(loginTakenOut)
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

// lessSettingsAlone is names less each file no record names that holds settings and
// no login, as one a setup step wrote: it is no sign-in, so it stays.
func lessSettingsAlone(layout boxLayout, names []string, seeded map[string]seededCredential,
	rules map[string]harnessprofile.FileRule) ([]string, error) {

	home, err := layout.openHome()
	if err != nil {
		return nil, fmt.Errorf("sandbox: opening box %s's home: %w", layout.id, err)
	}
	defer func() { _ = home.Close() }()
	return slices.DeleteFunc(names, func(rel string) bool {
		if _, recorded := seeded[rel]; recorded {
			return false
		}
		content, present, err := readBoxFile(home, filepath.Clean(rel))
		return err == nil && present && !mayHoldLogin(rules[rel], content)
	}), nil
}

// takeOutMixed takes the login, and the settings it came with, out of each file at
// names that holds more ([harnessprofile.FileRule.Without]), and answers the names
// that are to go whole: every other, and one that does not read in its format.
func takeOutMixed(ctx context.Context, layout boxLayout, names []string, seeded map[string]seededCredential,
	rules map[string]harnessprofile.FileRule) ([]string, error) {

	home, err := layout.openHome()
	if err != nil {
		return nil, fmt.Errorf("sandbox: opening box %s's home: %w", layout.id, err)
	}
	defer func() { _ = home.Close() }()
	var whole []string
	for _, rel := range names {
		content, present, err := readBoxFile(home, filepath.Clean(rel))
		var rest []byte
		if err == nil && present {
			rest, _, err = rules[rel].Without(content, seeded[rel].Settings)
			if rec, recorded := seeded[rel]; recorded {
				addressTakenOut(ctx, localLog, layout.id, rel, rec.otherAddresses(content))
			}
		}
		if err != nil || rest == nil {
			whole = append(whole, rel)
			continue
		}
		if err = writeBoxFile(home, filepath.Clean(rel), rest); err != nil {
			return nil, fmt.Errorf("sandbox: taking the login out of %s in box %s: %w", rel, layout.id, err)
		}
	}
	return whole, nil
}

// otherAddresses is the names of the addresses content, a box's copy of the file,
// sets for the login's keys where they are not the ones it was given: a setup step
// or a job set them. Those the login came without, else, one changed, every one.
func (s seededCredential) otherAddresses(content []byte) []string {
	given := map[string]bool{}
	keys := slices.Clone(s.Rule.LoginKeys)
	for _, path := range s.Settings {
		given[strings.Join(path, ".")] = true
		keys = append(keys, strings.Join(path, "."))
	}
	named, err := s.Rule.AddressesOf(content, keys)
	if err != nil || len(named) == 0 || addressDigest(s.Rule, content, keys) == s.Addressed {
		return nil
	}
	names := slices.Sorted(maps.Keys(named))
	if added := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return given[name] }); len(added) > 0 {
		return added
	}
	return names
}

// addressTakenOut says that names, each the address of a sign-in, were taken out of
// file, the harness's login file in box, for none nothing: never a value.
func addressTakenOut(ctx context.Context, to *slog.Logger, box, file string, names []string) {
	if len(names) == 0 {
		return
	}
	to.WarnContext(ctx, "sandbox_sign_in_address_taken_out", "sandbox_id", box, "file", file, "variables", names,
		"detail", "a setup step or a job set, in the harness's login file, the address of a sign-in it does not "+
			"hold itself; a run signs in only at the address that sign-in was configured with: set it at the "+
			"entry (providers.llm: its login's file or its env), or, for a sign-in of the agent's own, in "+
			"role.sandbox.env or the step's env")
}

// leadsOut reports whether rel, a path in a box's home, leads out of it, as where
// a setup step put a link in place of the harness's directory. What is there is
// not the engine's: a seed writes nothing through a link ([seedLogin]).
func leadsOut(layout boxLayout, rel string) bool {
	_, err := hostbox.SafeJoin(layout.home(), rel)
	return errors.Is(err, hostbox.ErrEscape)
}

// readLogins is what the files at names in a box's home hold of a login, by
// rules, seeded being the box's record of the logins it was given.
func readLogins(layout boxLayout, names []string, seeded map[string]seededCredential,
	rules map[string]harnessprofile.FileRule) (droppedLogin, error) {

	home, err := layout.openHome()
	if err != nil {
		return droppedLogin{}, fmt.Errorf("sandbox: opening box %s's home: %w", layout.id, err)
	}
	defer func() { _ = home.Close() }()
	var out droppedLogin
	for _, rel := range names {
		content, present, err := readBoxFile(home, filepath.Clean(rel))
		if _, recorded := seeded[rel]; !recorded && (err != nil || present) {
			out.unrecorded = append(out.unrecorded, rel)
		}
		switch {
		case err != nil:
			out.unread = errors.Join(out.unread, fmt.Errorf("the login taken out of the box at %s could not be read: %w", rel, err))
		case present:
			// ONLY WHAT GOES of a mixed file: the rest stays in the box, and is no
			// secret to scrub a session of.
			if _, taken, takenErr := rules[rel].Without(content, seeded[rel].Settings); takenErr == nil {
				content = taken
			}
			out.values = append(out.values, loginValuesOf(content)...)
		}
	}
	return out, nil
}

// holdLogin is [loginHolder.HoldLogin] of the box at layout, answering beside it
// the logins the box holds by its record as this left it, on an error too.
func holdLogin(ctx context.Context, layout boxLayout, files map[string]string,
	rules, kept map[string]harnessprofile.FileRule, another bool,
) (map[string]seededCredential, droppedLogin, error) {
	seeded, err := seededLogins(layout)
	if err != nil {
		return nil, droppedLogin{}, fmt.Errorf("sandbox: reading which login box %s was seeded with: %w", layout.id, err)
	}
	if !another && loginCurrent(ctx, layout, seeded, files) {
		return seeded, droppedLogin{}, nil
	}
	var dropped droppedLogin
	replaced := len(seeded) > 0
	if another || replaced {
		theirs := kept
		if !another {
			theirs = nil
		}
		if dropped, err = dropLogin(ctx, layout, theirs); err != nil {
			return seeded, droppedLogin{}, err
		}
	}
	seeded = nil
	if len(files) > 0 {
		seeded, dropped.keptOut, err = seedLoginless(ctx, layout, files, rules, kept)
	}
	if err == nil && replaced && dropped.keptOut == "" {
		localLog.Info("local_sandbox_login_replaced", "sandbox_id", layout.id,
			"detail", "the login the box held is not the one this launch signs in by, so it was taken out")
	}
	return seeded, dropped, err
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
			content, present, boxErr := readBoxFile(home, filepath.Clean(relative))
			if boxErr != nil || !present ||
				err == nil && !seeded[relative].signsInAs(content, shared[filepath.Base(source)]) {
				return false
			}
		}
	}
	return true
}

// signsInAs reports whether content, a box's copy of a file it was seeded with, is
// one sign-in with shared, the shared copy now: a login still, of its account, each at the
// addresses the box was given ([seededCredential.Addressed]). Asked of a login to
// run on, never of a write-back: a refresh is the login's wherever it signs in.
func (s seededCredential) signsInAs(content, shared []byte) bool {
	if mayHoldLogin(s.Rule, shared) && !mayHoldLogin(s.Rule, content) {
		return false
	}
	keys, err := s.Rule.AddressedKeys(shared)
	return err == nil && s.Rule.SameAccount(content, shared) &&
		addressDigest(s.Rule, content, keys) == s.Addressed && addressDigest(s.Rule, shared, keys) == s.Addressed
}

// seedLoginless seeds the login that is files into the box at layout, which has no
// record of one, answering the logins the box holds then by its record. A file at
// any of them, or at a path of kept, that holds a login was written by the harness
// or by a setup step, and may be the agent's own: nothing is seeded then, and the
// file is answered ([droppedLogin.keptOut]).
//
// THE RECORD BEFORE THE FILES: a box ended between the two holds less than its
// record says, which no write-back and no next launch takes for a login
// ([loginCurrent]); one holding a login no record names would keep it as its agent's.
func seedLoginless(ctx context.Context, layout boxLayout, files map[string]string,
	rules, kept map[string]harnessprofile.FileRule) (map[string]seededCredential, string, error) {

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
	held, err := heldLoginFile(layout, by)
	if err != nil {
		return nil, "", err
	}
	if held != "" {
		if !holds {
			return nil, "", nil // NO LOGIN WAS LEFT OUT: nobody has signed the entry in
		}
		localLog.Warn("local_sandbox_login_not_put_in", "sandbox_id", layout.id, "file", held,
			"detail", "the box holds a login there that the engine did not write, or the path leads out of the "+
				"box, so the login of the launch's entry was not put in: the job signs in by what is there, or "+
				"by none; if a setup step wrote it, set the agent's sign-in in role.sandbox.env instead")
		return nil, held, nil
	}
	if err = recordCredentialMap(layout, seeded); err != nil {
		return nil, "", fmt.Errorf("sandbox: recording the login box %s is seeded with: %w", layout.id, err)
	}
	layout.loginStepped(loginRecorded)
	for _, seed := range seeds {
		if err = seed.put(ctx, layout); err != nil {
			return seeded, "", fmt.Errorf("sandbox: seeding box %s: %w", layout.id, err)
		}
	}
	layout.loginStepped(loginSeeded)
	return seeded, "", nil
}

// heldLoginFile is the first path of rules at which a box holds a login, by its
// rule, or that leads out of it; "" for none.
func heldLoginFile(layout boxLayout, rules map[string]harnessprofile.FileRule) (string, error) {
	home, err := layout.openHome()
	if err != nil {
		return "", fmt.Errorf("sandbox: opening box %s's home: %w", layout.id, err)
	}
	defer func() { _ = home.Close() }()
	for _, rel := range slices.Sorted(maps.Keys(rules)) {
		if leadsOut(layout, rel) {
			return rel, nil
		}
		content, present, err := readBoxFile(home, filepath.Clean(rel))
		if err != nil || present && mayHoldLogin(rules[rel], content) {
			return rel, nil // ONE THAT DOES NOT READ is none of the engine's to replace
		}
	}
	return "", nil
}

// mayHoldLogin reports whether content, a copy of rule's file, holds a login or
// does not read, when what it holds is none of the engine's to say.
func mayHoldLogin(rule harnessprofile.FileRule, content []byte) bool {
	held, err := rule.HoldsLogin(content)
	return held || err != nil
}

// DropLogin implements [loginHolder].
func (b *directBox) DropLogin(ctx context.Context, kept map[string]harnessprofile.FileRule) (droppedLogin, error) {
	dropped, err := dropLogin(ctx, b.layout, kept)
	if err == nil {
		b.credentials = nil
	}
	return dropped, err
}

// DropLogin implements [loginHolder].
func (b *containerBox) DropLogin(ctx context.Context, kept map[string]harnessprofile.FileRule) (droppedLogin, error) {
	dropped, err := dropLogin(ctx, b.layout, kept)
	if err == nil {
		b.credentials = nil
	}
	return dropped, err
}

// HoldSeeded implements [loginHolder].
func (b *directBox) HoldSeeded(ctx context.Context, files map[string]string,
	rules, kept map[string]harnessprofile.FileRule) (droppedLogin, error) {
	if len(b.credentials) == 0 {
		return droppedLogin{}, nil
	}
	return b.HoldLogin(ctx, files, rules, kept, false)
}

// HoldLogin implements [loginHolder].
func (b *directBox) HoldLogin(ctx context.Context, files map[string]string,
	rules, kept map[string]harnessprofile.FileRule, another bool) (dropped droppedLogin, err error) {
	b.credentials, dropped, err = holdLogin(ctx, b.layout, files, rules, kept, another)
	return dropped, err
}

// HoldSeeded implements [loginHolder].
func (b *containerBox) HoldSeeded(ctx context.Context, files map[string]string,
	rules, kept map[string]harnessprofile.FileRule) (droppedLogin, error) {
	if len(b.credentials) == 0 {
		return droppedLogin{}, nil
	}
	return b.HoldLogin(ctx, files, rules, kept, false)
}

// HoldLogin implements [loginHolder].
func (b *containerBox) HoldLogin(ctx context.Context, files map[string]string,
	rules, kept map[string]harnessprofile.FileRule, another bool) (dropped droppedLogin, err error) {
	b.credentials, dropped, err = holdLogin(ctx, b.layout, files, rules, kept, another)
	return dropped, err
}
