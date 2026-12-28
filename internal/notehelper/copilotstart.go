package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/copilottrust"
	"github.com/crewlet/crewlet/internal/repoconfig"
)

// launchTrusts is where a harness that starts in a checkout keeps the folders
// it trusts (Copilot's config.json), and whether the file is a person's own, so
// that what it lists outside the workspace stays ([copilottrust.Run]); Home, the
// box's home, outside which the file may be anybody's; Added, the record of the
// folder a start added to such a file ([addedTrust]); and Lock, the engine's shell
// that holds the file's lock ([editTrusts]).
type launchTrusts struct {
	File   string `json:"file"`
	Person bool   `json:"person,omitempty"`
	Home   string `json:"home"`
	Added  string `json:"added"`
	Lock   string `json:"lock"`
}

// addedTrust is the record of the one folder a start added to a file of trusted
// folders that is not the box's own, where its links led: the run's end takes it
// out ([runCopilotUntrust]), the next clear or start after a run that was killed.
type addedTrust struct {
	File   string `json:"file"`
	Folder string `json:"folder"`
}

// checkoutStart is the checkout a run's harness starts in: its name in the
// workspace, whether the harness trusts it, so its config loads, and by which
// entries of the engine's ([copilottrust.Decision], Own).
type checkoutStart struct {
	name    string
	trusted bool
	own     []string
}

// startIn decides, for a harness that starts in a checkout, which one: the
// first under work, in hand order, whose clone has finished, WHATEVER its
// trust, since an untrusted start still loads its instructions and skills
// (measured on Copilot 1.0.129); nil for none, AND FOR ONE THAT A FOLDER THE RUN
// MAY NOT TAKE OUT TRUSTS WHERE THE SEAT DOES NOT ([copilottrust.Decision]). The
// harness's trusted folders are set to what the seat trusts at this start, with no
// checkout too, and what of the checkouts' config does not load is written for
// the run, for a start there and for one that leaves it ([repoConfigListLeft]).
func (rc *launchRepoConfig) startIn(ctx context.Context, state, work string, first []string, gitlet string, stderr io.Writer) (
	*checkoutStart, error) {
	names, err := finishedCheckouts(work, first)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		_, err = rc.setTrusts(ctx, copilottrust.Run{Workspace: work, Person: rc.Trusts.Person}, replaceUnchanged, stderr)
		return nil, err
	}
	run, why := rc.startTrust(work, names[0], gitlet, stderr)
	d, err := rc.setTrusts(ctx, run, replaceUnchanged, stderr)
	if err != nil {
		return nil, err
	}
	type listing struct{ file, dir string }
	lists := []listing{{repoConfigListLeft, ""}}
	var start *checkoutStart
	trusted := false
	if d.Untrusted == "" {
		// THE PERSON'S OWN ENTRY COUNTS, as it does in a session they start there.
		trusted = copilottrust.Trusts(d.Folders, run.Start)
		start = &checkoutStart{name: names[0], trusted: trusted, own: d.Own}
		lists = append(lists, listing{repoConfigList, start.name})
	} else {
		moved := fmt.Sprintf("%s trusts the folder %s, and with it this checkout, whose %s config your seat does not "+
			"trust: the run starts in the workspace", rc.Trusts.File, d.Untrusted, rc.Harness)
		fmt.Fprintf(stderr, "notehelper: the checkout %q: %s\n", names[0], moved)
		if why != "" {
			moved = why + "; " + moved
		}
		why = moved
	}
	reasons := []string{why}
	loads := []bool{run.Trusted || trusted && why != ""}
	for _, name := range names[1:] {
		does, why := rc.loads(name, filepath.Join(work, name), gitlet, stderr)
		loads, reasons = append(loads, does), append(reasons, why)
	}
	for _, at := range lists {
		where, loaded := "the workspace", ""
		if at.dir != "" {
			where = "`" + at.dir + "`"
			if trusted {
				loaded = at.dir
			}
		}
		var listed []string
		for i, name := range names {
			why := reasons[i]
			switch {
			case name == loaded:
				continue
			case loads[i]:
				why = fmt.Sprintf("its %s config is trusted, and loads only in a run that starts in it: this one "+
					"starts in %s", rc.Harness, where)
			case why == "":
				continue
			}
			listed = append(listed, "- `"+name+"` ("+filepath.Join(work, name)+"): "+why)
		}
		if list := rc.list(listed, loaded); list != "" {
			if err = os.WriteFile(filepath.Join(state, at.file), []byte(list), 0o600); err != nil {
				return nil, err
			}
		}
	}
	return start, nil
}

