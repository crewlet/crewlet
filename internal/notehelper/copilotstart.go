package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/copilottrust"
	"github.com/crewlet/crewlet/internal/repoconfig"
)

// launchTrusts is where a harness that starts in a checkout keeps the folders
// it trusts (Copilot's config.json), and whether the file is a person's own, so
// that what it lists outside the workspace stays ([copilottrust.Run]).
type launchTrusts struct {
	File   string `json:"file"`
	Person bool   `json:"person,omitempty"`
}

// checkoutStart is the checkout a run's harness starts in: its name under the
// working directory, and whether the harness trusts it, so its config loads.
type checkoutStart struct {
	name    string
	trusted bool
}

// startIn decides, for a harness that starts in a checkout, which one: the
// first under work, in hand order, whose clone has finished, WHATEVER its
// trust, since an untrusted start still loads its instructions and skills
// (measured on Copilot 1.0.129); nil for none. The harness's trusted folders
// are set to what the seat trusts at this start ([copilottrust.Kept]), with no
// checkout too, and what of the checkouts' config does not load is written for
// the run, for a start there and for one that leaves it ([repoConfigListLeft]).
func (rc *launchRepoConfig) startIn(state, work string, first []string, gitlet string, stderr io.Writer) (
	*checkoutStart, error) {
	names, err := finishedCheckouts(work, first)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		_, err = rc.setTrusts(copilottrust.Run{Workspace: work, Person: rc.Trusts.Person}, replaceUnchanged)
		return nil, err
	}
	run, why := rc.startTrust(work, names[0], gitlet, stderr)
	folders, err := rc.setTrusts(run, replaceUnchanged)
	if err != nil {
		return nil, err
	}
	// THE PERSON'S OWN ENTRY COUNTS, as it does in a session they start there.
	start := &checkoutStart{name: names[0], trusted: copilottrust.Trusts(folders, run.Start)}
	reasons := []string{why}
	loads := []bool{run.Trusted || start.trusted && why != ""}
	for _, name := range names[1:] {
		does, why := rc.loads(name, filepath.Join(work, name), gitlet, stderr)
		loads, reasons = append(loads, does), append(reasons, why)
	}
	for _, at := range []struct{ file, dir string }{{repoConfigList, start.name}, {repoConfigListLeft, ""}} {
		where, loaded := "the workspace", ""
		if at.dir != "" {
			where = "`" + at.dir + "`"
			if start.trusted {
				loaded = at.dir
			}
		}
		var listed []string
		for i, name := range names {
			why := reasons[i]
			switch {
			case name == loaded:
				continue
			case loads[i]:
				why = fmt.Sprintf("its %s config is trusted, and loads only in a run that starts in it: this one "+
					"starts in %s", rc.Harness, where)
			case why == "":
				continue
			}
			listed = append(listed, "- `"+name+"` ("+filepath.Join(work, name)+"): "+why)
		}
		if list := rc.list(listed, loaded); list != "" {
			if err = os.WriteFile(filepath.Join(state, at.file), []byte(list), 0o600); err != nil {
				return nil, err
			}
		}
	}
	return start, nil
}

// startTrust is what decides the trusted folders of a start in the checkout
// name under work, and why the seat's trust does not load its config, "" where
// it does or there is none. A START THAT LEADS TO THE WORKSPACE OR ABOVE IT IS
// TRUSTED IN NO BOX: Copilot trusts what lies below a folder, so every checkout
// would be trusted with it.
func (rc *launchRepoConfig) startTrust(work, name, gitlet string, stderr io.Writer) (copilottrust.Run, string) {
	run := copilottrust.Run{Workspace: work, Start: filepath.Join(work, name), Person: rc.Trusts.Person}
	var why string
	run.Trusted, why = rc.loads(name, run.Start, gitlet, stderr)
	if run.Trusted && copilottrust.Trusts([]string{run.Start}, work) {
		run.Trusted, why = false, fmt.Sprintf("its %s config is trusted but not loaded: it is a link to the workspace "+
			"or a folder above it, and trusting that would trust every checkout", rc.Harness)
	}
	return run, why
}

// finishedCheckouts is the checkouts under work whose clone has finished, in
// hand order ([checkoutNames]): the first is the one a run starts in.
func finishedCheckouts(work string, first []string) ([]string, error) {
	names, err := checkoutNames(work, first)
	return slices.DeleteFunc(names, func(name string) bool { return !cloneFinished(filepath.Join(work, name)) }), err
}

// runCheckoutStart prints the checkout a run launched now would start in, its
// path, where that checkout's config loads, and nothing where it does not or
// there is none: what the engine asks before the run starts, since only those
// settings of a repository's are ones its harness applies.
func runCheckoutStart(_ context.Context, f flags, _ io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	dir, err := loadedStart(f.config, getenv(gitURLVar), stderr)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: finding the checkout the run starts in: %v\n", err)
		return exitError
	}
	if dir != "" {
		fmt.Fprintln(stdout, dir)
	}
	return exitDone
}

// loadedStart is [runCheckoutStart]'s checkout under the launch config at
// config, decided as [launchRepoConfig.startIn] does and writing nothing.
func loadedStart(config, gitlet string, stderr io.Writer) (string, error) {
	raw, err := readBounded(config, maxConfig)
	if err != nil {
		return "", err
	}
	var c launchConfig
	if err = json.Unmarshal(raw, &c); err != nil {
		return "", err
	}
	if c.RepoConfig == nil {
		return "", errors.New("the launch config names no repoConfig")
	}
	if err = c.RepoConfig.check(); err != nil {
		return "", err
	}
	work, err := os.Getwd()
	if err == nil {
		work, err = filepath.EvalSymlinks(work)
	}
	if err != nil {
		return "", err
	}
	names, err := finishedCheckouts(work, c.First)
	if err != nil || len(names) == 0 {
		return "", err
	}
	run, _ := c.RepoConfig.startTrust(work, names[0], gitlet, stderr)
	file, _, err := c.RepoConfig.trustsFile()
	if err != nil {
		return "", err
	}
	raw, err = readTrusts(file)
	if err != nil {
		return "", err
	}
	listed, err := copilottrust.Folders(raw)
	if err != nil {
		return "", fmt.Errorf("%s %w", file, err)
	}
	if !copilottrust.Trusts(copilottrust.Kept(listed, run), run.Start) {
		return "", nil
	}
	return run.Start, nil
}

