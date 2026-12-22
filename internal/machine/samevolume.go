package machine

// Whether two directories draw on one pool of space decides what a writer to one
// leaves the other: the code cache's budget and a backup's room. They are ONE
// VOLUME when any reading says so: the same st_dev; the same nonzero f_fsid
// (overlay and bind mounts); or, on two filesystems with blocks, the same bytes
// available at one instant, within the coarser block size ([sameSpaceLeft]): the
// one reading a pool's btrfs subvolumes and quota-less ZFS datasets share. The
// instant is read, not assumed: the first volume is read before and after the
// other, and the pair is apart only if it held still ([volumeReads]).
//
// UNCERTAIN IS SHARED: two wrongly read as apart let one tenant fill the disk, so
// a directory that cannot be read, or readings that never hold still, share.

// volumeReads is how many times a pair whose readings moved under them is read
// before it is judged shared: a volume that changes between every pair of
// statfs calls three times running has an identity that cannot be read.
const volumeReads = 3

// SameVolume reports whether two directories draw on one pool of space, a pair
// that cannot be told apart included. One held to a quota is on its filesystem's
// volume here, though a reading lists it as one of its own ([filed.has]).
func SameVolume(a, b string) bool { return sameVolumeBy(StatVolume, a, b) }

// sameVolumeBy is [SameVolume] over a reading of a directory's volume —
// [StatVolume] in production, a fake in a test.
func sameVolumeBy(read func(dir string) (VolumeStat, error), a, b string) bool {
	for range volumeReads {
		before, errA := read(a)
		other, errB := read(b)
		after, errC := read(a)
		if errA != nil || errB != nil || errC != nil {
			return true
		}
		switch {
		case before.Dev == other.Dev:
			return true
		case before.FSID != [2]int32{} && before.FSID == other.FSID:
			return true
		case before.Blocks == 0 || other.Blocks == 0:
			// A FILESYSTEM OF NO BLOCKS (proc, sysfs) holds no space, so the
			// space left cannot make the pair one: apart, asked before the
			// instant, or a busy first volume would use up the reads and be
			// judged to share with procfs.
			return false
		case before.Available != after.Available:
			// THE FIRST VOLUME MOVED while the other was read: not one
			// instant, so read again. To the byte: one filesystem, one block.
			continue
		}
		return sameSpaceLeft(before, other)
	}
	return true
}

// sameSpaceLeft reports whether two readings of the space left are one pool's
// at one instant: within the COARSER of their two blocks, since each rounds the
// pool's space down to its own (a ZFS dataset's recordsize, so datasets at 16 KiB
// and 128 KiB read one pool up to 128 KiB apart). Two filesystems that close are
// read as one, the safe direction. A zero block compares to the byte.
func sameSpaceLeft(a, b VolumeStat) bool {
	diff := a.Available - b.Available
	if diff < 0 {
		diff = -diff
	}
	return diff < max(a.Block, b.Block, 1)
}
