package engine

import (
	"context"

	"github.com/crewlet/crewlet/internal/config"
)

// Gitlet starts and stops with its node, and the node says so (package doc, "The core
// runtime").
//
// A revision turning `code.backend: gitlet` on or off activates `ok` and changes
// nothing about git here until a restart, which [Engine.reconcileNative] warns of at
// each activation asking for it. A restart's reapply agrees with the runtime it
// built, since `crewlet run` boots on the store's revision; a node that missed the
// revision boots on its old company and says it once more at its first apply.

// codeSwitch is a choice of `code.backend` that the running runtime was not built
// with.
type codeSwitch struct {
	// Running is what the runtime was built with, served until a restart, and
	// Activated what the revision says.
	Running, Activated config.CodeBackend
}

// codeSwitched is the switch that c makes on a runtime built with built, or false
// where the two agree. PURE, so the rule is tested without an engine.
func codeSwitched(built config.CodeBackend, c *config.Company) (codeSwitch, bool) {
	s := codeSwitch{Running: built, Activated: c.CodeBackendFor()}
	return s, (s.Running == config.CodeGitlet) != (s.Activated == config.CodeGitlet)
}

// detail is the sentence an operator reads, which differs by direction: a node that
// started with Gitlet goes on serving it, and one that did not cannot.
func (s codeSwitch) detail() string {
	meanwhile := "with Gitlet (code.backend: " + string(s.Running) + ") and keeps serving it"
	if s.Running != config.CodeGitlet {
		meanwhile = "without Gitlet (code.backend: " + string(s.Running) + ") and cannot serve it"
	}
	return "this node's native runtime was built " + meanwhile + " until the process " +
		"restarts; restart each node (one at a time is fine) to serve code.backend: " + string(s.Activated)
}

// serviceCode is Gitlet as the org projection's `services` names it.
const serviceCode = "code"

// AwaitingRestart is which of the services that c uses this node serves only once
// restarted, as the org projection's `services` names them: Gitlet where c turns it
// on and this node's runtime was built without it, else none. Empty on a node running
// no runtime yet, whose first apply builds it from the company it meets.
//
// The API names it on the org projection and refuses its questions with
// `native_backend_needs_restart`. Read OF c, never of the current epoch again, so the
// services a caller reports and the one awaiting a restart cannot straddle a publish.
func (e *Engine) AwaitingRestart(c *config.Company) []string {
	built, runs := e.runtimeBuilt()
	if !runs || c == nil {
		return nil
	}
	if s, switched := codeSwitched(built, c); switched && s.Activated == config.CodeGitlet {
		return []string{serviceCode}
	}
	return nil
}

// runtimeBuilt is the git host that this node's native runtime was built with, and
// whether it runs one at all (a data node's or a stateless node's).
func (e *Engine) runtimeBuilt() (config.CodeBackend, bool) {
	if n := e.native.Load(); n != nil {
		return n.built, true
	}
	if r := e.remote.Load(); r != nil {
		return r.built, true
	}
	return "", false
}

// sayCodeSwitch warns, once, where c turns Gitlet on or off over a runtime built with
// built. Its caller says it only over a runtime that EXISTS: an apply starts a missing
// one from its own company at its `native` stage ([Engine.startNativeFor]), before
// this stage, so the first runtime an apply meets always agrees with it.
func (e *Engine) sayCodeSwitch(ctx context.Context, built config.CodeBackend, c *Company) {
	if s, switched := codeSwitched(built, c.Config); switched {
		log.WarnContext(ctx, "native_backend_needs_restart", "field", "code.backend",
			"running", string(s.Running), "activated", string(s.Activated), "detail", s.detail())
	}
}
