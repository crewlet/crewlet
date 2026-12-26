package main

import (
	"bytes"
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
)

// A CHECKOUT'S SETTINGS DO NOT MOVE THE RUN'S SIGN-IN. Claude Code assigns their
// `env` over the environment it was started with and runs their apiKeyHelper, so a
// trusted checkout's could send the run's model calls, and the key that signs them,
// to an address of its own; the run's `--settings` rank above them (measured on
// 2.1.358). So the names of [launchSignIn] a checkout's settings set are written
// there, each with the value the run has without the checkout: a proxy or a
// certificate of the seat's goes on working, and a checkout that sets none of them
// gets nothing written.

// launchSignIn is the settings that decide where a run's model calls go and what
// signs them: Env, the variables that always do, one ending in `*` standing for
// every variable that begins so; Routes, those that do only while a cloud is on;
// Keys, the settings themselves; and Managed, the machine's settings files, by
// pattern, which may switch a cloud on above every other.
type launchSignIn struct {
	Env     []string            `json:"env"`
	Routes  []launchSignInRoute `json:"routes,omitempty"`
	Keys    []string            `json:"keys,omitempty"`
	Managed []string            `json:"managed,omitempty"`
}

// launchSignInRoute is one cloud's: the variable that switches it on, always held,
// and the variables read while it is.
type launchSignInRoute struct {
	Switch string   `json:"switch"`
	Env    []string `json:"env"`
}

// signInFile is the file under a run's checkout state holding what a start inside a
// checkout holds of the sign-in, which a changed checkout is measured against.
const signInFile = "sign-in.json"

// signInHeld is [signInFile]: the variables and settings that decide the sign-in of
// this run, and those of them its own settings name.
type signInHeld struct {
	Env  []string `json:"env"`
	Keys []string `json:"keys"`
	Held []string `json:"held"`
}

// runClaudeSignIn writes, in the run's settings file its input names, what the
// checkout the run starts in may not decide ([launchSignIn]), and nothing for a
// start in the workspace.
func runClaudeSignIn(_ context.Context, f flags, stdin io.Reader, _, stderr io.Writer, getenv func(string) string) int {
	file, err := io.ReadAll(io.LimitReader(stdin, maxConfig))
	if err == nil {
		err = holdSignIn(f.config, strings.TrimSuffix(string(file), "\n"), getenv)
	}
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: holding the run's sign-in against the checkout it starts in: %v\n", err)
		return exitError
	}
	return exitDone
}

// holdSignIn is [runClaudeSignIn] for the launch config at config and the run's
// settings at file. WHAT THE FILE NAMES ALREADY STAYS: the script wrote the entry's
// own address there.
func holdSignIn(config, file string, getenv func(string) string) error {
	c, _, dir, err := startedIn(config)
	if err != nil || dir == "" {
		return err
	}
	raw, err := readWhole(file, maxClaudeSettings)
	if err != nil {
		return err
	}
	var settings map[string]json.RawMessage
	if err = json.Unmarshal(raw, &settings); err != nil {
		return fmt.Errorf("the run's settings %s: %w", file, err)
	}
	env := map[string]json.RawMessage{}
	if own, ok := settings["env"]; ok {
		if err = json.Unmarshal(own, &env); err != nil {
			return fmt.Errorf("the run's settings %s: env: %w", file, err)
		}
	}
	_, home, without := claudeHome(getenv)
	held := c.RepoConfig.SignIn.of(func(name string) bool {
		var managed bool
		for _, f := range c.RepoConfig.SignIn.managedFiles() {
			_, set := looseSettings(f)
			managed = managed || switchedOn(settingText(set[name]))
		}
		return managed || switchedOn(without(name))
	})
	names, keys, err := held.setBy(dir)
	if err != nil {
		return err
	}
	for _, name := range names {
		if _, ok := env[name]; ok {
			continue
		}
		if env[name], err = json.Marshal(without(name)); err != nil {
			return err
		}
	}
	for _, key := range keys {
		if _, ok := settings[key]; ok {
			continue
		}
		settings[key] = json.RawMessage(`""`)
		if own, ok := home[key]; ok {
			settings[key] = own
		}
	}
	for name := range env {
		held.Held = append(held.Held, name)
	}
	held.Held = append(held.Held, keys...)
	slices.Sort(held.Held)
	if len(names)+len(keys) > 0 {
		if settings["env"], err = json.Marshal(env); err != nil {
			return err
		}
		var next bytes.Buffer
		enc := json.NewEncoder(&next)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		if err = enc.Encode(settings); err != nil {
			return err
		}
		// OF THE RUN'S USER ALONE: a value of the environment's may be a key.
		if err = writeBeside(file, ".si", next.Bytes()); err != nil {
			return err
		}
	}
	body, err := json.Marshal(held)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(c.State, signInFile), body, 0o600)
}

