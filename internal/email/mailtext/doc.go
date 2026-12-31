// Package mailtext reads what every part of the engine's email has to read alike of a message:
// its header lines, its addresses, its character sets, the links in its text, what of a text
// a person sees, and the codes in which mail servers say why they did not take it.
//
// ONE READER, because two that disagree are a hole. One part proves who wrote a
// message, another counts what that writer sent, a third answers them. A line that
// one of them takes for a second From and another passes over, or an address that two
// of them split at different signs, has the engine prove one person and answer
// another. So what this package refuses is refused everywhere, and it refuses what no
// mail program writes rather than guess what it means.
//
// # Header lines
//
// [ReadHeader] takes a message as it came over SMTP: lines end in CRLF, and a line
// that begins with a space or a tab goes on with the one before it. It refuses a bare
// CR or LF, a NUL, a line that is no field, and a space before the colon: each is read
// one way by one program and another way by the next. The lines take at most
// [MaxHeader] bytes, since checking a signature takes time that grows with them.
// [SplitHeader] hands out the same lines byte for byte, which is what a signature is over.
//
// What the engine writes into a line of its own is [OneLine] of it.
//
// # Addresses
//
// An [Address] is a name of letters, digits and the signs RFC 5321 allows without
// quotes, an @, and a domain name. A quoted name, an IP address in brackets, a domain
// of one label and any character outside ASCII are refused: the engine does not offer
// SMTPUTF8, so no honest server sends one, and each of them is a way to make one
// address look like another. The domain is kept in lower case. The name keeps its
// case, which some servers mind when they are written to; [Address.Key] is what two
// spellings of one address have in common, and what the engine counts by. [Registered] is
// the domain whose owner has the names below it too. A line with one that is refused is refused
// whole, and of a broken line of receivers [LastAddress] says whom it ends in.
//
// # Character sets
//
// [Decode] reads the sets that browsers read, and the older ones the IANA lists. A set
// that nobody knows is no error: what is ASCII in it stands, and each other byte is a
// replacement character, so a message is read as far as it can be and what is missing
// shows. UTF-7 is one of those on purpose. It writes a `<` without a `<`.
//
// # Links
//
// [Links] finds the addresses in a text that a program would open. Mail programs differ in what
// they make a link of, so where in doubt it is one: whoever asks wants to know where a reader
// may end up, and a link that one part of the engine passes over is one that no part looked at.
// [Link.Key] is the same for all ways to write one address, and different where a server could
// tell two apart.
//
// # What a person sees
//
// An agent writes down what it read, and not the JSON or the page that it came in. So whoever
// looks for its words in what a program answered reads that by [Shown]. Which signs nobody sees, and
// where a text needs one all the same, is internal/unseen's to say.
//
// # The engine's own remarks
//
// In a copy of an email, and in a question about one, the engine says something of its own beside words
// of others. It stands between [MarkOpen] and [MarkShut], and those words are [WithoutMarks]: they have the
// plain [ and ] for the two marks, and for EVERY BRACKET OF UNICODE THAT COULD PASS FOR ONE. That is each
// of a square form, such as ［ and ］, tortoise shells and lenticular ones, such as 〔 and 【, and of the
// other forms what is drawn with a second line, such as 『 and 《. A round, curly or pointed one, a corner
// and a quotation mark stay, since none of them is more like a mark than [ is. Texts in Chinese and
// Japanese have many of these brackets, and say the same with the plain ones.
//
// Unicode says what a bracket is, by its categories Ps and Pe. A sign of any other category, such as a letter
// or a symbol, stays as it is.
//
// # The words of an agent's email
//
// They have one form from the start, the subject that of [OneLine] and the text that of
// [PlainText]. The rules for what must not leave, the check, the book and the finished email all have
// them in it: two that each clean a text in a way of their own would read two texts.
//
// # Status codes
//
// A mail server that refuses a message, and the notice of one that could not deliver it, say
// why in the same codes (RFC 3463), which [CutStatus] reads. [FailureOf] is the little of them
// that the engine goes by: many a server gives a code that means something else, or none.
package mailtext
