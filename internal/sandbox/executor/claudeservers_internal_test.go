package executor

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// claudeStateWritten is a state as Claude Code 2.1.358 lays one out, less what is of no matter here: an
// account and a machine's ids, and an entry for each directory, with SERVERS for the user's and LOCAL for
// the workspace's.
const claudeStateWritten = `{
  "machineID": "machine-0123",
  "oauthAccount": {"emailAddress": "person@example.com"},
  "mcpServers": SERVERS,
  "projects": {
    "HOME/workspace": {
      "allowedTools": [],
      "mcpServers": LOCAL,
      "hasTrustDialogAccepted": true
    },
    "/srv/elsewhere": {
      "mcpServers": {"theirs": {"command": "theirs"}}
    }
  },
  "userID": "user-4567"
}
`

// stateOf is that state in a box with paths, "" for a list of none.
func stateOf(paths Paths, servers, local string) string {
	return strings.NewReplacer("SERVERS", "{"+servers+"}", "HOME", claudeProjectsHome(paths), "LOCAL", "{"+local+"}").
		Replace(claudeStateWritten)
}

// readState is the servers of the state file at p, the user's by name and a directory's by that, a colon and
// the name, and what else it holds.
func readState(t *testing.T, p string) (servers map[string]string, rest map[string]any) {
	t.Helper()
	if err := json.Unmarshal([]byte(readAt(p)), &rest); err != nil {
		t.Fatalf("%s is no state file: %v\n%s", p, err, readAt(p))
	}
	servers = map[string]string{}
	take := func(in map[string]any, prefix string) {
		list, _ := in[claudeServersHeld].(map[string]any)
		for name, server := range list {
			raw, _ := json.Marshal(server)
			servers[prefix+name] = string(raw)
		}
		delete(in, claudeServersHeld)
	}
	take(rest, "")
	projects, _ := rest[claudeStateProjects].(map[string]any)
	for dir, project := range projects {
		if in, ok := project.(map[string]any); ok {
			take(in, dir+":")
		}
	}
	return servers, rest
}

// launchServers launches r in box, made for this job or the box of a job before it, over the seat's stored
// servers, "" for none.
func launchServers(t *testing.T, r *Runner, box sandbox.Sandbox, stored string) {
	t.Helper()
	mem := &sandbox.HarnessMemory{}
	if stored != "" {
		mem = memoryOfFiles(sandbox.HarnessMemoryFile{Path: claudeServersStored, Content: stored})
	}
	launchClaudeMemory(t, r, box, mem)
}

// keptServers is the seat's stored servers once a take's change is merged into them, "" for none.
func keptServers(t *testing.T, stored string, got map[string]executorkeep.FileChange) string {
	t.Helper()
	c, changed := got[claudeServersStored]
	if !changed {
		return stored
	}
	if c.Format != executorkeep.ClaudeServers.Name() || c.Kind != executorkeep.FileConfig || c.Executable {
		t.Errorf("the servers came back as %+v, want configuration of their format, not executable", c)
	}
	var was *string
	if stored != "" {
		was = &stored
	}
	m, err := executorkeep.MergeOn(executorkeep.ClaudeServers, was, c.Base, c.Captured)
	if err != nil {
		t.Fatal(err)
	}
	if m.Content == nil {
		return ""
	}
	return *m.Content
}

// leftServers is what a take left out, each a server's entry and why.
func leftServers(t *testing.T, left executorkeep.LeftOuts) []string {
	t.Helper()
	var out []string
	for _, f := range left.Files {
		if f.Path != claudeServersStored || !f.Config || f.Holds() {
			t.Errorf("left out is %+v, want servers alone, holding nothing back", f)
		}
		out = append(out, f.Entry+" "+string(f.Why))
	}
	slices.Sort(out)
	return out
}

