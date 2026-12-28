// Package moduletest is a made-up module, for the tests of what meets one.
package moduletest

import (
	"context"
	_ "embed"
	"errors"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module"
)

// Desk is a module of a support desk nobody runs: a setting of every kind, a
// secret the engine makes, a check, a webhook and a tool. Its requests go to the
// address the company gives, which a test's own server may have.
//
//go:embed desk.yaml
var Desk string

// Robots is a module of a service whose program makes each agent an account: levels, a
// scope, permissions beside them, and a token that only the engine keeps.
//
//go:embed robots.yaml
var Robots string

// Hub is a module of a code hub whose program gives each agent an app: permissions one by
// one, a scope, and a token the engine fetches with both.
//
//go:embed hub.yaml
var Hub string

// Visits is the robots' service where a person makes each robot and approves it: two trips,
// the first of which brings the token, to pages at a host of their own.
func Visits() string {
	return strings.NewReplacer("\nprogram:\n", `
pages:
  robots: {label: Robots, url: "https://console.robots.example.com/robots"}

program:
`, "    rotates: true\n", `    rotates: true
    trips:
      create: {by: program, label: Create the robot at Acme}
      approve: {by: program, label: Approve the robot at Acme}
`).Replace(Robots)
}

// Forge is a module of a code host nobody runs, whose program reads the company's merge
// requests there, and whose webhook tells of one that ended.
//
//go:embed forge.yaml
var Forge string

// Refunds is the desk whose agents have the levels read and operate, with a tool from
// the second on, refund, whose every call an administrator allows.
func Refunds() string {
	file := strings.Replace(Desk, "\nagent:\n", `
agent:
  access:
    levels:
      - {value: read, label: Read, is: viewer}
      - {value: operate, label: Operate, is: editor}
`, 1)
	file = strings.Replace(file, "    account: {id: id}\n", "    account: {id: id}\n    level: roles[].name\n", 1)
	return file + `  refund:
    about: Give a customer their money back.
    from: operate
    args: {ticket: {about: The ticket}, note: {about: What the customer reads, optional: true}}
    asks: {for: spend, to: "refund ticket {args.ticket}", final: true}
    post: "{company.url}/api/tickets/{args.ticket}/refunds"
    json: {note: "{args.note}"}
`
}

// Moves is the desk that gives refunds, and whose program plans how tickets move to
// another desk: what an administrator is asked about each time is the program's to say.
func Moves() string {
	return strings.Replace(Refunds(), "\nhosts:", "\nprogram: {protocol: 1}\nhosts:", 1) + `  move:
    about: Move tickets to another desk.
    args: {tickets: {about: Which, kind: list}}
    from: operate
    by: program
    asks: {for: admin}
`
}

// Silent is the desk without its webhook, and without what only that uses.
func Silent() string {
	before, rest, _ := strings.Cut(Desk, "\nwebhook:\n")
	_, tools, _ := strings.Cut(rest, "\ntools:\n")
	var kept []string
	for line := range strings.Lines(before) {
		if key := strings.TrimSpace(line); !strings.HasPrefix(key, "triage:") && !strings.HasPrefix(key, "signing_secret:") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "") + "\ntools:\n" + tools
}

// Cloud is a module of a cloud that stores no key of a company's: agents sign in there with
// keys the engine makes, which a text that a person runs has the cloud trust.
//
//go:embed cloud.yaml
var Cloud string

// Digest is what a document pins the desk's package by.
const Digest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

// Installed is the part of a company's document that installs the desk.
const Installed = `modules:
  desk: {source: ghcr.io/acme/crewlet-desk, version: 1.0.0, digest: "` + Digest + `"}
`

// Packages are the definitions a node has the packages of, each by its digest.
type Packages map[string]string

// read holds each file's definition, which so stays the same one from revision
// to revision, as a node's own does.
var read sync.Map

// Definition reads one, and fails for a package that is not there.
func (p Packages) Definition(_ context.Context, _ string, m config.Module) (*module.Definition, error) {
	file, ok := p[m.Digest]
	if !ok {
		return nil, errors.New("no node has this package")
	}
	if held, ok := read.Load(file); ok {
		return held.(*module.Definition), nil
	}
	d, err := module.Parse([]byte(file))
	if err != nil {
		return nil, err
	}
	held, _ := read.LoadOrStore(file, d)
	return held.(*module.Definition), nil
}

// Keep has nothing to do for a package that is there, and fails for another.
func (p Packages) Keep(ctx context.Context, modules map[string]config.Module) error {
	for name, m := range modules {
		if _, err := p.Definition(ctx, name, m); err != nil {
			return err
		}
	}
	return nil
}