// startTrust is what decides the trusted folders of a start in the checkout
// name under work, and why the seat's trust does not load its config, "" where
// it does or there is none. A START THAT LEADS TO THE WORKSPACE OR ABOVE IT IS
// TRUSTED IN NO BOX: Copilot trusts what lies below a folder, so every checkout
// would be trusted with it.
func (rc *launchRepoConfig) startTrust(work, name, gitlet string, stderr io.Writer) (copilottrust.Run, string) {
	run := copilottrust.Run{Workspace: work, Start: filepath.Join(work, name), Person: rc.Trusts.Person}
	var why string
	run.Trusted, why = rc.loads(name, run.Start, gitlet, stderr)
	if run.Trusted && copilottrust.Trusts([]string{run.Start}, work) {
		run.Trusted, why = false, fmt.Sprintf("its %s config is trusted but not loaded: it is a link to the workspace "+
			"or a folder above it, and trusting that would trust every checkout", rc.Harness)
	}
	return run, why
}

// finishedCheckouts is the checkouts under work whose clone has finished, in
// hand order ([checkoutNames]): the first is the one a run starts in.
func finishedCheckouts(work string, first []string) ([]string, error) {
	names, err := checkoutNames(work, first)
	return slices.DeleteFunc(names, func(name string) bool { return !cloneFinished(filepath.Join(work, name)) }), err
}

// runCheckoutStart prints the checkout a run launched now would start in, its
// path, where that checkout's config loads, and nothing where it does not or
// there is none: what the engine asks before the run starts, since only those
// settings of a repository's are ones its harness applies.
func runCheckoutStart(_ context.Context, f flags, _ io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	dir, err := loadedStart(f.config, getenv(gitURLVar), stderr)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: finding the checkout the run starts in: %v\n", err)
		return exitError
	}
	if dir != "" {
		fmt.Fprintln(stdout, dir)
	}
	return exitDone
}

// loadedStart is [runCheckoutStart]'s checkout under the launch config at
// config, decided as [launchRepoConfig.startIn] does and writing nothing.
func loadedStart(config, gitlet string, stderr io.Writer) (string, error) {
	c, work, err := readStart(config)
	if err != nil {
		return "", err
	}
	names, err := finishedCheckouts(work, c.First)
	if err != nil {
		return "", err
	}
	run := copilottrust.Run{Workspace: work, Person: c.RepoConfig.Trusts.Person}
	if len(names) > 0 {
		run, _ = c.RepoConfig.startTrust(work, names[0], gitlet, stderr)
	}
	_, d, err := c.RepoConfig.wouldTrust(run)
	if err != nil || run.Start == "" || d.Untrusted != "" || !copilottrust.Trusts(d.Folders, run.Start) {
		return "", err
	}
	return run.Start, nil
}

// readStart is the launch config at config, whose repoConfig is there and holds,
// and the directory its checkouts sit in.
func readStart(config string) (c launchConfig, work string, err error) {
	raw, err := readBounded(config, maxConfig)
	if err != nil {
		return c, "", err
	}
	if err = json.Unmarshal(raw, &c); err != nil {
		return c, "", err
	}
	if c.RepoConfig == nil {
		return c, "", errors.New("the launch config names no repoConfig")
	}
	if err = c.RepoConfig.check(); err != nil {
		return c, "", err
	}
	work, err = workdir(c.Workdir)
	return c, work, err
}