// A SERVER A RUN ADDS IS IN THE SEAT'S LATER RUNS, for the user or for the directory it was added in,
// beside those the next box's setup brings and in the place of one of the same name. The set holds the seat's
// servers, their paths by no box's home, and nothing else of Claude Code's state, which a launch leaves as the
// box has it. A run that changes none changes nothing.
//
// Mutations, each red: keep the user's servers alone; keep a directory's whole entry, or the servers of one
// outside the home; keep the setup's; lay the seat's in the place of the setup's; write the state from the
// servers alone; name the directory by the box it was in.
func TestAServerARunAddsIsInTheSeatsLaterRuns(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	paths := PathsFor(box)
	first := stateOf(paths, `"setups": {"command": "setups"}, "both": {"command": "setups"}`, "")
	putAt(t, paths.ClaudeState(), first)
	launchServers(t, r, box, "")
	if got := readAt(paths.ClaudeState()); got != first {
		t.Fatalf("with nothing of the seat's, the launch left\n%s", got)
	}
	if got, left := taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Fatalf("a run that added none hands back %v and leaves out %+v", keysOf(got), left)
	}
	putAt(t, paths.ClaudeState(), strings.Replace(stateOf(paths, `"setups": {"command": "setups"}, "both": {"command": "seats"}, "mine": {"type": "stdio",
		"command": "node", "args": ["`+claudeProjectsHome(paths)+`/mine.js"], "env": {"TOKEN": "${MINE_TOKEN}"}}`, `"here": {"command": "here"}`),
		`{"theirs": `, `{"added": {"command": "added"}, "theirs": `, 1))
	got, left := taken(t, r, box)
	stored := laidOut(t, `{"mcpServers":{"both":{"command":"seats"},"mine":{"type":"stdio","command":"node",`+
		`"args":["${BOX_HOME}/mine.js"],"env":{"TOKEN":"${MINE_TOKEN}"}}},`+
		`"projects":{"${BOX_HOME}/workspace":{"mcpServers":{"here":{"command":"here"}}}}}`)
	if now := keptServers(t, "", got); now != stored || len(got) != 1 || !left.Empty() {
		t.Errorf("of the run's servers the set keeps\n%s\nand %+v is left out; want\n%s\nand nothing", now, left, stored)
	}

	for _, setups := range []string{`"setups": {"command": "setups"}, "both": {"command": "setups"}`, ""} {
		r, box, _ = memoryBox(t)
		paths = PathsFor(box)
		want := map[string]string{"both": `{"command":"seats"}`, claudeProjectsHome(paths) + "/workspace:here": `{"command":"here"}`,
			"mine": `{"args":["` + paths.Home + `/mine.js"],"command":"node","env":{"TOKEN":"${MINE_TOKEN}"},"type":"stdio"}`}
		var was map[string]any
		if setups != "" { // else a box with no state yet
			putAt(t, paths.ClaudeState(), stateOf(paths, setups, ""))
			want["setups"], want["/srv/elsewhere:theirs"] = `{"command":"setups"}`, `{"command":"theirs"}`
			_, was = readState(t, paths.ClaudeState())
		}
		launchServers(t, r, box, stored)
		servers, rest := readState(t, paths.ClaudeState())
		if !maps.Equal(servers, want) {
			t.Errorf("the next run has\n%v\nwant\n%v", servers, want)
		}
		if was != nil && !reflect.DeepEqual(rest, was) {
			t.Errorf("beside the servers the state is\n%v\nand was\n%v", rest, was)
		}
		if got, left = taken(t, r, box); len(got) != 0 || !left.Empty() {
			t.Errorf("a run that changed none hands back %v and leaves out %+v", keysOf(got), left)
		}
	}
}

