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
var modules = []string{"ends.mjs", "hold.mjs", "hit.mjs", "prompts.mjs", "report.mjs", "guard.mjs", "input.mjs",
	"control.mjs"}

// GuardFrames is how many frames deep the guard follows a page's focus to the
// field, and GuardRoots how many closed shadow roots, past which the field is
// unknown (the package doc's "The guard"): far past any real page's nesting of
// frames, a hosted card field's two among them, and of a design system's
// closed roots. A frame costs the descent two to six DevTools round trips and
// a closed root three, so the deepest check they let through makes about two
// hundred, a quarter of a second at the millisecond each takes on both pins,
// and a page nested deeper costs no more.
const (
	GuardFrames = 16
	GuardRoots  = 32
)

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
