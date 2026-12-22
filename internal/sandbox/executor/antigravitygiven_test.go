package executor_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/repoconfig"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// agyGivenHarness is a stand-in agy that continues the conversation its
// `--resume` names, or mints the one $HOME/next-id names, as a store in its
// home; records its argv, brief and the run directory's rules; and prints the
// `init` and result 1.5.30 prints, unless $HOME/dies is there, when it exits
// before its `init`.
const agyGivenHarness = "#!/bin/sh\n" +
	"case \"$1\" in --version) echo 1.5.30; exit 0;; esac\n" +
	"id=; prev=; for a; do [ \"$prev\" = --resume ] && id=$a; prev=$a; done\n" +
	"[ -n \"$id\" ] || id=$(cat \"$HOME/next-id\")\n" +
	"mkdir -p \"$HOME/.gemini/antigravity-cli/conversations\" && printf store > \"$HOME/.gemini/antigravity-cli/conversations/$id.db\"\n" +
	"printf '%s\\n' \"$@\" > \"$HOME/observed.argv\"\n" +
	"cat > \"$HOME/observed.brief\"\n" +
	"cat \"$PWD\"/.agents/rules/*.md > \"$HOME/observed.rules\" 2> /dev/null\n" +
	"[ ! -e \"$HOME/dies\" ] || exit 1\n" +
	"printf '{\"event\":\"init\",\"conversation_id\":\"%s\"}\\n' \"$id\"\n" +
	"printf '{\"event\":\"result\",\"result\":{\"conversation_id\":\"%s\",\"status\":\"SUCCESS\",\"response\":\"done\"}}\\n' \"$id\"\n"

