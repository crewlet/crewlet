package repoconfig_test

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/repoconfig"
)

// BenchmarkWalkAndDigest is what one start pays to check a trust: the box's
// [repoconfig.Walk] of a checkout on disk, then its [repoconfig.Digest], for a
// config of n files holding [repoconfig.MaxBytes] between them (the most a
// config of n files may cost) and n files of 1 KiB (the per-file cost alone).
// [repoconfig.MaxFiles] and MaxBytes are set from it; run it with
// `-run '^$' -bench WalkAndDigest -benchtime 5x`.
func BenchmarkWalkAndDigest(b *testing.B) {
	for _, n := range []int{1 << 10, 4 << 10, 16 << 10} {
		for _, size := range []int64{repoconfig.MaxBytes / int64(n), 1 << 10} {
			b.Run(fmt.Sprintf("%d files of %d bytes", n, size), func(b *testing.B) {
				benchmarkWalk(b, n, size)
			})
		}
	}
	b.Run(fmt.Sprintf("one file of %d bytes", repoconfig.MaxBytes), func(b *testing.B) {
		benchmarkWalk(b, 1, repoconfig.MaxBytes)
	})
}

// benchmarkWalk lays out n files of size bytes as skills of 64 files each under
// .agents, and walks and digests them.
func benchmarkWalk(b *testing.B, n int, size int64) {
	dir := b.TempDir()
	data := make([]byte, size)
	for i := range n {
		p := filepath.Join(dir, ".agents", "skills", fmt.Sprintf("s%04d", i/64), fmt.Sprintf("f%02d.md", i%64))
		if i%64 == 0 {
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				b.Fatal(err)
			}
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			b.Fatal(err)
		}
	}
	fsys := os.DirFS(dir).(fs.ReadLinkFS)
	for b.Loop() {
		files, err := repoconfig.Walk(fsys, repoconfig.AntigravityCLI)
		if err != nil {
			b.Fatal(err)
		}
		if _, err := repoconfig.Digest(repoconfig.AntigravityCLI, files); err != nil {
			b.Fatal(err)
		}
	}
}
