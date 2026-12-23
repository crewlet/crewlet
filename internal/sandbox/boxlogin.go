package sandbox

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// loginHolder is a box a login is seeded into ([Spec.CredentialFiles]). A launch
// that continues in one has it hold what the launch signs in by
// ([Coordinator.settleLogin]): on an error of either method the box is not
// continued in. What the last job refreshed is written back before any login is
// taken out, and where that fails nothing is.
type loginHolder interface {
	// DropLogin takes out every login the box was seeded with, and every file at
	// paths, a harness's login paths.
	DropLogin(ctx context.Context, paths []string) (droppedLogin, error)

	// HoldLogin has the box hold the login that is files, none for no files, by
	// rules. One the box was seeded with stays while files name it and the shared
	// login is what it was then: the box may have refreshed it. Any other is taken
	// out and files' seeded. A login file no record names stays, and nothing is
	// seeded beside it, but where another says the last job ran on another entry:
	// then what is at paths is that entry's.
	HoldLogin(ctx context.Context, files map[string]string, rules map[string]harnessprofile.FileRule,
		paths []string, another bool) (droppedLogin, error)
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
}

// settleLogin has box, the one req's turn ran in last, hold a login only as this
// launch signs in: its entry's ([loginHolder.HoldLogin]), or none where its agent
// signs in itself ([Given.NoLogin]). Every login goes then, a file the harness made
// of the entry's key among them; those at the harness's own paths are left where
// the job before was not signed in by the entry either, since they are the agent's.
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
	another := prior.SignInID != NoSignIn && prior.Entry != "" && prior.Entry != req.Entry
	return holder.HoldLogin(ctx, req.Spec.CredentialFiles, req.Spec.CredentialRules, req.Spec.LoginPaths, another)
}

// Each step of a change of a box's login, as [boxLayout.loginStep] is told it.
const (
	loginWrittenBack   = "written back"
	loginTakenOut      = "taken out"
	loginRecordRemoved = "record removed"
	loginSeeded        = "seeded"
	loginRecorded      = "recorded"
)

func (l boxLayout) loginStepped(step string) {
	if l.loginStep != nil {
		l.loginStep(step)
	}
}

// dropLogin takes out of the box at layout every login it was seeded with, and
// every file at paths, read by its record's rule or by rules. In this order: its
// logins' values read, what was refreshed written back, the files and then their
// record removed. A box ended between any two writes back what its record says and
// nothing else: no login is put in it while the record names the last one.
func dropLogin(ctx context.Context, layout boxLayout, paths []string,
	rules map[string]harnessprofile.FileRule) (droppedLogin, error) {

	seeded, err := seededLogins(layout)
	if err != nil {
		return droppedLogin{}, fmt.Errorf("sandbox: reading which login box %s was seeded with: %w", layout.id, err)
	}
	names := slices.AppendSeq(slices.Clone(paths), maps.Keys(seeded))
	slices.Sort(names)
	names = slices.DeleteFunc(slices.Compact(names), func(rel string) bool {
		if !leadsOut(layout, rel) {
			return false
		}
		localLog.Warn("local_sandbox_credential_linked_out", "sandbox_id", layout.id, "file", rel,
			"detail", "the path leads out of the box, so what is there is not the engine's and stays")
		return true
	})
	by := maps.Clone(rules)
	if by == nil {
		by = map[string]harnessprofile.FileRule{}
	}
	for rel, rec := range seeded {
		by[rel] = rec.Rule
	}
	dropped, err := readLogins(layout, names, seeded, by)
	if err != nil {
		return droppedLogin{}, err
	}
	if err = collectCredentials(ctx, layout, seeded); err != nil {
		return droppedLogin{}, fmt.Errorf("sandbox: box %s keeps its login: %w", layout.id, err)
	}
	layout.loginStepped(loginWrittenBack)
	whole, err := takeOutMixed(layout, names, by)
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

// takeOutMixed takes the login out of each file at names that holds settings
// beside it, which stay ([harnessprofile.FileRule.Without]), and answers the names
// that are to go whole: every other, and one that does not read in its format.
func takeOutMixed(layout boxLayout, names []string, rules map[string]harnessprofile.FileRule) ([]string, error) {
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
			rest, err = rules[rel].Without(content)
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
		if _, recorded := seeded[rel]; !recorded && (err != nil || present && rules[rel].HoldsLogin(content)) {
			out.unrecorded = append(out.unrecorded, rel)
		}
		switch {
		case err != nil:
			out.unread = errors.Join(out.unread, fmt.Errorf("the login taken out of the box at %s could not be read: %w", rel, err))
		case present:
			// THE LOGIN'S FIELDS ALONE of a mixed file: its settings stay in the
			// box, and are no secret to scrub a session of.
			if login, loginErr := rules[rel].Login(content); loginErr == nil {
				content = login
			}
			out.values = append(out.values, loginValuesOf(content)...)
		}
	}
	return out, nil
}