// copilotTrustedWord is all copilot-held prints for a checkout the seat trusts as it
// stands; the run's extension takes any other answer for a no, copilotKeptWord for one
// under which Copilot trusts it all the same, by an entry no run may take out.
const (
	copilotTrustedWord = "trusted"
	copilotKeptWord    = "kept"
)

// runCopilotHeld takes the digest of the checkout a run started in again, during
// the run ([heldStart]): what the run's extension asks once a server file of that
// checkout changed (copilot_servers.mjs).
func runCopilotHeld(_ context.Context, f flags, _ io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	word, err := heldStart(f.config, getenv(gitURLVar), stderr)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: taking the digest of the checkout the run started in again: %v\n", err)
		return exitError
	}
	if word != "" {
		fmt.Fprintln(stdout, word)
	}
	return exitDone
}

// heldStart is the word for the checkout the run started in as it stands now, under
// the launch config at config, "" for one nothing trusts. IT WRITES NO TRUSTED FOLDERS:
// what it judged may have changed as it would, so the extension puts its entry back
// itself. An entry the run's end has to take out is recorded first, as at a start
// ([recordAdded]).
func heldStart(config, gitlet string, stderr io.Writer) (string, error) {
	c, work, err := readStart(config)
	if err != nil {
		return "", err
	}
	dir, err := readBounded(filepath.Join(c.State, startFile), maxConfig)
	if err != nil {
		return "", err
	}
	name, err := filepath.Rel(work, string(dir))
	if err != nil || len(dir) == 0 || !filepath.IsLocal(name) || name == "." {
		return "", fmt.Errorf("the run started in %q, which is no checkout of %s", dir, work)
	}
	run, _ := c.RepoConfig.startTrust(work, name, gitlet, stderr)
	file, d, err := c.RepoConfig.wouldTrust(run)
	switch {
	case err != nil:
		return "", err
	case run.Trusted && d.Added != "":
		return copilotTrustedWord, recordAdded(c.RepoConfig.Trusts.Added, addedTrust{File: file, Folder: d.Added})
	case run.Trusted:
		return copilotTrustedWord, nil
	case d.Untrusted != "" || copilottrust.Trusts(d.Folders, run.Start):
		return copilotKeptWord, nil
	}
	return "", nil
}

// wouldTrust is what a start r makes of the trusted folders, and the file that lists
// them, writing nothing.
func (rc *launchRepoConfig) wouldTrust(r copilottrust.Run) (string, copilottrust.Decision, error) {
	var none copilottrust.Decision
	file, _, err := rc.trustsFile()
	if err != nil {
		return "", none, err
	}
	raw, err := readTrusts(file)
	if err != nil {
		return "", none, err
	}
	listed, err := copilottrust.Folders(raw)
	if err != nil {
		return "", none, fmt.Errorf("%s %w", file, err)
	}
	r.Shared = !inHome(rc.Trusts.Home, file)
	d, err := rc.decideTrusts(file, listed, r)
	return file, d, err
}

// decideTrusts is what a start r makes of listed, the folders of the config.json
// at file, for the start and for what names it before the run ([loadedStart]):
// refused where a folder it may not take out trusts the workspace itself and that
// holds config of its own ([copilottrust.Refusal]).
func (rc *launchRepoConfig) decideTrusts(file string, listed []string, r copilottrust.Run) (copilottrust.Decision, error) {
	d := copilottrust.Decide(listed, r)
	if d.Above == "" {
		return d, nil
	}
	files, err := repoconfig.Walk(checkoutFiles(r.Workspace), rc.Harness)
	if err == nil && len(files) == 0 {
		return d, nil
	}
	var held []string // what the walk refuses stands there too
	for _, root := range repoconfig.Roots(rc.Harness) {
		if _, serr := os.Lstat(filepath.Join(r.Workspace, root)); serr == nil {
			held = append(held, root)
		}
	}
	return copilottrust.Decision{}, copilottrust.Refusal(file, d.Above, r.Workspace, held)
}