// ONE THE RUN TAKES OUT IS THE SEAT'S NO MORE, alone; one of the setup's that it takes out is named, and is
// there for the next job of the box, which has none that a run before it added and no launch laid.
//
// Mutations, each red: read a list a server is gone from as one unread; name nothing of the setup's; leave a
// kept box's servers as the last run left them; clear the setup's with them.
func TestAServerARunTakesOutIsTheSeatsNoMore(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	paths := PathsFor(box)
	putAt(t, paths.ClaudeState(), stateOf(paths, `"setups": {"command": "setups"}`, `"its": {"command": "its"}`))
	stored := laidOut(t, `{"mcpServers":{"a":{"command":"a"},"b":{"command":"b"}}}`)
	launchServers(t, r, box, stored)
	putAt(t, paths.ClaudeState(), stateOf(paths, `"b": {"command": "b"}, "c": {"command": "c"}`, ""))
	got, left := taken(t, r, box)
	if now := keptServers(t, stored, got); now != laidOut(t, `{"mcpServers":{"b":{"command":"b"},"c":{"command":"c"}}}`) {
		t.Errorf("of a and b, a taken out and c added, the set keeps\n%s", now)
	}
	if said, want := leftServers(t, left), []string{"mcpServers.setups delivered", "projects.~/workspace:its delivered"}; !slices.Equal(said, want) {
		t.Errorf("left out are %q, want the setup's two, %q", said, want)
	}

	launchServers(t, r, box, "") // the seat's have been deleted since
	servers, _ := readState(t, paths.ClaudeState())
	if want := map[string]string{"setups": `{"command":"setups"}`, claudeProjectsHome(paths) + "/workspace:its": `{"command":"its"}`,
		"/srv/elsewhere:theirs": `{"command":"theirs"}`}; !maps.Equal(servers, want) {
		t.Errorf("the box's next job has\n%v\nwant the setup's\n%v", servers, want)
	}
	if got, left = taken(t, r, box); len(got) != 0 || !left.Empty() {
		t.Errorf("a job after it that changed none hands back %v and leaves out %+v", keysOf(got), left)
	}

	r, box, _ = memoryBox(t) // whose setup left none
	paths = PathsFor(box)
	launchServers(t, r, box, stored)
	if err := os.Remove(paths.ClaudeState()); err != nil {
		t.Fatal(err)
	}
	got, _ = taken(t, r, box)
	if now := keptServers(t, stored, got); now != "" {
		t.Errorf("of a run that took its state away the set keeps\n%s", now)
	}
	putAt(t, paths.ClaudeState(), `{"mcpServers": {"gone": {"command": "gone"}}}`)
	launchServers(t, r, box, "")
	if servers, _ = readState(t, paths.ClaudeState()); len(servers) != 0 {
		t.Errorf("the next job of a box whose setup left none has %v, which was deleted since", servers)
	}
}

// A SERVER THAT IS NOT KEPT COSTS THE SEAT NOTHING ELSE: one with a secret, named by its place alone where
// the secret is its name, and one that goes by a name of the run's own server or has its tools among that
// one's, in any list. A secret named by its variable is none.
//
// Mutations, each red: judge a name before Claude Code writes it into its tools'; judge the user's servers
// alone; refuse every name that begins as the run's own does; leave the file out with one of them; keep a
// secret.
func TestAServerThatIsNotKeptCostsTheSeatNothingElse(t *testing.T) {
	t.Parallel()
	const secret = "sk-test-handed-to-the-job-0123456789"
	r, box, _ := memoryBox(t)
	paths := PathsFor(box)
	stored := laidOut(t, `{"mcpServers":{"held":{"command":"held"}}}`)
	launchServers(t, r, box, stored)
	putAt(t, paths.ClaudeState(), stateOf(paths, `"held": {"command": "held", "env": {"KEY": "`+secret+`"}}, "`+secret+`": {"command": "c"},
		"named": {"url": "https://example.com", "headers": {"Authorization": "Bearer ${KEY}"}}, "crewlet": {"command": "c"},
		"crewlet__x": {"command": "c"}, "crewlet é": {"command": "c"}, "crewlets": {"command": "c"}, "crewlet_x": {"command": "c"},
		"my-crewlet": {"command": "c"}`, `"crewlet": {"command": "c"}, "keyed": {"args": ["`+secret+`"]}, "ours": {"command": "c"}`))
	got, left := taken(t, r, box, secret)
	const c = `{"command":"c"}`
	if now := keptServers(t, stored, got); now != laidOut(t, `{"mcpServers":{"held":{"command":"held"},`+
		`"named":{"url":"https://example.com","headers":{"Authorization":"Bearer ${KEY}"}},"crewlets":`+c+`,"crewlet_x":`+c+`,"my-crewlet":`+c+`},`+
		`"projects":{"${BOX_HOME}/workspace":{"mcpServers":{"ours":`+c+`}}}}`) {
		t.Errorf("the set keeps\n%s\nwant the stored one as it stood, and those whose names are not the run's", now)
	}
	if ch := got[claudeServersStored]; ch.Captured == nil || strings.Contains(*ch.Captured, secret) {
		t.Errorf("the take sends %+v", ch)
	}
	accented := "mcpServers.~" + executorkeep.FileDigest("crewlet é")[:16]
	want := []string{"mcpServers holds_secret", "mcpServers.crewlet overrules_launch", "mcpServers.crewlet__x overrules_launch",
		"mcpServers.held holds_secret", accented + " overrules_launch", "projects.~/workspace:crewlet overrules_launch",
		"projects.~/workspace:keyed holds_secret"}
	slices.Sort(want)
	if said := leftServers(t, left); !slices.Equal(said, want) {
		t.Errorf("left out are\n%q\nwant\n%q", said, want)
	}

	r, box, _ = memoryBox(t) // one stored under a name that a launch now has
	launchServers(t, r, box, laidOut(t, `{"mcpServers":{"crewlet":{"command":"c"},"held":{"command":"held"}}}`))
	if servers, _ := readState(t, PathsFor(box).ClaudeState()); !maps.Equal(servers, map[string]string{"held": `{"command":"held"}`}) {
		t.Errorf("the run has %v, want no server of its launch's name", servers)
	}
}

