// Package mailcheck asks a model one closed question about an email, and says what the
// answer comes to.
//
// It is pure: it writes the question, holds the answer to it, and gives the verdict. Who
// is asked, for how long and at what cost is the business of the [Ask] that it is handed.
// It logs nothing, and no error of its own has a word of an email or of a model in it.
//
// # No answer is never a yes
//
// A model answers with one word of a closed list ([Question.Words]). An error, an empty
// answer, a word that nobody offered and a word about an email in the other direction all
// come to the same: no word. There is no default, so no path leads from something that
// went wrong to an email that is let in or sent. The caller has the email wait.
//
// # A refusal takes two nos
//
// [In] asks a second model wherever the first one objects, and what the two come to is
// what both of them say at least. One model that errs, or that somebody has tricked into
// it, turns nobody away. One of the company's own people and a system it listed are
// stopped only where both say attack: what they send may well read like spam, and of a
// system nobody would ever hear that its email was refused.
//
// The second model is shown the sentence that the first one objected to, and only where
// the email has it word for word. Whatever else a model writes is one more text that
// nobody checked, written by something that has just read a stranger's.
//
// # Whose words stand where
//
// What the engine knows stands outside the fence, and what a stranger wrote inside it
// ([github.com/crewlet/crewlet/internal/provenance]). A name or an address that somebody
// chose stands in quotes, on one line of the engine's. Each question has a token of its
// own, because a model can write the one it saw into its answer.
//
// # Versions
//
// The word about an email is kept and used again, but only for the question that it
// answered. So each prompt has a version, and it ends in a digest over the engine's words
// in it: they cannot change without it.
package mailcheck
