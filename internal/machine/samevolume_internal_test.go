package machine

import (
	"errors"
	"testing"
)

// TWO DIRECTORIES ARE ONE VOLUME WHEN THEY DRAW ON ONE POOL OF SPACE, which a
// device id alone does not say: a btrfs subvolume or quota-less ZFS dataset
// has its own. So a shared device id, filesystem id or space left each says
// "one", the space only once the first's reading held still across the
// other's, and anything uncertain reads as one. The space is compared within
// the COARSER OF THE TWO BLOCK SIZES, as each ZFS dataset rounds the pool's
// space down to its recordsize. A FILESYSTEM OF NO BLOCKS (procfs) IS APART AT
// ONCE, before any wait, lest a busy volume be judged one with /proc.
//
// Mutation: device ids alone reddens the pooled rows; space compared to the
// byte, the row of two block sizes; asking whether the first volume moved
// before whether either has blocks, the row of procfs beside a busy disk.
func TestTwoDirectoriesOnOnePoolAreOneVolume(t *testing.T) {
	t.Parallel()
	const kib = int64(1) << 10
	disk := VolumeStat{Dev: 1, FSID: [2]int32{7, 1}, Blocks: 1000, Block: 4 * kib, Available: 500 << 20}
	// ONE ZFS POOL WITH 500 MiB AND 100 KiB FREE, read through two datasets:
	// each rounds the pool's space down to its own recordsize.
	pool := 500<<20 + 100*kib
	firstDataset := VolumeStat{Dev: 1, FSID: [2]int32{7, 1}, Blocks: 1000, Block: 128 * kib,
		Available: pool / (128 * kib) * (128 * kib)}
	otherDataset := VolumeStat{Dev: 2, FSID: [2]int32{8, 2}, Blocks: 64000, Block: 16 * kib,
		Available: pool / (16 * kib) * (16 * kib)}
	for _, tc := range []struct {
		name   string
		first  []VolumeStat // its successive readings; the last repeats
		other  VolumeStat
		failed bool
		same   bool
	}{
		{"one filesystem", []VolumeStat{disk}, disk, false, true},
		{"one filesystem id on two devices",
			[]VolumeStat{disk}, VolumeStat{Dev: 2, FSID: disk.FSID, Blocks: 9, Available: 3}, false, true},
		// A btrfs subvolume masks its root into its filesystem id, and a ZFS
		// dataset counts only what it refers to in its blocks; the space left
		// is the reading both share with their pool.
		{"two subvolumes of one pool",
			[]VolumeStat{disk}, VolumeStat{Dev: 2, FSID: [2]int32{8, 2}, Blocks: 1200, Block: 4 * kib,
				Available: disk.Available},
			false, true},
		{"two datasets of one pool with different block sizes",
			[]VolumeStat{firstDataset}, otherDataset, false, true},
		{"two filesystems", []VolumeStat{disk},
			VolumeStat{Dev: 2, FSID: [2]int32{8, 2}, Blocks: 1000, Block: 4 * kib, Available: 300 << 20},
			false, false},
		{"two filesystems a block apart",
			[]VolumeStat{disk}, VolumeStat{Dev: 2, FSID: [2]int32{8, 2}, Blocks: 1000, Block: 4 * kib,
				Available: disk.Available - 4*kib},
			false, false},
		{"two filesystems giving no filesystem id", []VolumeStat{{Dev: 1, Blocks: 1000, Available: 5}},
			VolumeStat{Dev: 2, Blocks: 1000, Available: 6}, false, false},
		{"a filesystem of no blocks beside another of none", []VolumeStat{{Dev: 1, FSID: [2]int32{1, 1}}},
			VolumeStat{Dev: 2, FSID: [2]int32{2, 2}}, false, false},
		{"a first volume that moved once, then held still",
			[]VolumeStat{disk, {Dev: 1, FSID: disk.FSID, Blocks: 1000, Available: 400 << 20}},
			VolumeStat{Dev: 2, FSID: [2]int32{8, 2}, Blocks: 1000, Available: 300 << 20}, false, false},
		{"a first volume that never holds still", nil,
			VolumeStat{Dev: 2, FSID: [2]int32{8, 2}, Blocks: 1000, Available: 300 << 20}, false, true},
		// PROCFS BESIDE A BUSY DISK: no instant is needed, since no reading of
		// space makes a filesystem of no blocks one with anything.
		{"a first volume that never holds still beside a filesystem of no blocks", nil,
			VolumeStat{Dev: 2, FSID: [2]int32{2, 2}}, false, false},
		{"a directory that cannot be read", []VolumeStat{disk}, VolumeStat{}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := 0
			read := func(dir string) (VolumeStat, error) {
				if dir == "other" {
					if tc.failed {
						return VolumeStat{}, errors.New("permission denied")
					}
					return tc.other, nil
				}
				reads++
				if tc.first == nil {
					// EVERY READING DIFFERENT: a volume written to between
					// every pair of calls.
					return VolumeStat{Dev: 1, FSID: disk.FSID, Blocks: 1000, Available: int64(reads)}, nil
				}
				return tc.first[min(reads-1, len(tc.first)-1)], nil
			}
			if got := sameVolumeBy(read, "first", "other"); got != tc.same {
				t.Fatalf("sameVolumeBy = %t, want %t", got, tc.same)
			}
		})
	}
}