// holdLogin is [loginHolder.HoldLogin] of the box at layout, answering beside it
// the logins the box holds by its record as this left it, on an error too.
func holdLogin(ctx context.Context, layout boxLayout, files map[string]string,
	rules map[string]harnessprofile.FileRule, paths []string, another bool,
) (map[string]seededCredential, droppedLogin, error) {
	seeded, err := seededLogins(layout)
	if err != nil {
		return nil, droppedLogin{}, fmt.Errorf("sandbox: reading which login box %s was seeded with: %w", layout.id, err)
	}
	if loginCurrent(ctx, layout, seeded, files) {
		return seeded, droppedLogin{}, nil
	}
	named := map[string]harnessprofile.FileRule{}
	for rel, rule := range rules {
		rule.Name = filepath.Base(files[rel])
		named[rel] = rule
	}
	theirs := paths
	if !another {
		theirs = nil
	}
	var dropped droppedLogin
	if another || len(seeded) > 0 {
		if dropped, err = dropLogin(ctx, layout, theirs, named); err != nil {
			return seeded, droppedLogin{}, err
		}
	}
	if len(seeded) > 0 {
		localLog.Info("local_sandbox_login_replaced", "sandbox_id", layout.id,
			"detail", "the login the box's last job had is not the one this launch signs in by, so it was taken out")
	}
	if len(files) == 0 {
		return nil, dropped, nil
	}
	seeded, err = seedLoginless(ctx, layout, files, named, paths)
	return seeded, dropped, err
}

// loginCurrent reports whether the login a box was seeded with is the one that is
// files, and the shared login still what it was then. One that cannot be read
// counts as it: the box's copy is the only one there is to run on.
func loginCurrent(ctx context.Context, layout boxLayout, seeded map[string]seededCredential,
	files map[string]string) bool {

	if !maps.EqualFunc(seeded, files, func(held seededCredential, source string) bool {
		return held.Source == source
	}) {
		return false
	}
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
			continue
		}
		if !login.stillSeed(seeded, shared) {
			return false
		}
	}
	return true
}

// seedLoginless seeds the login that is files into the box at layout, which has no
// record of one, answering the logins the box holds then by its record, written
// after the files. A file at any of them that holds a login was written by the
// harness or by a setup step, and may be the agent's own: nothing is seeded then.
func seedLoginless(ctx context.Context, layout boxLayout, files map[string]string,
	rules map[string]harnessprofile.FileRule, paths []string) (map[string]seededCredential, error) {

	held, err := holdsLoginFile(layout, slices.AppendSeq(slices.Clone(paths), maps.Keys(files)), rules)
	if held || err != nil {
		return nil, err
	}
	seeded := map[string]seededCredential{}
	for _, login := range loginsOf(files) {
		got, seedErr := seedLogin(ctx, layout, login, rules)
		if seedErr != nil {
			return nil, fmt.Errorf("sandbox: seeding box %s with the login of %s: %w", layout.id, login.dir, seedErr)
		}
		maps.Copy(seeded, got)
	}
	layout.loginStepped(loginSeeded)
	if err = recordCredentialMap(layout, seeded); err != nil {
		return nil, fmt.Errorf("sandbox: recording the login box %s was seeded with: %w", layout.id, err)
	}
	layout.loginStepped(loginRecorded)
	return seeded, nil
}

// holdsLoginFile reports whether a box holds a login at one of paths, by rules, or
// one of them leads out of it.
func holdsLoginFile(layout boxLayout, paths []string, rules map[string]harnessprofile.FileRule) (bool, error) {
	home, err := layout.openHome()
	if err != nil {
		return false, fmt.Errorf("sandbox: opening box %s's home: %w", layout.id, err)
	}
	defer func() { _ = home.Close() }()
	for _, rel := range paths {
		if leadsOut(layout, rel) {
			return true, nil
		}
		content, present, err := readBoxFile(home, filepath.Clean(rel))
		if err != nil || present && rules[rel].HoldsLogin(content) {
			return true, nil // ONE THAT DOES NOT READ is none of the engine's to replace
		}
	}
	return false, nil
}

// DropLogin implements [loginHolder].
func (b *directBox) DropLogin(ctx context.Context, paths []string) (droppedLogin, error) {
	dropped, err := dropLogin(ctx, b.layout, paths, nil)
	if err == nil {
		b.credentials = nil
	}
	return dropped, err
}

// DropLogin implements [loginHolder].
func (b *containerBox) DropLogin(ctx context.Context, paths []string) (droppedLogin, error) {
	dropped, err := dropLogin(ctx, b.layout, paths, nil)
	if err == nil {
		b.credentials = nil
	}
	return dropped, err
}

// HoldLogin implements [loginHolder].
func (b *directBox) HoldLogin(ctx context.Context, files map[string]string,
	rules map[string]harnessprofile.FileRule, paths []string, another bool) (dropped droppedLogin, err error) {
	b.credentials, dropped, err = holdLogin(ctx, b.layout, files, rules, paths, another)
	return dropped, err
}

// HoldLogin implements [loginHolder].
func (b *containerBox) HoldLogin(ctx context.Context, files map[string]string,
	rules map[string]harnessprofile.FileRule, paths []string, another bool) (dropped droppedLogin, err error) {
	b.credentials, dropped, err = holdLogin(ctx, b.layout, files, rules, paths, another)
	return dropped, err
}
