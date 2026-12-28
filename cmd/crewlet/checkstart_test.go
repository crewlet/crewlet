package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engineparent"
	"github.com/crewlet/crewlet/internal/nodestart"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
)

// startOrCheck starts an engine with args, or checks that start.
func startOrCheck(check bool, args ...string) error {
	if check {
		args = append(args, "-"+engineparent.CheckFlag)
	}
	return runEngine(args, io.Discard, nil, engineparent.Parent{})
}

// A CHECK REFUSES WHAT THE START WOULD, in the same words: a node goes down on its word, and
// what the start alone refuses keeps it from coming back.
//
// Mutation: refuse any of these in the start alone, or in the check alone.
func TestACheckRefusesWhatTheStartWould(t *testing.T) {
	// Not parallel: a start reconfigures the process-wide logger. See [TestMain].
	t.Cleanup(silenceProcessLog)
	dir := brokertest.TempDir(t)
	const named = "node:\n  id: core-1\n"
	whole := named + "store:\n  path: " + filepath.Join(dir, "node", "crewlet.db") + "\n" +
		fixtureStream(dir) + fixtureKeyring
	// What a file that names no node is called.
	t.Setenv(config.NodeIDEnvVar, "not a node id")
	good, company := writeFile(t, dir, "good.yaml", whole), companyFile(t, dir, "company.yaml", nil)
	for want, args := range map[string][]string{
		"no_such_block":  {"-config", writeFile(t, dir, "unknown.yaml", whole+"no_such_block: 1\n"), "-company", company},
		"NOBODY_SET_IT":  {"-config", writeFile(t, dir, "unset.yaml", whole+"logging:\n  file:\n    path: ${NOBODY_SET_IT}\n"), "-company", company},
		"no-company":     {"-config", good, "-company", filepath.Join(dir, "no-company.yaml")},
		"no_such_field":  {"-config", good, "-company", writeFile(t, dir, "broken.yaml", "no_such_field: 1\n")},
		"opposite":       {"-config", good, "-company", company, "-import-company", company},
		"external_url":   {"-config", good, "-company", company, "-api-port", "8080"},
		"-dev-principal": {"-config", good, "-company", company, "-dev-principal", "ada:b"},
		"asleep":         {"-config", good, "-company", company, "-mode", "asleep"},
		"not a node id":  {"-config", writeFile(t, dir, "unnamed.yaml", strings.TrimPrefix(whole, named)), "-company", company},
	} {
		t.Run(want, func(t *testing.T) {
			start, check := startOrCheck(false, args...), startOrCheck(true, args...)
			if start == nil || check == nil || start.Error() != check.Error() || !strings.Contains(start.Error(), want) {
				t.Errorf("the start says\n%v\nand its check\n%v\nwant one refusal, of %q", start, check, want)
			}
		})
	}
}

// A CHECK LEAVES EVERYTHING OF THE NODE'S AS IT IS, since the node runs meanwhile: its claim,
// its store, its log file and its ports. What it can't tell without the store, it passes
// over: a file read back from the node, with its credentials masked.
//
// Mutation: check with the start's own way to the store, once the log file is open, or once
// the node is taken.
func TestACheckLeavesARunningNodeAsItIs(t *testing.T) {
	// Not parallel, as above.
	t.Cleanup(silenceProcessLog)
	dir := brokertest.TempDir(t)
	store := filepath.Join(dir, "crewlet.db")
	release, err := nodestart.Beside(store).Keep()
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	cfg := writeFile(t, dir, "crewlet.yaml", "node:\n  id: core-1\nstore:\n  path: "+store+"\nlogging:\n  file:\n    path: "+
		filepath.Join(dir, "node.log")+"\n"+fixtureStream(dir)+fixtureKeyring)
	masked := companyFile(t, dir, "masked.yaml", func(doc string) string {
		return strings.Replace(doc, `"${ANTHROPIC_API_KEY}"`, `"`+config.Redacted+`"`, 1)
	})
	files := func() (there []string) {
		err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
			there = append(there, path)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return there
	}
	before := files()
	for company, isMasked := range map[string]bool{companyFile(t, t.TempDir(), "company.yaml", nil): false, masked: true} {
		flags, err := parseNodeFlags(engineparent.Command, []string{cfg, "-company", company, "-check"}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		var said lockedBuffer
		if err := checkStart(t.Context(), flags, slog.New(slog.NewTextHandler(&said, nil))); err != nil {
			t.Errorf("a file that starts the node is refused: %v", err)
		}
		if tells := strings.Contains(said.String(), "company_masked=true"); tells != isMasked {
			t.Errorf("the check of %s said %q", company, said.String())
		}
		bind := func(context.Context, string) (net.Listener, error) {
			t.Error("a check binds an address")
			return nil, errors.New("not this one")
		}
		if err := runEngine([]string{cfg, "-company", company, "-check"}, io.Discard, bind, engineparent.Parent{}); err != nil {
			t.Errorf("beside the node, the check says %v", err)
		}
	}
	if after := files(); !slices.Equal(after, before) {
		t.Errorf("a check left %q, and there was %q", after, before)
	}
}
