# Releasing

Maintainer runbook for publishing Crewlet. A release is a pull request that
[`.github/workflows/release-commit.yml`](.github/workflows/release-commit.yml)
prepares and a `v*` tag on its first commit;
[`.github/workflows/release.yml`](.github/workflows/release.yml) does the rest
once the tag is pushed, driving [goreleaser](https://goreleaser.com) from
[`.goreleaser.yaml`](.goreleaser.yaml). The image of `main`, rebuilt on every
push to `main` by
[`.github/workflows/main-image.yml`](.github/workflows/main-image.yml), is not
a release ([Images from main](#images-from-main)).

Nothing here is needed to *use* Crewlet; it is for people with commit rights,
so it lives beside [CONTRIBUTING.md](CONTRIBUTING.md) rather than in `docs/`.

---

## How a release flows

```mermaid
flowchart TD
    C["<b>release-commit.yml</b><br/>B: the dashboard build on a main commit<br/>R: B's build removed again"] --> M
    M["<b>merge the release pull request</b><br/>as a merge commit"] --> T
    T["<b>git push origin v0.2.0</b><br/>the tag on B"] --> D
    D["<b>hold the tag to its dashboard build</b><br/>B and R as release-commit.yml makes them<br/>on main, the build what B's parent builds"] --> H
    H["<b>hold the tag to its issue report catalogue</b><br/>frozen in the tree"] --> G
    G["<b>goreleaser release</b><br/>4 targets, CGO_ENABLED=0, the tag stamped in<br/>archives, checksums, keyless cosign signature<br/>the GitHub Release, as a draft"] --> V
    V["<b>run the binary</b><br/>it must report the tag"] --> I
    I["<b>image</b><br/>the Dockerfile over goreleaser's dist/<br/>linux/amd64 + linux/arm64, pushed by digest, no tag<br/>then provenance for every archive, verified as a user would"] --> Q
    Q["<b>scan</b><br/>each platform's digest held to the image scan"] --> S
    S["<b>sign and attest the image</b><br/>keyless, by the digest scanned<br/>both listed by the registry, both verified as a user would"] --> P
    P["<b>tag the image</b><br/>latest only on a stable tag"] --> R
    R["<b>publish the Release</b><br/>the draft goes public"]
```

Pushing the tag publishes the release. The **GitHub Release is created
automatically**; never open the *Draft a new release* form. goreleaser titles
it from the version, has GitHub generate the body from the pull requests merged
since the previous tag, and attaches every archive, the checksum file and its
signature. It stays a draft, seen by maintainers alone, until the image is
scanned, signed and tagged; the last step publishes it.

**The tag is the version.** Nothing in the tree records one, so there is no
version bump. goreleaser refuses a tag that is not semver, and stamps the tag,
`v` included, into
`internal/version.value` at link time, so `crewlet version` from the release,
`go install …@v0.2.0`, the image tag `v0.2.0` and the Go module version read
the same string. A binary built any other way (`go install`, a local
`go build`) reports its module build info instead.

A well-formed but wrong number (one that skips a version, say) is caught by
nothing but you: read the tag before pushing it, and if it is wrong, delete it
and re-tag, which takes an admin ([If a release goes
wrong](#if-a-release-goes-wrong)).

---

## One-time setup

### Nothing, and that is the point

There is **no credential to provision**. The workflow authenticates with the
run's own short-lived identity:

| What | How |
|---|---|
| Creating the GitHub Release | `GITHUB_TOKEN`, `contents: write` |
| Pushing to `ghcr.io/crewlet/crewlet` | the same token, `packages: write` |
| Signing the checksums and the image | an OIDC token, `id-token: write` — cosign mints a short-lived certificate from it |

No API token, stored key, `~/.docker/config.json` or cosign private key: a
compromised workflow has nothing long-lived to steal.

Check once, in **Settings → Actions → General**, that the default workflow
token may write packages, or the image push fails at the end of an otherwise
complete release. The first push to `main` after `main-image.yml` lands, which
uses the same token, is usually where a missing permission shows first.

Once the package exists, check in **Package settings** for
`ghcr.io/crewlet/crewlet` that its visibility is **public** (GHCR makes a
workflow-created package private, so nobody without a token can pull it) and
that **Manage Actions access** gives this repository the **Admin** role: the
release needs write access to push, and `main-image.yml` needs Admin to delete
the images `main` no longer names, which fails with a 403 under less.

Releasing from a workstation is not supported: it skips the signature and
provenance the OIDC identity carries and produces binaries nobody checksummed.

---

## Cutting a release

1. **Pick the version.** [Semantic versioning](https://semver.org/): the
   **minor** number moves for features, the **patch** number for fixes. A
   pre-release (`v0.3.0-rc.1`) is released the same way and takes neither
   "Latest" on GitHub nor the `latest` image tag, so an operator who pinned
   nothing never receives one. Releases are numbered `v0.x` for now: the
   major number stays `0` until the project decides the engine's surfaces are
   stable, which is its own decision and its own release.

   **Tag the next version**, after the newest release:
   `git tag --list 'v*' --sort=-v:refname | head -1` prints it. A tag is `v`
   plus a SemVer version without build metadata (the tag is also the image's,
   which cannot hold `+`); goreleaser refuses one that is not semver, and
   nothing refuses a skipped number, so read the tag before pushing it.

   While the major number is `0`, a **break in a surface an earlier tag
   shipped** moves the minor too, and merits a paragraph in `release.header`
   (see [Release notes](#release-notes)), since a title cannot tell an operator
   what to change. A change to a surface **no tag has shipped** is not a break
   and needs no paragraph, no `!` and no `BREAKING CHANGE:` footer. Settle which
   it is by whether the previous tag carried the path:
   `git log <previous tag>..HEAD -- <path>`.
   [CONTRIBUTING.md](CONTRIBUTING.md#nothing-is-released-until-a-tag-ships-it)
   has the contributors' rule.

   The first tag that carries Go code is also the first that owes an **upgrade
   in place**. Until then nothing an older unreleased build wrote is read or
   migrated, and none of its peers joins a fleet beside a newer one. From that
   tag on, the next release must read what the tag wrote and run beside it in
   one fleet; a change breaking either is a break in a shipped surface. The
   forward mechanisms that allow it are listed in
   [CONTRIBUTING.md](CONTRIBUTING.md#nothing-is-released-until-a-tag-ships-it).
   One is the operator's to plan for: a data node of the older build refuses a
   newer node's request, write or read, that sets a field its build does not
   declare, so a release that adds a field to a routed request is rolled out to
   the data nodes first. That order has its own cost: once a newer data node
   holds a newer field set, a not-yet-upgraded node is refused the answers it
   would carry into another request (a publish keeping a version's files, a
   view save and the views listed to make one, a catalogue sent back whole)
   until it is upgraded too. What is owed is owed to a TAG: an unreleased build
   between two tags is owed nothing.

2. **Skim the merged pull requests** since the previous tag; they *are* the
   release notes. GitHub assembles the body from their titles at release time,
   so edit a title that reads as a commit log on the pull request *before* you
   tag.

3. **Run the checks CI runs:**

   ```bash
   make check
   ```

   Run that target, not its commands: a bare `go test ./...` runs the
   cluster-forming packages beside everything else and bypasses
   `internal/skipgate`, and `gofmt -l .` reads every nested checkout under
   `.claude/worktrees/` as this tree. [CONTRIBUTING.md](CONTRIBUTING.md) says
   what `make check` runs.

   Then ask whether the git the image builds is still upstream's newest of its
   series, which `make check` cannot answer because it reads no network:

   ```bash
   scripts/git-pin-check.sh
   ```

   Exit 0 is current. Exit 1 prints each pin that is behind, with the two lines
   of the bump and its pull request's title (the weekly issue
   `git pin behind upstream` says it too); a pin behind a security patch of its series is a
   release to hold (see [What ships in a
   release](#what-ships-in-a-release)). Exit 2 could not tell (kernel.org
   unreachable, a signature that does not verify) and is never a pass.

4. **Rehearse the release itself** if anything about the release surface
   changed (see below). It is cheap and offline; do it whenever unsure.

5. **Freeze the issue report catalogue this tag publishes**, and merge the file:

   ```bash
   go run ./cmd/crewlet schema issue-report-catalogue \
     -o "schema/issue-report-history/$(jq -r .schema schema/issue-report-catalogue.json).json"
   ```

   A release keeps sending reports of this shape after the code moves on, so the
   relay needs this copy ([ADR-0101](adr/0101-an-engine-reports-its-own-defects-as-typed-records-a-relay-files.md)),
   and `TestAPublishedClassShapeIsImmutable` holds the catalogue to it from now on.
   The relay takes the same file before the tag is pushed. The build job refuses
   a tag whose export differs from it. Nothing changed since an earlier tag at the
   same schema leaves the file as it is.

6. **Merge to `main`, then cut the release commit.** A tag's commit carries
   the dashboard build that `go install …@v0.2.0` embeds, in a commit of its
   own, since `main` commits none. Run **Actions → release-commit** on
   `main` with the version. It releases the `main` commit it runs at, builds
   the dashboard and pushes the branch `release/v0.2.0` with two commits on
   that commit: B adds the build and names the Node that made it, R removes it
   again (`scripts/release-commit.sh` says why both).

   To cut the same version again, delete the branch an earlier cut left first
   (`git push --delete origin release/v0.2.0`): the run overwrites none.

7. **Open the branch's pull request and merge it as a merge commit.** Open it
   yourself, with the `gh pr create` line the run's summary prints: a push by
   the workflow's own token starts no run, and your pull request runs
   `ci.yml`. It carries the `release` label, which keeps it out of the release
   notes (`.github/release.yml`). Its diff is empty; its commits are B and R.
   A merge commit keeps B in `main`'s history and `main`'s tree as it was; a
   squash or a rebase would not.

8. **Tag B and push the tag.** B is reached from the pull request's merge
   commit, whose second parent is R, so it is there whether or not the merge
   deleted the branch:

   ```bash
   git fetch origin main
   git tag v0.2.0 '<merge commit>^2^'
   git push origin v0.2.0
   ```

   A tag ruleset on `v*` lets only an organization or repository admin create,
   move or delete a release tag.

   Delete `release/v0.2.0` if the merge did not.

   The run refuses a tag on any other commit
   (`scripts/check-release-tag.sh`): one `main` has not merged, one built on a
   commit `main` never stood at (inside a pull request), and one whose R is
   missing or does not restore its parent's tree. It then rebuilds B's parent
   on the Node B names and refuses a build that differs by a byte
   (`scripts/check-release-build.sh`). So a tag on a plain `main` commit
   publishes nothing.

9. **Watch the run.** When green, the Release is public with the archives,
   checksums and signature, `ghcr.io/crewlet/crewlet:v0.2.0` is pullable, and
   both carry build provenance the run has already verified; nothing is
   published by hand.

---

## Rehearsing a release

The whole pipeline runs in **snapshot mode** without a tag and without
touching GitHub:

```bash
make snapshot   # goreleaser check
                # goreleaser release --snapshot --clean --skip=sign
                # one docker buildx build per platform, the repository as context
```

`check` runs first so a config error reads as one. **`--skip=sign` is not optional**: `--snapshot` does
not skip signing, so without it the rehearsal runs `cosign sign-blob --yes` and
tries to mint a real Sigstore certificate from a machine with no OIDC token.

It builds all four targets, the archives and the checksums with goreleaser,
then one image per platform into the local Docker, `crewlet:snapshot-amd64`
and `crewlet:snapshot-arm64`, from the `Dockerfile`, which copies goreleaser's
linux binaries out of `dist/`. The snapshot's version is `main-` and twelve
hex digits of the commit, as `main`'s image is. `make image` builds one image,
for this machine's architecture, as `crewlet:dev`.

Building the `linux/arm64` image on an amd64 machine needs binfmt registered
(`docker run --privileged --rm tonistiigi/binfmt --install all`), or the arm64
leg fails inside `apt-get` with an exit code and no explanation.

CI runs the snapshot, `release-check.yml`, on demand (**Actions → release check → Run workflow**) and
on any pull request touching `.goreleaser.yaml`, `Dockerfile`, `.dockerignore`,
`go.mod`, `internal/version/**`, `scripts/notices/**`, `scripts/notehelper/**`,
the git pin or its recipe (`scripts/git-pin.env`, `scripts/git.sh`), the scripts
that make and check a release's commit (`scripts/release-commit.sh`,
`scripts/check-release-tag.sh`, `scripts/check-release-build.sh`) or the
workflow, so the build never first runs on the tag that publishes. A second job
rehearses the release commit: it cuts one on the commit it runs at, lands and
tags it in its own checkout, and holds the tag to it and to a rebuild, as
`release.yml` does. Beyond
`make snapshot`, it runs the built binary, which must report the snapshot's
version, finds the note helpers' source digest in every engine and helper it
built, and holds both platforms' images to [the image scan](#the-image-scan).

No release job reads or saves a cache. A release downloads every module itself,
checked against `go.sum`, so what a tag signs is built from what `go.sum` pins
and from nothing an earlier workflow run left, and it compiles its four targets
cold (a few minutes, once per tag). The snapshot builds the same way, so it
fetches what the tag will.

---

## Images from main

`ghcr.io/crewlet/crewlet:main` is the engine image of `main`, from
[`.github/workflows/main-image.yml`](.github/workflows/main-image.yml). **It is
not a release**: no Release page, no notes, none of what a tag promises (see
[CONTRIBUTING.md](CONTRIBUTING.md#nothing-is-released-until-a-tag-ships-it)).
It is ONE tag, and it moves:

- **It sends engine issue reports**, for a company that opted in, like a release
  does ([ADR-0101](adr/0101-an-engine-reports-its-own-defects-as-typed-records-a-relay-files.md)),
  so `crewlet-operator`'s suites, which run this image, never start an engine with
  the setting on. Its workflow proves the build recorded the commit it stamps,
  since a report names it.
- **Every push to `main` rebuilds it** from the push's head commit and moves
  `main` to that build. Nothing else is pushed: no tag per commit, never
  `latest`, never a release's tag.
- **One run at a time, and it finishes.** All runs share one concurrency group
  without `cancel-in-progress`: a newer push waits for the run in progress and
  replaces one already waiting, so `main` keeps moving however close the pushes
  come, and the newest of them is built next.
- **The docs site follows it.** `docs-publish.yml` runs after each image and asks
  the site to rebuild when `/engine/next/` would change, so a docs change is live
  after its image, not after its merge. While the image is red (a scan finding,
  say), docs changes wait, and running `docs-publish.yml` by hand republishes the
  old image.
- **A commit that starts no run is never built.** Dependabot's bumps merge with
  `GITHUB_TOKEN`, and GitHub starts no workflow for a push that token made, so
  `main` keeps the last pushed commit's image until the next push.
- **Re-run only the newest run.** A re-run builds the commit it ran on and
  moves `main` to it, so re-running an older one moves `main` backwards until
  the next push, and it joins the concurrency group, replacing a newer run that
  waits there.

### What the binary reports

`crewlet version` in the image prints `main-` and the first twelve hex digits
of the commit, then Go's record of the whole commit:
`crewlet main-4e45c6b992a2 (4e45c6b992a2133639abebeec271236969b4ead4)`. The
commit is a build of `main`'s only identity. `main-` says where it came from and
has no leading `v`, so nothing (reader, version comparison, `latest` guard)
takes it for a release; twelve hex digits is Go's pseudo-version length and
never names two commits of this repository. The image's
`org.opencontainers.image.revision` label carries the whole commit too.

### How it is built

As a release's image is, from one build, in five steps:

1. **The binaries.** `goreleaser build --snapshot` builds every target with
   `.goreleaser.yaml`'s settings, stamped `main-` and the commit, and the
   linux/amd64 binary must report that version before anything is pushed: an
   unstamped build reports a module version, never `main-<commit>`, and that
   is the only symptom a stamp that applies to nothing has.
2. **The image.** `docker/build-push-action` builds the `Dockerfile` over
   goreleaser's `dist/` for linux/amd64 and linux/arm64 and pushes it by
   digest, with no tag.
3. **The scan.** A job per platform pulls the image by that digest and holds
   it to [the image scan](#the-image-scan). It holds no token that can push or
   sign: the scanner and its database are third-party code fetched as it runs.
4. **The signature**, keyless, by the digest the push reported, as the
   release's publish job signs a release's image. Then `main` moves to that
   digest.
5. **The cleanup.** Every image no tag names any more (the earlier images of
   `main`) is deleted once it is an hour old, with the signatures of the
   images deleted.

`main` moves only to an image that passed the scan and is signed, so a failed
or cancelled run leaves `main` where it was and its own untagged image for a
later cleanup. A failed run is red on `main`'s commit; a cancelled one was
waiting when a newer push replaced it.

### Verifying the image of main

```bash
cosign verify ghcr.io/crewlet/crewlet:main \
  --certificate-identity 'https://github.com/crewlet/crewlet/.github/workflows/main-image.yml@refs/heads/main' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The identity names `main-image.yml` on `main`, which no release image carries,
so a release never passes a check for `main`, nor the reverse. To bind the check to one commit, add
`--certificate-github-workflow-sha` with the commit's **full** hash (Fulcio
writes the run's base commit into the certificate). Use cosign
3, or cosign 2 with `--new-bundle-format`. The previous `main` image is deleted within the hour, so
never pin a digest of `main`; a deployment that must keep one build runs a release.

### What it costs

Each run compiles the four targets, builds the two-platform image once (arm64 under QEMU) and scans each platform's image in a job of its own. Cancelling a superseded run keeps a burst of merges to
one build. The package keeps `main`'s image and the releases:
each run deletes images no tag names once an hour old (the hour
covers an image mid-push, whose platform manifests upload
just before the index that tags them).

### Rehearsing it

The workflow runs only on a push to `main`. A pull request changing what the
image is built from runs `release-check.yml`'s snapshot, which builds the same
image the same way, checks the binary's version and scans both platforms'
images. A change to `main-image.yml` is first exercised on `main`: read its
run after the merge. Locally, `make image` builds the image for this machine
as `crewlet:dev`; push, scan, signature and cleanup run on `main` only.

---

## What CI already guards

[`ci.yml`](.github/workflows/ci.yml) runs the build, the race suite, the
end-to-end gates, a cross-compile of every release target and the linter on
every pull request. The race suite holds `.goreleaser.yaml`'s targets, its
notices hook's and the Makefile's `CROSS_TARGETS` to the platforms the store
builds for (`internal/store`'s `TestTheReleaseMatrixIsTheDriversMatrix`). The
rest of the release surface is guarded only by what the release pipeline does
when it runs:

- **`goreleaser check`** runs first in the snapshot, so a malformed or
  unknown field in `.goreleaser.yaml` is a config error, and `goreleaser
  release` refuses an invalid config before it builds.
- **The build job holds a tag to its frozen issue report catalogue**: it
  refuses a tag whose export differs from `schema/issue-report-history/<schema>.json`.
- **A tag is semver and names a release commit on `main`**: goreleaser refuses
  a tag that is not semver, and the first job a tag on any commit but one
  release-commit.yml makes, or whose dashboard build its source does not
  reproduce, before anything is built. `scripts/release-commit_test.sh` holds
  the scripts that make the commit and check it.
- **The release verifies the provenance it wrote**, with the
  `gh attestation verify` commands [Verifying a download](#verifying-a-download)
  gives: the build job for every archive, the publish job for the image.
- **No tag names a release's image until the registry shows it signed and
  attested.** cosign and `actions/attest` write to one list, and while the
  registry doesn't show that list yet, the attestation is written over the
  signature with both steps green. `cosign verify` doesn't notice, since it
  passes on the provenance too. So the publish job first finds both in one
  read of the list (`scripts/check-signed.sh`), then runs `cosign verify` and
  `gh attestation verify`, and only then tags the image. A lost signature ends
  the run red with the image public by its digest alone.
  `internal/publishgate` holds that order, and runs these steps' scripts with
  stand-ins for the registry.
- **`release-check.yml`'s snapshot builds everything** (four targets, archives,
  checksums, container images) on demand and on any pull request touching the
  release surface ([Rehearsing a release](#rehearsing-a-release)). A dependency
  needing cgo, a `Dockerfile` copying a path goreleaser no longer writes, or a
  `.dockerignore` that drops one fails there, not at tag time.
- **The image checks its own git** in the `Dockerfile`'s last git step, on
  both platforms, every build: its `git version` is the
  node pin's, `git-remote-https` links nothing the image lacks — GnuTLS's
  libcurl, and no OpenSSL of git's own — and reaches curl's connect on a
  loopback port, its checksums are block-sha1 (`git version
  --build-options`), it reads its system configuration from `/etc`, git's
  licence is there, and the source tarball beside it hashes to the pin's
  SHA-256. A stage that stopped building the pin, built another, dropped
  the recipe's choices, or linked a library the runtime stage does
  not install fails the snapshot on that pull request.
- **Every build runs the built binary** and compares its report with the
  version it was stamped with: the snapshot with goreleaser's
  `dist/metadata.json`, a release with its tag. That is the only symptom of a
  broken ldflags stamp: rename `internal/version.value`, move the package or
  change the module path and `-X` silently applies to nothing, and the binary
  falls back to its build info. The comparison is equality, never a sentinel
  (since Go 1.24 an unstamped build reports a tag-derived pseudo-version, so
  sniffing for `dev` passes it). Only the **snapshot** comparison catches an
  inapplicable stamp: a release builds at its tagged commit, where an
  unstamped binary's fallback version is the tag itself, so the release's
  check proves the binary names its tag, not that `-X` put it there. Keep the
  snapshot's paths covering `internal/version/**` for that reason.
- **A release's image runs the binaries its archives carry**, by
  construction: the build job builds the image from the `dist/` goreleaser
  archived, so there is no second build to compare.
- **The binary of `main` is checked before its image is pushed.** The amd64
  binary must report `main-<commit>` on every push to `main`, which catches an
  inapplicable stamp like the snapshot comparison. Then the image is pushed by
  its digest, scanned, signed and tagged.
- **No image is published with a fixable HIGH or CRITICAL vulnerability.**
  [The image scan](#the-image-scan) holds both platforms' images of every tag
  (by digest, before the publish job signs and tags it), of every push to
  `main` (before `main` moves) and of every pull request that runs the
  snapshot.
- **No image holds a setuid or setgid file.** The `Dockerfile` strips the
  bits from every file the packages install, and its last `RUN`, after every
  layer that adds files, fails the build on any file that still has one.

### What nothing guards — check these by hand

No actionlint, yamllint or schema validation exists in the tree (CodeQL reads
the workflows for security flaws, not for these), and GitHub accepts
each mistake below as valid configuration. Each fails **silently**
unless its bullet says otherwise (the pipeline stays green and stops
doing the thing, or does more), so read the file when you touch it:

- **`.github/release.yml` keeps its catch-all `*` category.** Without it an
  unlabelled pull request is omitted from the release body without warning, and
  nothing diffs that body against the merged pull requests. The
  notes are the release's only record.
- **`prerelease: auto`, and the `latest` image tag stays guarded on the release
  being stable** (`docker/metadata-action`'s `type=semver` adds `latest` only
  for a version with no pre-release part). Lose either and a release candidate becomes GitHub's "Latest" or
  answers `docker pull crewlet` for everyone who pinned nothing.
- **`release.draft: true`.** Lose it and the Release, its archives and
  checksums are public before the image is scanned, and stay public when the
  scan fails.
- **The `signs:` arguments match the cosign the build job installs.** The
  snapshot and `make snapshot` both pass `--skip=sign`, so the checksum
  signature is first exercised by the publishing tag. cosign 3 (from
  `sigstore/cosign-installer` v4) writes one `.sigstore.json` bundle and
  refuses the older `--output-signature`/`--output-certificate` pair without
  `--bundle`. A later cosign major arrives as a green
  Dependabot bump of the installer: read its release
  notes against `signs:` before merging, and update the verify
  commands here and in `docs/getting-started/installation.md`.
- **`changelog.use: github-native`.** Any other mode builds the body from commit
  subjects, not pull request titles, leaving `.github/release.yml` dead.
- **`release.yml` alone runs for a `v*` tag, and for nothing else.** Two
  workflows on one tag race to create its Release, and `docs-publish.yml`
  reads every successful `release` run as a published version, so `main`'s
  image is a workflow of its own, `main-image.yml`.
- **`main-image.yml` runs only on a push to `main`.** Its jobs hold
  `packages: write` and `id-token: write`, and the trigger list is the only
  guard (no job has an event condition), so a `pull_request`,
  `pull_request_target`, `workflow_run` or `workflow_dispatch` trigger would
  hand the registry and an OIDC signing identity to a run something other than
  a merge started. Its `if:` checks only the repository's name, which keeps a
  fork's `main` from running a job that holds the fork's token and could
  only fail.
- **Its runs keep ONE concurrency group, without `cancel-in-progress`.** Key the
  group per run or commit and two runs push side by side, the older able
  to land last and move `main` backwards. Cancel the run in progress and pushes
  closer together than a build takes leave `main` on an old image. Nothing turns
  red either way.
- **The image scan's settings are written four times, uncompared**: in
  `main-image.yml`'s scan job, `release.yml`'s scan job and both scan steps of
  `release-check.yml` (and `crewlet-operator` writes them again for its copy of the
  image). A drift in one (a severity dropped, `exit-code` lost, another ignore
  file) scans that image more loosely, and its run stays green.
- **Every job that tags an image needs the job that scans it, and tags the
  digest the build pushed**, in `release.yml` and `main-image.yml`. Drop the
  need, or tag by anything but that digest, and a tag publishes an image
  nobody scanned, green.
- **Each sign step signs the digest its push reported.** Signing `:main` by
  tag lets a newer run's push in between get this run's signature over an
  image it did not build. It stays green.
- **The cleanup deletes untagged IMAGES, never untagged package versions.**
  GHCR lists each platform manifest, attestation and signature of a tagged
  image as its own version, so deleting every untagged version
  (`actions/delete-package-versions` with `delete-only-untagged-versions`)
  removes them from under `main` and every release, and the next pull
  fails with *manifest unknown*. Its `older-than` keeps an image mid-push. The run stays green.
- **Every dependency surface has a `.github/dependabot.yml` entry.** An
  unlisted manifest produces no pull requests, like one with
  nothing to update. Ecosystem names must match whole: as a
  substring, `docker` is satisfied by the `docker-compose` entry.
- **`.github/workflows/dependabot-merge.yml`'s guard and its merge flags.** The
  job holds `contents: write` and `pull-requests: write` and approves a pull
  request; its `if:` alone stops it approving a commit a person
  pushed onto a Dependabot branch, and `--auto` queues the merge behind the checks
  `main` requires (drop it and, while `main` requires them, the step goes red;
  with no such rule it would merge before a check reported). It
  approves only while `reviewDecision` is neither `APPROVED` nor
  `CHANGES_REQUESTED`, and an EMPTY decision must keep approving: GitHub has been
  reported to leave it empty while a ruleset still blocks the merge,
  so skipping would stall every bump with nothing red. Loosening
  the `if:` makes the workflow run *more*; narrowing the approval silently stops
  it approving. Its `paths-ignore` keeps it off a bump of the Playwright tree a
  seat's box installs, which a person lands: drop it and that bump is approved
  and queued, and merges itself once anything pushed onto its branch turns it
  green.
- **`.github/workflows/dependabot-recreate.yml`'s filter, its command and its
  environment.** It comments `@dependabot recreate` on a bump in
  conflict that Dependabot will not rebase itself: one holding a commit that is
  neither Dependabot's nor marked `[dependabot skip]`. Widen the filter and it races
  Dependabot; narrow it and a stuck bump is never
  asked. `recreate` overwrites every commit on the branch. Each request carries the head
  it was made for in a hidden marker: one request per head, three per bump. The comment must come from a user account, with
  `DEPENDABOT_RECREATE_TOKEN`: fine-grained, this repository alone, Pull requests:
  read and write, as a secret of the `dependabot-recreate` ENVIRONMENT limited to
  the selected branch `main`, because that scope can also approve pull requests.
  Create the environment first (a workflow naming a missing one creates it
  open to every branch) and never give the token a scope that can push: with both
  it could land anything alone. An empty
  secret fails the run, and so does Dependabot answering "only users with push
  access"; weakening the filter, the environment or the token's scope stays
  green.
- **`.github/workflows/pins.yml` runs, on its schedule, with `contents: read`
  and `issues: write` and no secret.** It is the only watcher of
  `scripts/git-pin.env`, `scripts/chromium-pin.env` and
  `scripts/node-pin.env`, one matrix leg each; `scripts/git-pin_test.sh`,
  `scripts/chromium-pin_test.sh` and `scripts/node-pin_test.sh` hold the
  scripts it runs, and nothing holds the workflow. Each leg finds its issue by
  an exact title, `git pin behind upstream`, `chromium pin behind upstream` or
  `node pin behind upstream`, so renaming a title in one place opens a second
  issue; each reports a pin behind by that issue and a failed run, the git and
  floor Node legs a key near expiry by a failed run alone (notified to
  whoever last edited the schedule). GitHub DISABLES a public repository's
  scheduled workflows after 60 days without activity, saying so only
  by e-mail, after which a pin falls behind with nothing red. Before
  a tag, `scripts/git-pin-check.sh` (step 3 above) asks the git leg's question
  by hand; the Chromium and floor Node pins ship in no release, so no tag
  waits on them.
- **`.github/workflows/harnesses.yml` drives every harness's newest release every
  day**, and is the only thing that meets a vendor's release before a
  deployment does: a box runs whatever release its harness updated itself to.
  Its `issues` job alone may write, and only issues. It is disabled after 60
  quiet days as `pins.yml` is. An open issue titled `<harness>: its newest
  release fails the daily check` is a harness this engine drives wrongly today,
  so read them before a tag, which ships that; [CONTRIBUTING.md](CONTRIBUTING.md#every-harnesss-newest-release-is-checked-every-day)
  says how to work on one.

---

## What ships in a release

| | Contents |
|---|---|
| **archives** (`crewlet_X.Y.Z_<os>_<arch>.tar.gz`) | one `crewlet` binary, `LICENSE`, `NOTICE`, `README.md`, `THIRD_PARTY_NOTICES.txt` (the license and notice files of the Go toolchain and every Go module the binary and the note helper link, written by `scripts/notices` in goreleaser's before hook) and `dashboard/THIRD_PARTY_NOTICES.txt` (the embedded dashboard's bundled packages, fonts and icon paths, from the tag's own build), and the note helper a box runs, `notehelper-linux-amd64` and `notehelper-linux-arm64` (`scripts/notehelper` in the before hook), in every archive whatever its platform, since a container's or a pod's box is Linux and its arch is its own, and in a darwin archive `notehelper-darwin-<arch>` of its own arch too, since a `direct` box is the engine's host (about 12 MB, 6.4 to 6.9 MB compressed; a linux archive's own build is one of the two). Four of them: linux and darwin × amd64 and arm64. **No Windows**, and **no musl**; see below |
| **`checksums.txt`** | SHA-256 over every archive |
| **`checksums.txt.sigstore.json`** | the keyless cosign signature, its certificate and its Rekor entry, as one Sigstore bundle |
| **build provenance** | a [SLSA](https://slsa.dev/) build provenance attestation for every archive and for the image's digest, signed with the release workflow's keyless identity and stored with the repository's attestations (the image's also in GHCR beside it). It names the workflow, the commit and the run that built each artifact |
| **`ghcr.io/crewlet/crewlet:vX.Y.Z`** | a multi-arch image (linux/amd64, linux/arm64), tagged with the release tag itself, also `:latest` on a stable tag, and signed by digest with the same keyless identity as the checksums, after both platforms passed [the image scan](#the-image-scan). No file in it is setuid or setgid. The note helper's two builds (about 15 MB together) are under `/usr/local/share/crewlet/`. `LICENSE`, `NOTICE` and both notices files are under `/usr/share/doc/crewlet/`; the git it builds carries its own under `/usr/local/share/doc/git/`: git's licence texts, its source tarball, the recipe that built it and a `SOURCE` file saying which is which |

The binary is self-contained: dashboard assets embedded, the store a file it creates, the event stream an embedded NATS JetStream server. There is no runtime to install and no DSN.

The image is `debian:trixie-slim` with `ca-certificates`, `libcurl3t64-gnutls` and `tini`, every package upgraded to Debian's fixes as of the build ([The image scan](#the-image-scan)), not `distroless` or `scratch`, because the engine **spawns process trees**: the local sandbox backend runs a harness as a child process, setup recipes are shell, stdio MCP servers are child processes the config names, and Gitlet runs git. On `scratch` all four fail when used, from an image that started fine. Reasoning is at the top of the [`Dockerfile`](Dockerfile).

**Its git is the pin's, built rather than installed.** Debian trixie ships git 2.47. The image builds the release [`scripts/git-pin.env`](scripts/git-pin.env) names, from its checksummed tarball, with [`scripts/git.sh`](scripts/git.sh) (the recipe CI and `make git` run, so the suite tests the git the image ships), in a `Dockerfile` stage that runs on the build platform and cross-compiles per target. Under QEMU, compiling git for linux/arm64 took 812 s against 87 s cross-compiled, and the cross-compiled stage runs beside the runtime stage's emulated `apt-get`. Measured on one four-vCPU machine (cold cache, both platforms in one buildx run): 187-191 s with Debian's git, 246-248 s with the pin's, so **about a minute more a release**, where a QEMU-built stage would add about fourteen minutes. On the release runner (`ubuntu-24.04`, the snapshot job, then in `release.yml`, measured when one goreleaser step built the four binaries, the archives and both platforms' images) the step took 10 min 31 s with the pin's git ([run 39377818703](https://github.com/crewlet/crewlet/actions/runs/39377818703), commit `5ccb7d89a`) against 9 min 46 s with Debian's ([run 39258293385](https://github.com/crewlet/crewlet/actions/runs/39258293385), the newest successful snapshot run without the git stage). These are single shared-runner runs, so read it as about a minute; every pull request touching the pin or recipe reruns the snapshot for a later figure. A builder that keeps its layer cache pays none of it.

The image checks its own git as it is built (see [What CI already guards](#what-ci-already-guards)). It carries git's licence texts, source tarball, the recipe and a `SOURCE` file under `/usr/local/share/doc/git/`, because it redistributes a git binary it built and owes the source (GPLv2 §3).

**What of OpenSSL a git process holds.** git is GPLv2-only; OpenSSL 3 is Apache-2.0, which the FSF reads as not combinable with GPLv2. So the recipe builds git with no OpenSSL of its own (`NO_OPENSSL`) and the image's libcurl does TLS through GnuTLS (`libcurl3t64-gnutls`), Debian's own pairing. That keeps OpenSSL out of everything git links itself, but not out of git's processes: libcurl's dependencies link it (on trixie, libssh2 links `libcrypto.so.3`; OpenLDAP links `libssl.so.3` and `libcrypto.so.3`), so every `git-remote-https` maps both, as Debian's git does, and `libssl3t64` is in the image as their dependency. For that transitive load the image relies on Debian's reading of the licence, not its own. No OpenSSL at all in git's processes would need a libcurl built without libssh2 and LDAP, which the image does not build.

**A git security release is an engine release.** Every Gitlet node runs the image's git, so a git CVE reaches a deployment only through a pin bump and an image built from it; Debian's security updates never do. Hold a release cut while the pin is behind a security patch of its series until the pin moves. A bump changes a version and its SHA-256 together in `scripts/git-pin.env`; the pull request runs `release-check.yml`'s snapshot (the image builds and checks the new git on both platforms) and the suite, and lands before the tag. Nothing has to remember to look: [`pins.yml`](.github/workflows/pins.yml) runs [`scripts/git-pin-check.sh`](scripts/git-pin-check.sh) every Monday, and while any pin is behind it keeps ONE issue open, `git pin behind upstream`, naming each stale pin's two new lines (the SHA-256 of a tarball whose signature it verified against the git maintainer's key) and the pull request that moves it, and fails its run; it closes the issue once every pin is current. The run also fails 60 days before the key's signing subkeys expire, because after that no release can be verified and every later run fails (CONTRIBUTING.md, "The git pin is checked every week", says how to refresh it).

### The image scan

Every engine image is scanned with [Trivy](https://trivy.dev) before it is
published, on both platforms, by the digest it is published at: `main`'s and a
release's are pushed by digest with no tag, a job per platform scans that
digest, and only then is it signed and tagged. The image is built from
goreleaser's output by `docker/build-push-action` rather than by goreleaser's
`dockers_v2`, which pushes under the tags in the same step it builds, so a tag
would name an image no scan had read. The scan covers the
Debian packages and the Go binaries, and fails on a HIGH or CRITICAL finding
that has a fixed version (`--ignore-unfixed`). The `Dockerfile` upgrades the
runtime stage's packages, so every Debian fix published by the time of the
build is in the image; a failing scan names a fix the build cannot take by
itself, such as a Go toolchain or module to bump. A fixed finding is taken,
never accepted, so the scan has no ignore file.

To run the scan on an image:

```bash
trivy image --scanners vuln --severity HIGH,CRITICAL --ignore-unfixed \
  --platform linux/arm64 ghcr.io/crewlet/crewlet:main
```

### Verifying a download

```bash
cosign verify-blob checksums.txt \
  --bundle checksums.txt.sigstore.json \
  --certificate-identity 'https://github.com/crewlet/crewlet/.github/workflows/release.yml@refs/tags/v0.2.0' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com

sha256sum -c checksums.txt --ignore-missing
```

Or verify an archive's build provenance, which names the workflow, the tag and the commit it was built from ([GitHub CLI](https://cli.github.com/) 2.49 or newer):

```bash
gh attestation verify crewlet_0.2.0_linux_amd64.tar.gz --repo crewlet/crewlet \
  --signer-workflow crewlet/crewlet/.github/workflows/release.yml --source-ref refs/tags/v0.2.0
```

One signature covers every artifact: verify the checksums file, then the checksum of what you downloaded. The identity flags are required: without them `verify-blob` accepts a signature from *any* identity. The identity names the release workflow at the one tag you downloaded, exactly, not the repository (any workflow here granted an OIDC token can sign) and not a `refs/tags/v` prefix (that accepts any release's run for this one). The bundle is cosign 3's format; an older cosign reads it only with `--new-bundle-format`.

### Verifying an image

```bash
cosign verify ghcr.io/crewlet/crewlet:v0.2.0 \
  --certificate-identity 'https://github.com/crewlet/crewlet/.github/workflows/release.yml@refs/tags/v0.2.0' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

Its provenance verifies the same way, by digest:

```bash
gh attestation verify oci://ghcr.io/crewlet/crewlet:v0.2.0 --repo crewlet/crewlet \
  --signer-workflow crewlet/crewlet/.github/workflows/release.yml --source-ref refs/tags/v0.2.0
```

The publish job signs the image by **digest**, the one the scan passed, before any tag names it, so the signature covers the bytes, not the tag: `cosign verify` resolves the tag to its digest and checks that, and a deployment pinning the digest it verified gets those bytes for good. The identity is the release workflow at that exact tag, so an image signed by another workflow or another release carries a different one, and a `v0.2.0` tag moved onto another release's image fails rather than passing a `refs/tags/v` prefix.

The signature is written by cosign 3 (`sigstore/cosign-installer` v4's default) in the Sigstore bundle format (`cosign sign` stores it so). Verify with cosign 3, or cosign 2 with `--new-bundle-format`; cosign 2 without it looks for the older layout and finds nothing.

---

## Versions and compatibility

**A deployment may run two consecutive releases at once, N and N-1, and upgrades
from N-1 to N in place.** That is what a rolling upgrade of a fleet is, and what
an operator running several companies does while moving them one at a time. It is
owed from the first tag that carries the engine (see step 1 of [Cutting a
release](#cutting-a-release)), so the first pair it covers is that release and
the one after it:

- **N runs beside N-1** in one fleet: the forward mechanisms in
  [CONTRIBUTING.md](CONTRIBUTING.md#nothing-is-released-until-a-tag-ships-it)
  (additive events, state-log records stamped with the lowest version that reads
  them, the coordination protocol version) are what make N-1 a good older peer,
  and a release that adds a field to a routed request goes to the data nodes
  first.
- **N reads everything N-1 wrote**: its store, logs and objects, and the
  configuration N-1 accepted, unless N's release notes name a break and what to
  change first.
- **Not promised**: skipping a release (upgrade through each in turn),
  downgrading once N has written (restore the backup taken before the upgrade),
  and anything about `main`, which is not a release.

A change that would break any of these is a break in a shipped surface, with
the `!`, the footer and the release-notes paragraph that brings. The operator's
side of it, pinning a version and upgrading, is
[Versions and Upgrades](docs/guides/versions-and-upgrades.md).

---

## Release notes

The Release body is [generated by
GitHub](https://docs.github.com/en/repositories/releasing-projects-on-github/automatically-generated-release-notes) from the pull requests merged since the previous tag. Nothing is hand-assembled.

**They are the whole record of a release** (there is no `CHANGELOG.md`), so pull request titles carry the weight: a title is what a reader deciding whether to upgrade sees, and it is fixed once merged. `CONTRIBUTING.md` asks for titles written as release notes for that reason.

[`.github/release.yml`](.github/release.yml) groups the list into two categories: everything substantive first, then Dependabot's bumps (matched on the `dependencies` label it applies) at the bottom. The last category carries the catch-all `*`, so an unlabelled pull request still appears. Only a release's own pull request, labelled `release`, is left out (step 7).

**A release that changes what the fleet keyring signs needs a paragraph**, the one operator consequence a title cannot reliably carry. The keyring signs every state-log record, the two per-run sandbox tokens and every session cookie, and the rotation runbook's last step, dropping the old key, now also ends every session still signed under it. An operator reading only titles would do that step at the old cadence and sign the whole company out.

For other prose titles cannot carry (a migration note, a breaking change), put it in `release.header` or `release.footer` in `.goreleaser.yaml`, which wrap the generated list. Editing the body on GitHub afterwards works but is lost if the tag is re-run: `release.mode` is `replace`, so a re-run regenerates the body rather than duplicating it.

---

## If a release goes wrong

**Before the Release was published** (any failure up to the publish job's last step): nothing is public but, at most, an image, by its digest alone unless the step that tags it is the one that failed. Delete the draft Release on GitHub and the tag (`git push --delete origin v0.2.0 && git tag -d v0.2.0`; only an admin can, by the tag ruleset), fix the problem, merge, re-tag. The untagged image is deleted by `main`'s next cleanup. Before deleting anything, a publish job that failed on something transient (a registry or attestation blip) can instead be re-run within the hour; after that the cleanup may have deleted the untagged image, and its steps fail with *manifest unknown*.

**After the Release was published**: the artifacts and image tag are public, so treat the version as spent and fix forward with a new patch release. Deleting a Release and re-pushing the tag is the wrong instinct: anyone who pulled the image by digest or scripted the download URL is left with something that no longer matches what the tag means.

If the bad release is actively harmful (broken binary, wrong contents, a leaked credential), mark the Release as a pre-release so it stops being "Latest", cut the fix immediately, and say so in the fixing release's notes. Container tags are mutable and binaries are not, so re-point `latest` by releasing the fix, not by retagging the image by hand.

Failures that name their cause (deleting a tag and re-tagging take an admin, as step 8 says):

- **The tag was refused**, as not semver, not on `main`, or not a release commit: nothing was built. Delete the tag, cut the release commit again (steps 6 to 8) and tag its B.
- **The binary reports another version**: the stamp did not land. Fix `.goreleaser.yaml`'s `-X` flag or `internal/version`, then re-tag.
- **The scan failed**: fix the finding (a toolchain or module to bump, or a rebuild that takes a Debian fix), then re-tag.
- **The image push was rejected**: the build job's token could not write packages. Check **Settings → Actions → General** (workflow permissions) and that the package at `ghcr.io/crewlet/crewlet`, if it exists, lists this repository under its *Manage Actions access*.
- **A signature or provenance step failed**: the job got no OIDC token, or may not write attestations. Confirm `id-token: write` and `attestations: write` in that job's `permissions`; they are not inherited from the workflow-level block. A re-run replaces the draft from the same pull request list (`release.mode: replace`), and an attestation written twice for one digest is harmless.
- **The registry's list for the image holds no signature, or no provenance** (`check-signed.sh`): one was written over the other. Re-run the publish job, which signs and attests again.