// inHome reports whether file is known to lie in home, the box's, both as their
// links resolve, what is not there yet lying where the directory above it does.
// NOT KNOWN COUNTS AS OUTSIDE: what stands there may be somebody else's.
func inHome(home, file string) bool {
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		return false
	}
	for at := file; ; at = filepath.Dir(at) {
		if real, unread := filepath.EvalSymlinks(at); unread == nil {
			below, rerr := filepath.Rel(home, real)
			return rerr == nil && filepath.IsLocal(below)
		}
		if _, err = os.Lstat(at); !errors.Is(err, os.ErrNotExist) {
			return false // a link leading nowhere, or one that cannot be read
		}
	}
}

// trustsFile is where the links of the file of the trusted folders lead, and
// whether it is missing. A LINK LEADING NOWHERE IS REFUSED: a file put in its
// place would take the file off wherever its owner keeps it.
func (rc *launchRepoConfig) trustsFile() (string, bool, error) {
	file := rc.Trusts.File
	at, err := filepath.EvalSymlinks(file)
	if !errors.Is(err, os.ErrNotExist) {
		return at, false, err
	}
	if _, err = os.Lstat(file); err == nil {
		return "", false, fmt.Errorf("%s is kept through a link that leads to no file: make the file it names, or remove the link", file)
	}
	return file, true, nil
}

// readTrusts is the config.json at path, whole or refused
// ([copilottrust.Read]), nothing where it is missing.
func readTrusts(path string) ([]byte, error) {
	file, err := openRegular(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	raw, err := copilottrust.Read(file)
	if err != nil {
		return nil, fmt.Errorf("%s %w", path, err)
	}
	return raw, nil
}

// trustsStaged opens the name of the file the trusted folders' next content is staged
// in, beside them. ONCE THE TWO CHANGED PLACES IT HOLDS WHAT IT DISPLACED, which may be
// a sign-in saved that instant, so its name says what it should hold: the digest of the
// text the start read, then of the one it staged ([trustsDigest]). By that
// [sweepTrusts] tells a leftover from somebody's save. One still being written is named
// trustsWriting, and the run's extension names its own by its process
// (copilot_servers.mjs).
const (
	trustsStaged  = ".crewlet-trusts-"
	trustsWriting = trustsStaged + "new-"
)

// trustsNamed is a staged file's name, with the two digests it says.
var trustsNamed = regexp.MustCompile(`^` + regexp.QuoteMeta(trustsStaged) + `(` + noTrusts + `|[0-9a-f]{16})-([0-9a-f]{16})-`)

// trustsTries is how often a start sets the folders of a file that changed
// meanwhile: a write in the instant it takes to stage the next content, five
// times over, is no refreshed sign-in but a program that keeps writing.
const trustsTries = 5

// setTrusts sets the harness's trusted folders for r, and is what it decided,
// putting the file's next content in place by replace ([replaceUnchanged]), once
// what an earlier run's record names is out ([untrust]).
// THE FILE IS THE LOGIN'S TOO: it is replaced whole, in its own mode, where its
// links lead, by a rename no cut leaves half done, and one another program
// wrote meanwhile, a sign-in refreshed, is read again rather than written over.
// Copilot takes no lock, so what it saves is told by what the rename displaced
// ([replaceUnchanged]); Crewlet's own writers take one ([editTrusts]).
func (rc *launchRepoConfig) setTrusts(ctx context.Context, r copilottrust.Run,
	replace func(file string, was, next []byte) (bool, error), stderr io.Writer) (copilottrust.Decision, error) {
	var none copilottrust.Decision
	if err := untrust(ctx, rc.Trusts.Added, rc.Trusts.Lock, stderr); err != nil {
		return none, err
	}
	file, missing, err := rc.trustsFile()
	if err != nil {
		return none, err
	}
	if missing {
		if err = os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return none, err
		}
	}
	r.Shared = !inHome(rc.Trusts.Home, file)
	var d copilottrust.Decision
	if err = editTrusts(ctx, file, rc.Trusts.Lock, rc.startEdit(file, r, &d), replace, stderr); err != nil {
		return none, err
	}
	return d, nil
}

