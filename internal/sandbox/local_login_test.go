//go:build unix

package sandbox

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// These cases hold a two-file login (kimi-code's token beside its config.toml)
// to being ONE login: a box is seeded with both from one sign-in and writes
// both back in one step, or neither.

// twoFileBox is a login of two files in a shared directory of the case's own,
// mapped where a box keeps them: the map a harness entry hands a local box.
func twoFileBox(t *testing.T) (dir string, files map[string]string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "credentials")
	return dir, map[string]string{
		".fake/auth.json":   filepath.Join(dir, "auth.json"),
		".fake/config.toml": filepath.Join(dir, "config.toml"),
	}
}

// testRules is a rule for each file of files carrying back the token,
// refresh and provider fields these cases write: a file with no rule writes
// nothing back ([Spec.CredentialRules]).
func testRules(files map[string]string) map[string]harnessprofile.FileRule {
	rules := map[string]harnessprofile.FileRule{}
	for rel := range files {
		rules[rel] = harnessprofile.FileRule{RefreshKeys: []string{"token", "refresh", "provider"}}
	}
	return rules
}

// signedIn is a login of the two files, both naming one sign-in.
func signedIn(who string) map[string]string {
	return map[string]string{"auth.json": `{"token":"` + who + `"}`, "config.toml": `provider = "` + who + `"`}
}

// putLogin writes a login into a shared directory directly.
func putLogin(t *testing.T, dir string, login map[string]string) {
	t.Helper()
	for name, body := range login {
		writeFile(t, filepath.Join(dir, name), body)
	}
}

// sharedNow reads a shared directory's login as the next reader would.
func sharedNow(t *testing.T, dir string) map[string]string {
	t.Helper()
	release, err := hostbox.LockCredentials(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	login, err := hostbox.ReadCredentials(dir, []string{"auth.json", "config.toml"})
	if err != nil {
		t.Fatalf("ReadCredentials: %v", err)
	}
	out := map[string]string{}
	for name, content := range login {
		out[name] = string(content)
	}
	return out
}

// boxHolds reads a box's copy of the login, "" left out for a file it lacks.
func boxHolds(t *testing.T, box Sandbox) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, name := range []string{"auth.json", "config.toml"} {
		raw, err := os.ReadFile(filepath.Join(box.Home(), ".fake", name))
		switch {
		case err == nil:
			out[name] = string(raw)
		case !errors.Is(err, os.ErrNotExist):
			t.Fatal(err)
		}
	}
	return out
}

// A BOX IS SEEDED WITH THE LOGIN A WRITE COMMITTED, never the half a writer
// killed between its two files left beside its journal.
//
// Mutation: seed the box from the files as they lie, and it is handed half of
// each login.
func TestABoxIsSeededWithTheLoginAWriteCommitted(t *testing.T) {
	t.Parallel()
	dir, files := twoFileBox(t)
	putLogin(t, dir, signedIn("before"))
	// A writer killed between its two files, made by the primitive itself
	// elsewhere and moved into place.
	scratch := filepath.Join(t.TempDir(), "credentials")
	writeFile(t, filepath.Join(scratch, "config.toml", "in-the-way"), "x")
	after := map[string][]byte{}
	for name, body := range signedIn("after") {
		after[name] = []byte(body)
	}
	var unapplied *hostbox.UnappliedError
	if err := hostbox.WriteCredentials(scratch, []string{"auth.json", "config.toml"}, after, nil); !errors.As(err, &unapplied) {
		t.Fatalf("the premise: a write stopped by its second file = %v", err)
	}
	for from, to := range map[string]string{
		hostbox.CredentialJournal(scratch):  hostbox.CredentialJournal(dir),
		filepath.Join(scratch, "auth.json"): filepath.Join(dir, "auth.json"),
	} {
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}

	box := mustCreate(t, newDirect(t), Spec{CredentialFiles: files, CredentialRules: testRules(files)})
	if got, want := boxHolds(t, box), signedIn("after"); !maps.Equal(got, want) {
		t.Errorf("the box was seeded with %v, want the login the write committed %v", got, want)
	}
}

