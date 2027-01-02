package executor_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// noStores is a take's room where the job is over and its box holds no store.
func noStores(context.Context) (sandbox.SessionSpool, error) {
	return sandbox.SessionSpool{}, errors.New("no store is taken here")
}

// THE SEAT'S SETTINGS ARE IN ITS CODEX RUN, AND A TAKE READS THEM ONCE THE FILE IS THE HOME'S AGAIN, HOWEVER THE
// RUN ENDED. The run works on a file its launch composed, its bridge's address in it, and its script gives the
// home's own back at its end, what the run changed in it. A RUN KILLED OUTRIGHT LEFT THE LAUNCH'S THERE, so the
// take gives the home's own back first. WHERE THAT CAN'T BE, the run at work still, another's holding the same file
// or what held it no file any more, nothing of it is taken, it is named, and what the seat has stored stands.
//
// Mutations, each red: lay the seat's settings once the launch has composed its file; read the file as a killed
// run left it; give it back under a run at work; read it while another's run holds it; say nothing of it.
func TestASeatsCodexSettingsAreTakenOnceTheFileIsTheHomesAgain(t *testing.T) {
	t.Parallel()
	h := settingsHarnesses["codex"]
	const stored, added = "[mcp_servers.tickets]\ncommand = \"tickets-mcp\"\n", "[mcp_servers.added]\ncommand = \"added-mcp\"\n"
	for name, c := range map[string]struct{ works, killed, another, lost, taken bool }{
		"ends":                        {taken: true},
		"is killed":                   {killed: true, taken: true},
		"is at work":                  {works: true},
		"is killed beside another's":  {killed: true, another: true},
		"is killed, its hold no file": {killed: true, lost: true},
	} {
		t.Run("the run "+name, func(t *testing.T) {
			t.Parallel()
			runner, box := h.box(t)
			p := executor.PathsFor(box)
			file := p.CodexLiveConfig()
			plantFile(t, file, h.own)
			req := settingsRequest(settingsServer)
			req.Memory = &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{{Path: ".codex/config.toml", Content: stored}}}
			req.MemorySetup = sandbox.MemorySetup{Made: true}
			handle, err := runner.Start(t.Context(), box, req)
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			boxFileAppears(t, box, box.Home()+"/pid", "the stand-in to be at work")
			seen := h.tree(boxFile(t, box, box.Home()+"/seen"))
			if ours := h.server(seen, h.ours(t, seen)); len(ours) == 0 || h.server(seen, "home")["command"] != "home-mcp" ||
				h.server(seen, "tickets")["command"] != "tickets-mcp" || seen["model"] != "own-value" {
				t.Errorf("Codex started on %v, want the home's own, the seat's and the run's", seen)
			}
			atWork := hostFile(t, file) + "\n" + added
			if err = os.WriteFile(file, []byte(atWork), 0o600); err != nil {
				t.Fatal(err)
			}
			if c.another {
				other := p
				other.Box = "another"
				executor.KilledHold(t, other, file, filepath.Join(t.TempDir(), "held"), atWork)
			}
			if c.killed {
				killRun(t, box)
			} else if !c.works {
				plantFile(t, box.Home()+"/go", "x")
			}
			if !c.works {
				awaitOver(t, runner, box, handle, time.Minute, "it ends at once or is ended")
			}
			if c.lost {
				if err = errors.Join(os.Remove(file+".crewlet-shared"), os.Mkdir(file+".crewlet-shared", 0o700)); err != nil {
					t.Fatal(err)
				}
			}
			room := noStores
			if c.works {
				room = nil
			}
			take, err := runner.TakeMemory(t.Context(), box, nil, room, !c.works && !c.killed)
			if err != nil {
				t.Fatal(err)
			}
			now := hostFile(t, file)
			if !c.taken {
				want := []executorkeep.LeftOut{{Path: ".codex/config.toml", Why: executorkeep.LeftUntaken, Config: true}}
				if len(take.Changes) != 0 || !slices.Equal(take.LeftOut.Files, want) {
					t.Errorf("the take holds %+v and leaves out %+v, want %+v alone", take.Changes, take.LeftOut, want)
				}
				if c.works && now != atWork {
					t.Errorf("under the run at work the file became\n%s", now)
				}
				if c.works {
					plantFile(t, box.Home()+"/go", "x")
					awaitOver(t, runner, box, handle, time.Minute, "it ends at once")
				}
				return
			}
			if len(take.Changes) != 1 || take.Changes[0].Captured == nil || !take.LeftOut.Empty() {
				t.Fatalf("the take holds %+v and leaves out %+v, want the settings alone", take.Changes, take.LeftOut)
			}
			if kept := *take.Changes[0].Captured; kept != added+"\n"+stored {
				t.Errorf("the seat's settings become\n%s\nwant its own server and the run's", kept)
			}
			want := h.tree(h.own + "\n" + stored + added)
			if got := h.tree(now); !reflect.DeepEqual(got, want) || strings.Contains(now, "run-token") {
				t.Errorf("after the take the home's file reads\n%s\nwant the values %v", now, want)
			}
			if beside, _ := filepath.Glob(file + ".*"); len(beside) != 0 {
				t.Errorf("after the take %q lie beside the home's file, want nothing", beside)
			}
		})
	}
}

// THE SEAT'S INSTRUCTIONS WHERE ITS CODEX RUNS START ARE THERE AS ITS LAUNCH LOOKS: the directory is then somebody
// else's, so the run writes no file of its own beside them, the seat's stay as they are, and the standing
// instructions say where the repositories' are.
//
// Mutation: lay the seat's files once the launch has looked, and this goes red.
func TestACodexRunWritesNothingBesideTheSeatsInstructions(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.180.0")
	plant(t, box, clonedRepo("workspace/repo", map[string]string{"AGENTS.md": "REPO-INSTRUCTIONS\n"}))
	req := sandbox.RunRequest{Brief: "go", System: "STANDING", MCPServers: loadsBridge, MemorySetup: sandbox.MemorySetup{Made: true},
		Memory: &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{{Path: "workspace/AGENTS.md", Content: "SEAT'S\n"}}}}
	if _, res := runToEnd(t, runner, box, req); !res.Success {
		t.Fatalf("the run failed: %s", res.Error)
	}
	if start := recordedFile(t, record, "start.md"); start != "" {
		t.Errorf("beside the seat's instructions the run wrote its own:\n%s", start)
	}
	at := executor.PathsFor(box).CodexRepoAgents()
	if said := recordedFile(t, record, "config.toml"); !strings.Contains(said, "If `"+at+"` exists") {
		t.Errorf("the standing instructions do not say that the repositories' are in %s:\n%s", at, said)
	}
	if got := boxFile(t, box, box.Home()+"/workspace/AGENTS.md"); got != "SEAT'S\n" {
		t.Errorf("the seat's instructions read %q after its run", got)
	}
}
