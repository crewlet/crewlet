package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A TREE HOLDS ITS OWN REGULAR FILES AND NO MORE: a path that is one file is its
// size, what a link points at is somebody else's, and a path nobody has made yet
// holds nothing, since a node sizes itself before it has written anything.
//
// Mutations: stat what a link names, and the file outside counts; answer a missing
// path with an error, and a node's first start is one it cannot measure.
func TestATreeHoldsItsOwnFilesAndNoMore(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tree := filepath.Join(dir, "tree")
	if err := os.MkdirAll(filepath.Join(tree, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, size := range map[string]int{"outside": 4000, "tree/a": 1, "tree/sub/b": 20} {
		if err := os.WriteFile(filepath.Join(dir, name), make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, to := range map[string]string{"tree/file": "outside", "tree/dir": "."} {
		if err := os.Symlink(filepath.Join(dir, to), filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]int64{"tree": 21, "tree/sub/b": 20, "tree/not/made/yet": 0} {
		if got, err := TreeBytes(filepath.Join(dir, path)); err != nil || got != want {
			t.Errorf("%s holds %d bytes (%v), want %d", path, got, err, want)
		}
	}
}

// A DIRECTORY NOT MADE YET IS ON THE FILESYSTEM IT WILL BE MADE ON: one compared
// before it exists (the snapshots before the first one) is read at its nearest
// existing ancestor, never as unreadable.
//
// Mutation: drop the ancestor walk, and the directory not made yet is an error.
func TestAVolumeNotMadeYetIsItsAncestors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	parent, err := statVolume(dir)
	if err != nil {
		t.Fatalf("statVolume(%s): %v", dir, err)
	}
	child, err := statVolume(filepath.Join(dir, "not", "made", "yet"))
	if err != nil {
		t.Fatalf("a directory not made yet could not be read: %v", err)
	}
	if child.dev != parent.dev || child.fsid != parent.fsid {
		t.Fatalf("a directory not made yet reads as %+v, its parent as %+v", child, parent)
	}
	if _, err := VolumeFree(filepath.Join(dir, "not", "made", "yet")); err != nil {
		t.Errorf("what a directory not made yet will have free could not be read: %v", err)
	}
}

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
	disk := volumeStat{dev: 1, fsid: [2]int32{7, 1}, blocks: 1000, bsize: 4 * kib, avail: 500 << 20}
	// ONE ZFS POOL WITH 500 MiB AND 100 KiB FREE, read through two datasets:
	// each rounds the pool's space down to its own recordsize.
	pool := 500<<20 + 100*kib
	firstDataset := volumeStat{dev: 1, fsid: [2]int32{7, 1}, blocks: 1000, bsize: 128 * kib,
		avail: pool / (128 * kib) * (128 * kib)}
	otherDataset := volumeStat{dev: 2, fsid: [2]int32{8, 2}, blocks: 64000, bsize: 16 * kib,
		avail: pool / (16 * kib) * (16 * kib)}
	for _, tc := range []struct {
		name   string
		first  []volumeStat // its successive readings; the last repeats
		other  volumeStat
		failed bool
		same   bool
	}{
		{"one filesystem", []volumeStat{disk}, disk, false, true},
		{"one filesystem id on two devices",
			[]volumeStat{disk}, volumeStat{dev: 2, fsid: disk.fsid, blocks: 9, avail: 3}, false, true},
		// A btrfs subvolume masks its root into its filesystem id, and a ZFS
		// dataset counts only what it refers to in its blocks; the space left
		// is the reading both share with their pool.
		{"two subvolumes of one pool",
			[]volumeStat{disk}, volumeStat{dev: 2, fsid: [2]int32{8, 2}, blocks: 1200, bsize: 4 * kib,
				avail: disk.avail},
			false, true},
		{"two datasets of one pool with different block sizes",
			[]volumeStat{firstDataset}, otherDataset, false, true},
		{"two filesystems", []volumeStat{disk},
			volumeStat{dev: 2, fsid: [2]int32{8, 2}, blocks: 1000, bsize: 4 * kib, avail: 300 << 20},
			false, false},
		{"two filesystems a block apart",
			[]volumeStat{disk}, volumeStat{dev: 2, fsid: [2]int32{8, 2}, blocks: 1000, bsize: 4 * kib,
				avail: disk.avail - 4*kib},
			false, false},
		{"two filesystems giving no filesystem id", []volumeStat{{dev: 1, blocks: 1000, avail: 5}},
			volumeStat{dev: 2, blocks: 1000, avail: 6}, false, false},
		{"a filesystem of no blocks beside another of none", []volumeStat{{dev: 1, fsid: [2]int32{1, 1}}},
			volumeStat{dev: 2, fsid: [2]int32{2, 2}}, false, false},
		{"a first volume that moved once, then held still",
			[]volumeStat{disk, {dev: 1, fsid: disk.fsid, blocks: 1000, avail: 400 << 20}},
			volumeStat{dev: 2, fsid: [2]int32{8, 2}, blocks: 1000, avail: 300 << 20}, false, false},
		{"a first volume that never holds still", nil,
			volumeStat{dev: 2, fsid: [2]int32{8, 2}, blocks: 1000, avail: 300 << 20}, false, true},
		// PROCFS BESIDE A BUSY DISK: no instant is needed, since no reading of
		// space makes a filesystem of no blocks one with anything.
		{"a first volume that never holds still beside a filesystem of no blocks", nil,
			volumeStat{dev: 2, fsid: [2]int32{2, 2}}, false, false},
		{"a directory that cannot be read", []volumeStat{disk}, volumeStat{}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reads := 0
			read := func(dir string) (volumeStat, error) {
				if dir == "other" {
					if tc.failed {
						return volumeStat{}, errors.New("permission denied")
					}
					return tc.other, nil
				}
				reads++
				if tc.first == nil {
					// EVERY READING DIFFERENT: a volume written to between
					// every pair of calls.
					return volumeStat{dev: 1, fsid: disk.fsid, blocks: 1000, avail: int64(reads)}, nil
				}
				return tc.first[min(reads-1, len(tc.first)-1)], nil
			}
			if got := sameVolumeBy(read, "first", "other"); got != tc.same {
				t.Fatalf("sameVolumeBy = %t, want %t", got, tc.same)
			}
		})
	}
}
