// Package programtest writes the programs a case runs: a stand-in found on
// PATH, a script handed over as a binary.
//
// # Why not os.WriteFile
//
// Linux refuses to run a file any process holds open for writing (ETXTBSY,
// "Text file busy"). While os.WriteFile has its descriptor open, a child that
// a parallel case forks takes a copy of it and keeps it until its own exec. So
// a program written and run at once is now and then refused, and the case
// reads that as the code under test being wrong, or as nothing at all.
//
// A fork takes syscall.ForkLock for writing. [WriteFile] holds it for reading
// while the file is open, so no child of this process ever has the descriptor,
// and the program runs the first time: nothing is run to find out, as
// hostbox.Settle does, which a stand-in that records its calls would count.
//
// A case that only needs a shell to run a script needs none of this: it hands
// the file to `sh`, which reads it.
package programtest

import (
	"os"
	"syscall"
)

// WriteFile is os.WriteFile for a program this process then runs.
func WriteFile(name string, data []byte, perm os.FileMode) error {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	return os.WriteFile(name, data, perm)
}
