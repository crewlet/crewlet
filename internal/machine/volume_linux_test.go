package machine

import (
	"testing"

	"golang.org/x/sys/unix"
)

// A VOLUME'S SPACE IS COUNTED IN ITS OWN BLOCKS, f_frsize, never in the size it
// likes to be read in: a folder of a Mac shared into a Linux container says
// 4 KiB and 1 MiB, and read by the second its free space is 256 times what
// is there.
//
// Mutation: take f_bsize, and every ceiling, gate and alarm on such a volume
// is judged on space it does not have.
func TestAVolumesSpaceIsCountedInItsOwnBlocks(t *testing.T) {
	t.Parallel()
	if got := blockOf(&unix.Statfs_t{Bsize: 1 << 20, Frsize: 4096}); got != 4096 {
		t.Errorf("a volume of 4 KiB blocks read 1 MiB at a time counts its space in %d", got)
	}
	if got := blockOf(&unix.Statfs_t{Bsize: 4096}); got != 4096 {
		t.Errorf("a volume that names its block once counts its space in %d", got)
	}
}