// startEdit is the [editTrusts] step of a start r of the config.json file, which
// leaves in d what it decided: a file of the box's own is set whole, any other
// edited, what is added to it recorded first.
func (rc *launchRepoConfig) startEdit(file string, r copilottrust.Run, d *copilottrust.Decision) func([]byte) (
	[]byte, bool, error) {
	return func(raw []byte) ([]byte, bool, error) {
		listed, err := copilottrust.Folders(raw)
		if err != nil {
			return nil, false, fmt.Errorf("%s %w", file, err)
		}
		if *d, err = rc.decideTrusts(file, listed, r); err != nil {
			return nil, false, err
		}
		if !r.Shared {
			return copilottrust.Set(raw, d.Folders)
		}
		if err = recordAdded(rc.Trusts.Added, addedTrust{File: file, Folder: d.Added}); err != nil {
			return nil, false, err
		}
		return copilottrust.Edit(raw, d.Dropped, d.Added)
	}
}

// editTrusts puts what next makes of the config.json file in its place by
// replace, writing nothing where it changes nothing, and reads it again where
// another program wrote it meanwhile, [trustsTries] times at most. EACH TRY HOLDS
// THE FILE'S LOCK from its read to its rename (lock, the shell that takes it), so
// no other start or end of a run writes between them: an entry one run took out
// would come back, and one it added would go. What a run cut short left beside the
// file is settled first, under the same lock ([sweepTrusts]).
func editTrusts(ctx context.Context, file, lock string, next func(raw []byte) ([]byte, bool, error),
	replace func(file string, was, next []byte) (bool, error), stderr io.Writer) error {
	sweep := func() error { return sweepTrusts(file, stderr) }
	for range trustsTries {
		if done, err := tryTrusts(ctx, file, lock, sweep, next, replace); err != nil || done {
			return err
		}
		sweep = func() error { return nil } // said once
	}
	return fmt.Errorf("%s changed each of the %d times its folders were set: another program, or another run's "+
		"start, keeps writing it", file, trustsTries)
}

// tryTrusts is one try of [editTrusts], false where the file has to be read again:
// it changed, or the lock was broken as this run stalled, so another may be writing.
func tryTrusts(ctx context.Context, file, lock string, sweep func() error, next func(raw []byte) ([]byte, bool, error),
	replace func(file string, was, next []byte) (bool, error)) (bool, error) {
	held, err := takeSharedLock(ctx, lock, 0, file+copyShared)
	if err != nil {
		return false, fmt.Errorf("the lock of %s was not taken: %w", file, err)
	}
	defer held.release()
	if err = sweep(); err != nil {
		return false, err
	}
	raw, err := readTrusts(file)
	if err != nil {
		return false, err
	}
	body, changed, err := next(raw)
	if err != nil || !changed {
		return true, err
	}
	if !held.ours() {
		return false, nil
	}
	return replace(file, raw, body)
}

