// Package harnesscheck holds a REAL harness on this machine to what this build
// reads of it, against a stand-in model (wiretest), so no vendor is asked and
// no key is needed: the vendor's own binary is driven by the runner and the
// profile the engine drives it with, never by a copy of either.
//
// A harness ships a release every few days, and the engine reads what it
// writes: its events, its session's files, its token counts, its hooks. So
// `.github/workflows/harnesses.yml` runs this every day on each harness's
// newest release, and opens an issue naming what a release stopped doing
// (CONTRIBUTING.md, "Every harness's newest release is checked every day").
// Nothing here names a release: the check is of whichever one is on PATH.
//
// WHAT IS CHECKED IS WHAT EVERY RUNNER PROMISES, whatever its harness: a run
// that is handed its standing instructions as they are written, its repository's
// and its skill, with nothing kept beside that skill, and those of one it clones, is told of no
// skill of its home whose text was set aside, leaves a person's settings as they were, a field
// their harness does not know among them, reaches its shell and the seat's tools, takes
// a person's note, tells in its
// transcript what a colleague said to it in a meet, is charged what it spent, says
// where a request of its was lost, a reply broken off here once, and a sub-agent's too
// where the harness's stream says nothing of that one ([rig.delegates]), answers in its
// model's words once where a reply was cut short and asked for again, waits for what its
// memory asks of a turn once it is answered and says which model refused it, and is held to its
// cap; that has every tool its harness offers a person's session but those it is
// refused by name, where it is refused some so ([rig.refused]), each call of one refused
// where its harness offers it all the same ([rig.refusal]);
// its session, kept with every field its harness wrote and carried into
// another box, remembered there, sent whole just short of the point its box says
// it compacts at and compacted first at that point, as one is that a run itself brings
// there where its harness may go by a smaller window ([edge.grows]); where its session is what shows a
// note was read, one it compacts right after the note came is read by what the next
// request held; a run that leaves work running, a command, or a sub-agent where its harness
// has one ([rig.leavesAgent]), asks the engine of it at once, ends where it is told to with
// what its agent had said, whatever its harness tells its agent of a sub-agent that end
// stopped, and else gives its agent one more turn once the work ended, told of it once; one
// with fewer than two of its steps left by then keeps the answer it gave, and says so where
// that sub-agent's never reached its agent, and one that spent them all ends there beside a
// sub-agent still at work, and waits for its agent's own command though a sub-agent that was
// done is asked again meanwhile; an account its provider says is spent, read as one; and,
// on the engine's host, the doctor's own probes and every kind of call a phase makes,
// offered only the tools of its harness's own that its profile states
// (harnessprofile.HostTools), whose web fetch reaches nothing of that host, by its
// address, by name or by a redirect.
// And a harness whose resume this build models (Claude Code) resumes every recorded
// session, under every set of its flags, and its first request is held to what the
// model answers and to what each older release sent (internal/harnesscheck/resumes);
// a session of its own, and one of each way its auto mode goes on, holds no name the model
// does not know.
// What one harness alone does is its runner's suite's, but for this: what a run
// goes by of its harness's own state, Claude Code's approval of imports from outside the
// run's directory; that the folder of Claude Code, of Codex, of Qwen Code, of OpenCode and of
// Copilot CLI, which is the seat's, holds nothing after a run but what the run wrote there, that
// the next run loads that in another box, an MCP server the harness's own command added among it,
// and that the harness says itself which setting of it it can't read, or which setting, plugin or
// agent file would stop a run; that a hook which refuses a run of Codex or of Copilot CLI its
// brief or a note is named; that a plugin a run of Claude Code or of Codex installed is there from
// the first request of the seat's next run, in another box, by its settings alone, an extension one of
// Qwen Code installed by its install record or its declaration, and one the
// run wrote itself by its files, until a person deletes those; that none takes a tool of the run's or ends it, and one that
// can't be had is named; that a plugin of Codex's own marketplace is there as a run starts; what
// Claude Code loads of a checkout it starts in, a plugin of the checkout's own among it, before
// and after that changed; how it works in its auto mode, as
// every run of its here does, where no server reviews a step, itself asking a model or nothing
// reviewing it, and with that mode off; and, of Hermes, which values it
// takes for a key, of which this build has a list of its own, that it calls a provider at the
// address beside its key, for a model by the name a person wrote, which provider it picks
// by itself, that a session on an endpoint of a person's own goes on there, that a
// settings file it saves beside a run's own settings stays one it reads, and how it refuses
// a session begun with a key since replaced, told from a provider that refuses the request,
// and that a run whose model takes no connection says it waits for it and goes on once it does;
// and, of OpenCode, that it takes each setting a run configures it by, and makes and fires no
// automation under them though a person turned them on, that it has a person's settings as a
// launch judges them, that a launch reads what a box brings past a person's slow plugin, and
// that the daily tidy-up of its memory, begun beside a run, is let finish after it, on the run's
// model and charge and with nothing else of the run's; and, of Copilot, that an extension of a
// person's which never answers a hook is ended by the run's own, and the run goes on.
// What a runner reads of its harness's own code is held by a run that says it went without
// nothing: each says what it did without on its error stream, a name gone from that code
// among it.
//
// A HARNESS IS SET UP AS ITS VENDOR'S OWN SERVICE HAS IT where a stand-in would
// have it do less: its tool search on, a model of its own list named. What keeps
// a seat's tools in its model's sight has nothing to hold against otherwise.
//
// A FACT IS BROKEN OR DECLINED, never quietly skipped: declined is this build
// saying of itself that it does not do that on this release (a session it
// continues on the releases it was measured on alone), which the report lists
// and which fails nothing.
package harnesscheck
