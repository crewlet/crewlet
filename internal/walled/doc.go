// Package walled holds a process that reads what strangers wrote. Whatever reads it will
// have a fault some day, so such a process is one of its own, the engine's binary started
// once more, and it first gives up all that it does not need: a fault in it is then one
// in a process that reaches nothing. It gives that up by itself, so a container needs no
// right for it and a machine no program beside the engine's. internal/module/host runs
// the programs of modules in one.
//
// # The walls
//
// Each is there for what gets past the one before it.
//
//   - A PROCESS, on every platform. There is in it what it was handed, and what ends it
//     ends nothing else. But it runs as the engine's user, who can read the engine's
//     files and its environment, where its secrets are.
//   - LANDLOCK, on Linux from 5.13 where it is switched on. It leaves the process this
//     binary, the libraries that is linked to, and one folder ([Keep]). From 6.7 it also
//     takes TCP, and from 6.12 signals to a process outside.
//   - SYSTEM CALL FILTERS, on every Linux. The first ([RefuseStarts]) takes sockets, of
//     which Landlock knows one kind, and starting programs. The second ([GiveUp]) leaves
//     the thirty calls or so a Go program computes with: nothing is opened, connected,
//     started or signalled, and no memory is made code. What gets past is a fault in how
//     the kernel answers those.
//
// It is held to its memory as well, on Linux ([Hold]): the kernel refuses it more, which
// ends it, and where a machine has none left it ends such a process before the engine.
//
// ON macOS THERE IS THE PROCESS ALONE. Nothing here fails there, and no wall is named, so
// that whoever starts such a process can say that they are missing.
//
// # Why it starts its binary again
//
// Landlock holds the thread that asks and what that starts. Go has several threads from
// its first moment, and this binary cannot make a call on all of them
// ([syscall.AllThreadsSyscall] refuses one that loads C libraries, as this one does for
// its database), so only what is started again is held as a whole. [StartAgain] does
// both, with the descriptors, core files and new privileges given up before. The filters
// hold every thread there is, and are set after: the first of them takes starting
// programs, which this is.
package walled
