package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/crewlet/crewlet/internal/gitref"
	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/words"
)

// gitURLVar is the variable holding the base a box clones Gitlet's
// repositories from, each to "<base>/<name>.git" (sandbox.GitURLVar, which a
// case holds this to; the helper does not import the sandbox).
const gitURLVar = "CREWLET_GIT_URL"

// repoConfigArgs is what repo-config prints: trust_repository_config's
// arguments for the checkout, all but the reason, which only the seat can
// give. The repository's name and its branch are words its owner and pushers
// chose.
type repoConfigArgs struct {
	Repo    string             `json:"repo" untrusted:"name"`
	Harness repoconfig.Harness `json:"harness"`
	Digest  string             `json:"digest"`
	Roots   []repoConfigRoot   `json:"roots"`
	Commit  string             `json:"commit,omitempty"`
	Branch  string             `json:"branch,omitempty" untrusted:"name"`
}

// repoConfigRoot is one config root the digest covers files under, with how
// many and their bytes, as the tool takes each of its roots.
type repoConfigRoot struct {
	Path  string `json:"path" untrusted:"name"`
	Files int    `json:"files"`
	Bytes int64  `json:"bytes"`
}

// runRepoConfig prints, as one JSON object, the trust a seat would hand its
// tool for the harness config of the checkout holding -dir (the working
// directory by default). Exit 0 once printed, 1 where nothing was, saying
// why, 2 without a harness internal/repoconfig knows.
func runRepoConfig(_ context.Context, f flags, _ io.Reader, stdout, stderr io.Writer,
	getenv func(string) string) int {

	h := repoconfig.Harness(f.harness)
	if !h.Valid() {
		fmt.Fprintf(stderr, "notehelper: repo-config takes -harness, one of %s, and -dir, a directory of "+
			"the checkout (the working directory by default)\n", words.Or(repoconfig.Harnesses))
		return exitUsage
	}
	dir := f.dir
	if dir == "" {
		var err error
		if dir, err = os.Getwd(); err != nil {
			fmt.Fprintf(stderr, "notehelper: repo-config: %v\n", err)
			return exitError
		}
	}
	args, err := repoConfigOf(dir, h, getenv(gitURLVar))
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: repo-config: %v\n", err)
		return exitError
	}
	out := json.NewEncoder(stdout)
	out.SetEscapeHTML(false)
	if err = out.Encode(args); err != nil {
		fmt.Fprintf(stderr, "notehelper: repo-config: %v\n", err)
		return exitError
	}
	return exitDone
}

// repoConfigOf is the trust's arguments for h's config in the checkout
// holding dir, its repository named as gitlet, the base Gitlet's clones come
// from, decides; an error where the checkout holds no config of h's or one no
// trust can cover, or where no trust can name its repository.
func repoConfigOf(dir string, h repoconfig.Harness, gitlet string) (repoConfigArgs, error) {
	top, gitDir, err := checkoutOf(dir)
	if err != nil {
		return repoConfigArgs{}, err
	}
	origin, ok := gitConfig(gitDir, "remote", "origin", "url")
	if !ok || origin == "" {
		return repoConfigArgs{}, fmt.Errorf("the checkout at %s has no origin remote, so no trust can name "+
			"its repository", top)
	}
	repo, err := repoNamed(origin, gitlet)
	if err != nil {
		return repoConfigArgs{}, fmt.Errorf("the checkout at %s: %w", top, err)
	}
	plugins := pluginsOf(top, h).roots
	files, err := repoconfig.Walk(checkoutFiles(top), h, plugins...)
	if err != nil {
		return repoConfigArgs{}, fmt.Errorf("the checkout at %s: %w", top, err)
	}
	if len(files) == 0 {
		return repoConfigArgs{}, fmt.Errorf("the checkout at %s holds nothing under %s, so none of its %s "+
			"config loads and there is nothing to trust", top, words.Or(repoconfig.Roots(h)), h)
	}
	digest, err := repoconfig.Digest(h, files, plugins...)
	if err != nil {
		return repoConfigArgs{}, fmt.Errorf("the checkout at %s: %w", top, err)
	}
	commit, branch := headOf(gitDir)
	return repoConfigArgs{Repo: repo, Harness: h, Digest: digest, Roots: rootsOf(h, files, plugins), Commit: commit,
		Branch: branch}, nil
}

