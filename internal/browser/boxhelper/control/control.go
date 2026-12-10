package control

import (
	"embed"
	"fmt"
	"slices"
)

// js is the control's modules, the bytes the engine writes into a box beside
// the helper's own and the live view's.
//
//go:embed js/*.mjs
var js embed.FS

// modules is every module of the control, in the order the box helper writes
// them, after the live view's: each after every module it imports.
var modules = []string{"ends.mjs", "hold.mjs", "hit.mjs", "prompts.mjs", "report.mjs", "input.mjs", "control.mjs"}

// Modules is the control's modules by name, in the order they are written.
func Modules() []string { return slices.Clone(modules) }

// Module is the embedded module name, shared by every caller, which reads it
// and never writes into it. The modules are embedded from this repository,
// so a listed one that is missing is a build whose modules are not the
// list's, which TestEveryModuleIsListedAndEmbedded refuses: it panics.
func Module(name string) []byte {
	body, err := js.ReadFile("js/" + name)
	if err != nil {
		panic(fmt.Sprintf("control: js/%s is listed and not embedded: %v", name, err))
	}
	return body
}
