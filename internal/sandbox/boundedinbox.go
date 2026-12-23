package sandbox

import (
	"fmt"
	"time"
)

// BoundedInBox is cmd, a question asked of the box, ending IN THE BOX at wait
// with every process it started: an exec's timeout stops only the engine's wait
// ([Sandbox.Exec]), and a question stuck on a pipe would leave one more process
// each time it is asked. A watcher KILLs the shell's process group at wait; a cmd
// ending first TERMs it, and its trap KILLs its sleep (`$!`): a TERM landing before
// the sleep's exec is caught by the handler it inherits, and lost. Neither waits
// on the other: busybox ash's wait can miss a child's end there. `-$$` is the
// shell's own group in every cell: a direct exec is detached into one, a
// container's or a pod's leads its session, and where a runtime leads none the kill
// finds no such group. Its stdio is /dev/null, so no exec waits on it.
func BoundedInBox(cmd string, wait time.Duration) string {
	return fmt.Sprintf("( trap 'kill -s KILL $! 2> /dev/null; exit 0' TERM; sleep %d & wait $!; "+
		"kill -s KILL -- -$$ ) > /dev/null 2>&1 < /dev/null & crw=$!\n( %s\n)\ncrx=$?; kill $crw 2> /dev/null; "+
		"exit $crx\n",
		int(wait.Seconds()), cmd)
}