// recordAdded writes at record what a start is about to add, BEFORE IT ADDS IT, so
// a run killed between the two leaves none that nobody takes out; and removes the
// record where it adds none, an entry that stood before being somebody else's. It is
// renamed into place, so a run killed as it writes leaves the whole record or none.
func recordAdded(record string, added addedTrust) error {
	if added.Folder == "" {
		if err := os.Remove(record); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	raw, err := json.Marshal(added)
	if err != nil {
		return err
	}
	if err = os.WriteFile(record+".next", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(record+".next", record)
}

// runCopilotUntrust takes out the folder a run's start added to a config.json that
// is not the box's own, as the record at -config names it, and then the record,
// which stays where the file could not be read or written. Its input is the shell
// that holds the file's lock ([editTrusts]).
func runCopilotUntrust(ctx context.Context, f flags, stdin io.Reader, _, stderr io.Writer, _ func(string) string) int {
	lock, err := io.ReadAll(io.LimitReader(stdin, maxConfig))
	if err == nil {
		err = untrust(ctx, f.config, string(lock), stderr)
	}
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: taking out the folder the run's start trusted: %v\n", err)
		return exitError
	}
	return exitDone
}

// untrust is [runCopilotUntrust] for the record at record, nothing where there is
// none. ANOTHER BOX MAY HAVE FOUND THE ENTRY STANDING, where it links the same file
// and keeps its workspace at the same path: it recorded nothing, and loses the
// entry here. Its run goes on: a subagent it starts later loads no hook of the
// checkout's, and its servers stop where their file changes, until its extension's
// next look puts the entry back (1.0.129; copilot_servers.mjs), recorded then ([heldStart]).
//
// A RECORD THAT DOES NOT READ IS DROPPED, and said: a start puts it there whole
// before it adds the folder ([recordAdded]), so this one names none, and kept, it
// would refuse every start after it.
func untrust(ctx context.Context, record, lock string, stderr io.Writer) error {
	raw, err := readBounded(record, maxConfig)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var added addedTrust
	if err = json.Unmarshal(raw, &added); err != nil {
		fmt.Fprintf(stderr, "notehelper: the record of the folder a run trusted, %s, does not read and is dropped: %v\n", record, err)
		return os.Remove(record)
	}
	file, err := filepath.EvalSymlinks(added.File)
	if err == nil {
		err = editTrusts(ctx, file, lock, func(raw []byte) ([]byte, bool, error) {
			next, changed, eerr := copilottrust.Edit(raw, []string{added.Folder}, "")
			if eerr != nil {
				eerr = fmt.Errorf("%s %w", file, eerr)
			}
			return next, changed, eerr
		}, replaceUnchanged, stderr)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Remove(record)
}

// swapTrusts has two files change places ([exchangeNames]), and stageTrustsNew writes one
// beside another; a test stands in for each to save, to be cut short or to be another
// start, between two steps.
var (
	swapTrusts     = exchangeNames
	stageTrustsNew = stageBeside
)

// replaceUnchanged puts next in the place of file, in file's mode, where it
// still holds was (nil for no file); false, the file as it is, where it does not. A
// FILE WHOSE MODE GRANTS NO WRITE IS REFUSED, as the engine's own write of a home file
// is: the person made it read-only, though its directory would let the rename through.
//
// WHAT IT DISPLACED DECIDES, not the last look before: the two files change places in
// one step, so config.json is never missing, and what came out is compared with was.
// Anything else was saved in between and goes back ([putBackSaved]). Two saves are not
// seen: one written into the open file rather than renamed over it, and, on a
// filesystem that knows no exchange, one between the last look and the rename.
func replaceUnchanged(file string, was, next []byte) (bool, error) {
	mode := os.FileMode(0o600)
	if info, err := os.Stat(file); err == nil {
		mode = info.Mode().Perm()
	}
	if mode&0o222 == 0 {
		return false, fmt.Errorf("%s is read-only, its mode granting no write, so its trusted folders were not set: "+
			"make it writable (chmod u+w), or point a link at a writable copy", file)
	}
	read, put := trustsDigest(was), trustsDigest(next)
	staged, err := stageTrusts(file, read, put, next, mode)
	if err != nil {
		return false, fmt.Errorf("writing %s: %w", file, err)
	}
	if staged == "" {
		return false, nil // another start broke the lock and took it for a leftover
	}
	now, err := trustsDigestAt(file)
	switch {
	case err != nil || now != read:
		return false, errors.Join(err, dropStaged(staged))
	case was == nil:
		if err = landEntry(staged, file); err == nil {
			return true, nil
		}
		if errors.Is(err, os.ErrExist) || errors.Is(err, os.ErrNotExist) {
			err = nil // saved meanwhile, or another start took the staged file for a leftover
		}
		return false, errors.Join(err, dropStaged(staged))
	}
	switch err = swapTrusts(staged, file); {
	case noSuchRename(err):
		if err = os.Rename(staged, file); err == nil {
			return true, nil
		}
		fallthrough
	case err != nil:
		if errors.Is(err, os.ErrNotExist) {
			err = nil // the file was removed meanwhile, or another start took the staged one
		}
		return false, errors.Join(err, dropStaged(staged))
	}
	displaced, err := trustsDigestAt(staged)
	switch {
	case err == nil && displaced == noTrusts:
		return false, nil // another start broke the lock and settled it ([sweepTrusts])
	case err == nil && displaced == read:
		return true, dropStaged(staged)
	}
	return false, putBackSaved(staged, file, put)
}

// putBackSaved puts the save staged holds back in the place of file, whose content,
// put, displaced it. A SAVE LATER STILL COMES OUT IN ITS PLACE, and goes back the same
// way: whatever is displaced last is the newest. A staged file that is gone was taken
// by another start, which broke the lock ([sweepTrusts]). WHERE FILE IS GONE, IT WAS
// REMOVED AFTER THE SAVE, a sign-out say, since the exchange leaves one there: the save
// goes too.
func putBackSaved(staged, file, put string) error {
	for range trustsTries {
		saved, _ := trustsDigestAt(staged) // "" for one that doesn't read, which goes back all the same
		if saved == noTrusts {
			return nil
		}
		if err := swapTrusts(staged, file); errors.Is(err, os.ErrNotExist) {
			if now, nerr := trustsDigestAt(file); nerr == nil && now == noTrusts {
				return dropStaged(staged)
			}
			continue // the staged file is gone, or the file is back
		} else if err != nil {
			return fmt.Errorf("%s holds a newer %s, which could not be put back: %w", staged, file, err)
		}
		if out, err := trustsDigestAt(staged); err == nil && out == put {
			return dropStaged(staged)
		}
		put = saved
	}
	return fmt.Errorf("%s was saved each of the %d times a newer one was put back: the newest is %s", file, trustsTries, staged)
}

// sweepTrusts settles what runs cut short left beside file, under its lock, since a
// live one's staged file may hold the only copy of a save: a file still being written,
// the extension's, and one holding what its name says ([trustsStaged]) go. ANYTHING
// ELSE IS A SAVE IT DISPLACED: it goes back where file still reads as that run wrote it,
// and goes where there is no file, whose removal came later ([putBackSaved]). Else
// nothing tells which of the two is newer, so it stays, and is said, as is one that
// can't be read.
//
// EACH IS TAKEN BY A NAME OF THIS SWEEP'S OWN before it is read, so that no two starts,
// one having broken the other's lock, put one save back twice, the second time out again.
func sweepTrusts(file string, stderr io.Writer) error {
	entries, err := os.ReadDir(filepath.Dir(file))
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), trustsStaged) || !e.Type().IsRegular() {
			continue
		}
		left := filepath.Join(filepath.Dir(file), e.Name())
		named := trustsNamed.FindStringSubmatch(e.Name())
		if named == nil {
			if err = dropStaged(left); err != nil {
				return err
			}
			continue
		}
		taken := left + "-"
		if err = os.Rename(left, taken); errors.Is(err, os.ErrNotExist) {
			continue // another start's by now
		}
		var stays string
		if stays, err = settleTaken(taken, file, named[1:], err); err != nil {
			return err
		}
		if stays == "" {
			continue
		}
		if err = os.Rename(taken, left); err != nil && !errors.Is(err, os.ErrNotExist) {
			left = taken
		}
		fmt.Fprintf(stderr, "notehelper: %s %s\n", left, stays)
	}
	return nil
}

