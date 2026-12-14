package harnessprofile

import (
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/crewlet/crewlet/internal/shellword"
)

// Refusal is the answer a harness's PreToolUse hook prints to refuse a call:
// Antigravity CLI's, which hands the model the reason.
type Refusal struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

// denyCommandJSON is where a seed file's content takes the command printing
// a refusal: `{deny_command_json:<key>}`, the key one of [Profile.DenyReasons].
var denyCommandJSON = regexp.MustCompile(`\{deny_command_json:([a-z0-9_]+)\}`)

// fillRefusals writes each `{deny_command_json:<key>}` in a seed file as the
// JSON string of the command printing the refusal with that key's reason
// ([shellword.PrintJSON]), so a reason is encoded and quoted by code and never
// by hand in the table. A key the profile does not declare is an error.
func (p *Profile) fillRefusals() error {
	seeds := []*[]SeedFile{&p.SeedFiles, &p.KeySeedFiles}
	if p.MCP != nil {
		seeds = append(seeds, &p.MCP.Seed)
	}
	if p.WebDenial != nil {
		seeds = append(seeds, &p.WebDenial.SeedFiles)
		if p.WebDenial.MCP != nil {
			seeds = append(seeds, &p.WebDenial.MCP.Seed)
		}
	}
	var failed error
	for _, files := range seeds {
		for i := range *files {
			f := &(*files)[i]
			f.Content = denyCommandJSON.ReplaceAllStringFunc(f.Content, func(at string) string {
				key := denyCommandJSON.FindStringSubmatch(at)[1]
				reason, ok := p.DenyReasons[key]
				if !ok {
					failed = fmt.Errorf("seed file %s names deny_reasons.%s, which the profile does not "+
						"declare — add it under deny_reasons", f.Path, key)
					return at
				}
				command, err := shellword.PrintJSON(Refusal{Decision: "deny", Reason: reason})
				if err == nil {
					var quoted []byte
					quoted, err = json.Marshal(command)
					command = string(quoted)
				}
				if err != nil {
					failed = fmt.Errorf("seed file %s: deny_reasons.%s: %w", f.Path, key, err)
					return at
				}
				return command
			})
		}
	}
	return failed
}
