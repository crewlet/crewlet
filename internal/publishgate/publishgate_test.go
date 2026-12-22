package publishgate

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

const (
	release, mainImage = "release.yml", "main-image.yml"

	// The programs of the workflows' that ask a registry.
	docker, cosign, gh = "docker", "cosign", "gh"

	// What a program answers when it fails: that the registry does not show
	// what it took a moment before, and the error of the last run it is given.
	notFound, lastError = "error: not found", "error the last"

	// annotation begins a line GitHub shows as the step's error.
	annotation = "::error::"

	digest, otherDigest = "sha256:aaaa", "sha256:bbbb"
)

// step is what these gates read of a workflow's step.
type step struct {
	Uses string `yaml:"uses"`
	Run  string `yaml:"run"`
}

// steps is each job's steps in the workflow called file.
func steps(t *testing.T, file string) map[string][]step {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), ".github", "workflows", file))
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []step `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	jobs := map[string][]step{}
	for name, job := range workflow.Jobs {
		jobs[name] = job.Steps
	}
	return jobs
}

// only is where the one step of job that holds part, in its script or its
// action, stands among the job's steps.
func only(t *testing.T, job []step, part string) int {
	t.Helper()
	holds := func(s step) bool { return strings.Contains(s.Run, part) || strings.HasPrefix(s.Uses, part) }
	at := slices.IndexFunc(job, holds)
	if at < 0 || slices.ContainsFunc(job[at+1:], holds) {
		t.Fatalf("want exactly one step of the job to hold %q", part)
	}
	return at
}

// publishStep is the script of file's publish job's one step that holds part, in
// a file, to be run as GitHub runs it.
func publishStep(t *testing.T, file, part string) []string {
	t.Helper()
	job := steps(t, file)["publish"]
	script := filepath.Join(t.TempDir(), "step.sh")
	if err := os.WriteFile(script, []byte(job[only(t, job, part)].Run), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"bash", "-e", script}
}

// asked is one run of a command against testdata/standin.sh: what it answered,
// and what each program it ran was given, run by run.
type asked struct {
	err  error
	last string // the last line it said
	runs map[string][]string
}

// ask runs argv where the workflows' steps run, beside scripts/, with every
// program that asks a registry answered by testdata/standin.sh: answers is each
// one's, run by run.
func ask(t *testing.T, answers map[string][]string, env []string, argv ...string) asked {
	t.Helper()
	prereqtest.OnPath(t, "bash", "the workflows' scripts run under it", "install bash")
	prereqtest.OnPath(t, "python3", "scripts/check-signed.sh reads manifests with it", "install python3")
	root, dir := sourcetree.Root(t), t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{filepath.Join(dir, "scripts"): filepath.Join(root, "scripts")}
	programs := []string{docker, cosign, gh, "sleep"}
	for _, program := range programs {
		links[filepath.Join(bin, program)] = filepath.Join(root, "internal", "publishgate", "testdata", "standin.sh")
	}
	for link, to := range links {
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
	}
	for program, lines := range answers {
		body := []byte(strings.Join(lines, "\n") + "\n")
		if err := os.WriteFile(filepath.Join(dir, program+".answers"), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...) //nolint:gosec // the scripts under test
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "STANDIN="+dir, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	t.Logf("%q said:\n%s", argv, out)
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	got := asked{err: err, last: lines[len(lines)-1], runs: map[string][]string{}}
	for _, program := range programs {
		raw, err := os.ReadFile(filepath.Join(dir, program+".runs"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		got.runs[program] = strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	}
	return got
}

// ended holds a run to having passed or not, and to what its last line says.
func (a asked) ended(t *testing.T, passes bool, says ...string) {
	t.Helper()
	if (a.err == nil) != passes {
		t.Errorf("it answered %v, want it to pass: %v", a.err, passes)
	}
	for _, part := range says {
		if !strings.Contains(a.last, part) {
			t.Errorf("it ends saying %q, want %q in it", a.last, part)
		}
	}
}

// ran holds what program was run with, run by run.
func (a asked) ran(t *testing.T, program string, want ...string) {
	t.Helper()
	if !slices.Equal(a.runs[program], want) {
		t.Errorf("%s was run with\n\t%q\nwant\n\t%q", program, a.runs[program], want)
	}
}

// pauses is what sleep is given between n runs of a command.
func pauses(n int) []string { return slices.Repeat([]string{"5"}, n-1) }

// A TAG IS READ BACK UNTIL THE REGISTRY ANSWERS, AND ITS ANSWER IS FINAL: a
// registry may not show a tag in the second it took the push, so a read that
// errs is asked again, up to five in all, the last error said when none
// answers; a tag that names another digest fails on the read that says so.
//
// Mutation, red: run once, ask again after another digest, pass once the runs
// are used up, drop the pause, or pass on what a failed run printed.
func TestAPushedTagIsReadBackUntilTheRegistryAnswers(t *testing.T) {
	t.Parallel()
	const tag = "ghcr.io/example/image:v1"
	for name, c := range map[string]struct {
		answers []string
		passes  bool
		reads   int
		says    []string
	}{
		"the digest at once":          {[]string{digest}, true, 1, nil},
		"two errors, then the digest": {[]string{notFound, notFound, digest}, true, 3, nil},
		"the digest on the last read": {[]string{notFound, notFound, notFound, notFound, digest}, true, 5, nil},
		"an error every time": {
			[]string{notFound, notFound, notFound, notFound, lastError, digest}, false, 5,
			[]string{annotation, tag, lastError},
		},
		"another digest":                {[]string{otherDigest, digest}, false, 1, []string{annotation, tag, otherDigest, digest}},
		"an error, then another digest": {[]string{notFound, otherDigest, digest}, false, 2, []string{annotation, tag, otherDigest}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := ask(t, map[string][]string{docker: c.answers}, nil, "scripts/check-tag.sh", tag, digest)
			got.ended(t, c.passes, c.says...)
			read := "buildx imagetools inspect " + tag + " --format {{.Manifest.Digest}}"
			got.ran(t, docker, slices.Repeat([]string{read}, c.reads)...)
			got.ran(t, "sleep", pauses(c.reads)...)
		})
	}
}

// What the registry holds of an image: the list of what belongs to it, and the
// two manifests cosign and actions/attest each add to it.
const (
	listsBoth       = `{"manifests": [{"digest": "sha256:51"}, {"digest": "sha256:a7"}]}`
	listsSignature  = `{"manifests": [{"digest": "sha256:51"}]}`
	listsProvenance = `{"manifests": [{"digest": "sha256:a7"}]}`
	signature       = `{"annotations": {"dev.sigstore.bundle.predicateType": "https://sigstore.dev/cosign/sign/v1"}}`
	provenance      = `{"annotations": {"dev.sigstore.bundle.predicateType": "https://slsa.dev/provenance/v1"}}`
)

// AN IMAGE IS SIGNED AND ATTESTED ONLY WHERE ONE LIST SAYS BOTH: the attestation
// can be written over the signature, and an older copy of the list, which holds
// the signature alone, may answer a second read.
//
// Mutation, red: want either one, take an entry of another kind for one of them,
// or read the list once for each.
func TestAnImageIsSignedOnlyWhereOneListHoldsBoth(t *testing.T) {
	t.Parallel()
	const image = "ghcr.io/example/image"
	for name, c := range map[string]struct {
		answers []string
		passes  bool
		says    string
	}{
		"both":                       {[]string{listsBoth, signature, provenance}, true, ""},
		"the provenance alone":       {[]string{listsProvenance, provenance, listsSignature, signature}, false, "cosign/sign"},
		"the signature alone":        {[]string{listsSignature, signature, listsProvenance, provenance}, false, "slsa.dev"},
		"neither":                    {[]string{`{"manifests": []}`}, false, "nothing"},
		"an entry of no kind":        {[]string{listsBoth, `{}`, provenance}, false, "cosign/sign"},
		"no list":                    {[]string{notFound}, false, notFound},
		"an entry that is not there": {[]string{listsBoth, signature, notFound}, false, notFound},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := ask(t, map[string][]string{docker: c.answers}, nil, "scripts/check-signed.sh", image+"@"+digest)
			got.ended(t, c.passes, c.says)
			lists := slices.DeleteFunc(slices.Clone(got.runs[docker]), func(run string) bool {
				return run != "buildx imagetools inspect --raw "+image+":sha256-aaaa"
			})
			if len(lists) != 1 {
				t.Errorf("the list was read %d times, want once: %q", len(lists), got.runs[docker])
			}
		})
	}
}

// A RELEASE'S IMAGE IS HELD TO ITS SIGNATURE AND ITS PROVENANCE by the step's own
// script: what the registry lists first, then the commands a user verifies them
// with, at this tag's identity. Each is run again on an error, up to five times, and a
// signature that stays lost ends the step red.
//
// Mutation, red: drop any of the three or its retry, or verify the signature of
// another workflow, ref or image.
func TestAReleaseImageIsHeldToItsSignatureAndProvenance(t *testing.T) {
	t.Parallel()
	const image = "ghcr.io/crewlet/crewlet@" + digest
	const workflow = "crewlet/crewlet/.github/workflows/release.yml"
	const signed = "verify " + image + " --certificate-identity https://github.com/" + workflow +
		"@refs/tags/v1.2.3 --certificate-oidc-issuer https://token.actions.githubusercontent.com"
	const attested = "attestation verify oci://" + image + " --repo crewlet/crewlet --signer-workflow " + workflow +
		" --source-ref refs/tags/v1.2.3"
	argv := publishStep(t, release, "scripts/check-signed.sh")
	env := []string{"DIGEST=" + digest, "GITHUB_REPOSITORY=crewlet/crewlet", "GITHUB_REF=refs/tags/v1.2.3"}
	both, ok := []string{listsBoth, signature, provenance}, []string{"verified"}
	failing := []string{notFound, notFound, notFound, notFound, lastError, "verified"}
	for name, c := range map[string]struct {
		docker, cosign, gh []string
		passes             bool
		verifies, attests  int // how often cosign and gh are run
		pauses             int
		says               string
	}{
		"all at once": {both, ok, ok, true, 1, 1, 0, ""},
		"an older list, then the newest": {
			slices.Concat([]string{notFound, listsSignature, signature}, both), ok, ok, true, 1, 1, 2, "",
		},
		"a signature that stays lost": {
			slices.Repeat([]string{listsProvenance, provenance}, 6), ok, ok, false, 0, 0, 4, "cosign/sign",
		},
		"a signature that verifies late":   {both, []string{notFound, "verified"}, ok, true, 2, 1, 1, ""},
		"a signature that never verifies":  {both, failing, ok, false, 5, 0, 4, lastError},
		"a provenance that verifies late":  {both, ok, []string{notFound, "verified"}, true, 1, 2, 1, ""},
		"a provenance that never verifies": {both, ok, failing, false, 1, 5, 4, lastError},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := ask(t, map[string][]string{docker: c.docker, cosign: c.cosign, gh: c.gh}, env, argv...)
			got.ended(t, c.passes, c.says)
			got.ran(t, cosign, slices.Repeat([]string{signed}, c.verifies)...)
			got.ran(t, gh, slices.Repeat([]string{attested}, c.attests)...)
			got.ran(t, "sleep", pauses(c.pauses+1)...)
		})
	}
}

// NOTHING POINTS AT A RELEASE'S IMAGE BEFORE ITS SIGNATURE AND PROVENANCE HOLD:
// no tag, and no public Release. The check comes after both are written, or it
// would pass before the second could drop the first.
//
// Mutation, red: move any of the five steps past its neighbour.
func TestNothingPointsAtAReleaseImageBeforeItsSignatureHolds(t *testing.T) {
	t.Parallel()
	job := steps(t, release)["publish"]
	order := []string{"cosign sign ", "actions/attest@", "scripts/check-signed.sh ", "imagetools create ", "gh release edit "}
	at := make([]int, len(order))
	for i, part := range order {
		at[i] = only(t, job, part)
	}
	if !slices.IsSorted(at) {
		t.Errorf("release.yml's publish job has %q at steps %v, want them in that order", order, at)
	}
}

// EVERY TAG A WORKFLOW MOVES IS READ BACK, by the step's own script, so a tag
// the registry shows late does not fail a run that moved it, and one that names
// another image does.
//
// Mutation, red: read no tag back, only the first, or before the push.
func TestEveryTagAWorkflowMovesIsReadBack(t *testing.T) {
	t.Parallel()
	const image = "ghcr.io/crewlet/crewlet"
	for file, tags := range map[string][]string{
		release:   {image + ":v1.2.3", image + ":latest"},
		mainImage: {image + ":main"},
	} {
		argv := publishStep(t, file, "imagetools create ")
		env := []string{"DIGEST=" + digest, "TAGS=" + strings.Join(tags, "\n")}
		push, reads := "buildx imagetools create", []string{}
		for _, tag := range tags {
			push += " --tag " + tag
			reads = append(reads, "buildx imagetools inspect "+tag+" --format {{.Manifest.Digest}}")
		}
		push += " " + image + "@" + digest
		answers := slices.Concat([]string{"pushed", notFound}, slices.Repeat([]string{digest}, len(tags)))

		got := ask(t, map[string][]string{docker: answers}, env, argv...)
		got.ended(t, true)
		got.ran(t, docker, slices.Concat([]string{push, reads[0]}, reads)...)

		answers[len(answers)-1] = otherDigest
		ask(t, map[string][]string{docker: answers}, env, argv...).ended(t, false, annotation, tags[len(tags)-1], otherDigest)
	}
}

// A JOB THAT RUNS A SCRIPT OF THE REPOSITORY'S CHECKS IT OUT FIRST. One that
// does not fails first on a push to main or a release's tag, past the scan.
//
// Mutation, red: drop either publish job's checkout.
func TestAJobThatRunsAScriptChecksItOutFirst(t *testing.T) {
	t.Parallel()
	for _, file := range []string{release, mainImage} {
		var scripts int
		for name, job := range steps(t, file) {
			at := slices.IndexFunc(job, func(s step) bool { return strings.Contains(s.Run, "scripts/") })
			if at < 0 {
				continue
			}
			scripts++
			if !slices.ContainsFunc(job[:at], func(s step) bool { return strings.HasPrefix(s.Uses, "actions/checkout@") }) {
				t.Errorf("%s: job %s runs a script of the repository's with no checkout before it", file, name)
			}
		}
		if scripts == 0 {
			t.Errorf("%s: no job runs a script, so no checkout was checked", file)
		}
	}
}
