package api

import (
	"errors"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/gitlet/host"
)

// EngineCode is [CodeSurface] over a running engine (Gitlet, the code domain's
// reads, who read a unit's repository, and the box tokens every node holds from
// boot), or nil for a nil engine, which [New] refuses by name. It lives beside
// the seam so `crewlet run` and any harness serving the API share one adapter.
//
// RESOLVED PER CALL, never once, as native.go reads the native halves: Gitlet
// is built at boot or at the first apply whose company sets code.backend:
// gitlet, after the API was assembled on a node that booted with no company,
// and a host captured at assembly would serve that node no git for the life of
// the process. Each call is an atomic load: no lock, no I/O.
func EngineCode(e *engine.Engine) CodeSurface {
	if e == nil {
		return nil
	}
	return engineCode{e: e}
}

// engineCode is [EngineCode]'s adapter.
type engineCode struct{ e *engine.Engine }

// GitRoutes is Gitlet, or why this node does not run it
// ([engine.Engine.CodeUnserved]). A nil host is answered absent rather than
// handed over inside the interface, where it would pass the route's check
// and panic on the first request.
func (c engineCode) GitRoutes() (GitRoutes, error) {
	if h, ok := c.e.GitletHost(); ok && h != nil {
		return h, nil
	}
	why := c.e.CodeUnserved()
	// ASKED AGAIN after the reason, because an apply publishes the runtime
	// before its epoch: a host that came up between the two reads would
	// otherwise be answered with the reason the new epoch now gives — a
	// restart this node does not need.
	if h, ok := c.e.GitletHost(); ok && h != nil {
		return h, nil
	}
	return nil, why
}

// CodeReads is the code domain's read through this node's estate router — the
// copy that serves, wherever it is (ADR-0079) — or why this node's running
// runtime serves none ([engine.OperatorCode], [engine.Engine.CodeUnserved]),
// asked again after the reason for GitRoutes' reason.
func (c engineCode) CodeReads() (queries.CodeReads, error) {
	if seam, ok := engine.OperatorCode(c.e); ok {
		return seam, nil
	}
	why := c.e.CodeUnserved()
	if seam, ok := engine.OperatorCode(c.e); ok {
		return seam, nil
	}
	return nil, why
}

// RepoReaders is who read a unit's repository — the usage domain's readers
// through this node's estate router, with the company's clock — on CodeReads'
// terms ([engine.CodeReaderDeps]): where this node's running runtime does not
// serve Gitlet, why, asked again after the reason for GitRoutes' reason.
func (c engineCode) RepoReaders() (builtin.ReadersDeps, error) {
	if deps := engine.CodeReaderDeps(c.e); deps.Readers != nil {
		return deps, nil
	}
	why := c.e.CodeUnserved()
	if deps := engine.CodeReaderDeps(c.e); deps.Readers != nil {
		return deps, nil
	}
	return builtin.ReadersDeps{}, why
}

// CheckLogs is the fleet's object store, which a failed check's log is kept
// in and read from, on CodeReads' terms ([engine.OperatorCode]): where this
// node's running runtime does not serve Gitlet, why, asked again after the
// reason for GitRoutes' reason. A node serving Gitlet with no object
// store is a fault of the engine's own — Gitlet keeps its packs there
// — never a reason a wait clears.
func (c engineCode) CheckLogs() (queries.CheckLogs, error) {
	if _, ok := engine.OperatorCode(c.e); !ok {
		why := c.e.CodeUnserved()
		if _, ok := engine.OperatorCode(c.e); !ok {
			return nil, why
		}
	}
	if objects := c.e.Objects(); objects != nil {
		return objects, nil
	}
	return nil, errNoObjectStore
}

// errNoObjectStore is a node serving Gitlet on no object store.
var errNoObjectStore = errors.New("api: this node serves Gitlet with no object store to read a " +
	"check's log from")

// CodeSearcher is the engine's code search over the fleet's Gitlet nodes
// ([engine.Engine.CodeSearch]) on CodeReads' terms ([engine.OperatorCode]):
// where this node's running runtime does not serve Gitlet, why, asked again
// after the reason for GitRoutes' reason. The engine itself is the searcher,
// so a search finds the runtime as it stands when it is asked.
func (c engineCode) CodeSearcher() (queries.CodeSearcher, error) {
	if _, ok := engine.OperatorCode(c.e); ok {
		return c.e, nil
	}
	why := c.e.CodeUnserved()
	if _, ok := engine.OperatorCode(c.e); ok {
		return c.e, nil
	}
	return nil, why
}

// CodeRepairer is the engine's asking of the fleet's Gitlet nodes
// ([engine.Engine.RepairCode]), on CodeSearcher's terms.
func (c engineCode) CodeRepairer() (CodeRepairer, error) {
	if _, ok := engine.OperatorCode(c.e); ok {
		return c.e, nil
	}
	why := c.e.CodeUnserved()
	if _, ok := engine.OperatorCode(c.e); ok {
		return c.e, nil
	}
	return nil, why
}

// GitReads is the code domain's reads by object id through this node's estate
// router — the repository's home Gitlet node first — on CodeReads' terms
// ([engine.OperatorCode]): where this node's running runtime does not serve
// Gitlet, why, asked again after the reason for GitRoutes' reason.
func (c engineCode) GitReads() (GitReader, error) {
	if seam, ok := engine.OperatorCode(c.e); ok {
		return seam, nil
	}
	why := c.e.CodeUnserved()
	if seam, ok := engine.OperatorCode(c.e); ok {
		return seam, nil
	}
	return nil, why
}

// VerifyBox is whether token is the credential user presents on a box route,
// signed by this fleet (host.VerifyBox), by the engine's own box and check
// tokens ([engine.Engine.BoxTokens], [engine.Engine.CheckTokens]): built at
// New on every node over the keyring Tier A requires there, so it answers on
// a node where Gitlet is not built — the one place it is asked.
func (c engineCode) VerifyBox(user, token string) bool {
	return host.VerifyBox(c.e.BoxTokens(), c.e.CheckTokens(), user, token)
}
