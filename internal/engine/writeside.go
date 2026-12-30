package engine

import (
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/worklet"
)

// writeSides are this node's own write authorities over the estate, one per
// domain a surface writes: Worklet's writer, Doclet's and Chatlet's stores,
// and Gitlet's committer (pushes), change writer (changes' conversations),
// checks writer, marks (a person's code notices) and store (the repositories'
// reconcile and retention). A nil one is a domain this node does not write.
type writeSides struct {
	tracker   *worklet.Writer
	pages     *doclet.Store
	chat      *chatlet.Store
	committer *gitlet.Committer
	changes   *gitlet.ChangeWriter
	checks    *gitlet.ChecksWriter
	marks     *gitlet.Marks
	code      *gitlet.Store
}

// writeSide is this node's own write authorities, as one reading of its runtime:
// each nil where that does not run the domain natively. Every write that this
// node's copy makes goes through one: a seat's tools, the operator's MCP, the
// purge route, the applies, the chat prune, Gitlet's committer deciding a peer's
// push, and the estate server writing for a peer.
func (e *Engine) writeSide() writeSides {
	n := e.native.Load()
	if n == nil {
		return writeSides{}
	}
	return writeSides{tracker: n.writer, pages: n.pages, chat: n.chat,
		committer: n.committer, changes: n.changeWriter, checks: n.checksWriter,
		marks: n.marks, code: n.codeStore}
}
