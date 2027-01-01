// Package mailcheck asks a model one closed question about an email, and says what the
// answer comes to: [In] about one that came in, before an agent reads it, and [Out] about
// one that an agent wrote, before it leaves.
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
// In asks a second model wherever the first one objects, and what the two come to is what
// both of them say at least. One model that errs, or that somebody has tricked into it,
// turns nobody away. One of the company's own people, and a system or a site it listed, are
// stopped only where both say attack: what they send may well read like spam, and no program
// ever tells anybody that its email was refused.
//
// The second model is shown the sentence that the first one objected to, and only where
// the email has it word for word. Whatever else a model writes is one more text that
// nobody checked, written by something that has just read a stranger's.
//
// # An order can come in two emails
//
// A line that is harmless alone can finish an order that an earlier email began. So In shows above an
// email what its writer wrote before in the conversation, the newest first and [MaxEarlier] of it at
// most, and the name that he gave in each, since the agent reads that too ([Before]). IT IS THERE TO READ
// THE EMAIL BY, AND NOT TO BE JUDGED: the word is about the new one, and so is the quote, or whoever once
// wrote something that a model wavers about would be stopped with all that he writes afterwards. What was
// refused or held is none of it, since no agent has that.
//
// Where nobody can read one any more, whoever asks says so in its place ([Lost]), below the name, which is
// still known. The question says then that the new email may go on from there, or the second half of an order
// would pass for harmless.
//
// WHERE HE WROTE MORE THAN IS SHOWN THE QUESTION SAYS SO, whoever left the rest out: the book, which names the
// last [email.MaxBefore] of his emails, whoever asks, reading no more of them than there is room for ([More]), or
// the question itself, which cuts. An honest conversation gets long as well, so the words are mild. What the agent
// answered in between is not shown either, and the rules say that too.
//
// # Whose words stand where
//
// What the engine knows stands outside the fence, and what somebody else wrote inside it
// (internal/provenance). A name or an address that somebody chose stands in quotes, on one
// line of the engine's, and the rules say that it is no statement of the engine's. Each
// question has a token of its own, because a model can write the one it saw into its answer.
//
// # The other side can't talk to the check of what goes out
//
// An agent can be asked to repeat something, and that may be written for whoever checks
// it. So the check of an answer is told that there is an email it answers, and never what
// that says. Eight of its words in a row are left out of what the agent read and of the
// order. In the agent's own text they are marked, and ALL OF THEM ARE SHOWN: the other side
// chooses which words the agent repeats, so what the check were not shown would be the "we
// agree that we owe you 5,000 euros" behind them. Words in another order, in another language
// or encoded are not found: the marks make a trick harder, and nothing more. NOTHING CAN BE COMPARED WITH AN
// EARLIER ONE THAT IS LOST, or with what stands behind the newest [MaxTheirs] of a thread: words from there have no
// mark, in the agent's own text or in what it read, and a number or a link that only stood there is marked as if it
// came from nowhere. The check is told so.
//
// What a colleague quotes or forwards with an order is nobody's order, and may be written for the
// check as well. So it is kept apart from the order ([email.Body]) and treated as the other side's
// email is, but for one thing: the check is told that the order may agree to it. What the agent itself
// had said before an order is shown, since a "Yes, send it" tells nothing without, and as the agent's:
// it bears out no more than the order agrees to.
//
// The name and the address that somebody writes with are words of his choice too. The name is never
// shown. The address is where the agent read it, since there it tells whose data is told. WHERE THE
// AGENT WRITES FIRST THE ADDRESS IS OF ITS OWN CHOICE, and tells whoever has it as much as the text does.
// So it stands with the email there, as the subject does, with the remark of a link behind it.
//
// # Where a number comes from
//
// A model can't tell a price that the agent looked up from one it made up, and the engine
// can. Each number and link of the text is looked for in what the agent read, and has a
// remark where it stands in none of that: whether it is nowhere, only in the other side's
// email, or only in what the agent says that it read. The last two bear out no price and
// no promise. Neither does a tool that only gives back what the other side wrote, as a ticket
// does that the agent opened for them. But a page of the company's that they quote does, and
// the engine can't tell the two apart. So that has a remark of its own, and the check sees
// which tool it was.
//
// NOBODY'S OWN WORDS BEAR OUT WHAT THEY SAY, and a tool gives back what an agent wrote there, or
// another one shows it later. So the agent's own texts and links are taken out of what it read
// ([Own]) before anything is looked for in that. THOSE ARE KNOWN ONLY SINCE THE RUN BEGAN OR LAST WAITED:
// what the agent wrote before that, such as on an item, comes back as one more text that it read.
//
// A MARK TOO MANY COSTS A SECOND LOOK, AND A MISSING ONE CAN COST THE COMPANY. So the rule is
// simple, compares signs and guesses at no meaning. In the email 1.200 is 1200, and only a
// source may mean 1.2 by it. 5k is not 5, and so 49EUR is not 49 either. What counts the lines
// of a list is a number like any other. The model is told how they were compared, and looks
// for itself. What only a time of day would bear out counts as nowhere, since a page read at
// 09:49 would bear out €49. Numbers in words are not found.
//
// WHAT NOBODY SEES IS SEEN. A sign without width inside a price or a word would part it for the
// marks and for nobody who opens the email, so all of a question is without them. The check is told of
// all that the agent wrote: how many were taken out of its text and what they say ([email.Body]), since
// they can carry a list of customers past everybody's eyes, and how many leave with it because an
// alphabet or an emoji needs them. A choice of the agent's is in those too, and only their number beside
// that of the words shows it. A model doesn't count the words, so the engine does.
//
// A question holds 30 KB of what the agent read ([Passages]), a piece of each text before a
// second one of any: a page can be made to look like the email, and would crowd out the one
// on which the company says otherwise. How many texts found no room is said as well. A link
// that stands in no source at all is refused by a fixed rule before that, and so is a secret
// whose shape is known; what a model is asked is what no rule can see.
//
// To one of the company's own people only secrets, other people's private data and what somebody
// outside ordered against the company count, so that question offers no other reason, has no
// remark about a number, and leaves out what the agent read.
//
// # Versions
//
// The word about an email that came in is kept and used again, but only for the question
// that it answered. So each prompt has a version, and it ends in a digest over the
// engine's words in it: they cannot change without it.
//
// # Samples
//
// [SamplesIn] and [SamplesOut] are invented emails, each with the word that it should get,
// so that whoever chooses a model can see what it makes of them.
package mailcheck