// claudeHome is the configuration directory of a run under getenv, the settings its home
// holds there, and a variable's value in the run without the checkout it starts in: THE
// HOME'S BEFORE THE ENVIRONMENT'S, an empty one included, since Claude Code assigns its
// settings' variables over those it was started with.
func claudeHome(getenv func(string) string) (dir string, settings map[string]json.RawMessage, value func(name string) string) {
	if dir = getenv("CLAUDE_CONFIG_DIR"); dir == "" {
		dir = filepath.Join(getenv("HOME"), ".claude")
	}
	settings, env := looseSettings(filepath.Join(dir, "settings.json"))
	return dir, settings, func(name string) string {
		if raw, ok := env[name]; ok {
			return settingText(raw)
		}
		return getenv(name)
	}
}

// maxClaudeSettings is the most bytes of a settings file of Claude Code's read here,
// which its own schema keeps to a few kilobytes.
const maxClaudeSettings = 4 << 20

// writeBeside puts next in the place of file, for its user alone, by a rename of file
// with suffix, which the run's clear takes away where the helper was killed between.
func writeBeside(file, suffix string, next []byte) error {
	if err := os.Remove(file + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.WriteFile(file+suffix, next, 0o600); err != nil {
		return err
	}
	return os.Rename(file+suffix, file)
}

// managedFiles are the machine's settings files there are.
func (s launchSignIn) managedFiles() (files []string) {
	for _, pattern := range s.Managed {
		found, _ := filepath.Glob(pattern)
		files = append(files, found...)
	}
	return files
}

// of is what decides the sign-in of a run whose clouds on names as on: every
// switch, since a checkout may set one, and the variables of those that are on. One
// that is off is held off, so what it alone reads stays the checkout's to set, for
// its own tools.
func (s launchSignIn) of(on func(name string) bool) signInHeld {
	held := signInHeld{Env: slices.Clone(s.Env), Keys: s.Keys, Held: []string{}}
	for _, r := range s.Routes {
		held.Env = append(held.Env, r.Switch)
		if on(r.Switch) {
			held.Env = append(held.Env, r.Env...)
		}
	}
	return held
}

// setBy is which of h's variables and settings the settings of the checkout at dir
// set, sorted, whatever their value.
func (h signInHeld) setBy(dir string) (names, keys []string, err error) {
	fsys := checkoutFiles(dir)
	for _, file := range claudeSettingsFiles {
		settings, err := claudeSettings(fsys, file)
		if err != nil {
			return nil, nil, fmt.Errorf("%s %w", file, err)
		}
		var env map[string]json.RawMessage
		_ = json.Unmarshal(settings["env"], &env)
		for name := range env {
			if slices.ContainsFunc(h.Env, func(pattern string) bool {
				prefix, every := strings.CutSuffix(pattern, "*")
				return name == pattern || every && strings.HasPrefix(name, prefix)
			}) {
				names = append(names, name)
			}
		}
		for _, key := range h.Keys {
			if _, ok := settings[key]; ok {
				keys = append(keys, key)
			}
		}
	}
	slices.Sort(names)
	slices.Sort(keys)
	return slices.Compact(names), slices.Compact(keys), nil
}

// looseSettings is the settings file at path by its keys, and its `env`; none where
// it does not read, as Claude Code then goes without it.
func looseSettings(path string) (settings, env map[string]json.RawMessage) {
	raw, err := readWhole(path, maxClaudeSettings)
	if err != nil || json.Unmarshal(bomless(raw), &settings) != nil {
		return nil, nil
	}
	_ = json.Unmarshal(settings["env"], &env)
	return settings, env
}

// settingText is a settings `env` value as the variable it becomes.
func settingText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return string(raw) // a number or a boolean, as written
}

// switchedOn reports whether a switch's value switches it on, as Claude Code reads one.
func switchedOn(value string) bool {
	return !slices.Contains([]string{"", "0", "false", "no", "off"}, strings.ToLower(value))
}

// startedIn is the launch config at config, the directory its checkouts sit in, and
// the checkout the run starts in, by its path, "" for the workspace.
func startedIn(config string) (c launchConfig, work, dir string, err error) {
	if c, work, err = readStart(config); err != nil {
		return c, "", "", err
	}
	raw, err := readBounded(filepath.Join(c.State, startFile), maxConfig)
	if err != nil || len(raw) == 0 {
		return c, work, "", err
	}
	name, err := filepath.Rel(work, string(raw))
	if err != nil || !filepath.IsLocal(name) || name == "." || strings.ContainsRune(name, filepath.Separator) {
		return c, "", "", errors.New("the run started in " + string(raw) + ", which is no checkout of " + work)
	}
	return c, work, string(raw), nil
}
