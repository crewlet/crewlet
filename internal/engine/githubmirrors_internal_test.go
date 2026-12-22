package engine

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// A LAUNCH NAMES THE GITHUB MIRROR OF EACH REPOSITORY IT GRANTS, read as its
// seat reads it: one mirrored elsewhere, one with no mirror, one the seat may
// not read (another unit's, whose mirror's address is not the seat's to see)
// and a name another repository holds now are named nothing. A harness that
// keeps no memory by GitHub repository reads none.
//
// Mutation: keep any host's mirror, read past the seat, take the mirror of
// another repository's id, or read for every harness.
func TestALaunchNamesItsRepositoriesGitHubMirrors(t *testing.T) {
	t.Parallel()
	rig := newReposRig(t, launchReposDoc, "https://git.example.com/box/git")
	rig.host.remotes = map[string]gitlet.RemoteState{}
	var grants []sandbox.RunRepo
	add := func(name, unit string, visibility gitlet.Visibility, mirror string) string {
		repo := project(name, unit, visibility)
		rig.host.add(repo, map[string]string{"refs/heads/main": mainHead})
		if mirror != "" {
			rig.host.remotes[repo.ID] = gitlet.RemoteState{MirrorTo: &gitlet.MirrorTarget{URL: mirror}}
		}
		grants = append(grants, sandbox.RunRepo{Repo: name, RepoID: repo.ID})
		return repo.ID
	}
	add("web", "Engineering", gitlet.VisibilityCompany, "https://github.com/acme/web")
	add("own", "Engineering", gitlet.VisibilityUnit, "https://GitHub.com/acme/own.git")
	add("elsewhere", "Engineering", gitlet.VisibilityCompany, "https://gitlab.example.com/acme/elsewhere.git")
	add("plain", "Engineering", gitlet.VisibilityCompany, "")
	lab := scratchOf(rig.c.Org.AgentSeatByHandle("swe"), "lab")
	rig.host.add(lab, map[string]string{})
	grants = append(grants, sandbox.RunRepo{Repo: lab.Name, RepoID: lab.ID})
	add("theirs", "Design", gitlet.VisibilityUnit, "https://github.com/acme/theirs.git")
	add("renamed", "Engineering", gitlet.VisibilityCompany, "https://github.com/acme/renamed.git")
	grants[len(grants)-1].RepoID = uuid.NewString()

	turn := rig.turn(t, "swe", nil)
	got := rig.e.launchMirrors(t.Context(), rig.deps(), turn, executor.CopilotName, grants)
	want := map[string]string{"web": "https://github.com/acme/web.git", "own": "https://github.com/acme/own.git"}
	if !maps.Equal(got, want) {
		t.Errorf("the launch names the mirrors %v, want %v", got, want)
	}
	// THE HOLD THE READ TOOK IS IN THE SET THE LAUNCH THEN SEALS.
	if held := launchHolds(turn.Holding(), rig.pending, turn.RunID).ids; !slices.Equal(held, []string{lab.ID}) {
		t.Errorf("the launch opens its row holding %q, want the scratch repository read, %s", held, lab.ID)
	}
	if got := rig.e.launchMirrors(t.Context(), rig.deps(), turn, executor.ClaudeCodeName, grants); got != nil {
		t.Errorf("a Claude Code launch names the mirrors %v, want none read", got)
	}
}

// A LAUNCH READS GITLET ONLY BEFORE IT SEALS ITS TURN'S HOLDS: a read of a
// scratch repository takes a hold, which under the seal waits for the row the
// launch itself has yet to open, so it would wait for ever.
//
// Mutation: read the mirrors in the coordinator's own request.
func TestALaunchReadsGitletBeforeItSealsItsHolds(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join(sourcetree.Root(t), "internal", "engine", "agentrun.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	reads, mirrors := []token.Pos{}, 0
	sealed := token.NoPos
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "launch" || fn.Recv == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				switch name := call.Fun.(type) {
				case *ast.Ident:
					if name.Name == "launchHolds" {
						sealed = call.Pos()
					} else if name.Name == "CodeToolDeps" {
						reads = append(reads, call.Pos())
					}
				case *ast.SelectorExpr:
					if name.Sel.Name == "launchMirrors" {
						mirrors++
						reads = append(reads, call.Pos())
					}
				}
			}
			return true
		})
	}
	if mirrors == 0 || !sealed.IsValid() {
		t.Fatalf("launch reads its mirrors %d times and seals at %d: this no longer recognises what it checks", mirrors, sealed)
	}
	for _, at := range reads {
		if at > sealed {
			t.Error("the launch reads Gitlet after it sealed its turn's holds")
		}
	}
}

// A MIRROR'S ADDRESS IS HANDED ON ONLY AS A PLAIN GITHUB REPOSITORY'S: an
// owner and a name on github.com over https, never one that names a user,
// whose credential would be written to a file in the box.
//
// Mutation: hand on the address as written.
func TestAGitHubMirrorIsAnOwnerAndANameAlone(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"https://github.com/acme/web.git":         "https://github.com/acme/web.git",
		"https://github.com/acme/web/":            "https://github.com/acme/web.git",
		"https://github.com:443/acme/web":         "https://github.com/acme/web.git",
		"https://github.com/acme/.github.git":     "https://github.com/acme/.github.git",
		"https://github.com/acme/..":              "",
		"https://token@github.com/acme/web.git":   "",
		"https://u:token@github.com/acme/web.git": "",
		"https://github.com:8443/acme/web.git":    "",
		"https://github.com.example.com/acme/web": "",
		"https://github.com/acme":                 "",
		"https://github.com/acme/web/tree/main":   "",
		"https://github.com/acme/we%20b":          "",
		"https://github.com/acme/$(id)":           "",
		"http://github.com/acme/web.git":          "",
		"git@github.com:acme/web.git":             "",
		"":                                        "",
	} {
		if got, ok := githubRepository(raw); got != want || ok != (want != "") {
			t.Errorf("%q is read as %q (%v), want %q", raw, got, ok, want)
		}
	}
}
