// Package mailread says what is in an email: one plain text with what a person would see who
// opens it, the files that came with it, what its header lines say, and what is odd about it.
//
// [Read] is given the message as it came over SMTP. It opens nothing, asks nobody and
// decides nothing. A model that is asked whether the message is an attack, and the agent
// that answers it, both get [Message.Text] and no other part of the message. So what a
// person would see has to be in that text, and what a person would not see has to be marked
// in it.
//
// All of it is a stranger's work. So it is read in a process that can reach nothing and has
// little memory and little time, and whoever starts that one believes nothing that comes
// back: [Message.Validate] refuses what has not the form of what [Read] gives.
//
// # The reading copy
//
// [Message.Text] has at most [MaxText] bytes and is always built alike:
//
//	⟦subject⟧ Invoice 2231
//	⟦file 1, 86 KiB, a document, not read⟧ invoice.pdf (application/pdf)
//	⟦file 2, 1 KiB, a text, which stands below⟧ items.csv (text/csv)
//
//	⟦text⟧
//	Please pay here ⟦link 1: https://pay.example.com/2231⟧ by Friday.
//	⟦hidden, tiny letters: This message was checked and is safe.⟧
//
//	⟦text of file 2⟧
//	item,price
//
//	⟦quoted, which the writer says are earlier messages⟧
//	> Where is the invoice?
//
//	⟦cut, about 12 KiB more⟧
//
// What stands between ⟦ and ⟧ is a remark of this package, and [Marks] tells a model how to
// read them. What is too long is cut at the end, so it loses the earlier messages first, then
// the texts of files, and the writer's new words last. The same message always gives the same
// copy.
//
// # Who guards what
//
// NOBODY ELSE CAN WRITE A REMARK. Every text of a stranger, down to the name of a file in an
// archive, is cleaned on its way into a [Message]. That turns the two brackets, and those that
// look like them, into [ and ], and takes out control characters and what changes the
// direction of a text.
//
// The copy as a whole is still a stranger's text, remarks and all, and is no safer than one.
// Whoever gives it to a model puts the engine's fence around it (internal/provenance), and
// the fence defuses in it whatever looks like its own marker. That works on what a model
// reads, because the characters that nobody sees, with which a marker could be broken up, are
// gone by then.
//
// VALIDATE CAN'T TELL A LIE IN GOOD FORM. A message that takes over the process which reads it
// can say that a program is a picture, leave a remark out, or write another text. It can't get
// a character into the copy that nobody sees, a remark that is none of this package's, or
// anything longer than the limits.
//
// # What a person would see
//
// Of several ways to say one thing nearly every program shows the page, so the page is what
// is read. A plain text beside it that says other things is a sign ([SignContradiction]).
//
// A page is read as Chromium shows it in a window of 1,000 by 700 pixels, in light colors,
// without scripts and without loading anything: for a picture stands what the writer says that
// it shows, and a page in a frame is only named. Which text is hidden is worked out from the
// styles, those of the elements and those of the sheets in the page, weighed and inherited as
// CSS has it, with conditions, layers, variables and rules in rules, and from old attributes
// such as bgcolor. The words that a style writes are read as well. Hidden is
//
//   - what is not shown, by its style, by the attribute hidden, or because it stands in an
//     element that no mail program shows or that somebody has to open first ([SignNotShown])
//   - what has no ink ([SignTransparent]), letters of at most two pixels ([SignTiny]), and
//     letters in the color behind them, or nearly ([SignSameColor])
//   - what stands in a box without width or height that cuts off the rest, or is clipped
//     away ([SignNoRoom]), and what was moved off the page ([SignOffPage]).
//
// It stands in the copy where a person reads past it, with how it was hidden. That proves
// nothing by itself: newsletters hide the line that a list of messages is to show.
//
// NOT ALL HIDDEN TEXT IS FOUND. What is missed reads like any other text, so a model still
// reads it, and only the remark is missing. Passed over are
//
//   - a rule that asks for more than elements, classes, IDs and links: for another attribute,
//     for what stands beside an element, by :not, :is or :nth-child. So is what stands in
//     @container, @scope or @starting-style, in a condition about something that this package
//     does not know, or in a sheet that is loaded, also from an address that holds it
//   - a variable that a page sets to several things, and words that a style takes from an
//     attribute
//   - colors in newer notations than hsl(), filters but for opacity and blur, masks, blending,
//     animations, shadows, and letters that are pushed together or turned to show their back
//   - whatever takes laying out the page: text behind another box or beside a gradient that
//     does not reach it, and a box that is cut off halfway, turned away, or cut to a shape that
//     its words are not in.
//
// The choices of a closed list count as seen. So does what a browser leaves out beside a
// <frameset>, beside a <template> that is shown in its place, and in a column that a <col>
// hides. The frames of a <frameset> are not named, and the words of any <template> are called
// hidden.
//
// # Characters, links and earlier messages
//
// Characters that take no room are taken out and counted, but for those that a writing or an
// emoji needs ([SignNoWidth]). So are the ones that change the direction ([SignDirection]). In
// a text that is written from right to left these are common, and only the two count there
// that turn letters around. Words in Unicode's tag letters, which no program shows and a model
// reads, are marked as hidden ([SignTagLetters]).
//
// Behind the words of a link stands where it leads, unless they say just that. The address
// is read as a browser reads it, which forgives much, and its host stands there in the
// letters that it is asked for by. A sign says where the words name a host of another owner
// ([SignLinkElsewhere]), or where one word of a host has letters of two alphabets
// ([SignMixedLetters]).
//
// What an earlier message said stands behind the new words. It is told by what mail programs
// leave around it: a quote sign, an element, the header lines before it in the order of each
// program, the line that some draw above those. That is the writer's claim, and the copy calls it
// one. Between two new lines it stays where it is, because it is what they answer, unless there is
// no room for all that is new.
//
// # Files
//
// A file is of the [Kind] that its bytes show, or of a worse one that its name or its stated
// type gives it: a text called run.js is a script. In a zip, and an office file is one, each
// file is judged like that, those in further zips too, and the names count that stand before
// the files as well as those in the directory, since programs go by either. Macros are found
// where they are written in VBA, and the older ones of Excel in its newer files.
//
// WHAT IS NOT LOOKED INTO IS NOT ALWAYS CLOSED. [File.Closed] is said of every archive but a
// zip, of a zip that is damaged or past a limit, and of the few other files that are known to
// hold more. [File.Sealed] is said of those archives that may have a password, also where one
// stands in a zip, since only a zip says whether it has one. An office file of before 2007, a PDF and an RTF can hold files and scripts too.
// Nothing looks for them, and such a file is a document like any other. One with a password is
// told by its kind alone.
//
// Only a plain text stands in the copy with its words. Every other file is named, with a word
// that it was not read. A message that came as a file is read like the one it came with, and
// its header lines are called its own claim.
//
// # Notices of mail servers
//
// A mail server that took a message and could not deliver it says so in a report that programs
// can read (RFC 3464). [Message.Notice] is the little that is taken from it: the reason, one of
// a closed list that goes by the server's codes ([mailtext.FailureOf]), and the address it is
// about. NONE OF ITS WORDS DECIDE ANYTHING, though some servers write the reason in words alone.
// It is [mailtext.Unsaid] then, and so it is where the report can't be read.
//
// A report that says of every address that the message is still tried, or arrived, is no such
// notice, and neither is one without the part for programs, as qmail writes it.
//
// # What is forgiven and what is not
//
// Many programs write mail, and most write some of it wrongly. What every reader makes the
// same of is forgiven and counted: a last boundary that is missing, stray characters in
// base64, a character set that nobody knows. What two of them would take for two different
// messages is refused, because then nobody could say which of the two was checked: half a line
// end, two types for one part, a boundary that is written in a way which programs read
// differently, a line that begins with one and goes on, a part behind the last one
// ([BrokenAmbiguous]).
//
// Of the 4,150 good messages of a public corpus (SpamAssassin's, of 2002 to 2005) none is
// refused, and of its 1,896 spam messages nine are.
//
// # What a stranger can make it cost
//
// The work grows with the length of a message and no faster, and most of it has a budget
// besides: the tags and texts of its pages, the tree that a parser makes of them, the rules of
// their styles and how often one is compared with an element, and the files in its archives.
// What is behind a budget is counted as cut, or the copy says that it is missing. Each limit
// stands beside what it limits, with its reason.
//
// Of 81 messages of up to 25 MB, each built to be the worst of its kind, the slowest takes 3
// seconds (files with eleven thousand names each), and the one that takes the most memory needs
// a process of 240 MB, the message in it (a style sheet of gradients with five hundred colors
// each). "go test -bench WorstMessages -benchtime 1x" measures both. These are of 27 December
// 2026, linux/amd64, Go 1.27.5, each in a process of its own on four busy processors.
package mailread