// A RESUMED AGY CONVERSATION NEVER LOADS A ROOT ITS START DOES NOT ADD: 1.5.30
// resumes a conversation with every root it was ever given (measured:
// testdata/agy/1.5.30/trust/measured.txt, M6), so a run continuing one given
// a checkout whose trust was since withdrawn, or one with no record of its
// roots, starts a new one with its own roots, the brief told under
// roots_withheld and a rule saying why, its record reporting that loss. A
// resume records its roots before agy starts, so one that ends before `init`
// still holds them. A conversation whose roots are all still added continues.
//
// Mutations, each red: drop the check of the recorded roots; record no roots
// for a new conversation, or for a resume before agy starts; hand the
// restore's brief on a refusal; write no rule.
func TestAResumedAgyConversationNeverLoadsARootItsStartDoesNotAdd(t *testing.T) {
	t.Parallel()
	runner, box := standInBox(t, executor.NewAntigravityCLI(), map[string]string{"agy": agyGivenHarness})
	home := box.Home()
	for rel, body := range map[string]string{".git/HEAD": "ref: refs/heads/main\n", ".git/index": "DIRC",
		".git/refs/heads/main":  strings.Repeat("0", 40) + "\n",
		".git/config":           "[remote \"origin\"]\n\turl = https://github.com/acme/web.git\n",
		".agents/rules/kept.md": "---\ntrigger: always_on\n---\nThe web rule.\n"} {
		plantFile(t, filepath.Join(home, "web", rel), body)
	}
	trusts := func(trusted ...sandbox.RepoConfigTrusted) *sandbox.RepoConfigLaunch {
		return &sandbox.RepoConfigLaunch{RepoConfigTrusts: sandbox.RepoConfigTrusts{
			Harness: repoconfig.AntigravityCLI, Trusted: trusted}}
	}
	web := sandbox.RepoConfigTrusted{RepoKey: "git:github.com/acme/web", Digest: agyDigest(t, home+"/web")}
	const first, second = "0b5e0000-0000-4000-8000-0000000000a1", "0b5e0000-0000-4000-8000-0000000000a2"
	mint := func(id string) { plantFile(t, filepath.Join(home, "next-id"), id) }
	roots := func() (added []string, resumed string) {
		argv := strings.Split(strings.TrimSuffix(boxFile(t, box, home+"/observed.argv"), "\n"), "\n")
		for i := 0; i+1 < len(argv); i++ {
			switch argv[i] {
			case "--add-dir":
				added = append(added, filepath.Base(argv[i+1]))
			case "--resume":
				resumed = argv[i+1]
			}
		}
		return added, resumed
	}
	resume := func(id string, rc *sandbox.RepoConfigLaunch) sandbox.Result {
		_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "carry on", FreshBrief: "from the top",
			RefusedBrief: "from the top, refused", Resume: id, MCPServers: loadsBridge, RepoConfig: rc})
		return res
	}

	mint(first)
	if _, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "begin", MCPServers: loadsBridge,
		RepoConfig: trusts(web)}); res.SessionID != first {
		t.Fatalf("the first run's conversation is %q, want %q", res.SessionID, first)
	}
	if added, _ := roots(); !slices.Equal(added, []string{filepath.Base(home), "web"}) {
		t.Fatalf("the first run added %q, want the home and web", added)
	}

	res := resume(first, trusts(web))
	added, resumed := roots()
	if !res.Continued || resumed != first || !slices.Contains(added, "web") {
		t.Errorf("a conversation whose roots are all still trusted was not continued: continued %v, "+
			"resumed %q, roots %q (fell back: %q)", res.Continued, resumed, added, res.FellBack)
	}

	mint(second)
	res = resume(first, trusts())
	added, resumed = roots()
	if res.Continued || resumed != "" || slices.Contains(added, "web") || res.SessionID != second {
		t.Fatalf("a conversation given web, whose trust is withdrawn, was continued %v (resumed %q, roots %q, "+
			"session %q)", res.Continued, resumed, added, res.SessionID)
	}
	if res.FellBackRefusal != executorkeep.LossRootsWithheld ||
		!strings.Contains(res.FellBack, "no longer loads its config at this start") {
		t.Errorf("the run's record says refused %q, why %q: want roots_withheld and its reason",
			res.FellBackRefusal, res.FellBack)
	}
	if brief := boxFile(t, box, home+"/observed.brief"); !strings.Contains(brief, "from the top, refused") {
		t.Errorf("the new conversation read %q, want the brief told under roots_withheld", brief)
	}
	rules := boxFile(t, box, home+"/observed.rules")
	for _, want := range []string{"This conversation is new", first, "no longer loads its config at this start"} {
		if !strings.Contains(rules, want) {
			t.Errorf("the new conversation's rules do not say %q:\n%s", want, rules)
		}
	}

	given := filepath.Join(executor.PathsFor(box).AgyGiven(), second)
	if err := os.Remove(given); err != nil {
		t.Fatalf("the new conversation's roots are not recorded: %v", err)
	}
	mint(first)
	res = resume(second, trusts(web))
	if _, resumed = roots(); res.Continued || resumed != "" || res.FellBackRefusal != executorkeep.LossRootsWithheld ||
		!strings.Contains(res.FellBack, "no record says which repositories it was given") {
		t.Errorf("a conversation with no record of its roots was continued %v (resumed %q, refused %q, why %q)",
			res.Continued, resumed, res.FellBackRefusal, res.FellBack)
	}

	// A resume that adds web and ends before agy's `init` has still given the
	// conversation web, so withdrawing web refuses the next resume.
	const third, fourth = "0b5e0000-0000-4000-8000-0000000000a3", "0b5e0000-0000-4000-8000-0000000000a4"
	mint(third)
	if _, res = runToEnd(t, runner, box, sandbox.RunRequest{Brief: "begin", MCPServers: loadsBridge,
		RepoConfig: trusts()}); res.SessionID != third {
		t.Fatalf("the rootless run's conversation is %q, want %q", res.SessionID, third)
	}
	plantFile(t, filepath.Join(home, "dies"), "")
	res = resume(third, trusts(web))
	if added, resumed = roots(); resumed != third || !slices.Contains(added, "web") {
		t.Fatalf("the resume that adds web resumed %q with roots %q (refused %q, why %q), its script saying:\n%s",
			resumed, added, res.FellBackRefusal, res.FellBack, boxFile(t, box, executor.PathsFor(box).Err()))
	}
	if err := os.Remove(filepath.Join(home, "dies")); err != nil {
		t.Fatal(err)
	}
	mint(fourth)
	res = resume(third, trusts())
	if _, resumed = roots(); res.Continued || resumed != "" || res.FellBackRefusal != executorkeep.LossRootsWithheld ||
		!strings.Contains(res.FellBack, "no longer loads its config at this start") {
		t.Errorf("a conversation given web by a resume that ended before init was continued %v once web was "+
			"withdrawn (resumed %q, refused %q, why %q)", res.Continued, resumed, res.FellBackRefusal, res.FellBack)
	}
}
