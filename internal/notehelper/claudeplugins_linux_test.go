package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A LIST ON A DISK MOUNTED INTO THE HOME IS NOT WRITTEN: another box may have it too, whose
// record knows nothing of this one's. Told by the disk, since no path says so: here the home
// is /dev, and the list lies in the memory file system every Linux mounts below it.
//
// Mutation, red: go by the path alone.
func TestAListOnADiskMountedIntoTheHomeIsNotWritten(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("/dev/shm", "crewlet-plugins-") //nolint:usetesting // on this disk, where t.TempDir is not
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if one, err := sameDisk("/dev", dir); err != nil || one {
		t.Fatalf("/dev/shm is on /dev's own disk (%v), so this shows nothing", err)
	}
	rc := &launchRepoConfig{TrustAdded: filepath.Join(t.TempDir(), "added.json")}
	err = rc.listIn("/dev", dir, map[string]ownMarket{"team": {folder: t.TempDir()}}, &claudeAdded{})
	if err == nil || !strings.Contains(err.Error(), "another disk") {
		t.Errorf("the list is taken for the home's: %v", err)
	}
	if held, err := os.ReadDir(dir); err != nil || len(held) != 0 {
		t.Errorf("the disk was written to: %v %v", held, err)
	}
}
