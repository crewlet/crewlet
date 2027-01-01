// Package walled holds a process that reads what strangers wrote. Whatever reads it will
// have a fault some day, so such a process is one of its own, the engine's binary started
// once more, and it first gives up all that it does not need: a fault in it is then one
// in a process that reaches nothing. It gives that up by itself, so a container needs no
// right for it and a machine no program beside the engine's.
//
// There are two kinds. One COMPUTES and does nothing else, as what runs the programs of
// modules (internal/module/host) and what hears dictation (internal/speech) do. Each puts its
// walls up from [StartAgain], [RefuseStarts] and [GiveUp]. One also TALKS, over connections
// that its engine took or made and hands it. That kind is for email, which anybody can send,
// and this package has all of it: [Start] is the engine's side, and [Run] the process's.
//
// # The walls
//
// Each is there for what gets past the one before it.
//
//   - A PROCESS, on every platform. There is in it what it was handed, and what ends it
//     ends nothing else. But it runs as the engine's user, who can read the engine's
//     files and its environment, where its secrets are.
//   - LANDLOCK, on Linux from 5.13 where it is switched on. It leaves the process this
//     binary, the libraries that it is linked to or has loaded, and the files and the folder
//     that are named for it ([Keep]). From 6.7 it also takes TCP, and from 6.12 signals to a
//     process outside.
//   - SYSTEM CALL FILTERS, on every Linux. The first ([RefuseStarts]) takes sockets, of
//     which Landlock knows one kind, starting programs, and getting into another namespace,
//     since whoever makes one of users is root in it. The second ([GiveUp]) leaves the 33 calls
//     a Go program computes with: nothing is opened, connected, started or signalled, and no
//     memory is made code. What gets past is a fault in how the kernel answers those. One that
//     talks has a single filter, those and five more. None of the three lets by the two advices
//     of madvise by which root takes memory out of the machine's use.
//
// IT HAS NONE OF ROOT'S RIGHTS (capabilities(7)), on Linux, be its engine root or a user who may
// listen at port 25. It gives them up before it starts itself again, and can gain none.
//
// It is held to its memory as well, on Linux ([Hold]): the kernel refuses it more, which
// ends it, and where a machine has none left it ends such a process before the engine.
//
// ON macOS THERE IS THE PROCESS ALONE. For one that computes nothing here fails there, and
// no wall is named, so that whoever starts it can say that they are missing. One that
// talks is not started there at all ([ErrNoLock]).
//
// # Why it starts its binary again
//
// Landlock holds the thread that asks and what that starts. Go has several threads from
// its first moment, and this binary cannot make a call on all of them
// ([syscall.AllThreadsSyscall] refuses one that loads C libraries, as this one does for
// its database), so only what is started again is held as a whole. [StartAgain] does
// both, with the descriptors, core files and new privileges given up before, and root's
// rights, which are one thread's as well. The filters hold every thread there is, and are set
// after: the first of them takes starting programs, which this is.
//
// An engine could keep one thread behind Landlock for good, start such processes from that,
// and save one start of two. It would be a second way to put up the same wall, and any work
// of the engine's own that came to run on that thread could open none of its files.
//
// # A process that talks
//
// It has nothing of its engine's: no environment, no folder, and one LINE, a Unix socket
// for its standard input. Over that its engine opens CHANNELS ([Process.Open]), one for
// each job. A channel is a socket pair of its own, whose end is handed over together with
// the connection the job is about. So the kernel keeps the flow of each apart: a job that
// takes nothing in holds up nobody else's, and there is no multiplexer here to have a
// fault. A channel carries messages, and streams for what is longer ([Channel]). A stream
// is said to be over, or to have broken off, so one that was cut is never read as whole.
//
// LANDLOCK IS REQUIRED HERE, where one that computes goes on behind its filters without it:
// an admin chooses a module, only a colleague dictates, and nobody chooses who writes an email.
//
// NO WALL STANDS BETWEEN THE JOBS OF ONE PROCESS. Whoever gets into one has the channels
// and the connections of all, and what those before them left in its memory. Two
// strangers who are to be kept apart take two processes.
//
// # What its filter allows
//
// 38 calls. Five are for sockets: recvmsg, fcntl and getsockopt, each the way it is used
// here and no other, and getsockname and shutdown. With the first it takes in what it is
// handed, without MSG_PEEK and MSG_OOB: on a Unix socket each has been a way from inside a
// browser's sandbox into the kernel (CVE-2021-0920, CVE-2025-38236). With the next three Go
// makes a connection of that, and with the last a job closes its own half of one and hears
// the other out. Left out, since nothing here needs them:
//
//   - getpeername, which says who is at the other end. Its engine knows. The kernel does not
//     once a connection was reset, so a job that went by it would fall over the first
//     stranger who resets at once, with every other job of its process.
//   - sendmsg, which hands descriptors on, and like sendto can name who it sends to.
//   - setsockopt, which reaches more of the kernel than all of those. What a connection
//     needs is set by the engine before it hands it over, and stays.
//   - readv, writev and recvfrom, which do what read and write do. [net.Buffers] is what
//     fails for want of them.
//   - ioctl, and the rest of fcntl, with which a file can be had to signal a process.
//
// # What it tries first
//
// Before it reads anything it tries to get out, at every start and on several threads at
// once. It goes for files, sockets and programs that its engine laid out for this, for its
// own binary and for its engine, and makes a call in each of the two ways that go round a
// filter which does not know them: io_uring, and x32's numbers on amd64. Its engine judges
// what became of each try, and looks at every thread of it from outside, for the filter and for
// rights of root's. ONE THAT WAS NOT REFUSED, or that nothing is said of, and there is no
// process ([ErrNotHeld]).
//
// Only the walls' own answer is a refusal, so a target that is not there counts as a way out.
// And each try works where there are no walls, which a case of this package holds, but for
// three that some machines shut to everybody: x32's numbers, by a kernel built without them;
// io_uring, by a setting or a container's own filter, whose answer is the same as ours, so
// that the try shows nothing there; and starting the program that was laid out, by a file
// system that starts none.
//
// # What its engine believes
//
// NOTHING IT SAYS once it has read a stranger's words. What a frame announces is held to
// what one of its kind may be before memory is set aside for it, a message holds what its
// type declares and no more, and a word out of place ends the process with all its jobs
// ([BrokeRules]). NO ERROR REPEATS WHAT IT SAID, which can be out of somebody's email. That
// goes for its standard error too, where a crash prints what it was at: only the kind of
// its end is read from it ([EndError]). A start that fails is told in its own words, since
// it has read nobody else's.
//
// # How it ends
//
// With its line. Its engine closes that ([Process.Stop]), or the kernel does for an engine
// that is gone, and its jobs are told, with a moment to say goodbye to whoever they talk
// with. Linux can also end a process with its parent, but goes by the thread that started
// it, which in a Go program can end before the program does.
//
// Whoever took it over does not listen. An engine that is there kills it then. Where there
// is none left [Command.CPU] ends one that computes on, and one that only waits goes with
// the engine's unit or container.
//
// # What somebody inside one can still do
//
//   - Lie, in what its channels can carry. Of what an email says that is no more than whoever
//     wrote it could have written. Of who wrote it, where a job finds that out, it is more: that
//     it was a colleague, and that every proof of it holds.
//   - Read and send as he likes on the connections of every job in it.
//   - Compute, for as long as it may. Each of its threads weighs a tenth of one of the engine's
//     ([Niceness]), so he starts more: 40 took three quarters of a processor that one of the
//     engine's wanted too. A process without [Command.CPU] does so until it is ended.
//   - Hold its memory, and as many threads as the engine's user or its container has left,
//     until it is ended.
//   - Look for a fault in how the kernel answers those 38 calls, and measure what a
//     processor gives away of the work beside his.
//
// # What it takes
//
// Measured with the engine's whole binary on a server of twelve processors that others kept
// busy, in three runs. From [Start] to a process that is ready it takes 85 to 110 ms at the
// median (p95 115 to 205), most of it two starts of the binary at some 45 each. A channel,
// opened and answered, takes 0.15 ms. 25 MB go into a process that holds them whole in 45 to
// 70 ms, and out again in 20 to 25. Ready it has 9 MiB of its own, and to hold those 25 MB
// [Command.Memory] has to be 160 MiB.
package walled