// trustsFile is where the links of the file of the trusted folders lead, and
// whether it is missing. A LINK LEADING NOWHERE IS REFUSED: a file put in its
// place would take the file off wherever its owner keeps it.
func (rc *launchRepoConfig) trustsFile() (string, bool, error) {
	file := rc.Trusts.File
	at, err := filepath.EvalSymlinks(file)
	if !errors.Is(err, os.ErrNotExist) {
		return at, false, err
	}
	if _, err = os.Lstat(file); err == nil {
		return "", false, fmt.Errorf("%s is kept through a link that leads to no file: make the file it names, or remove the link", file)
	}
	return file, true, nil
}

// readTrusts is the config.json at path, whole or refused
// ([copilottrust.Read]), nothing where it is missing.
func readTrusts(path string) ([]byte, error) {
	file, err := openRegular(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	raw, err := copilottrust.Read(file)
	if err != nil {
		return nil, fmt.Errorf("%s %w", path, err)
	}
	return raw, nil
}

// trustsStaged opens the name of the file a start writes the trusted folders'
// next content to, beside them. It holds the login too, so the next start
// removes one a start cut short left.
const trustsStaged = ".crewlet-trusts-"

// trustsTries is how often a start sets the folders of a file that changed
// meanwhile: a write in the instant it takes to stage the next content, five
// times over, is no refreshed sign-in but a program that keeps writing.
const trustsTries = 5

// setTrusts sets the harness's trusted folders for r, and is what they are,
// putting the file's next content in place by replace ([replaceUnchanged]).
// THE FILE IS THE LOGIN'S TOO: it is replaced whole, in its own mode, where its
// links lead, by a rename no cut leaves half done, and one another program
// wrote meanwhile, a sign-in refreshed, is read again rather than written over.
// WHAT IS WRITTEN BETWEEN THAT READING AND THE RENAME IS STILL LOST: Copilot
// takes no lock another program could wait on, so the gap is kept small, never
// closed.
func (rc *launchRepoConfig) setTrusts(r copilottrust.Run, replace func(file string, was, next []byte) (bool, error)) (
	[]string, error) {
	file, missing, err := rc.trustsFile()
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(file)
	if missing {
		if err = os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), trustsStaged) && e.Type().IsRegular() {
			if err = os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
	}
	for range trustsTries {
		folders, done, err := setTrustsOnce(file, r, replace)
		if err != nil || done {
			return folders, err
		}
	}
	return nil, fmt.Errorf("%s changed each of the %d times its folders were set: another program, or another run's "+
		"start, keeps writing it", file, trustsTries)
}

// setTrustsOnce sets the folders of the config.json file for r, false where
// the file changed while its next content was written.
func setTrustsOnce(file string, r copilottrust.Run, replace func(file string, was, next []byte) (bool, error)) (
	[]string, bool, error) {
	raw, err := readTrusts(file)
	if err != nil {
		return nil, false, err
	}
	listed, err := copilottrust.Folders(raw)
	if err != nil {
		return nil, false, fmt.Errorf("%s %w", file, err)
	}
	folders := copilottrust.Kept(listed, r)
	next, changed, err := copilottrust.Set(raw, folders)
	if err != nil {
		return nil, false, fmt.Errorf("%s %w", file, err)
	}
	if !changed {
		return folders, true, nil
	}
	done, err := replace(file, raw, next)
	return folders, done, err
}

// replaceUnchanged puts next in the place of file, in file's mode, where it
// still holds was; false, the file as it is, where it does not.
func replaceUnchanged(file string, was, next []byte) (bool, error) {
	mode := os.FileMode(0o600)
	if info, err := os.Stat(file); err == nil {
		mode = info.Mode().Perm()
	}
	staged, err := stageBeside(file, trustsStaged+"*", next, mode)
	if err != nil {
		return false, fmt.Errorf("writing %s: %w", file, err)
	}
	now, err := readTrusts(file)
	if err == nil && bytes.Equal(now, was) {
		if err = os.Rename(staged, file); err == nil {
			return true, nil
		}
		if errors.Is(err, os.ErrNotExist) {
			return false, nil // another start took the staged file for a leftover
		}
	}
	_ = os.Remove(staged)
	return false, err
}

// native is spec as the checkout s names is handed: its instructions as any
// other's, for the launch that leaves it out ([copilotLaunch]), and none of
// the skills the harness lists itself from the checkout it starts in.
func (s *checkoutStart) native(h repoconfig.Harness, spec checkoutSpec) checkoutSpec {
	if s == nil {
		return spec
	}
	spec.native, spec.nativeSkills = s.name, nil
	if !s.trusted {
		for _, dir := range handedForms[h].trustedSkills {
			spec.nativeSkills = append(spec.nativeSkills, skillDirSlot{Dir: dir})
		}
	}
	return spec
}

// handedTo is spec as the checkout name is handed ([checkoutStart.native]).
func (spec checkoutSpec) handedTo(name string) checkoutSpec {
	if spec.native != "" && spec.native == name {
		spec.SkillDirs = spec.nativeSkills
	}
	return spec
}
