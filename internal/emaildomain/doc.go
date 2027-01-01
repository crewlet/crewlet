// Package emaildomain is the state-log domain of agents' email: every email an agent gets
// or sends, what is used up of the limits on them, and the addresses nobody writes to
// first, on the `CREWLET_EMAIL_LOG` stream and applied into every data node's replicated
// estate. [Log] decides on those rows and answers from them, and [Book] is how the rest of the
// engine reads and changes emails, on any node: its rows, and what each email says.
//
// # Who has to agree on it
//
// Every data node. An email that came in on one server is answered on another, and any of
// them delivers it, so each has to know how every email stands.
//
// # Nothing is decided here
//
// What becomes of an email is internal/email/book's: which one is taken, who may claim the
// next step, what a limit has room for. It reads the rows through a view ([book.View]) and
// says how they are afterwards ([book.Change]). This package holds the rows, finds them,
// seals what others must not read, and writes a change whole or not at all.
//
// # One subject
//
// Every change is one record on ONE subject, `book`. A budget, the places held for answers
// and the emails of a thread belong to many emails at once, so two decisions on subjects of
// their own could each take the last place. On one subject the broker lets one of them in,
// and the other is decided again on rows that hold the first. So:
//
//   - THE APPLIER JUDGES NOTHING. The rows a record finds are the ones it was decided on,
//     also when the log is replayed.
//   - A LATE RECORD BRINGS NOTHING BACK. A step that was decided before somebody erased its
//     email is no longer the next record, and decided again it finds no email.
//   - A process decides ONE EMAIL AT A TIME ([Log]): two at once would only race each
//     other at the broker, and each round of a race is a decision made in vain.
//
// An email and its answer are about eight records. A company at its default budgets writes a
// few thousand a day, and the broker takes that many within a minute.
//
// # What a record carries
//
// The rows and counts as they are afterwards, never what to add to them, so a record
// applied twice changes nothing. An email's words are most of it and seldom change, since a
// check asks its agent for other ones twice at most. They travel with the email, and a step
// ([Step]) has only what steps move.
//
// A change names no person. Who erased an email or changed a budget is told by the engine's
// own events, and what a mail server did by the rows. Only a node's eviction, its
// readmission and a reanchor name who ran them, as on every log.
//
// # Sealed, and found by a hash
//
// The estate is not encrypted at rest. Addresses, names, subjects, the ids of messages and
// what another mail server said are sealed under a key of the company's own
// ([ContentKeyName]), and rows are found by hashes under a second one ([LookupKeyName]):
// an address can be guessed, so a plain digest of it would tell who writes to whom.
//
// In the clear stand an agent's handle, times, sizes and how far an email got; whether it left
// encrypted; what the checks said of it, and whether it may shut its writer out; whether the
// other side is one of the company's people, a system, a site or an outsider, and new; whether
// nothing shows that its writer sent it to the company; which emails belong together; for whom
// of the company an agent wrote one first, by their seat and their account, and what they could
// use; and the signs that a refusal ended in.
//
// The keys are never changed. They are made by the first decision about an email, or before it by
// the engine, which has them there once email is on ([Options.MakeKeys]). A QUESTION MAKES NONE:
// its asker waits a few seconds, and a busy node may need longer for two keys. Until there are keys
// the book is empty, and a question is answered from that ([Log.List]). The applier needs none, so
// every node writes the same bytes. Nothing of an email is ever in a log line, a subject or a metric.
//
// # A node that is behind
//
// The broker arbitrates what is written. "No such email" and "nothing to do" are written
// nowhere, and this node's rows may be a moment behind the record that says otherwise: a
// wake would be thrown away, or an email that arrived sent once more. So before either is
// said, the question is asked again of rows that hold the whole log. That costs one record.
// What is asked all the time is answered without one: what strangers ask, an email that
// comes ([Log.Look], [Log.Take]) and whose return address one is ([Log.Returned]); and a
// claim, which every server but one loses ([Log.Claim]).
//
// A company without keys is told that its book is empty by rows that hold the whole log, since one
// that lost a key has none either and is to hear that ([ErrKeyDeleted]). A node that is up to date,
// by what it knows itself, has such rows already, and writes no record.
//
// A node that holds a record it can't read, from a newer build, answers nothing and
// decides nothing: its rows may lack an email, a count or a deletion.
//
// # Files
//
// What an email says is too large for a row and not for everybody. It lies in the object store
// ([Files], [SealedFiles]), ONE FILE FOR EACH EMAIL: of one that came in the text its agent reads
// and the original as it arrived, of one that goes out the finished email, what its agent was
// asked to do and what it had read. The node that writes a file seals it, and stores it before
// the record that names it: once, however many connections bring the email at the same time, since
// a file that no row names is counted by no limit ([Book.Take]). It opens in its own place alone,
// each part whole or not at all, and the text is read without the original behind it. The rows are
// declared where the store's collector looks ([ObjectReferences]), so a file goes when its last
// row has gone.
//
// # On any node
//
// [Book] is one way through the code for every node, with company data or without: it asks
// [Rows], which is a data node's [Log] or the estate router in front of one, and keeps the
// files itself. A decision needs a digest of what the email says and its length, and never a word
// of it, so no question holds one. Every call may be asked twice, since a router does.
//
// # For how long
//
// [KeptFor], and [UnreachedKeptFor] of what reached nobody; an agent's until a day after it has
// left. The engine deletes them (internal/engine/emailkept.go). Its questions for that ask for no
// key, since it asks them every hour, also in a company that has none.
package emaildomain
