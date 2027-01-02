package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// `speech prepare` NEEDS ITS DIRECTORY AND A LANGUAGE IT KNOWS, and says so
// before fetching anything.
func TestSpeechPrepareSaysWhatItNeeds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		args []string
		says string
	}{
		"no subcommand":       {nil, "prepare"},
		"no directory":        {[]string{"prepare"}, "-dir"},
		"no language":         {[]string{"prepare", "-dir", t.TempDir(), "-languages", ","}, "-languages"},
		"an unknown language": {[]string{"prepare", "-dir", t.TempDir(), "-languages", "en-US,tlh"}, `"tlh"`},
	} {
		var stdout, stderr bytes.Buffer
		if err := runSpeech(c.args, &stdout, &stderr); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v, want an error naming %s", name, err, c.says)
		}
	}
}

// A NODE SWITCHED OFF HANDS OUT NOTHING, and one on keeps what it fetched
// beside its database, on the data volume.
func TestDictationsFilesFollowTheDictationBlock(t *testing.T) {
	t.Parallel()
	off := false
	boot := config.DefaultBootstrap()
	boot.Dictation.Enabled = &off
	if dictationFiles(&boot) != nil {
		t.Error("a node with dictation.enabled: false hands out files")
	}
	if got := speechDataDir(filepath.Join("/data", "crewlet.db")); got != "/data" {
		t.Errorf("a fetched file goes to %s, want the store's directory", got)
	}
	if got := speechDataDir(":memory:"); filepath.Base(got) != "crewlet-speech" {
		t.Errorf("an in-memory store keeps a fetched file in %s, want the native-library cache", got)
	}
}
