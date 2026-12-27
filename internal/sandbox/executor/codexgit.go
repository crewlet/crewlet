package executor

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/words"
)

// THE RUN'S GIT UNDER A PERSON'S SHELL POLICY. Git reads its settings from
// variables, the credential helpers of Gitlet and of every other host it signs in
// to, the seat's identity and the commit credit among them, which a policy that
// inherits less than everything takes from the model's commands though it never
// named them. Those are handed back through the policy's `set`. WHAT A PATTERN
// NAMES IS THE PERSON'S CHOICE and stays out ([codexCommandPolicy.hides]), and the
// run says so ([codexGitLostNote]); the entries git counts stay out where a pattern
// names the parameters too, one naming those entries alone being read as aimed at a
// credential's name.

// codexGitNames are the variables the run's git and its workspace are reached
// by, beside the entries git counts.
var codexGitNames = []string{sandbox.GitConfigParametersVar, sandbox.GitAccessFileVar, sandbox.GitURLVar,
	sandbox.WorkspaceVar}

// codexGitEntries is the patterns of the entries git counts, as a person names
// them in a policy.
var codexGitEntries = []string{sandbox.GitConfigCountVar, "GIT_CONFIG_KEY_*", "GIT_CONFIG_VALUE_*"}

// codexGitHanded is what p's commands are given of req's git through `set`,
// which Codex lays over what its excludes left, and what they are without.
// ONLY WHAT THE ENGINE WROTE ([sandbox.RunRequest.GitOwn]), an operator's own
// entry being possibly a credential, and only in place of what p dropped: the
// parameters, and the counted entries where one of them is gone, as one leaving
// out `*KEY*` drops, since git refuses every command under a count it cannot
// fill. Where the entries cannot be given the count is zero for that reason, and
// a count the person set themselves is left with the entries it counts.
func codexGitHanded(p codexCommandPolicy, req sandbox.RunRequest, paths Paths) (handed map[string]string, lost []string) {
	handed = map[string]string{}
	own := map[string]string{sandbox.GitConfigParametersVar: req.GitOwn[sandbox.GitConfigParametersVar]}
	if req.Attribution != nil {
		own[sandbox.GitConfigParametersVar] = strings.TrimSpace(own[sandbox.GitConfigParametersVar] + " " +
			hooksParameter(paths.GitHooks()))
	}
	for _, name := range codexGitNames[1:] {
		own[name] = req.Env[name]
	}
	for _, name := range codexGitNames {
		switch {
		case own[name] == "" || p.inherits(name):
		case p.hides(name) || p.sets(name):
			lost = append(lost, name)
		default:
			handed[name] = own[name]
		}
	}
	count, entries := sandbox.GitConfigCountVar, maps.Clone(req.GitOwn)
	maps.DeleteFunc(entries, func(name, _ string) bool { return slices.Contains(codexGitNames, name) })
	if p.sets(count) {
		if len(entries) > 0 {
			lost = append(lost, codexGitEntries...)
		}
		return handed, lost
	}
	if p.inherits(count) && !sandbox.GitEntriesCut(req.Env, p.reaches) {
		return handed, lost
	}
	kept := func(name string) bool { return p.includes(name) && !p.sets(name) }
	if !p.hides(sandbox.GitConfigParametersVar) && !slices.ContainsFunc(slices.Collect(maps.Keys(entries)),
		func(name string) bool { return !kept(name) }) {
		maps.Copy(handed, entries)
	} else if len(entries) > 0 {
		lost = append(lost, codexGitEntries...)
	}
	if p.inherits(count) && handed[count] == "" {
		handed[count] = "0"
	}
	return handed, lost
}

// codexGitLostNote is what the run's standing instructions say where its
// commands are without what a push to places authenticates by, over the brief,
// which is written before anything knows the box's policy.
func codexGitLostNote(places []words.Said) string {
	return "What your brief says about git being configured for " + words.And(places) + " does not hold in this run: " +
		"the box's Codex configuration (" + codexShellPolicyKey + ") keeps Crewlet's git settings from the commands you " +
		"run. A push to " + words.Or(places) + " will not authenticate: say so in your answer instead of trying ways around it."
}

// codexGitSignsInTo is each place that req's git signs in to and that it does not
// without lost: Gitlet, whose helper reads its file by a variable of its own, and
// each host whose settings name theirs.
func codexGitSignsInTo(req sandbox.RunRequest, lost []string) []words.Said {
	parameters := slices.Contains(lost, sandbox.GitConfigParametersVar)
	var places []words.Said
	if req.GitOwn[sandbox.GitURLVar] != "" && (parameters || slices.Contains(lost, sandbox.GitAccessFileVar)) {
		places = append(places, "Gitlet")
	}
	if parameters {
		for _, host := range req.GitHosts {
			places = append(places, words.Said(host))
		}
	}
	return places
}

// withCodexGitLost is system with [codexGitLostNote] where a run lost what a push to
// Gitlet or another host authenticates by, and the warning the person who wrote the
// policy hears of it by, wherever anything is lost.
func withCodexGitLost(ctx context.Context, req sandbox.RunRequest, lost []string, system string) string {
	if len(lost) == 0 {
		return system
	}
	log.WarnContext(ctx, "executor_codex_shell_policy_hides_git", "setting", codexShellPolicyKey,
		"hidden", lost, "fix", "let these names through the policy's exclude, include_only or filters, and set none of them")
	places := codexGitSignsInTo(req, lost)
	if len(places) == 0 {
		return system
	}
	if system == "" {
		return codexGitLostNote(places)
	}
	return system + "\n\n" + codexGitLostNote(places)
}

// logCodexGitReplaced warns, by their variables' names alone, where handed puts
// the engine's own git settings, or none, in place of ones that have an
// operator's among them: a proxy or a certificate file git no longer reads there.
func logCodexGitReplaced(ctx context.Context, req sandbox.RunRequest, handed map[string]string) {
	var replaced []string
	for name, names := range map[string][]string{sandbox.GitConfigParametersVar: {sandbox.GitConfigParametersVar},
		sandbox.GitConfigCountVar: codexGitEntries} {
		if handed[name] != "" && req.Env[name] != "" && req.Env[name] != req.GitOwn[name] {
			replaced = append(replaced, names...)
		}
	}
	if len(replaced) == 0 {
		return
	}
	slices.Sort(replaced)
	log.WarnContext(ctx, "executor_codex_shell_policy_replaces_git", "setting", codexShellPolicyKey, "replaced", replaced,
		"fix", "let these names through the policy, or put the operator's own settings in the box's git configuration")
}
