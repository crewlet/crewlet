package executor_test

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// qwenStartStandIn is a Qwen Code that keeps what a run's start gives it to go by, in the box's home: the settings
// over every other, the list of the trusted directories and the settings where it starts. It ends there. Asked what
// it can read of the seat's settings, in a home of the question's own, it reads them all.
const qwenStartStandIn = `#!/bin/sh
case "$1 $HOME" in --version*) echo 0.28.4; exit 0;; *-ask) exit 0;; esac
cp "$QWEN_CODE_TRUSTED_FOLDERS_PATH" "$HOME/started.trusted"
cp .qwen/settings.json "$HOME/started.work"
cp "$QWEN_CODE_SYSTEM_SETTINGS_PATH" "$HOME/started.settings"
exit 3
`

// A LAUNCH HAS QWEN CODE TRUST THE DIRECTORY ITS RUN STARTS IN, where the seat's settings are, so that the hooks a run
// wrote there run in the next one; and NOT WHERE A LAUNCH IN THE BOX FOUND A REPOSITORY, its `.git` gone since or not:
// what stands there is the repository's then, and the seat's isn't laid. Whole launches, to what Qwen Code is given.
//
// Mutations, each red: name no list of the trusted among the run's variables; leave trust out of its settings; tell
// its helper nothing of the repositories a launch found.
func TestALaunchHasQwenCodeTrustWhereItsRunStarts(t *testing.T) {
	t.Parallel()
	runner, box := qwenBox(t, "exit 1")
	realNodeIn(t, box)
	writeBoxStandIn(t, box, executor.PathsFor(box).BinDir()+"/qwen", qwenStartStandIn)
	const seats, theirs = `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"true"}]}]}}`, `{"ui":{"theme":"theirs"}}`
	req := sandbox.RunRequest{Brief: "go", Env: map[string]string{"OPENAI_API_KEY": "key-placeholder"},
		MemorySetup: sandbox.MemorySetup{Made: true}, Memory: &sandbox.HarnessMemory{
			Files: []sandbox.HarnessMemoryFile{{Path: "workspace/.qwen/settings.json", Content: seats}}}}
	value := func(text string) (v any) {
		if text != "" {
			if err := json.Unmarshal([]byte(text), &v); err != nil {
				t.Fatalf("Qwen Code was given %q: %v", text, err)
			}
		}
		return v
	}
	for _, start := range []struct {
		where, before, list, work string
	}{
		{"in an empty workspace", "true", `{"/":"TRUST_FOLDER"}`, seats},
		{"in a repository", "mkdir .git; echo '" + theirs + "' > .qwen/settings.json", "", theirs},
		{"where its last run took a repository away", "rmdir .git", "", theirs},
	} {
		inBox(t, box, `rm -f "$HOME"/started.*; `+start.before)
		handle, _ := runToEnd(t, runner, box, req)
		settings, _ := value(startedRecord(t, box, box.Home()+"/started.settings")).(map[string]any)
		security, _ := settings["security"].(map[string]any)
		if want := map[string]any{"enabled": start.list != ""}; !reflect.DeepEqual(security["folderTrust"], want) {
			t.Errorf("%s: the run's settings say of trust %v, want %v", start.where, security["folderTrust"], want)
		}
		for name, want := range map[string]string{"trusted": start.list, "work": start.work} {
			if got := boxFile(t, box, box.Home()+"/started."+name); !reflect.DeepEqual(value(got), value(want)) {
				t.Errorf("%s: %s reads %q, want %q", start.where, name, got, want)
			}
		}
		req.MemorySetup = sandbox.MemorySetup{From: handle.MemoryLaunch}
	}
}
