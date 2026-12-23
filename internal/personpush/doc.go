// Package personpush is what a person is told of on their own devices: what
// waits on them, said as a notification says it.
//
// # What is told
//
// One [Item] for each thing that waits, in one of three groups a person turns
// on and off apart ([Group]): what needs them (a question, an approval, work
// handed to them, a review, a report that contradicts what they said of a
// system, an agent stopped at a limit they can raise and, for an administrator,
// what the engine cannot put right by itself), messages to them (chat that
// waits on them, a mention, an answer, a reply where they wrote), and what
// finished of theirs. An update that asks nothing of them (a watched task
// edited, an agent's note on their own) is not told: it is in the Inbox, and a
// phone that rings for one is a phone somebody turns off. Nor is what the Inbox
// shows of the agents' own state (a seat paused, a model at its limit): it
// clears by itself, or is a notice of the platform's once it does not.
//
// # Read, never queued
//
// An item is what waits NOW, read off the rows the Inbox and the chat's badges
// are drawn from, and nothing is kept when it happens. So a thing settled on
// any screen before its person was told of it is never told, a restart neither
// loses one nor tells it twice, and no second list has to be kept in step with
// the first. One thing is told from another by its [Item.Key], the same at every
// read, and what it said before from something new to say by when it came to wait
// ([Item.At]: a room's next message, a notice put off and back) or, where nothing
// says when, by its [Item.Mark] (a limit raised and spent again).
//
// A source that could not be read whole is named beside the items
// ([Waits.Partial]), because an item missing from one is not an item settled.
//
// # The words
//
// This package words every item, from the domains' own rows; who reads them
// decides only what the person may be shown (internal/api/queries). A
// notification is read at a glance off a locked screen: the title says who and
// about what, the text what they said or what to do, as plain words ([plain]),
// since a device draws no Markdown.
//
// Every reason a domain tells a person under is worded here or listed as not
// told, with why ([quietWork], [quietCode], [quietArtifacts]). A test holds the
// two to the domain's own list, so a reason added later is decided rather than
// missed.
//
// AS IT STANDS, not as it was: a notice says what happened then, so work
// finished, removed or handed on since asks nothing, and a change merged since
// needs no review.
//
// # Where a press goes
//
// [Item.Open] is an address of the dashboard, from its `#/` on: the Inbox's own
// row for the thing, which says it whole and is where it is acted on, or the
// room a message was said in.
package personpush
