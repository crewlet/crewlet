// Package module is the format a module is written in: what `module.yaml`
// says, read strictly and checked as a whole. An author reads what each key holds
// in docs/reference/module-format.md, which a test holds to this package.
//
// A module is one integration that is not part of the engine. Its definition
// is all the engine learns of the app: what a person fills in, how a request
// is signed, how a delivery is proven and read, whom an event wakes, and what
// an agent's box, tool servers and tools get. This package reads the file and
// gives its small language a meaning. It sends nothing, stores nothing and
// knows no app by name.
//
// # The line between the file and a program
//
// The file holds what the ENGINE has to know, because it shows it, keeps it,
// signs with it, sends it, or asks a person to agree to it. What only the
// vendor's own logic knows is a program's. So the language has three things
// and will not grow a fourth: text with named places ([Template]), where a
// value stands in a message ([Path]), and whether a value is one of a list
// ([Condition]). Each is read by a person at a glance, and none can loop,
// compute or fail at run time in a way the file does not show.
//
// A brace is what marks a place, everywhere. A value an event says is a path,
// or a template whose places are paths ([Value]); a sentence of the module's
// own ([Event.Did], [Event.Do]) takes no place at all.
//
// # How a request is signed
//
// An [Auth] says what a request is sent with, and the engine makes it. A key or a
// [JWT] is good for any request while it lasts. Two are good for one alone, made
// anew for each try: a token that says which request it is for ([RequestClaim]),
// and a signature over all that is sent ([SigV4]). An [HMAC] beside a credential
// shows that its sender has a second secret, which never goes out itself. Where the
// vendor takes a word in what signs a request, such as whose project it is for, a program
// says it for each, as the file allows ([Auth.Where]).
//
// Some vendors hold no key of a company's, and trust what its own key signs. The engine
// makes that key and keeps it ([Make]): [MakeES256] signs a token, and [MakeAuthority]
// vouches for the [Certificate] a request is signed with. The private half stands nowhere
// but there. The public half, which the vendor is given once, is read as any other value
// is ([Make.Publics]), so a page can show it and a program can be told it. Where a person
// gives it to the vendor by running something there, the program writes that text
// ([Run]), and what it prints answers a setting.
//
// Other vendors want a person of the company to agree. A file then says where they sign in,
// what is asked for and which registered app asks ([SignIn]), and everything between is the
// engine's (ADR-4038): it sends them there, keeps what comes back, renews it, and ends it.
// A module's program has no part in that, so one that is only a file has it too, and nobody
// else's code sees a code or a refresh token. What an agent's level needs beside
// ([Level].Scopes) is asked for once an agent has it.
//
// # What a definition cannot do
//
// [Parse] refuses a definition that does any of these, so whoever installs a
// module relies on the check and not on having read the file:
//
//   - PUT A SECRET WHERE IT IS READ BACK. A secret stands in an [Auth], a
//     webhook's [Proof] or a [Box], and one that works once in the one request
//     that uses it up ([Issued.Next]). In any other request's own parts, an
//     address, a form's words or an event it is refused.
//   - HAND AN AGENT THE COMPANY'S. A box holds only that agent's own secrets
//     (ADR-0102), and its git signs in with one of them, to one host ([Git]).
//   - SIGN IN AS SOMEBODY ELSE. A certificate's name is who signs in, so it is made of
//     the definition's words, the company's settings and the agent's own handle
//     ([Certificate]), and one that is too long is refused and never cut.
//   - SEND ANYTHING ELSEWHERE. Every request names a host that [Definition.Hosts]
//     lists, compared as the file wrote it. A setting may be part of a host as
//     a closed choice, as one label of a name the definition finishes itself,
//     or as a whole address a person gave ([reader.settleHost]), and what fills
//     a place in an address never adds to it ([Template.Address]). A program may
//     choose a label of a host among the words, or by the pattern, that the file
//     has for it, and never the name's end ([Host]). The engine sends
//     a [Page] nothing, so its host need not be listed, and is held to the same. A
//     person on a [Trip] is led to a host of either.
//   - ASK FOR WHAT IT DOES NOT USE. A setting, a host, an auth or a person's
//     account that nothing uses is refused, because the page that asks a person
//     to agree lists them.
//   - LEAN ON A VALUE THAT MAY BE ABSENT. An optional setting or argument
//     stands alone, and what it stands in is left out where it is empty, so a
//     definition does not work for one company and fail for the next.
//   - LEAVE WHAT AN AGENT MAY DO TO THE VENDOR. Its permissions stand alone in a
//     body, never among other words or in an address, and a request that would
//     name none of them is not sent: many vendors read that as all there are.
//   - LOOK AT SOMEBODY ELSE'S. A check asks about at least one thing the company
//     named in a setting, and its request uses it. It only reads.
//   - TURN A VENDOR'S WORDS INTO AN INSTRUCTION. What an agent is told to do is
//     the definition's own sentence. What the vendor sent is data, and what
//     fills a place is never read as a template again.
//   - WAKE AN AGENT WITH ITS OWN ACT BY OVERSIGHT. An event says who acted, or
//     that the vendor names nobody, and a definition that names accounts says
//     which one is the agent's.
//
// # What it is taken at its word for
//
// No rule here can know what a vendor does with a request: whether it only looks
// ([Request.Writes], for a program's tool), and whether it spends money, is read by
// customers or manages the account, so that an administrator has to allow it
// ([Tool.Asks]). A program says that of each call, up to what its tool's asks names, and
// what one that spends adds to a day: the engine holds that figure to the company's limits
// ([Spend]) and has no other. Whoever installs a module is told what every tool may do
// (internal/module/asks), and again where an update changes it.
//
// Nor can one know what stood in a thread of the company's chat, and whose words they are
// ([Chat].Thread). An agent reads what the program says of it as other people's words.
//
// Or what the company's wiki has ([Knowledge]): its search, and the pages of a space, which
// each wiki writes in a form of its own.
//
// Or which projects a tracker has ([Tracker].Projects), which only its vendor's own way to
// search or list them tells.
//
// # Who is who is the company's to say
//
// A definition says how its vendor knows an agent ([Check].Account) and a person
// ([People]), and where an event names a project or a page space
// ([Audience.Project]). Whose each one is stands in the company: an account with
// the seat of whoever has it, a project with the unit that works in it. So an
// event reaches a unit's lead, and what a colleague wrote is known as theirs, by
// a file that names neither.
//
// # What several products share
//
// A vendor may have several products behind one sign-in, and one module then holds
// them all (ADR-3980): [Definition.Products], each a definition in a file of its own,
// connected by itself. What it takes from its module's own connection it names as
// {base.…}, wherever {company.…} may stand, and by the same rules: the company's half
// alone, and no secret of it in a box. [ParseAll] reads the files together, because a
// setting of the module's that only a product uses is used. Two of them may share an
// agent's account at the vendor, so the program is told where else the agent is.
//
// # Strict on purpose
//
// An unknown key, a key written twice, an empty value and an anchor are all
// refused, and every problem is reported at once with its line. A key this
// build does not know is never passed over: a definition written for a newer
// engine says so in its format's number, and half a definition obeyed is worse
// than one refused.
package module