// WHAT IS NO LIST OF SERVERS TAKES NONE FROM THE SEAT: a state the run left as no object, or with something
// else where a list stands, says nothing of the servers, and is named for it. The next job of the box has the
// seat's again wherever the state still is an object. One they can't be put into is left to Claude Code,
// which starts a new one, and so is one the box's setup left like that: each is named by that job's take.
//
// Mutations, each red: read such a list as an empty one; write a state over one that does not read; lay the
// seat's over a setup's that does not; say nothing of a state that takes none.
func TestAStateWithNoServersToReadTakesNoneFromTheSeat(t *testing.T) {
	t.Parallel()
	stored := laidOut(t, `{"mcpServers":{"a":{"command":"a"}},"projects":{"${BOX_HOME}/workspace":{"mcpServers":{"b":{"command":"b"}}}}}`)
	const held = "nothing for either, as none held" // which null reads as
	leftAsItIs := func(t *testing.T, r *Runner, box sandbox.Sandbox, state string) {
		t.Helper()
		launchServers(t, r, box, stored)
		if now := readAt(PathsFor(box).ClaudeState()); now != state {
			t.Errorf("over %s the launch wrote\n%s", state, now)
		}
		if got, left := taken(t, r, box); len(got) != 0 || !slices.Equal(leftServers(t, left), []string{" setup_unknown"}) {
			t.Errorf("of %s that job's take hands back %v and leaves out %+v, want the file named alone", state, keysOf(got), left)
		}
	}
	for name, tc := range map[string]struct {
		state  string
		mended bool
	}{
		"no JSON": {`{"mcpServers": {`, false}, "a list": {`[]`, false},
		"servers no list of any": {`{"mcpServers": [], "userID": "u"}`, true}, "a word for them": {`{"mcpServers": "a", "userID": "u"}`, true},
		"directories no object":         {`{"projects": [], "userID": "u"}`, true},
		"a directory no object":         {`{"projects": {"HOME/workspace": 1}, "userID": "u"}`, true},
		"a directory's servers no list": {`{"projects": {"HOME/workspace": {"mcpServers": 1}}, "userID": "u"}`, true},
		held:                            {`{"mcpServers": null, "projects": null, "userID": "u"}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, _ := memoryBox(t)
			paths := PathsFor(box)
			launchServers(t, r, box, stored)
			state := strings.ReplaceAll(tc.state, "HOME", claudeProjectsHome(paths))
			putAt(t, paths.ClaudeState(), state)
			got, left := taken(t, r, box)
			if name == held {
				if now := keptServers(t, stored, got); now != "" || !left.Empty() {
					t.Errorf("the set keeps\n%s\nand %+v is left out, want neither", now, left)
				}
			} else if len(got) != 0 || !slices.Equal(leftServers(t, left), []string{" invalid"}) {
				t.Errorf("the take hands back %v and leaves out %+v, want the file named alone", keysOf(got), left)
			}
			if name != held {
				r, box, _ := memoryBox(t) // whose setup left it
				theirs := strings.ReplaceAll(tc.state, "HOME", claudeProjectsHome(PathsFor(box)))
				putAt(t, PathsFor(box).ClaudeState(), theirs)
				leftAsItIs(t, r, box, theirs)
			}
			if !tc.mended {
				leftAsItIs(t, r, box, state)
				return
			}
			launchServers(t, r, box, stored)
			servers, rest := readState(t, paths.ClaudeState())
			if want := map[string]string{"a": `{"command":"a"}`, claudeProjectsHome(paths) + "/workspace:b": `{"command":"b"}`}; !maps.Equal(servers, want) {
				t.Errorf("the next job has %v, want %v", servers, want)
			}
			if rest["userID"] != "u" {
				t.Errorf("the state lost what else it held: %v", rest)
			}
		})
	}
}

// A STATE PAST WHAT IS READ OF A BOX'S FILE IS LEFT AS IT IS, never read as one that holds no server: a take
// says it was not read, the seat's servers stand, and the box's next launch writes nothing there.
//
// Mutations, each red: read what is refused as an empty file; say nothing of it at the take.
func TestAFileThatIsRefusedHasNoPart(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	paths, stored := PathsFor(box), laidOut(t, `{"mcpServers":{"a":{"command":"a"}}}`)
	launchServers(t, r, box, stored)
	const size = sandbox.MaxFileBytes + 1
	if err := os.Truncate(paths.ClaudeState(), size); err != nil {
		t.Fatal(err)
	}
	take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if why := leftByPath(take)[claudeServersStored]; why != executorkeep.LeftUnlisted || len(take.Changes) != 0 {
		t.Errorf("the take hands back %q and says %q of the servers, want nothing and that they were not read", takenPaths(take), why)
	}
	launchServers(t, r, box, stored)
	if fi, err := os.Stat(paths.ClaudeState()); err != nil || fi.Size() != size {
		t.Errorf("the next job's launch left %v (%v)", fi, err)
	}
}

// NOTHING ELSE OF CLAUDE CODE'S STATE IS EVER WRITTEN ANYWHERE: not in the launch's record, the setup's copy
// or a take, each of which speaks of its servers.
//
// Mutation: copy the setup's state as the other files of its are, and it goes red.
func TestNothingOfClaudeCodesStateButItsServersIsCopied(t *testing.T) {
	t.Parallel()
	r, box, _ := memoryBox(t)
	paths := PathsFor(box)
	putAt(t, paths.ClaudeState(), stateOf(paths, `"setups": {"command": "setups"}`, ""))
	launchServers(t, r, box, laidOut(t, `{"mcpServers":{"a":{"command":"a"}}}`))
	putAt(t, paths.ClaudeState(), stateOf(paths, `"setups": {"command": "setups"}, "b": {"command": "b"}`, ""))
	got, _ := taken(t, r, box)
	if copied := readAt(paths.memorySetupCopy() + "/" + claudeServersStored); copied != laidOut(t, `{"mcpServers":{"setups":{"command":"setups"}}}`) {
		t.Errorf("the setup's copy holds\n%s\nwant its server alone", copied)
	}
	sent, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]string{"the take": string(sent)}
	if err = filepath.WalkDir(paths.WorkDir(), func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			kept[p] = readAt(p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for p, text := range kept {
		for _, private := range []string{"machine-0123", "user-4567", "person@example.com", "elsewhere"} {
			if strings.Contains(text, private) {
				t.Errorf("%s holds %q of Claude Code's state", p, private)
			}
		}
	}
	if len(kept) < 3 {
		t.Errorf("looked in %v alone, want the launch's record and the setup's copy too", slices.Sorted(maps.Keys(kept)))
	}
}

// A STATE THAT IS NOT THE BOX'S ALONE IS LEFT AS IT IS: one that is a link, or in a person's folder that the
// box's `~/.claude` leads to. The seat's servers are not laid there and stand, a take names their place, and
// the rest of the seat's files are carried as ever.
//
// Mutations, each red: write the state through its link; take a person's servers for the seat's.
func TestAStateThatIsNotTheBoxsAloneIsLeftAsItIs(t *testing.T) {
	t.Parallel()
	stored := laidOut(t, `{"mcpServers":{"a":{"command":"a"}}}`)
	theirs := `{"mcpServers": {"theirs": {"command": "theirs"}}}`
	for name, lies := range map[string]func(paths Paths, theirs string){
		"a link in the home": func(paths Paths, theirs string) { link(t, theirs, paths.ClaudeState()) },
		"a link in the folder": func(paths Paths, theirs string) {
			putAt(t, paths.ClaudeConfigDir()+"/CLAUDE.md", "mine")
			link(t, theirs, paths.ClaudeConfigDir()+"/.claude.json")
		},
		"in a person's folder": func(paths Paths, theirs string) { link(t, filepath.Dir(theirs), paths.ClaudeConfigDir()) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, box, _ := memoryBox(t)
			at := filepath.Join(t.TempDir(), ".claude.json")
			putAt(t, at, theirs)
			lies(PathsFor(box), at)
			launchServers(t, r, box, stored)
			if now := readAt(at); now != theirs {
				t.Errorf("the launch wrote\n%s", now)
			}
			putAt(t, at, `{"mcpServers": {"theirs": {"command": "theirs"}, "more": {"command": "more"}}}`)
			take, err := r.TakeMemory(t.Context(), box, nil, nil, true)
			if err != nil {
				t.Fatal(err)
			}
			if why := leftByPath(take)[claudeServersStored]; why != executorkeep.LeftPlaceUnusable || len(take.Changes) != 0 {
				t.Errorf("the take hands back %q and says %q of the servers, want nothing and their place named", takenPaths(take), why)
			}
		})
	}
}

// A BOX TAKEN FOR A NEXT TURN HAS THE SERVERS ITS SETUP LEFT, before the setup runs again: none of the last
// run's or of the seat's. Where neither the box nor its copy has the setup's any more the list is left empty,
// and no launch of the box lays or takes any, since which are the setup's is not known.
//
// Mutations, each red: leave the list out of a revert; put the copy back unread; call the servers of a box
// that lost its setup's the seat's.
func TestATakenBoxHasTheServersItsSetupLeft(t *testing.T) {
	t.Parallel()
	setups := map[string]string{"setups": `{"command":"setups"}`, "/srv/elsewhere:theirs": `{"command":"theirs"}`}
	for _, copied := range []bool{true, false} {
		r, box, _ := memoryBox(t)
		paths := PathsFor(box)
		putAt(t, paths.ClaudeState(), stateOf(paths, `"setups": {"command": "setups"}`, ""))
		launchServers(t, r, box, laidOut(t, `{"mcpServers":{"a":{"command":"a"}}}`))
		putAt(t, paths.ClaudeState(), stateOf(paths, `"a": {"command": "a"}, "b": {"command": "b"}`, `"c": {"command": "c"}`))
		want := maps.Clone(setups)
		var lost []string
		if !copied {
			putAt(t, paths.memorySetupCopy()+"/"+claudeServersStored, `{"mcpServers": {"another": {}}}`)
			delete(want, "setups")
			lost = []string{claudeServersStored}
		}
		reverted, err := r.RevertSetup(t.Context(), box, memoryLaunchDigest([]byte(readAt(paths.memoryLaunchRecord()))))
		if err != nil {
			t.Fatal(err)
		}
		if servers, _ := readState(t, paths.ClaudeState()); !maps.Equal(servers, want) || !slices.Equal(reverted.Lost, lost) {
			t.Errorf("with the copy there %v, the box has %v and %q is lost, want %v and %q", copied, servers, reverted.Lost, want, lost)
		}
	}
}

// THE SERVERS GO INTO THE STATE AS IT STANDS, every other member of it by its bytes and in its place, a
// directory's entry by the path Claude Code has it by where the box's home is reached through a link, and none
// where nothing changes. What is no directory's entry in the home becomes an empty one, and one given twice is
// read as Claude Code reads it, the last of the two.
//
// Mutations, each red: spell a directory as the box's home is spelled; write a state that has the servers
// already; drop a directory the seat has none for; empty a list by dropping it; read the first of two.
func TestTheServersGoIntoTheStateAsItStands(t *testing.T) {
	t.Parallel()
	paths := Paths{Home: "/link/h", Real: "/real/h"}
	const part = `{"mcpServers":{"a":{"command":"${BOX_HOME}/a"}},"projects":{"${BOX_HOME}":{"mcpServers":{"h":{}}},` +
		`"${BOX_HOME}/w":{"mcpServers":{"w":{}}}}}`
	lay := laidOut(t, paths.laid(part))
	for name, tc := range map[string]struct {
		whole, part, want string
		as                []string // what of whole is there byte for byte
	}{
		"into none":                          {whole: "", part: lay, want: `{"mcpServers":{"a":{"command":"/link/h/a"}},"projects":{"/real/h":{"mcpServers":{"h":{}}},"/real/h/w":{"mcpServers":{"w":{}}}}}`},
		"none into none, and it is not made": {whole: "", part: "{}\n", want: ""},
		"none where none are":                {whole: " {\"x\": 1}\n", part: "{}\n", want: " {\"x\": 1}\n", as: []string{" {\"x\": 1}\n"}},
		"beside the rest": {whole: `{"b": [1,  2], "projects": {"/real/h/w": {"x":  1, "mcpServers": {"old": {}}, "y": 2}, "/link/h/w": {"mcpServers": {"z": {}}},
			"/real/h/o": {"mcpServers": {"o": {}}}, "/real/hx": {"mcpServers": {"x": {}}}, "/real/h/n": {"n":  1}, "/real/h/s": "text"}, "a": null}`, part: lay,
			want: `{"b":[1,2],"projects":{"/real/h/w":{"x":1,"mcpServers":{"w":{}},"y":2},"/link/h/w":{"mcpServers":{"z":{}}},` +
				`"/real/h/o":{"mcpServers":{}},"/real/hx":{"mcpServers":{"x":{}}},"/real/h/n":{"n":1},"/real/h/s":{"mcpServers":{}},` +
				`"/real/h":{"mcpServers":{"h":{}}}},"a":null,"mcpServers":{"a":{"command":"/link/h/a"}}}`,
			as: []string{`[1,  2]`, `{"n":  1}`, `{"mcpServers": {"z": {}}}`, `{"mcpServers": {"x": {}}}`}},
		"over the last of two": {whole: `{"mcpServers": {"a":  1}, "mcpServers": {"b": 1}}`, part: "{}\n", want: `{"mcpServers":{"a":1},"mcpServers":{}}`,
			as: []string{`{"a":  1}`}},
	} {
		got, err := claudeServersWith(paths, tc.whole, tc.part)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if unspaced(got) != unspaced(tc.want) {
			t.Errorf("%s: the state is\n%s\nwant\n%s", name, got, tc.want)
		}
		for _, as := range tc.as {
			if !strings.Contains(got, as) {
				t.Errorf("%s: the state no longer holds %q as it was written:\n%s", name, as, got)
			}
		}
		if again, err := claudeServersWith(paths, got, tc.part); err != nil || again != got {
			t.Errorf("%s: put there again, the state is\n%s (%v)\nwant it as it was\n%s", name, again, err, got)
		}
		if has, err := claudeServersOf(paths, got); err != nil || !maps.Equal(serversIn(t, paths.kept(has)), serversIn(t, paths.kept(tc.part))) {
			t.Errorf("%s: of that state the servers read as\n%s (%v)\nwant, in any order,\n%s", name, has, err, tc.part)
		}
	}
	if got, err := claudeServersOf(paths, `{"mcpServers": {"a": {}}, "mcpServers": {"b": {}}}`); err != nil || got != laidOut(t, `{"mcpServers":{"b":{}}}`) {
		t.Errorf("a list given twice reads as\n%s (%v)\nwant the last of the two", got, err)
	}
}

// serversIn is each entry of part, a state file of servers alone, by its key.
func serversIn(t *testing.T, part string) map[string]string {
	t.Helper()
	entries, err := executorkeep.ClaudeServers.Split(part)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range entries {
		out[e.Key] = e.Text
	}
	return out
}

// unspaced is text without the space a JSON writer is free to leave out.
func unspaced(text string) string {
	var b bytes.Buffer
	if json.Compact(&b, []byte(text)) != nil {
		return text
	}
	return b.String()
}
