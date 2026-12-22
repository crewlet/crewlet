package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/crewlet/crewlet/internal/copilottrust"
	"github.com/crewlet/crewlet/internal/repoconfig"
)

// launchTrusts is where a harness that starts in a checkout keeps the folders
// it trusts (Copilot's config.json), and whether an entry above the workspace
// is the person's own ([copilottrust.Run]).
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
// (measured on Copilot 1.0.129); nil for none. The
// harness's trusted folders are set to what the seat trusts at this start
// ([copilottrust.Kept]), with no checkout too, and what of the checkouts'
// config does not load is written for the run ([repoConfigList]).
func (rc *launchRepoConfig) startIn(state, work string, first []string, gitlet string, stderr io.Writer) (
	*checkoutStart, error) {
	names, err := finishedCheckouts(work, first)
	if err != nil {
		return nil, err
	}
	run := copilottrust.Run{Workspace: work, Person: rc.Trusts.Person}
	if len(names) == 0 {
		_, err = rc.setTrusts(run)
		return nil, err
	}
	start := &checkoutStart{name: names[0]}
	run.Start = filepath.Join(work, start.name)
	seat, why := rc.loads(start.name, run.Start, gitlet, stderr)
	run.Trusted = seat
	folders, err := rc.setTrusts(run)
	if err != nil {
		return nil, err
	}
	// THE PERSON'S OWN ENTRY COUNTS, as it does in a session they start there.
	start.trusted = copilottrust.Trusts(folders, run.Start)
	var listed []string
	if !start.trusted && why != "" {
		listed = append(listed, "- `"+start.name+"` ("+run.Start+"): "+why)
	}
	for _, name := range names[1:] {
		root := filepath.Join(work, name)
		loads, why := rc.loads(name, root, gitlet, stderr)
		if loads {
			why = fmt.Sprintf("its %s config is trusted, and loads only in a run that starts in it: this one starts in `%s`",
				rc.Harness, start.name)
		}
		if why != "" {
			listed = append(listed, "- `"+name+"` ("+root+"): "+why)
		}
	}
	list := rc.list(listed)
	if rc.Unread && start.trusted {
		list = ""
	}
	if list == "" {
		return start, nil
	}
	return start, os.WriteFile(filepath.Join(state, repoConfigList), []byte(list), 0o600)
}

// finishedCheckouts is the checkouts under work whose clone has finished, in
// hand order ([checkoutNames]): the first is the one a run starts in.
func finishedCheckouts(work string, first []string) ([]string, error) {
	names, err := checkoutNames(work, first)
	return slices.DeleteFunc(names, func(name string) bool { return !cloneFinished(filepath.Join(work, name)) }), err
}

// runCheckoutStart prints the checkout a run launched now would start in, its
// path, and nothing where there is none: what the engine asks before the run
// starts, of the settings its harness would read there.
func runCheckoutStart(_ context.Context, f flags, _ io.Reader, stdout, stderr io.Writer, _ func(string) string) int {
	var c launchConfig
	raw, err := readBounded(f.config, maxConfig)
	if err == nil {
		err = json.Unmarshal(raw, &c)
	}
	var work string
	if err == nil {
		work, err = os.Getwd()
	}
	if err == nil {
		work, err = filepath.EvalSymlinks(work)
	}
	var names []string
	if err == nil {
		names, err = finishedCheckouts(work, c.First)
	}
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: finding the checkout the run starts in: %v\n", err)
		return exitError
	}
	if len(names) > 0 {
		fmt.Fprintln(stdout, filepath.Join(work, names[0]))
	}
	return exitDone
}

// setTrusts sets the harness's trusted folders for r, and is what they are.
// The file is replaced whole beside where its links lead, so one cut short
// never loses the login it holds.
func (rc *launchRepoConfig) setTrusts(r copilottrust.Run) ([]string, error) {
	file := rc.Trusts.File
	raw, err := readBounded(file, maxConfig)
	missing := errors.Is(err, os.ErrNotExist)
	if err != nil && !missing {
		return nil, err
	}
	if missing {
		// A LINK LEADING NOWHERE IS REFUSED: the rename below would replace it.
		if _, lerr := os.Lstat(file); lerr == nil {
			return nil, fmt.Errorf("%s is kept through a link that leads to no file: make the file it names, or remove the link", file)
		}
	}
	listed, err := copilottrust.Folders(raw)
	if err != nil {
		return nil, fmt.Errorf("%s %w", file, err)
	}
	folders := copilottrust.Kept(listed, r)
	next, changed, err := copilottrust.Set(raw, folders)
	if err != nil {
		return nil, fmt.Errorf("%s %w", file, err)
	}
	if !changed {
		return folders, nil
	}
	if !missing {
		if file, err = filepath.EvalSymlinks(file); err != nil {
			return nil, err
		}
	}
	return folders, writeAtomic(file, next)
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