// settleTaken settles the leftover taken of file, whose name says it was staged over the
// first of digests to hold the second, unread what kept it from being taken: why it stays,
// "" where it is settled.
func settleTaken(taken, file string, digests []string, unread error) (string, error) {
	holds := ""
	if unread == nil {
		holds, unread = trustsDigestAt(taken)
	}
	if unread != nil {
		return fmt.Sprintf("was left beside %s by a run that was cut short, and can't be read: %v. If it holds a save of the "+
			"file, the newer of the two belongs in its place, else it can go", file, unread), nil
	}
	if holds == noTrusts || slices.Contains(digests, holds) {
		return "", dropStaged(taken)
	}
	switch now, err := trustsDigestAt(file); {
	case err != nil:
		return "", err
	case now == noTrusts:
		return "", dropStaged(taken)
	case now == digests[1]:
		return "", putBackSaved(taken, file, now)
	}
	return fmt.Sprintf("holds a save of %s from the moment a run that was cut short set its folders, and "+
		"the file changed since: the newer of the two belongs in its place, the other can go", file), nil
}

// stageTrusts writes next, on disk, to a file beside file, in mode, and names it by
// read and put once it is whole ([trustsStaged]); "" where another start, the lock
// broken, took it for a leftover before that.
func stageTrusts(file, read, put string, next []byte, mode os.FileMode) (string, error) {
	writing, err := stageTrustsNew(file, trustsWriting+"*", next, mode)
	if err != nil {
		return "", err
	}
	staged := filepath.Join(filepath.Dir(file), trustsStaged+read+"-"+put+"-"+
		strings.TrimPrefix(filepath.Base(writing), trustsWriting))
	if err = os.Rename(writing, staged); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", errors.Join(err, dropStaged(writing))
	}
	return staged, nil
}

