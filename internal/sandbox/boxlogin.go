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
// continued in, and keeps what a later write-back needs.
type loginHolder interface {
	// DropLogin takes out every login the box was seeded with, and every file at
	// paths, a harness's login paths; what the last job refreshed is written back
	// first, and on an error nothing is taken out.
	DropLogin(ctx context.Context, paths []string) (droppedLogin, error)

	// SeedLogin seeds files by rules into a box that holds no login: one with a
	// record of a login, a file at any of paths or one leading out is left as it is.
	SeedLogin(ctx context.Context, files map[string]string, rules map[string]harnessprofile.FileRule,
		paths []string) error

	// LoginGiven reports whether the box was given a login: a file of one was
	// written into it, not only named, as an entry's nobody signed in to is.
	LoginGiven() bool
}

// loginSeeded reports whether req's launch put its entry's login into box, which
// signs its job in there ([RunRequest.SeededLogin], [PointAsk.SeededLogin]).
func loginSeeded(req LaunchRequest, box Sandbox) bool {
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
// launch signs in ([Given.NoLogin]). Where its agent signs in itself every login
// goes, a file the harness made of the entry's key among them; those at the
// harness's own paths are left where the job before was not signed in by the
// entry either, since they are the agent's then.
func (c *Coordinator) settleLogin(ctx context.Context, req LaunchRequest, prior PriorBox, box Sandbox) (droppedLogin, error) {
	holder, holds := Inner(box).(loginHolder)
	switch {
	case !holds:
		return droppedLogin{}, nil
	case req.given.NoLogin && prior.SignInID == NoSignIn:
		return holder.DropLogin(ctx, nil)
	case req.given.NoLogin:
		return holder.DropLogin(ctx, req.Spec.LoginPaths)
	case len(req.Spec.CredentialFiles) > 0:
		return droppedLogin{}, holder.SeedLogin(ctx, req.Spec.CredentialFiles, req.Spec.CredentialRules,
			req.Spec.LoginPaths)
	}
	return droppedLogin{}, nil
}

// dropLogin is [loginHolder.DropLogin] of the box at layout. In this order: its
// logins' values read, what was refreshed written back, the files and then their
// record removed, so the box's end writes none.
func dropLogin(ctx context.Context, layout boxLayout, paths []string) (droppedLogin, error) {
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
	dropped, err := readLogins(layout, names, seeded)
	if err != nil {
		return droppedLogin{}, err
	}
	if err = collectCredentials(ctx, layout, seeded); err != nil {
		return droppedLogin{}, fmt.Errorf("sandbox: box %s keeps its login: %w", layout.id, err)
	}
	if err = dropLogins(layout, names); err != nil {
		return droppedLogin{}, err
	}
	for _, rel := range dropped.unrecorded {
		localLog.Warn("local_sandbox_unrecorded_login_removed", "sandbox_id", layout.id, "file", rel,
			"detail", "the harness's login file held one the engine did not write, and the box's last job was "+
				"signed in by its entry, so it may be the entry's; if a setup step wrote it, have the step put "+
				"the agent's sign-in in role.sandbox.env instead, which every job of a box is handed")
	}
	return dropped, nil
}

// leadsOut reports whether rel, a path in a box's home, leads out of it, as where
// a setup step put a link in place of the harness's directory. What is there is
// not the engine's: a seed writes nothing through a link ([seedLogin]).
func leadsOut(layout boxLayout, rel string) bool {
	_, err := hostbox.SafeJoin(layout.home(), rel)
	return errors.Is(err, hostbox.ErrEscape)
}

// readLogins is what the files at names in a box's home hold, seeded being the
// box's record of the logins it was given.
func readLogins(layout boxLayout, names []string, seeded map[string]seededCredential) (droppedLogin, error) {
	home, err := layout.openHome()
	if err != nil {
		return droppedLogin{}, fmt.Errorf("sandbox: opening box %s's home: %w", layout.id, err)
	}
	defer func() { _ = home.Close() }()
	var out droppedLogin
	for _, rel := range names {
		content, present, err := readBoxFile(home, filepath.Clean(rel))
		if _, recorded := seeded[rel]; !recorded && (present || err != nil) {
			out.unrecorded = append(out.unrecorded, rel)
		}
		switch {
		case err != nil:
			out.unread = errors.Join(out.unread, fmt.Errorf("the login taken out of the box at %s could not be read: %w", rel, err))
		case present:
			out.values = append(out.values, loginValuesOf(content)...)
		}
	}
	return out, nil
}

// seedLoginless is [loginHolder.SeedLogin] of the box at layout, answering the
// logins the box holds then by its record, which is written after the files.
//
// ONLY A BOX THAT HOLDS NONE: a record is of a login the box may have refreshed,
// and a file without one was written by the harness or by a setup step, and may be
// the agent's own.
func seedLoginless(ctx context.Context, layout boxLayout, files map[string]string,
	rules map[string]harnessprofile.FileRule, paths []string) (map[string]seededCredential, error) {

	seeded, err := seededLogins(layout)
	if err != nil {
		return nil, fmt.Errorf("sandbox: reading which login box %s was seeded with: %w", layout.id, err)
	}
	if len(seeded) > 0 {
		return seeded, nil
	}
	held, err := holdsLoginFile(layout, slices.AppendSeq(slices.Clone(paths), maps.Keys(files)))
	if held || err != nil {
		return nil, err
	}
	seeded = map[string]seededCredential{}
	for _, login := range loginsOf(files) {
		got, seedErr := seedLogin(ctx, layout, login, rules)
		if seedErr != nil {
			return nil, fmt.Errorf("sandbox: seeding box %s with the login of %s: %w", layout.id, login.dir, seedErr)
		}
		maps.Copy(seeded, got)
	}
	if err = recordCredentialMap(layout, seeded); err != nil {
		return nil, fmt.Errorf("sandbox: recording the login box %s was seeded with: %w", layout.id, err)
	}
	return seeded, nil
}

// holdsLoginFile reports whether a box holds anything at one of paths, or one of
// them leads out of it.
func holdsLoginFile(layout boxLayout, paths []string) (bool, error) {
	home, err := layout.openHome()
	if err != nil {
		return false, fmt.Errorf("sandbox: opening box %s's home: %w", layout.id, err)
	}
	defer func() { _ = home.Close() }()
	for _, rel := range paths {
		if leadsOut(layout, rel) {
			return true, nil
		}
		if _, err := home.Lstat(filepath.Clean(rel)); err == nil {
			return true, nil
		} else if !absent(err) {
			return false, fmt.Errorf("sandbox: looking for a login at %s in box %s: %w", rel, layout.id, err)
		}
	}
	return false, nil
}

// DropLogin implements [loginHolder].
func (b *directBox) DropLogin(ctx context.Context, paths []string) (droppedLogin, error) {
	dropped, err := dropLogin(ctx, b.layout, paths)
	if err == nil {
		b.credentials = nil
	}
	return dropped, err
}

// DropLogin implements [loginHolder].
func (b *containerBox) DropLogin(ctx context.Context, paths []string) (droppedLogin, error) {
	dropped, err := dropLogin(ctx, b.layout, paths)
	if err == nil {
		b.credentials = nil
	}
	return dropped, err
}

// SeedLogin implements [loginHolder].
func (b *directBox) SeedLogin(ctx context.Context, files map[string]string,
	rules map[string]harnessprofile.FileRule, paths []string) error {
	seeded, err := seedLoginless(ctx, b.layout, files, rules, paths)
	if err == nil {
		b.credentials = seeded
	}
	return err
}

// SeedLogin implements [loginHolder].
func (b *containerBox) SeedLogin(ctx context.Context, files map[string]string,
	rules map[string]harnessprofile.FileRule, paths []string) error {
	seeded, err := seedLoginless(ctx, b.layout, files, rules, paths)
	if err == nil {
		b.credentials = seeded
	}
	return err
}
