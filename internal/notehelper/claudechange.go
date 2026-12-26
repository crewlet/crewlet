package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/repoconfig"
)

// THE CHECKOUT A CLAUDE CODE RUN STARTED IN IS HELD TO A TRUSTED DIGEST FOR THE WHOLE
// RUN. Claude Code takes up a changed settings file or skill as it lands, so a branch
// switched to would bring its own hooks: its ConfigChange hook asks first, and a
// change it refuses leaves everything as it was at the start (measured on 2.1.358).

// claudeChangeIn is all claude-config-change prints for a change that may come in; the
// hook's shell takes anything else, and any other end, for a no.
const claudeChangeIn = "let-in"

// claudeChangeWait bounds one look, within the hook's own limit: CLAUDE CODE LETS A
// CHANGE IN WHERE THE HOOK RUNS OUT OF TIME (measured), so the helper ends itself
// first, whatever its read waits on.
const claudeChangeWait = 20 * time.Second

// The files under a run's checkout state by which a refused change reaches the agent:
// what it has not been told of yet, and what it was told last.
const (
	changeRefused = "change-refused"
	changeTold    = "change-told"
)

// runClaudeConfigChange answers one firing of the ConfigChange hook: whether the
// checkout the run started in, as it stands now, may load.
func runClaudeConfigChange(_ context.Context, f flags, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	limit := time.AfterFunc(claudeChangeWait, func() { os.Exit(exitError) })
	defer limit.Stop()
	_, _ = io.Copy(io.Discard, io.LimitReader(stdin, maxHookInput))
	why, err := changedConfig(f.config, getenv, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: looking at the checkout the run started in again: %v\n", err)
		return exitError
	}
	if why == "" {
		fmt.Fprintln(stdout, claudeChangeIn)
	}
	return exitDone
}

// changedConfig is why the config of the checkout a run started in, under the launch
// config at config, may not load as it stands now, "" where it may: what a start there
// asks ([launchRepoConfig.loads]), and that it sets nothing of the sign-in the run's
// own settings do not hold, WHICH ARE FIXED AT THE START, a trusted digest or not. The
// answer is of the whole checkout, whatever file the change is in: a file of the
// home's may only be taken up beside a checkout that may be.
func changedConfig(config string, getenv func(string) string, stderr io.Writer) (why string, err error) {
	c, _, dir, err := startedIn(config)
	if err != nil {
		return "", err
	}
	if dir == "" {
		return "", errors.New("the run started in no checkout")
	}
	name := filepath.Base(dir)
	c.RepoConfig.markets = c.RepoConfig.readHomeMarkets(getenv)
	loads, why := c.RepoConfig.loads(name, dir, getenv(gitURLVar), stderr)
	if !loads && why == "" {
		files, werr := repoconfig.Walk(checkoutFiles(dir), c.RepoConfig.Harness)
		loads = werr == nil && len(files) == 0 // it holds no config any more
		why = "its " + string(c.RepoConfig.Harness) + " config cannot be told"
	}
	if loads {
		held, herr := readSignIn(c.State)
		if herr != nil {
			return "", herr
		}
		names, keys, herr := held.setBy(dir)
		if herr != nil {
			return "", herr
		}
		names = slices.DeleteFunc(slices.Concat(names, keys), func(n string) bool { return slices.Contains(held.Held, n) })
		if why = ""; len(names) > 0 {
			why = "it sets " + strings.Join(names, ", ") + ", which decides where the run's model calls go and was not set as " +
				"the run started"
		}
	}
	return why, tellChange(c.State, name, dir, why)
}

// readSignIn is state's [signInFile].
func readSignIn(state string) (held signInHeld, err error) {
	raw, err := readBounded(filepath.Join(state, signInFile), maxConfig)
	if err == nil {
		err = json.Unmarshal(raw, &held)
	}
	return held, err
}

// tellChange leaves what the agent is told of a refused change, why "" for one that
// came in, which takes back what it was not told yet. ONCE FOR EACH REASON: a branch
// switch fires the hook for every file it changes.
func tellChange(state, name, dir, why string) error {
	refused := filepath.Join(state, changeRefused)
	if why == "" {
		for _, file := range []string{refused, filepath.Join(state, changeTold)} {
			if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return nil
	}
	line := "The Claude Code config of `" + name + "` (" + dir + "), the checkout this run started in, changed during the run " +
		"and was not taken up: " + why + ". Claude Code goes on with the config the run started with."
	if told, err := readBounded(filepath.Join(state, changeTold), maxConfig); err == nil && string(told) == line {
		return nil
	}
	return writeBeside(refused, ".next", []byte(line))
}

// takeChange is what the agent has not been told of a refused change, "" for nothing,
// taken by a rename so that of two firings at once only one tells it.
func takeChange(state string) string {
	told := filepath.Join(state, changeTold)
	if os.Rename(filepath.Join(state, changeRefused), told) != nil {
		return ""
	}
	line, err := readBounded(told, maxConfig)
	if err != nil {
		return ""
	}
	return string(line)
}
