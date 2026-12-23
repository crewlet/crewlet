---
paths:
  - "{.goreleaser.yaml,Dockerfile,.dockerignore,Makefile,RELEASING.md,.github/release.yml}"
  - ".github/workflows/{release,release-commit,release-check,main-image,docs-publish}.yml"
  - "scripts/{release-commit,check-release-tag,check-release-build}.sh"
  - "internal/version/**"
  - "internal/store/{turso,platform}.go"
  - ".claude/worktrees/*/{.goreleaser.yaml,Dockerfile,.dockerignore,Makefile,RELEASING.md,.github/release.yml}"
  - ".claude/worktrees/*/.github/workflows/{release,release-commit,release-check,main-image,docs-publish}.yml"
  - ".claude/worktrees/*/scripts/{release-commit,check-release-tag,check-release-build}.sh"
  - ".claude/worktrees/*/internal/version/**"
  - ".claude/worktrees/*/internal/store/{turso,platform}.go"
---

# Build and Release
## The build
- **`CGO_ENABLED=0`** (`CLAUDE.md`, "Tech Stack") makes cross-compiling a plain `GOOS`/`GOARCH` loop over the four platforms the store driver has a database engine for. It does NOT make the linux artifact static; see Turso
- **Turso** is the only driver, so use what it has. It needs no cgo, but its engine is a ~20 MB native library embedded in the driver and extracted at runtime into a shared per-user cache; `internal/store/turso.go` prepares it under a lock, because upstream writes it non-atomically and panics on what a concurrent reader sees. The library:
  - bounds the release matrix to linux and darwin on amd64 and arm64, no Windows; `internal/store/platform.go` makes any other build a compile error, android's and ios's included, and `TestTheReleaseMatrixIsTheDriversMatrix` holds the Makefile's `CROSS_TARGETS`, `.goreleaser.yaml`'s builds and its notices hook's `-targets` to the platforms the store builds for
  - links the linux binary dynamically against glibc, so it does not run on musl or `scratch`. Do NOT "fix" that with `-extldflags -static`: a static program cannot `dlopen`, so that build segfaults on its first query (ci.yml's `cross` job asserts the artifact stays dynamic). `-tags musl` picks the embedded `.so`, not the binary's linkage, so it gives no Alpine build either

- **Dictation's recognizer is a native library the binary does NOT embed**: sherpa-onnx's official shared-library archive per platform, pinned in `internal/speech/native.go` (URL, size, SHA-256 and its members'), fetched into `internal/nativelib`'s cache like Turso's is extracted there. The Dockerfile's `speech` stage runs the target's own `crewlet speech prepare` and bakes the library and the model beside the binary. A bump changes the four pins, `SherpaVersion` and the notices under `internal/speech/third_party/` together

- **The note helper a box runs is built beside the engine, never committed**: goreleaser's before hook runs `scripts/notehelper` (`internal/notehelper/helperbuild`'s recipe) for linux and darwin on amd64 and arm64, stamped with its source digest and the tag, and writes the digest to `build/notehelper.digest`, which the engine's second `-X` reads (`helpersource`); every archive carries both linux builds beside the binary (a container's or a pod's box is Linux of its own arch), a darwin archive its own arch's darwin build too (a `direct` box is the engine's host), and the image the linux builds under `/usr/local/share/crewlet/`. The executor looks only in `CREWLET_NOTE_HELPER_DIR` while it is set, else beside its executable, then there; an install missing them refuses every executor launch, and `scripts/notices` covers the helper's modules

## Releases
Signed binaries and a container image from a `v*` tag, built ONCE: goreleaser builds every binary (`.goreleaser.yaml`), and every engine image is the `Dockerfile` over the repository root after goreleaser ran, copying its binary from `dist/` (`.dockerignore` admits only what it copies).
- **The tag is the version** (`CLAUDE.md`): goreleaser refuses a tag that is not semver; a snapshot (`main`'s image, every rehearsal) is stamped `main-` plus twelve hex digits of the commit, and a binary built any other way reports its module build info
- **A tag names a release commit** (`release-commit.yml`, `scripts/release-commit.sh`): B, the dashboard build on a `main` commit, merged with R, which restores that commit's tree, as a merge commit; `release.yml` refuses any other tag (`scripts/check-release-tag.sh`) and one whose build B's parent does not reproduce on the Node B names (`scripts/check-release-build.sh`)
- **Pushing the tag publishes the release** (`release.yml`): four targets, keyless Sigstore signatures on the checksums and the image, SLSA build provenance on every archive and the image, the image on GHCR as `v<version>`, and a GitHub Release whose notes are generated from the merged pull request titles. A pre-release gets neither "Latest" nor the `latest` image tag. A tag must be on `main`. Two consecutive releases run side by side and upgrade in place (`RELEASING.md`, "Versions and compatibility")
- **`main` gets an image, not a release**: `.github/workflows/main-image.yml` rebuilds `ghcr.io/crewlet/crewlet:main` on every push to `main` with `goreleaser build --snapshot` and the same `Dockerfile`. Nothing builds it before a merge, so read its run on `main` after one (`RELEASING.md`, "Images from main")
- **Nothing is public until the image is scanned**: `release.yml` and `main-image.yml` push the image by digest, scan each platform's digest with no fixable HIGH or CRITICAL vulnerability accepted, and only then sign and tag it; a release stays a draft until then, and its image gets no tag until the registry lists its signature and provenance and the commands a user verifies them with pass (`internal/publishgate`). `release-check.yml` builds and scans the snapshot on every pull request touching the release surface (`RELEASING.md`, "The image scan"). There is no ignore file
- **The image holds no setuid or setgid file**: the `Dockerfile` strips the bits and its last `RUN` fails a build that keeps one. The engine's user runs configured shell commands, so a setuid binary would be a path to root
- **The release surface is barely asserted; read it when you touch it**: the race suite holds its targets (above), `release-check.yml`'s snapshot (`goreleaser check`, the build, the binary's version, both images and their scan) catches some of it, `internal/publishgate` runs the image's signature check and tagging against stand-ins, and CodeQL reads the workflows; `release.yml`'s publishing steps, `.github/release.yml`, `.github/dependabot.yml` and `docs-publish.yml`'s `workflow_run` name are first exercised by a tag (`RELEASING.md`, "What CI already guards")