// rootsOf counts files by the root of h's, or the folder of plugins, each lies
// under, in [repoconfig.AllRoots]' order, a root holding none left out.
func rootsOf(h repoconfig.Harness, files []repoconfig.File, plugins []string) []repoConfigRoot {
	var out []repoConfigRoot
	roots, _ := repoconfig.AllRoots(h, plugins...) // the digest took them
	for _, root := range roots {
		r := repoConfigRoot{Path: root}
		for _, f := range files {
			if f.Path == root || strings.HasPrefix(f.Path, root+"/") {
				r.Files++
				r.Bytes += f.Bytes
			}
		}
		if r.Files > 0 {
			out = append(out, r)
		}
	}
	return out
}

// checkoutOf is the top of the checkout holding dir, as git finds it (the
// nearest directory up from dir holding .git), and its git directory.
func checkoutOf(dir string) (top, gitDir string, err error) {
	at, err := filepath.Abs(dir)
	if err != nil {
		return "", "", err
	}
	for d := at; ; {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			gitDir, ok := gitDirOf(d)
			if !ok {
				return "", "", fmt.Errorf("%s/.git names no git directory", d)
			}
			return d, gitDir, nil
		}
		up := filepath.Dir(d)
		if up == d {
			return "", "", fmt.Errorf("%s is not inside a git checkout", at)
		}
		d = up
	}
}

// repoNamed is how a trust names the repository cloned from origin: its
// Gitlet name, for a clone of this company's Gitlet (a remote under gitlet,
// keyed as the engine keys one, so a user part or a default port changes
// nothing); else a URL spelt from the remote's key, its host and path alone,
// since origin's user part may carry a credential. Never a Gitlet URL: the
// engine refuses one, as a launch keys a Gitlet checkout by its id.
func repoNamed(origin, gitlet string) (string, error) {
	key, err := repoconfig.RemoteKey(origin)
	if err != nil {
		return "", fmt.Errorf("its origin remote names no repository a trust can: %w", err)
	}
	if name, under := gitletName(key, gitlet); under {
		if !gitref.ValidRepoName(name) {
			return "", fmt.Errorf("its origin remote is on this company's Gitlet but names no "+
				"repository there (%s)", strings.TrimPrefix(key, repoconfig.RemotePrefix))
		}
		return name, nil
	}
	return remoteSpelling(key)
}

// gitletName is the path under gitlet, the base Gitlet's clones come from, of
// the remote whose key is key, and whether it is under that base at all
// (compared by key, so a user part or a default port changes nothing).
func gitletName(key, gitlet string) (string, bool) {
	if gitlet == "" {
		return "", false
	}
	base, err := repoconfig.RemoteKey(strings.TrimRight(gitlet, "/") + "/_")
	if err != nil {
		return "", false
	}
	return strings.CutPrefix(key, strings.TrimSuffix(base, "_"))
}

// remoteSpelling is a remote URL whose key is key, spelt from its host and
// path alone: https where that keys back to it, else ssh (a port https drops
// as its default), else scp's host:path (a path a URL cannot spell).
func remoteSpelling(key string) (string, error) {
	rest := strings.TrimPrefix(key, repoconfig.RemotePrefix)
	host, p, _ := strings.Cut(rest, "/")
	for _, spelt := range []string{"https://" + rest, "ssh://" + rest, host + ":" + p} {
		if back, err := repoconfig.RemoteKey(spelt); err == nil && back == key {
			return spelt, nil
		}
	}
	return "", fmt.Errorf("its origin remote, %s, has no spelling a trust takes", rest)
}
