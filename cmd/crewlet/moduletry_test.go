package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module/pack"
)

// ONE CALL OR ONE DELIVERY, from a folder that has a definition and nothing else yet. What
// is refused prints nothing beside its error, so that no script takes half of it for a yes.
func TestAModuleIsTriedFromItsDefinitionAlone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, body string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write(pack.Definition, `format: 1
name: acme_notes
version: 0.1.0
title: Acme Notes
summary: Agents keep notes.
category: other
hosts: [api.notes.example.com]
company:
  settings:
    key: {kind: secret, label: Key}
  steps: [Create a key.]
  check: {get: https://api.notes.example.com/v1/me}
agent:
  settings:
    token: {kind: secret, label: Token}
  check: {get: https://api.notes.example.com/v1/me, account: {id: id}}
auth:
  company: {headers: {X-Key: "{company.key}"}}
  agent: {headers: {X-Key: "{agent.token}"}}
webhook:
  steps: [Add the address.]
  proof: {kind: token, header: X-Token, secret: "{company.key}"}
  id: id
  events:
    - {when: {type: added}, did: A note was added, for: {account: to}, about: note, by: nobody}
tools:
  add:
    about: Add a note.
    args: {text: {about: The note}}
    as: company
    post: https://api.notes.example.com/v1/notes
    json: {text: "{args.text}"}
`)
	answer, delivery := write("answer.json", `{"id": "n-1"}`), write("added.txt", "X-Token: zz\n\n"+`{"id": "1", "type": "added", "to": "u-1", "note": "n-1"}`)
	for name, c := range map[string]struct {
		args          []string
		prints, fails string
	}{
		"a call":             {[]string{dir, "add", "-args", `{"text": "hi"}`, "-answer", answer}, "n-1", ""},
		"a delivery":         {[]string{dir, "-delivery", delivery, "-account", "ada=u-1", "-account", "bob=u-2"}, "Wakes ada", ""},
		"nobody":             {[]string{dir, "-delivery", delivery, "-account", "bob=u-2"}, "Doesn't wake bob", ""},
		"neither":            {[]string{dir}, "", "name one tool"},
		"both":               {[]string{dir, "add", "-delivery", delivery}, "", "nothing called add that takes deliveries"},
		"another's flag":     {[]string{dir, "add", "-account", "ada=u-1"}, "", "are for a delivery"},
		"no object":          {[]string{dir, "add", "-args", "text=hi"}, "", "-args is no JSON object"},
		"an argument wanted": {[]string{dir, "add"}, "", "text"},
		"a secret":           {[]string{dir, "add", "-args", `{"text": "hi"}`, "-set", "company.key=zz"}, "", "Key is a secret"},
		"no folder":          {[]string{filepath.Join(dir, "none"), "add"}, "", "none"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			err := runModule(config.MapSource{}, append([]string{"try"}, c.args...), nil, &out, io.Discard)
			switch {
			case c.fails == "" && (err != nil || !strings.Contains(out.String(), c.prints)):
				t.Errorf("%v, and it prints\n%s", err, &out)
			case c.fails != "" && (err == nil || !strings.Contains(err.Error(), c.fails) || out.Len() > 0):
				t.Errorf("%v, and it prints %q", err, &out)
			case strings.Contains(out.String(), "zz"):
				t.Errorf("it prints a secret:\n%s", &out)
			}
		})
	}
}

// A PROGRAM RUNS IN THE HOST A NODE HAS, out of the module's folder. This one ends without a
// word, which is an author's to mend and nothing that an agent would read.
func TestAModulesProgramIsRunFromItsFolder(t *testing.T) {
	t.Parallel()
	const file = `format: 1
name: acme_notes
version: 0.1.0
title: Acme Notes
summary: Agents keep notes.
category: other
program: {protocol: 1}
hosts: [api.notes.example.com]
company:
  settings:
    key: {kind: secret, label: Key}
  steps: [Create a key.]
  check: {get: https://api.notes.example.com/v1/me}
auth:
  company: {headers: {X-Key: "{company.key}"}}
tools:
  list:
    about: List the notes.
    by: program
    writes: false
`
	folder := func(file string, program string) string {
		t.Helper()
		dir := t.TempDir()
		for name, body := range map[string]string{pack.Definition: file, pack.Program: program} {
			if body == "" {
				continue
			}
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	bare := strings.NewReplacer("program: {protocol: 1}\n", "", "    by: program\n    writes: false\n", "    as: company\n    get: https://api.notes.example.com/v1/notes\n").Replace(file)
	recorded := t.TempDir()
	for want, args := range map[string][]string{
		"the program has no answer":    {folder(file, startsAndEnds), "list", "-answers", recorded},
		"holds no module.wasm":         {folder(file, ""), "list", "-answers", recorded},
		"brings no program":            {folder(bare, ""), "list", "-answers", recorded},
		"no such file or directory":    {folder(file, startsAndEnds), "list", "-answers", filepath.Join(recorded, "none")},
		"with -answers DIR. Or run it": {folder(file, startsAndEnds), "list"},
	} {
		var out bytes.Buffer
		err := runModule(config.MapSource{}, append([]string{"try"}, args...), nil, &out, io.Discard)
		if err == nil || !strings.Contains(err.Error(), want) || out.Len() > 0 {
			t.Errorf("want %q, it came to %v and prints %q", want, err, &out)
		}
	}
}