// A BOX IS SEEDED WITH A WHOLE LOGIN OR NONE. One file's path climbs out of
// the home, so the box is given neither: on half a login the harness fails
// inside the run in a way nothing outside it explains.
//
// Mutation: seed the files that can be placed and skip the one that cannot,
// and the box holds half a login.
func TestABoxIsSeededWithAWholeLoginOrNone(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "credentials")
	putLogin(t, dir, signedIn("whole"))
	box := mustCreate(t, newDirect(t), Spec{CredentialFiles: map[string]string{
		".fake/auth.json":      filepath.Join(dir, "auth.json"),
		"../../../config.toml": filepath.Join(dir, "config.toml"),
	}})
	if got := boxHolds(t, box); len(got) != 0 {
		t.Errorf("a box that could not be given the whole login was given %v", got)
	}
}

// A BOX THAT REFRESHED BOTH FILES WRITES BOTH BACK, as one login.
func TestABoxWritesBackEveryFileItRefreshed(t *testing.T) {
	t.Parallel()
	dir, files := twoFileBox(t)
	putLogin(t, dir, signedIn("seed"))
	box, err := newDirect(t).Create(t.Context(), Spec{CredentialFiles: files, CredentialRules: testRules(files)})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	for name, body := range signedIn("refreshed") {
		writeFile(t, filepath.Join(box.Home(), ".fake", name), body)
	}
	if err := box.Close(t.Context()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got, want := sharedNow(t, dir), signedIn("refreshed"); !maps.Equal(got, want) {
		t.Errorf("the shared login is %v, want the box's refresh %v", got, want)
	}
}

// A BOX'S REFRESH IS WRITTEN ONLY OVER THE WHOLE LOGIN IT WAS SEEDED WITH. The
// run refreshed the token while the host rewrote config.toml: judged a file at
// a time, the token would land beside the host's config.toml, a login no
// harness wrote. The host's newer login is kept whole.
//
// Mutation: compare each file the run changed with its own seed alone, and
// the box's token lands beside the host's config.toml.
func TestABoxRefreshIsNeverWrittenBesideAnotherWritersFile(t *testing.T) {
	t.Parallel()
	dir, files := twoFileBox(t)
	putLogin(t, dir, signedIn("seed"))
	box, err := newDirect(t).Create(t.Context(), Spec{CredentialFiles: files, CredentialRules: testRules(files)})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	writeFile(t, filepath.Join(box.Home(), ".fake", "auth.json"), `{"token":"box-refreshed"}`)
	writeFile(t, filepath.Join(dir, "config.toml"), `provider = "host"`)
	if err := box.Close(t.Context()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	want := map[string]string{"auth.json": `{"token":"seed"}`, "config.toml": `provider = "host"`}
	if got := sharedNow(t, dir); !maps.Equal(got, want) {
		t.Errorf("the shared login is %v, want the host's kept whole %v", got, want)
	}
}

// A FILE THE LOGIN GAINED WHILE THE BOX RAN IS A NEWER LOGIN TOO. The box was
// seeded with the token alone and the host's login gained a config.toml; the
// box's token written beside it would make a login no harness wrote.
//
// Mutation: record only the files a box was given, and the box's token is
// written beside the host's new config.toml.
func TestABoxRefreshIsNeverWrittenOverALoginThatGainedAFile(t *testing.T) {
	t.Parallel()
	dir, files := twoFileBox(t)
	putLogin(t, dir, map[string]string{"auth.json": `{"token":"seed"}`})
	box, err := newDirect(t).Create(t.Context(), Spec{CredentialFiles: files, CredentialRules: testRules(files)})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	writeFile(t, filepath.Join(box.Home(), ".fake", "auth.json"), `{"token":"box-refreshed"}`)
	writeFile(t, filepath.Join(dir, "config.toml"), `provider = "host"`)
	if err := box.Close(t.Context()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	want := map[string]string{"auth.json": `{"token":"seed"}`, "config.toml": `provider = "host"`}
	if got := sharedNow(t, dir); !maps.Equal(got, want) {
		t.Errorf("the shared login is %v, want the host's kept whole %v", got, want)
	}
}

// A BOX OF A LOGIN NOBODY MADE IS GIVEN NOTHING, so the harness inside answers
// its own plain "not authenticated" rather than failing on a missing file.
func TestABoxOfALoginNobodyMadeIsGivenNothing(t *testing.T) {
	t.Parallel()
	_, files := twoFileBox(t)
	box := mustCreate(t, newDirect(t), Spec{CredentialFiles: files, CredentialRules: testRules(files)})
	if got := boxHolds(t, box); len(got) != 0 {
		t.Errorf("a box of a login nobody made was given %v", got)
	}
}

// twoFileLogin is the box login of [twoFileBox]: both files from dir, seeded at
// the paths a box keeps them.
func twoFileLogin(dir string, files map[string]string) boxLogin {
	return boxLogin{dir: dir, files: files}
}

// A BOX SEED THAT STOPS PART WAY TAKES BACK WHAT IT PUT IN THE BOX: the second
// file is blocked after the first was written, and half a login fails inside
// the run in a way nothing outside it explains.
//
// Mutation: drop seedLogin's removal of the files it had already written, and
// the box holds the first file.
func TestABoxSeedThatStopsPartWayLeavesTheBoxNoFile(t *testing.T) {
	t.Parallel()
	dir, files := twoFileBox(t)
	putLogin(t, dir, signedIn("whole"))
	layout := boxLayout{id: "seed", root: t.TempDir()}
	// A directory in the second file's place fails it after the first
	// (sorted ahead) is in.
	writeFile(t, filepath.Join(layout.home(), ".fake", "config.toml", "in-the-way"), "x")
	if err := seedLogin(t.Context(), layout, twoFileLogin(dir, files), nil, map[string]seededCredential{}); err == nil {
		t.Fatal("a seed whose second file could not be written reported success")
	}
	if _, err := os.Lstat(filepath.Join(layout.home(), ".fake", "auth.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a seed that stopped part way left its first file in the box (%v)", err)
	}
}

// A BOX REFRESH WHOSE WRITE COMMITTED IS WRITTEN, even where the disk refused
// one of its files: its journal landed, so it is the login of record, which
// the next reader puts in place. A failed write-back would misreport it.
//
// NOT PARALLEL: it reads the process's log.
//
// Mutation: treat any error from the write as a write-back that failed, and
// the refresh is reported as not written.
func TestABoxRefreshThatCommittedIsWrittenThoughAFileWasRefused(t *testing.T) {
	logs := captureLogs(t)
	dir, files := twoFileBox(t)
	putLogin(t, dir, signedIn("before"))
	layout := boxLayout{id: "unapplied", root: t.TempDir()}
	seeded := map[string]seededCredential{}
	rules := testRules(files)
	for relative, source := range files {
		rule := rules[relative]
		rule.Name = filepath.Base(source)
		seeded[relative] = seededCredential{
			Source: source, Seed: digestOf([]byte(signedIn("before")[filepath.Base(source)])), Rule: rule,
		}
	}
	for name, body := range signedIn("refreshed") {
		writeFile(t, filepath.Join(layout.home(), ".fake", name), body)
	}
	obstacle := filepath.Join(dir, "config.toml")
	// The obstacle goes down between the write-back's read and its write, so
	// config.toml is refused after the write commits.
	refuseSecond := func(d string, names []string, login map[string][]byte) error {
		if err := os.Remove(obstacle); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Join(obstacle, "in-the-way"), 0o700); err != nil {
			return err
		}
		return hostbox.WriteCredentials(d, names, login, nil)
	}

	got, err := writeBackLogin(t.Context(), layout, twoFileLogin(dir, files), seeded, heldIn(t, layout, seeded), refuseSecond)
	if err != nil {
		t.Fatalf("a refresh whose write committed was reported as failed: %v", err)
	}
	for relative := range files {
		if got[relative] != writeBackWritten {
			t.Errorf("%s: %q, want %q", relative, got[relative], writeBackWritten)
		}
	}
	if !strings.Contains(logs.String(), "local_sandbox_credential_unapplied") {
		t.Errorf("a refresh not yet put in place was not said: %q", logs.String())
	}
	if err := os.RemoveAll(obstacle); err != nil {
		t.Fatal(err)
	}
	if got, want := sharedNow(t, dir), signedIn("refreshed"); !maps.Equal(got, want) {
		t.Errorf("the next reader read %v, want the refresh the write committed %v", got, want)
	}
}

// A BOX'S LOGIN FILE PAST THE LOGIN BOUND CARRIES NOTHING BACK, though what it
// carries would fit: Claude Code's scopes, an array a refresh carries whole,
// grown to most of [hostbox.MaxCredentialBytes] beside padding no key carries.
// The bound the box's copy is read under holds it, no new one, so the shared
// login keeps its seed.
//
// Mutation: read the box's copy past the bound, and the swollen scopes are
// written into the shared login.
func TestABoxLoginFilePastTheBoundCarriesNothing(t *testing.T) {
	t.Parallel()
	profile, ok := harnessprofile.Builtin("claude-code")
	if !ok {
		t.Fatal("no claude-code profile")
	}
	rule := profile.FileRule(".credentials.json")
	dir := filepath.Join(t.TempDir(), "credentials")
	const relative = ".claude/.credentials.json"
	seed := `{"claudeAiOauth":{"accessToken":"access-1","refreshToken":"refresh-1","expiresAt":1,"scopes":["user:inference"]}}`
	putLogin(t, dir, map[string]string{".credentials.json": seed})
	scope := `"user:inference",`
	scopes := strings.Repeat(scope, hostbox.MaxCredentialBytes*9/10/len(scope))
	swollen := `{"claudeAiOauth":{"accessToken":"access-2","refreshToken":"refresh-2","expiresAt":2,"scopes":[` +
		scopes + `"user:profile"],"padding":"` + strings.Repeat("x", hostbox.MaxCredentialBytes/5) + `"}}`
	carried, err := rule.Carry([]byte(swollen), []byte(seed))
	if len(swollen) <= hostbox.MaxCredentialBytes || err != nil || len(carried) > hostbox.MaxCredentialBytes ||
		!strings.Contains(string(carried), `"user:profile"`) {
		t.Fatalf("the premise: a box copy of %d bytes past the bound whose carry (%d bytes, %v) fits and holds the scopes",
			len(swollen), len(carried), err)
	}
	layout := boxLayout{id: "swollen", root: t.TempDir()}
	writeFile(t, filepath.Join(layout.home(), relative), swollen)
	files := map[string]string{relative: filepath.Join(dir, ".credentials.json")}
	seeded := map[string]seededCredential{relative: {Source: files[relative], Seed: seedDigest(rule, []byte(seed)), Rule: rule}}
	commit := func(d string, names []string, login map[string][]byte) error {
		return hostbox.WriteCredentials(d, names, login, nil)
	}
	if _, err := writeBackLogin(t.Context(), layout, boxLogin{dir: dir, files: files}, seeded, heldIn(t, layout, seeded), commit); err == nil {
		t.Error("a box login file past the bound was read for its write-back")
	}
	if got, err := os.ReadFile(filepath.Join(dir, ".credentials.json")); err != nil || string(got) != seed {
		t.Errorf("the shared login is %.200q, %v; want its seed", got, err)
	}
}