// dropStaged removes a staged file, there or not.
func dropStaged(staged string) error {
	if err := os.Remove(staged); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// noTrusts is [trustsDigest] no file.
const noTrusts = "none"

// trustsDigest is the opening of the SHA-256 of a config.json's text, [noTrusts] for nil.
func trustsDigest(text []byte) string {
	if text == nil {
		return noTrusts
	}
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:8])
}

// trustsDigestAt is [trustsDigest] the file at path, however long it is.
func trustsDigestAt(path string) (string, error) {
	file, err := openRegular(path)
	if errors.Is(err, os.ErrNotExist) {
		return noTrusts, nil
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	sum := sha256.New()
	if _, err = io.Copy(sum, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)[:8]), nil
}

// native is spec as the checkout s names is handed: its instructions as any
// other's, for the launch that leaves it out ([copilotLaunch]), and none of
// the skills the harness lists itself from the checkout it starts in. A harness that
// starts in no other than one it loads whole is handed neither.
func (s *checkoutStart) native(h repoconfig.Harness, spec checkoutSpec) checkoutSpec {
	if s == nil {
		return spec
	}
	spec.native, spec.nativeSkills, spec.nativeText = s.name, nil, handedForms[h].inside
	if !s.trusted {
		for _, dir := range handedForms[h].trustedSkills {
			spec.nativeSkills = append(spec.nativeSkills, skillDirSlot{Dir: dir})
		}
	}
	return spec
}

// handedTo is spec as the checkout name is handed ([checkoutStart.native]).
func (spec checkoutSpec) handedTo(name string) checkoutSpec {
	if spec.native != "" && spec.native == name {
		if spec.SkillDirs = spec.nativeSkills; spec.nativeText {
			spec.Instructions = nil
		}
	}
	return spec
}
