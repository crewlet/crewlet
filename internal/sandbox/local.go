package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/procgroup"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// localLog names the LOCAL backend; the package-neutral logger is in
// protocol.go, so the shared runtime is not stamped "sandbox.local".
var localLog = logging.Get("sandbox.local")

// WorkspaceSubdir is where a box's checkout lives, relative to its home: the
// harness's working directory. Kept under the home so container mode
// needs exactly one bind mount.
const WorkspaceSubdir = "workspace"

// WorkspaceVar is the variable a box's commands read its workspace's absolute
// path from ([Workspace]): a harness may start in a checkout below it, so
// nothing a run is told counts from its working directory. The ENGINE'S, set
// for every job and check (config.ReservedSandboxEnv lists it).
const WorkspaceVar = "CREWLET_WORKSPACE"

// Workspace is the absolute path of the workspace of a box whose home is home.
func Workspace(home string) string { return home + "/" + WorkspaceSubdir }

// InWorkspace is the absolute path p in box relative to box's workspace, and
// whether it lies there: under the workspace as it is written ([Workspace]) or,
// on a direct box, whose files this process sees, as its links resolve, since a
// harness's own directory reads so where its home is reached through a link.
func InWorkspace(box Sandbox, p string) (string, bool) {
	at := Workspace(box.Home())
	clean := path.Clean(p) + "/"
	rel, inside := strings.CutPrefix(clean, at+"/")
	if _, direct := box.(*directBox); direct && !inside {
		if linked, err := filepath.EvalSymlinks(at); err == nil {
			rel, inside = strings.CutPrefix(clean, linked+"/")
		}
	}
	if !inside {
		return "", false
	}
	return path.Clean(rel), true
}

// ContainerPrefix names every container this backend starts, so a stray box is
// identifiable — and greppable in `docker ps` — without consulting Crewlet.
const ContainerPrefix = "crewlet-sbx-"

// ControlTimeout bounds a CONTROL-PLANE command: mkdir, `docker exec`, the
// liveness probe, and a container box's start (its `docker run`, including
// the pull of an image the host lacks). Never the detached launched job,
// which is deliberately uncapped. Sized for a container runtime under load.
//
// Exported for internal/org's DefaultScheduleTimeout, which must outlast what
// a turn spends before its run starts, the box's start among it; a test in
// internal/engine holds the two in order.
const ControlTimeout = 120 * time.Second

// minReapAge floors the orphan reaper's cutoff whatever grace it is handed: a
// tiny one would otherwise make every box on the host reapable at once,
// including ones another engine just created.
const minReapAge = time.Minute

// BoxRootEnv overrides where local boxes are created.
const BoxRootEnv = "CREWLET_SANDBOX_LOCAL_HOME"

// LocalError reports a local box that could not be created, reached, or torn
// down.
type LocalError struct {
	msg string

	// class is what clears it, where the backend knows ([WhyOf]); empty
	// for a failure of the engine host's own — a directory it could not
	// create — which is the node's fault to report as one.
	class Why
	// cause is the failure the box's refusals are classed by ([leftRoot],
	// [refusedPath]), where the message words one: nil for most.
	cause error
}

func (e *LocalError) Error() string { return e.msg }

// Unwrap is the failure the message words, nil where there is none.
func (e *LocalError) Unwrap() error { return e.cause }

// localCausef is a [LocalError] wording cause: a directory a box's root would
// not make, refused for where its way leads as a read of it is.
func localCausef(cause error, format string, args ...any) error {
	return &LocalError{msg: fmt.Sprintf(format, args...), cause: cause}
}

func (e *LocalError) why() (Why, bool) { return e.class, e.class != "" }

func localErrorf(format string, args ...any) error {
	return &LocalError{msg: fmt.Sprintf(format, args...)}
}

// localRefusedf is a [LocalError] the backend can class: a container runtime
// that will not start the configured image, or a mount it cannot share.
func localRefusedf(why Why, format string, args ...any) error {
	return &LocalError{msg: fmt.Sprintf(format, args...), class: why}
}

// BoxRoot is the directory local boxes are made under for a company whose
// `providers.sandbox.local.state_dir` is stateDir: the state_dir as written,
// else [DefaultBoxRoot].
//
// ONE RULE for every box the engine makes on its host: a seat's boxes in
// either local cell ([NewLocal]). This is the volume an operator sizes for
// boxes; a root derived from anything else puts a run's writes on a volume
// nobody sized for them.
func BoxRoot(stateDir string) string {
	if stateDir == "" {
		return DefaultBoxRoot()
	}
	return stateDir
}

// absBoxRoot is [BoxRoot] of stateDir as an absolute path: read against the
// directory the engine started in, whatever a later change of it.
func absBoxRoot(stateDir string) (string, error) {
	root := BoxRoot(stateDir)
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", localErrorf("providers.sandbox.local.state_dir %q is not a usable path: %v", root, err)
	}
	return abs, nil
}

// DefaultBoxRoot is the parent directory local boxes are created under when
// the company names no `providers.sandbox.local.state_dir` ([BoxRoot]).
func DefaultBoxRoot() string {
	if override := strings.TrimSpace(os.Getenv(BoxRootEnv)); override != "" {
		return override
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = os.TempDir()
	}
	return filepath.Join(home, ".crewlet", "sandboxes")
}

// ---------------------------------------------------------------------
// box layout
// ---------------------------------------------------------------------

// boxLayout is where one box's files live on the engine host: one directory,
// root, holding TWO SIDES that must never be one.
//
// HOME is the box's side: the harness's HOME, checkout and run files, and in
// container mode the only directory bind-mounted, so whatever runs in the box
// writes all of it. RECORDS is the engine's side, beside the home: what a
// reconnect needs (Connect gets only an id, maybe in another process), worth
// keeping only if the box cannot rewrite it. A box that could would name any
// host file as the login to write back over, plant a link the next env rewrite
// follows out, or leave a pipe whose open blocks every reader.
//
// In direct mode (engine's user, no mount) nothing here is a boundary.
type boxLayout struct {
	id   string
	root string
	// fixedHome is the box's home where its backend keeps it at a fixed path
	// ([LocalOptions.Home]), else empty and the home is under root.
	fixedHome string
	// seenHome is the box's home as the box names it, "" where that is the host's
	// path for it: what an absolute link in the home is judged by ([boxLayout.loginPlace]).
	seenHome string
	// credentialSteps observes this box's teardown login write-back
	// ([hostbox.CredentialSteps]): its backend's ([Local.credentialSteps]), nil
	// in production. On the layout because the layout is the one value every
	// teardown holds (Close, Kill, the orphan reaper, a reconnected box).
	credentialSteps hostbox.CredentialSteps
	// loginStep observes each step of a change of the login the box holds, its
	// backend's ([Local.loginStep]): nil in production.
	loginStep func(step string)
	// opening observes each directory the box's removal is about to open
	// ([openDirs]), its backend's ([Local.opening]): nil in production.
	opening func(dir string)
	// stampEvery is how often [keepStamped] stamps the box, its backend's
	// ([Local.stampEvery]): zero, for [provisionRefresh], in production.
	stampEvery time.Duration
	// statTaken observes each read's open once the one stat that sizes it
	// and that its change check compares with is taken ([boxLayout.opened]):
	// nil in production, a test's writer growing the file there.
	statTaken func(f *os.File)
	// handing is the launch's [Spec.Handing], nil where none makes or takes the box.
	handing Handing
}

// home is the box's own side: its HOME, and its mount in container mode.
func (l boxLayout) home() string {
	if l.fixedHome != "" {
		return l.fixedHome
	}
	return filepath.Join(l.root, "home")
}

// records is the engine's side, out of the box's reach in container mode.
func (l boxLayout) records() string { return filepath.Join(l.root, "records") }

func (l boxLayout) workspace() string { return filepath.Join(l.home(), WorkspaceSubdir) }

// tmp is the box's own temporary directory: every temp root its processes
// are pointed at ([TempRootEnv]), inside the home so a run's temporary files
// stay in its box.
func (l boxLayout) tmp() string { return filepath.Join(l.home(), ".tmp") }

// meta is the box's own .crewlet/, where its runner's markers, reports and
// bin directory live: the box's side, never a record.
func (l boxLayout) meta() string { return filepath.Join(l.home(), ".crewlet") }

// metaName is [boxLayout.meta] as a name in the home.
const metaName = ".crewlet"

// openHome is the box's home opened as an os.Root; EVERY HOST-SIDE ACCESS TO
// A FILE THE BOX HOLDS (read, write, mkdir, remove) goes through one, by a
// name relative to it.
//
// THE HOME IS THE BOX'S TO WRITE: a container's job writes its whole mounted
// home, a direct job its whole home, and both run a checkout's scripts. So any directory in it may become a link
// at any moment; a path checked then opened by name is two walks, while the
// root walks it once and refuses a link leading outside it.
//
// Opened per access, not held: a box value is remade by every reconnect and
// dropped without teardown, and a held descriptor would outlive the directory.
func (l boxLayout) openHome() (*os.Root, error) { return os.OpenRoot(l.home()) }

// openRecords is the box's records opened as an os.Root, which every access to
// one of the engine's records about the box is made through, for the same
// reason as [boxLayout.openHome]: a direct box's job runs as the engine's own
// user, and nothing about where a record lies is taken on trust.
func (l boxLayout) openRecords() (*os.Root, error) { return os.OpenRoot(l.records()) }

// mkdirHome makes rel, and every directory above it, in the box's home,
// through its root. Something other than a directory on the way is refused
// as what it is ([notDirOnWay]), as a read of a file beneath it is: looked at
// first, since the root's MkdirAll makes a directory a link leading to nothing
// names once it is beneath it, and again where the making failed.
func (l boxLayout) mkdirHome(rel string) error {
	home, err := l.openHome()
	if err != nil {
		return err
	}
	defer func() { _ = home.Close() }()
	if refused := notDirOnWay(home, rel, true); refused != nil {
		return refused
	}
	err = home.MkdirAll(rel, hostbox.DirMode)
	if err != nil {
		if refused := notDirOnWay(home, rel, true); refused != nil {
			return refused
		}
	}
	return err
}

// pidFile records the detached job's process group so teardown can reach it
// even in a fresh engine that never held the handle.
//
// It holds a [procgroup.Leader], the pid AND its leader's start time, never a
// bare pid: the file is read back by a later process, possibly hours on, and a
// pid alone may by then lead a stranger's group. Signalling that would reach
// somebody else's processes, and probing it would keep a dead box alive.
func (l boxLayout) pidFile() string { return filepath.Join(l.records(), pidRecord) }

// aliveFile is the keepalive stamp the orphan reaper reads ([lastSeen]) of a box
// that records neither a run nor a check ([recordedRun]): a cached home's build
// box, or one a crash cut off as it was made.
//
// A directory's mtime does NOT move on writes inside its subdirectories, so
// the box root's timestamp is its creation time for life. This file is touched
// on every [Sandbox.Touch] (the waiter's, once per poll for the box it keeps
// alive) and by a launch for the box it is provisioning, which has no job yet
// and only the stamp keeps from another launch's orphan sweep.
func (l boxLayout) aliveFile() string { return filepath.Join(l.records(), aliveRecord) }

// credentialsFile records the logins this box was seeded with
// ([seededCredential]), so a reconnect knows which files to write back and
// against what. Every production teardown goes through Connect or Kill, never
// the object Create returned, so without it every run's refreshed login would
// be discarded.
func (l boxLayout) credentialsFile() string { return filepath.Join(l.records(), credentialsRecord) }

// runFile records the run or check the box was made for ([boxRun]), which is
// how this host tells a box nothing names any more from one in use ([HostBox],
// [CheckBox]).
func (l boxLayout) runFile() string { return filepath.Join(l.records(), runRecord) }

// startFile records when a container box's job started and its process group IN
// ITS CONTAINER, as the exec that started it read them off the kernel
// ([containerBox.StartBackground]): `<start> <group> <handle>`, so
// [containerBox.KillJob] can end every process of the job it names and nothing
// else. Only the exec knows them: the job's first process may be gone at once.
// A record of the engine's, out of the job's reach, since what is signalled
// through it is read back from it.
func (l boxLayout) startFile() string { return filepath.Join(l.records(), startRecord) }

// leftFile is where a direct job's supervisor names the processes it could not
// end ([logLeft]).
func (l boxLayout) leftFile() string { return filepath.Join(l.records(), leftRecord) }

// witnessFile records the engine process that last saw the box's job running,
// which is how a job its engine's restart killed is told from one that ended
// ([jobEnd]).
func (l boxLayout) witnessFile() string { return filepath.Join(l.records(), witnessRecord) }

// The records' names in the box's records ([boxLayout.openRecords]), each the
// last element of the path its method above names.
const (
	pidRecord         = "box.pid"
	aliveRecord       = "alive"
	credentialsRecord = "credentials.json"
	runRecord         = "run.json"
	witnessRecord     = "witness"
	startRecord       = "job.start"
	leftRecord        = "job.left"
	leftLoginsRecord  = "logins.left" // ([leftLogins])
)

// seededCredential is one login file a box was seeded with, as the box's
// RECORD keeps it: its source on the engine host, the SHA-256 of the bytes the
// box was given ("" for a file the shared login did not hold then), and its
// rule ([Spec.CredentialRules]), by which a mixed file's seed is its login's
// fields alone.
//
// THE SEED IS WHAT A WRITE-BACK IS JUDGED AGAINST, not the shared login at
// teardown: an idle box's copy differs from that once anybody else writes, and
// putting a stale seed back over a login the host refreshed meanwhile, whose
// refresh token the vendor had already rotated away, logs every seat out. An
// absent file is recorded too: a file added since is a newer login.
type seededCredential struct {
	Source string                  `json:"source"`
	Seed   string                  `json:"seed"`
	Rule   harnessprofile.FileRule `json:"rule"`

	// At is where in the home the file was last put or seen to lie, its path's links
	// followed ([boxLayout.loginPlace]); "" is not known.
	At string `json:"at,omitempty"`

	// Brought is what a mixed file came with, its settings too, which goes out of
	// the box with the login. NIL IS NOT RECORDED, by a build that does not know the
	// field: every login key goes then. A build that drops it leaves the settings.
	Brought *harnessprofile.Brought `json:"brought,omitempty"`
}

// brought is Brought, nothing for none recorded.
func (s seededCredential) brought() harnessprofile.Brought {
	if s.Brought == nil {
		return harnessprofile.Brought{}
	}
	return *s.Brought
}

// boxLogin is one login a box is seeded with: the files of one shared
// credential directory, by the path relative to the box's home each is seeded
// at, against its absolute path on the engine host.
type boxLogin struct {
	dir   string
	files map[string]string
}

// names is every file of the login, by its name in the shared directory.
func (b boxLogin) names() []string {
	names := make([]string, 0, len(b.files))
	for _, source := range b.files {
		names = append(names, filepath.Base(source))
	}
	slices.Sort(names)
	return names
}

// stillSeed reports whether shared, what the login's directory holds now, is
// what a box was seeded with: every file it was given with the login it had, and
// none it was not given.
func (b boxLogin) stillSeed(seeded map[string]seededCredential, shared map[string][]byte) bool {
	for relative, source := range b.files {
		content, present := shared[filepath.Base(source)]
		seed := seeded[relative].Seed
		if (seed == "") == present || (present && seedDigest(seeded[relative].Rule, content) != seed) {
			return false
		}
	}
	return true
}

// loginsOf groups a box's credential files into the LOGINS they are: one per
// shared credential directory, which is the unit every writer of that
// directory writes and every reader reads ([hostbox.WriteCredentials]). A
// profile's credential files all live in one directory, so a box has one —
// but a map naming two is two logins, each read and written whole.
func loginsOf(files map[string]string) []boxLogin {
	byDir := map[string]map[string]string{}
	for relative, source := range files {
		dir := filepath.Dir(source)
		if byDir[dir] == nil {
			byDir[dir] = map[string]string{}
		}
		byDir[dir][relative] = source
	}
	out := make([]boxLogin, 0, len(byDir))
	for _, dir := range slices.Sorted(maps.Keys(byDir)) {
		out = append(out, boxLogin{dir: dir, files: byDir[dir]})
	}
	return out
}

// seedCredentials copies the harness login into the box before the harness runs, and
// reports what it seeded: every file of the login by its path relative to the home, with
// the digest of what the box was given, and "" for a file the shared directory lacks,
// which is not seeded and so never written back over. A login that cannot be put in is
// said and left out; one the box's record cannot name, or that does not come out again
// whole, is an error.
//
// Each login is READ WHOLE under the shared directory's lock ([hostbox.ReadCredentials]),
// so a seed never straddles a write, and seeded WHOLE OR NOT AT ALL ([seedLogin]): half a
// login fails inside the run in a way nothing outside explains. Keys come from an
// operator-overridable profile, so each is placed in the home first ([boxLayout.loginPlace]):
// a "../../etc/cron.d/x" would otherwise write a host file.
func seedCredentials(
	ctx context.Context, l boxLayout, files map[string]string, rules map[string]harnessprofile.FileRule,
) (map[string]seededCredential, error) {
	seeded := map[string]seededCredential{}
	if len(files) > 0 {
		l.beforeLogin(ctx)
	}
	for _, login := range loginsOf(files) {
		err := seedLogin(ctx, l, login, rules, seeded)
		if errors.Is(err, errLoginUnrecorded) {
			return nil, fmt.Errorf("sandbox: seeding box %s with the login of %s: %w", l.id, login.dir, err)
		}
		if err != nil {
			localLog.Warn("local_sandbox_credential_seed_failed",
				"sandbox_id", l.id, "dir", login.dir, "error", err.Error(),
				"detail", "the box was given none of this login, so its run is not signed in by it")
		}
	}
	return seeded, nil
}

// errLoginUnrecorded says that a login lies in the box, or would, that its record does
// not name.
var errLoginUnrecorded = errors.New("the box's record of the logins it holds could not be kept")

// loginsHeld is the paths of files whose engine-host source is there
// ([RunRequest.LoginFiles]), and of those that hold a login by their rule
// ([RunRequest.Logins]): an entry names every file its login may hold, so one
// nobody signed in to names files too, and a logout leaves a mixed one its
// settings. ONE THAT CANNOT BE READ OR JUDGED IS NOT NAMED: a run speaks of the
// login the company set, and nothing here shows that it set one.
func loginsHeld(files map[string]string, rules map[string]harnessprofile.FileRule) (there, held []string) {
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		content, err := os.ReadFile(files[rel]) //nolint:gosec // the entry's own login, at the path its harness keeps it
		if err != nil {
			continue
		}
		there = append(there, rel)
		rule := rules[rel]
		rule.Name = filepath.Base(files[rel])
		if login, err := rule.HoldsLogin(content); err == nil && login {
			held = append(held, rel)
		}
	}
	return there, held
}

// seedLogin seeds one login into a box, every file the shared directory
// holds of it or none, and adds it to seeded, the box's record, WRITTEN BEFORE THE FILES as
// in [seedLoginless]. Each file is handed whole,
// a mixed one's settings with its login, and held to its login alone
// ([harnessprofile.FileRule.Login]); one that cannot be read for it fails the
// whole login.
func seedLogin(
	ctx context.Context, l boxLayout, login boxLogin, rules map[string]harnessprofile.FileRule,
	seeded map[string]seededCredential,
) error {
	// PLACED BEFORE ANYTHING IS READ, so a login with one path out of the box is
	// seeded nowhere.
	places, err := l.takesLogin(login.files)
	if err != nil {
		return err
	}
	seed, err := readLoginSeed(ctx, login, rules)
	if err != nil {
		return err
	}
	if err = l.handed(ctx, seed); err != nil {
		return fmt.Errorf("%w: %w", errLoginUnrecorded, err)
	}
	nowAt(seed.record, places)
	maps.Copy(seeded, seed.record)
	if err = recordCredentialMap(l, seeded); err != nil {
		return fmt.Errorf("%w: %w", errLoginUnrecorded, err)
	}
	if err = seed.put(ctx, l); err == nil || errors.Is(err, errLoginUnrecorded) {
		return err
	}
	for rel := range seed.record {
		delete(seeded, rel)
	}
	// WHERE THIS FAILS the record names more than the box holds, which nothing takes for a login.
	if len(seeded) == 0 {
		return errors.Join(err, removeLoginRecord(l))
	}
	return errors.Join(err, recordCredentialMap(l, seeded))
}

// takesLogin is where each of files, a login's by their paths in the home, lies in the
// box at l, or why one has no place there.
func (l boxLayout) takesLogin(files map[string]string) (map[string]string, error) {
	home, err := l.openHome()
	if err != nil {
		return nil, err
	}
	defer func() { _ = home.Close() }()
	places := map[string]string{}
	for _, relative := range slices.Sorted(maps.Keys(files)) {
		if places[relative], err = l.loginPlace(home, relative); err != nil {
			return nil, fmt.Errorf("the credential path %q: %w", relative, err)
		}
	}
	return places, nil
}

// nowAt sets where each file of seeded that places names lies. Of a record that names a
// place already, only [boxLayout.stillAt] asks it, which settled that one.
func nowAt(seeded map[string]seededCredential, places map[string]string) {
	for rel, at := range places {
		if rec, recorded := seeded[rel]; recorded {
			rec.At = at
			seeded[rel] = rec
		}
	}
}

// loginSeed is one login read to seed a box with: what the box's record says of
// it, and the content of each file the shared directory holds of it, by its path
// in the box's home.
type loginSeed struct {
	record  map[string]seededCredential
	content map[string][]byte
}

// handed tells the launch what seed holds, before any of it is in the box
// ([Spec.Handing]).
func (l boxLayout) handed(ctx context.Context, seed loginSeed) error {
	var values []string
	for _, rel := range slices.Sorted(maps.Keys(seed.content)) {
		values = append(values, loginValues(seed.content[rel])...)
	}
	return l.names(ctx, values, nil)
}

// names tells the launch of values: those a login about to be in the box holds, and those
// of one about to be taken out, which the box may have refreshed itself, so that nothing
// but its file names them; unread is why one of those could not be read. An error leaves
// the box as it is.
func (l boxLayout) names(ctx context.Context, values []string, unread error) error {
	if l.handing == nil {
		return nil
	}
	return l.handing(ctx, values, unread)
}

// readLoginSeed reads login whole, writing nothing.
func readLoginSeed(ctx context.Context, login boxLogin, rules map[string]harnessprofile.FileRule) (loginSeed, error) {
	seed := loginSeed{record: map[string]seededCredential{}, content: map[string][]byte{}}
	names := login.names()
	if len(slices.Compact(slices.Clone(names))) != len(names) {
		return loginSeed{}, fmt.Errorf("two of its files share a name in %s, which keeps one file by each name",
			login.dir)
	}
	unlock, err := hostbox.LockCredentials(ctx, login.dir)
	if err != nil {
		return loginSeed{}, err
	}
	shared, err := hostbox.ReadCredentials(login.dir, names)
	unlock()
	if err != nil {
		return loginSeed{}, err
	}
	for relative, source := range login.files {
		// A FILE WITH NO RULE carries nothing back: its zero rule names no
		// field and no store; one with a rule is read by its shared name.
		rec := seededCredential{Source: source, Brought: &harnessprofile.Brought{}}
		if rule, ruled := rules[relative]; ruled {
			rec.Rule = rule
			rec.Rule.Name = filepath.Base(source)
		}
		if content, present := shared[filepath.Base(source)]; present {
			held, err := rec.Rule.Login(content)
			if err == nil {
				*rec.Brought, err = rec.Rule.Brings(content)
			}
			if err != nil {
				return loginSeed{}, fmt.Errorf("seeding %q: %w", relative, err)
			}
			// THE SEED'S DIGEST IS OF THE LOGIN THE BOX IS GIVEN: read separately
			// it could describe a newer file than the box's, and the teardown
			// would then excuse a write it should have refused.
			rec.Seed = digestOf(held)
			seed.content[relative] = content
		}
		seed.record[relative] = rec
	}
	return seed, nil
}

// holds reports whether any file of s holds a login by its rule.
func (s loginSeed) holds() bool {
	for relative, content := range s.content {
		if mayHoldLogin(s.record[relative].Rule, content) {
			return true
		}
	}
	return false
}

// put writes s's files into the box at l, every one or none, each where its path
// leads in the box's home ([boxLayout.loginPlace]), its directories made there, so a
// link to nothing leads to the login then.
func (s loginSeed) put(ctx context.Context, l boxLayout) error {
	home, err := l.openHome()
	if err != nil {
		return err
	}
	defer func() { _ = home.Close() }()
	var written []string
	for _, relative := range slices.Sorted(maps.Keys(s.content)) {
		content := s.content[relative]
		target, placeErr := l.loginPlace(home, relative)
		if placeErr == nil && target != s.record[relative].At {
			placeErr = loginMoved(relative) // THE RECORD NAMES THE OTHER
		}
		if placeErr != nil {
			return errors.Join(fmt.Errorf("seeding %q: %w", relative, placeErr), takeBack(home, written))
		}
		if rule := s.record[relative].Rule; rule.Mixed() {
			content = ontoBoxFile(ctx, l, home, target, rule, content)
		}
		if err = writeBoxFile(home, target, content); movedSince(err) {
			err = loginMoved(relative)
		} else if holdsNoLogin(err) { // a directory made there that the box's user shut, or a name too long
			err = &unplacedLoginError{path: relative, why: "leads where no login can be put: " + err.Error(), inHome: true}
		}
		if err != nil {
			return errors.Join(fmt.Errorf("seeding %q: %w", relative, err), takeBack(home, written))
		}
		written = append(written, target)
	}
	return nil
}

// takeBack removes the files of a login that was not written whole.
func takeBack(home *os.Root, written []string) error {
	for _, name := range written {
		if err := home.Remove(name); err != nil && !absent(err) {
			return fmt.Errorf("%w: %w", errLoginUnrecorded, err)
		}
	}
	return nil
}

// ontoBoxFile is shared, a mixed file, as the box l is given it: whole, over what
// the copy the box has at name holds beside it, as a setup step or the last job
// wrote it ([harnessprofile.FileRule.Onto]), an address of a key it brings said;
// shared itself where none there reads.
func ontoBoxFile(
	ctx context.Context, l boxLayout, home *os.Root, name string, rule harnessprofile.FileRule, shared []byte,
) []byte {
	content, present, err := readBoxFile(home, name)
	if err != nil || !present {
		return shared
	}
	onto, dropped, err := rule.Onto(content, shared)
	if err != nil {
		return shared
	}
	addressTakenOut(ctx, localLog, l.id, name, dropped)
	return onto
}

// writeBoxFile puts one seeded login file at name in a box's home, its parents
// created, as every file of a box is written: replaced whole, every step
// through the home's root ([replaceIn]).
func writeBoxFile(home *os.Root, name string, content []byte) error {
	if err := home.MkdirAll(filepath.Dir(name), hostbox.DirMode); err != nil {
		return err
	}
	return replaceIn(home, name, content)
}

// seedDigest is the digest of the login content holds, a copy of the file
// ([harnessprofile.FileRule.Login]): two copies whose login is one have one,
// whatever settings beside it differ. A copy that cannot be read for its login
// has "", no seed's.
func seedDigest(rule harnessprofile.FileRule, content []byte) string {
	seed, err := rule.Login(content)
	if err != nil {
		return ""
	}
	return digestOf(seed)
}

// digestOf is the SHA-256 of content in [hostbox.Digest]'s form.
func digestOf(content []byte) string {
	digest, _ := hostbox.Digest(bytes.NewReader(content)) // a bytes.Reader does not fail
	return digest
}

// collectCredentials writes each login the run refreshed back to the shared
// directory, a COMPARE-AND-SWAP against the seed ([writeBackLogin]).
//
// Most vendors rotate the refresh token with the access token, so discarding a
// refresh logs the fleet out, as does writing a login the box did not refresh
// over one the host did. Reads stay in the box's home ([readBoxFile]), so a
// "../../" key copies no host file over the credential store, and the map is the
// box's RECORD, out of its reach: the operator's profile says where it is written.
//
// A TEARDOWN, so it takes [context.WithoutCancel]; its one wait, another
// writer's lock, is bounded. Its error is why a login was not written back, and the
// box's removal then keeps that login ([boxLayout.removeEnded]).
func (l boxLayout) collectCredentials(ctx context.Context, seeded map[string]seededCredential) error {
	held, err := l.copies(seeded, l.saysUnplaced)
	if err != nil {
		return err
	}
	if err = l.waitsFor(refreshed(seeded, held)); err != nil {
		return err
	}
	return errors.Join(collectCopies(ctx, l, seeded, held)...)
}

// writeBack is collectCredentials of a box that yields to no other's login.
func (l boxLayout) writeBack(ctx context.Context, seeded map[string]seededCredential) error {
	held, err := l.copies(seeded, func(string, *unplacedLoginError) {}) // said already
	if err != nil {
		return err
	}
	return errors.Join(collectCopies(ctx, l, seeded, held)...)
}

// collectCopies is writeBack of held, the box's copies of the files of seeded, and
// answers why each login not written back was not: a box that lives on keeps its copy.
func collectCopies(ctx context.Context, l boxLayout, seeded map[string]seededCredential, held map[string]boxCopy) []error {
	ctx = context.WithoutCancel(ctx)
	var failed []error
	for _, login := range loginsOf(sourcesOf(seeded)) {
		got, err := writeBackLogin(ctx, l, login, seeded, held, l.commit)
		if err != nil {
			failed = append(failed, fmt.Errorf("writing back the login of %s: %w", login.dir, err))
			continue
		}
		l.saysWriteBack(seeded, got)
	}
	return failed
}

// commit is the [loginCommit] of every box.
func (l boxLayout) commit(dir string, names []string, next map[string][]byte) error {
	return hostbox.WriteCredentials(dir, names, next, l.credentialSteps)
}

// saysWriteBack logs what became of each file of seeded a write-back judged.
func (l boxLayout) saysWriteBack(seeded map[string]seededCredential, got map[string]writeBack) {
	for _, relative := range slices.Sorted(maps.Keys(got)) {
		switch outcome := got[relative]; outcome {
		case writeBackWritten:
			localLog.Info("local_sandbox_credential_refreshed", "sandbox_id", l.id, "file", relative)
		case writeBackChanged, writeBackRemoved, writeBackOtherAccount, writeBackNoAccount, writeBackUnreadable:
			// WARN: the one trace that a refresh the run made went nowhere;
			// two in a row on one login are worth a look. It names the file,
			// never what either copy holds.
			localLog.Warn("local_sandbox_credential_superseded",
				"sandbox_id", l.id, "file", relative, "path", seeded[relative].Source,
				"shared", string(outcome), "detail", supersededDetail[outcome])
		}
	}
}

// writeBack is what a teardown did with one login file.
type writeBack string

// supersededDetail is what local_sandbox_credential_superseded says of each
// outcome in which a login the run refreshed was not written back: one
// sentence apiece, because each leaves a different thing behind.
var supersededDetail = map[writeBack]string{
	writeBackUnreadable: "the box's copy of this login could not be read, so nothing of it was " +
		"written back, and the shared one was kept",
	writeBackOtherAccount: "the box's copy of this login names another account than the shared " +
		"one in its account fields or named token, so it was not written back, and the shared one was kept",
	writeBackNoAccount: "the file of this login that names its account lies where the engine reads none, so whose " +
		"the box's copy is could not be told: it was not written back, and the shared one was kept",
	writeBackChanged: "the run refreshed this login, but the shared one changed after the box " +
		"was seeded — another seat's refresh, or a new crewlet llm login — so the shared one " +
		"was kept, being the newer",
	writeBackRemoved: "the run refreshed this login, but the shared one was removed after the " +
		"box was seeded — crewlet llm logout — and a box never creates one, so none was written",
}

const (
	// writeBackIdle: the box holds what it was seeded with, or nothing —
	// the run refreshed nothing, so there is nothing to write.
	writeBackIdle writeBack = "idle"
	// writeBackWritten: the box's refreshed login replaced the shared one.
	writeBackWritten writeBack = "written"
	// writeBackHeld: the shared login already holds what the box does.
	writeBackHeld writeBack = "held"
	// writeBackChanged: the shared login moved past the seed while the box
	// ran — another seat's refresh, a new `crewlet llm login` — so it is
	// newer than anything the box has to say, and was kept.
	writeBackChanged writeBack = "changed"
	// writeBackRemoved: the shared login was removed while the box ran —
	// `crewlet llm logout` — and a box never creates one.
	writeBackRemoved writeBack = "removed"
	// writeBackUnreadable: a file of the box's copy could not be read, so
	// nothing of it can be told apart, and the shared one was kept.
	writeBackUnreadable writeBack = "unreadable"
	// writeBackOtherAccount: the box's copy names another account than the
	// shared login ([harnessprofile.FileRule.SameAccount]), so it is no refresh of
	// that login, and the shared one was kept.
	writeBackOtherAccount writeBack = "other_account"
	// writeBackNoAccount: every file of the box's copy that would name its account lies
	// nowhere the engine reads ([boxCopy.nowhere]), so the shared one was kept.
	writeBackNoAccount writeBack = "account_unread"
)

// writeBackLogin writes the files of one login the run CHANGED back over the
// shared login, only while the shared login is STILL, as a whole, the one the
// box was seeded with, and reports what became of each changed file.
//
// TWO CONDITIONS, each a different lost login: a copy still holding its seed
// refreshed nothing, and writing it back reverts the host's writes since; a
// shared login no longer holding the seed (any file of it, or one it lacked)
// was rewritten by another refresh or a new login, and is the newer. So the
// compare and ONE WRITE of the whole login (never half, even if killed) are
// one step under [hostbox.LockCredentials], which every writer takes. A file
// the box was not seeded with is never written. commit: see [loginCommit].
func writeBackLogin(
	ctx context.Context, l boxLayout, login boxLogin, seeded map[string]seededCredential, copies map[string]boxCopy,
	commit loginCommit,
) (map[string]writeBack, error) {
	got := map[string]writeBack{}
	changed := map[string][]byte{}
	byName := map[string]string{}
	for _, relative := range slices.Sorted(maps.Keys(login.files)) {
		rec, held := seeded[relative], copies[relative]
		name := filepath.Base(rec.Source)
		byName[name] = relative
		switch {
		case rec.Seed == "":
		case held.err != nil:
			return nil, held.unread(relative)
		case !held.present || seedDigest(rec.Rule, held.content) == rec.Seed:
			got[relative] = writeBackIdle
		default:
			changed[name] = held.content
		}
	}
	if len(changed) == 0 {
		return got, nil
	}
	verdict := func(outcome writeBack) map[string]writeBack {
		for name := range changed {
			got[byName[name]] = outcome
		}
		return got
	}
	unlock, err := hostbox.LockCredentials(ctx, login.dir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	names := login.names()
	current, err := hostbox.ReadCredentials(login.dir, names)
	if err != nil {
		return nil, fmt.Errorf("reading the shared login: %w", err)
	}
	// A REFRESH THE SHARED LOGIN HOLDS ALREADY is written back, as by the change of
	// login this box ended in the middle of: nobody else moved the shared one.
	for name, content := range changed {
		if seeded[byName[name]].Rule.SameTokens(content, current[name]) {
			delete(changed, name)
			got[byName[name]] = writeBackHeld
		}
	}
	if len(changed) == 0 {
		return got, nil
	}
	// THE SHARED LOGIN STILL THE SEED, judged before anything is carried: a
	// login another writer moved or removed is newer than any refresh here.
	if !login.stillSeed(seeded, current) {
		if len(current) == 0 {
			return verdict(writeBackRemoved), nil
		}
		return verdict(writeBackChanged), nil
	}
	// ONLY TOKENS ARE CARRIED ([harnessprofile.FileRule.Carry]): a file's
	// refresh keys, never an endpoint, a key the run minted or a setting it
	// wrote, and a store's document held to the logins it was handed. A file
	// that then is the shared one changed nothing.
	for _, name := range slices.Sorted(maps.Keys(changed)) {
		kept, carryErr := seeded[byName[name]].Rule.Carry(changed[name], current[name])
		if carryErr != nil {
			// A COPY THAT CANNOT BE READ carries nothing: the shared login
			// stays, said as unreadable, never with the parser's words, which
			// may quote the file.
			return verdict(writeBackUnreadable), nil
		}
		if bytes.Equal(kept, current[name]) {
			delete(changed, name)
			got[byName[name]] = writeBackIdle
			continue
		}
		changed[name] = kept
	}
	if len(changed) == 0 {
		return got, nil
	}
	next := maps.Clone(current)
	maps.Copy(next, changed)
	if maps.EqualFunc(next, current, bytes.Equal) {
		return verdict(writeBackHeld), nil
	}
	// A COPY WHOSE ACCOUNT FIELDS OR NAMED TOKEN NAME ANOTHER ACCOUNT is not
	// written back ([harnessprofile.FileRule.SameAccount]): the whole login
	// stays as it is. Asked of EVERY file of the box's copy, changed or not,
	// against the login it was seeded with, which current is here; a file
	// holding them that the box dropped names none. One that lies nowhere the
	// engine reads is passed over where another names the account.
	named, unread := false, false
	for _, relative := range slices.Sorted(maps.Keys(login.files)) {
		rec := seeded[relative]
		if rec.Seed == "" || len(rec.Rule.IdentityKeys) == 0 {
			continue
		}
		held := copies[relative]
		if held.nowhere {
			unread = true
			continue
		}
		named = true
		if !held.present || !rec.Rule.SameAccountOf(held.content, current[filepath.Base(login.files[relative])], rec.brought()) {
			return verdict(writeBackOtherAccount), nil
		}
	}
	if unread && !named {
		return verdict(writeBackNoAccount), nil
	}
	err = commit(login.dir, names, next)
	if !hostbox.Committed(err) {
		return nil, err
	}
	if err != nil {
		// THE REFRESH IS THE LOGIN OF RECORD — its journal landed, and every
		// reader puts it in place before it reads — so it was written, and
		// the step that could not be finished now is said.
		localLog.Warn("local_sandbox_credential_unapplied", "sandbox_id", l.id, "dir", login.dir,
			"error", err.Error())
	}
	return verdict(writeBackWritten), nil
}

// loginCommit is how a write-back puts a whole login in the shared directory:
// [hostbox.WriteCredentials] with the layout's observer
// ([boxLayout.credentialSteps]), in every box.
//
// A PARAMETER for the one failure after which the refresh HAS been written
// (its journal landed; the next reader puts a refused file in place), which a
// write-back must report as written. No obstacle a test leaves beforehand
// reaches it, since the read under the same lock refuses whatever would stop
// the write, so a test hands in a commit that puts one down between the two.
type loginCommit func(dir string, names []string, login map[string][]byte) error

// readBoxFile reads one login file at name in a box's home, false where it
// holds none.
//
// OPENED ONCE ([openRegularIn]), since the box's side names the path: a pipe
// answers at once rather than blocking a teardown, a link is refused, no
// directory on the way leads out, and what is written back is what was read.
// Past [hostbox.MaxCredentialBytes] it is refused ([hostbox.ReadCredentialFile]).
func readBoxFile(home *os.Root, name string) ([]byte, bool, error) {
	src := filepath.Join(home.Name(), name)
	in, err := openRegularIn(home, name)
	switch {
	case absent(err):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	defer func() { _ = in.Close() }()
	content, err := hostbox.ReadCredentialFile(in, src)
	if err != nil {
		return nil, false, err
	}
	return content, true, nil
}

// recordCredentialMap persists what the box was seeded with so Connect can
// write a refreshed login back. It returns its failure, though the caller
// only logs it, so a test can assert on it.
func recordCredentialMap(l boxLayout, seeded map[string]seededCredential) error {
	if len(seeded) == 0 {
		return nil
	}
	blob, err := json.Marshal(seeded)
	if err != nil {
		return fmt.Errorf("encoding the credential map: %w", err)
	}
	if err := os.MkdirAll(l.records(), hostbox.DirMode); err != nil {
		return fmt.Errorf("preparing %q: %w", l.records(), err)
	}
	if err := writeRecord(l, credentialsRecord, blob); err != nil {
		return fmt.Errorf("writing %q: %w", l.credentialsFile(), err)
	}
	return nil
}

// readCredentialMap is what the box was seeded with, as recorded at Create:
// nil when nothing was.
//
// A RECORD THAT CANNOT BE USED IS SAID and read as no map: every reconnect
// (the poll, the collection, both reapers) reads it and none may fail over
// it; what is lost is a refreshed login's write-back, which the warning names.
func readCredentialMap(l boxLayout) map[string]seededCredential {
	seeded, err := seededLogins(l)
	if err == nil {
		return seeded
	}
	localLog.Warn("local_sandbox_credential_map_unreadable", "sandbox_id", l.id,
		"path", l.credentialsFile(), "error", err.Error(),
		"detail", "the box's record of the logins it was seeded with could not be used, so a "+
			"login the run refreshed is not written back to the shared credential directory")
	return nil
}

// seededLogins is [readCredentialMap] for a box that lives on, whose login is
// about to be changed: a record that cannot be used is an error, not a box
// seeded with none.
func seededLogins(l boxLayout) (map[string]seededCredential, error) {
	blob, err := readRecord(l, credentialsRecord)
	if absent(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var seeded map[string]seededCredential
	if err = json.Unmarshal(blob, &seeded); err != nil {
		return nil, err
	}
	return seeded, nil
}

// maxRecordBytes bounds one read of a box's record. The largest the engine
// writes, the credential map, is a few kibibytes; a mebibyte holds over a
// hundred and twenty entries at a filesystem's longest paths, so a record past
// it is not this engine's and is not read whole to find that out.
const maxRecordBytes = 1 << 20

// errRecordOversized is a record past [maxRecordBytes].
var errRecordOversized = fmt.Errorf("past %d KiB, which no record this engine writes is, so it was not read",
	maxRecordBytes>>10)

// readRecord reads the engine's record called name about a box
// ([readRegular]), through the box's records ([boxLayout.openRecords]). An
// absent record answers [fs.ErrNotExist].
func readRecord(l boxLayout, name string) ([]byte, error) {
	records, err := l.openRecords()
	if err != nil {
		return nil, err
	}
	defer func() { _ = records.Close() }()
	return readRegular(records, name)
}

// readRegular reads one of the engine's records beneath root, the way every
// file beside or under a box is read on the engine host: through the root it
// lies under, and only a REGULAR FILE WHERE IT LIES ([openRegularIn]), so a
// record that is a named pipe answers at once as what it is rather than
// blocking whoever asked, and a link is refused rather than followed.
func readRegular(root *os.Root, name string) ([]byte, error) {
	path := filepath.Join(root.Name(), name)
	f, err := openRegularIn(root, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxRecordBytes+1))
	if err != nil {
		return nil, &fs.PathError{Op: "read", Path: path, Err: err}
	}
	if len(raw) > maxRecordBytes {
		return nil, fmt.Errorf("%s is %w", path, errRecordOversized)
	}
	return raw, nil
}

// touchAlive refreshes the box's keepalive stamp, through the box's records
// ([boxLayout.openRecords]). Never fatal.
func touchAlive(l boxLayout) {
	if err := os.MkdirAll(l.records(), hostbox.DirMode); err != nil {
		localLog.Debug("local_sandbox_keepalive_unwritable", "sandbox_id", l.id, "error", err.Error())
		return
	}
	records, err := l.openRecords()
	if err != nil {
		localLog.Debug("local_sandbox_keepalive_unwritable", "sandbox_id", l.id, "error", err.Error())
		return
	}
	defer func() { _ = records.Close() }()
	now := time.Now()
	if records.Chtimes(aliveRecord, now, now) == nil {
		return
	}
	// The stamp is made, empty, where there is none yet: a keepalive that
	// did not land is a box the reaper will treat as an orphan, so the
	// failure is worth the same line as the records' open.
	if err := replaceIn(records, aliveRecord, nil); err != nil {
		localLog.Debug("local_sandbox_keepalive_unwritable", "sandbox_id", l.id, "error", err.Error())
	}
}

// recordLeader writes the detached job's group identity into the box's
// records.
func recordLeader(l boxLayout, leader procgroup.Leader) error {
	if err := os.MkdirAll(l.records(), hostbox.DirMode); err != nil {
		return err
	}
	return writeRecord(l, pidRecord, []byte(leader.String()))
}

// writeRecord puts blob at the engine's record called name about a box,
// through the box's records ([boxLayout.openRecords]): replaced whole, and
// only over a regular file where it lies ([replaceIn]), so a reader — another
// goroutine's poll, the next engine after a restart — finds the record before the write or after it, never half of
// one. The records directory must exist.
func writeRecord(l boxLayout, name string, blob []byte) error {
	records, err := l.openRecords()
	if err != nil {
		return err
	}
	defer func() { _ = records.Close() }()
	return replaceIn(records, name, blob)
}

// removeRecord removes the engine's record called name about a box, through the
// box's records ([boxLayout.openRecords]); one that is not there is nothing.
func removeRecord(l boxLayout, name string) error {
	records, err := l.openRecords()
	if absent(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = records.Close() }()
	if err := records.Remove(name); err != nil && !absent(err) {
		return err
	}
	return nil
}

// containerJobStart is what a container box recorded of the job pid names as it
// started ([boxLayout.startFile]), the zero value where there is none: another
// job's record, or an unreadable one, which is said. The sweep then reads the
// job's start off its first process ([sweepKnown]).
func containerJobStart(l boxLayout, pid int) jobStart {
	raw, err := readRecord(l, startRecord)
	if absent(err) {
		return jobStart{}
	}
	if err != nil {
		localLog.Warn("local_sandbox_job_start_unreadable", "sandbox_id", l.id, "path", l.startFile(),
			"error", err.Error(), "detail", "when the job started in its container could not be read, "+
				"so its kill reads it off the job's first process instead")
		return jobStart{}
	}
	var job jobStart
	var first int
	if n, err := fmt.Sscan(string(raw), &job.start, &job.group, &first); err != nil || n != 3 || first != pid {
		return jobStart{}
	}
	return job
}

// killJobGroup ends a direct box's job and leaves the box and its files
// ([Sandbox.KillJob]): through its supervisor where one runs ([endSupervised]),
// which ends every process the job started. Where none does (no supervisor on
// this platform, or the job killed it), by the group alone ([endGroup]): what
// left that group is found by the box's mark, at its keep and its release
// ([endMarked]). What a supervisor could not end is said then too ([logLeft]).
func killJobGroup(ctx context.Context, l boxLayout) {
	if !endSupervised(ctx, l) {
		endGroup(ctx, l, time.Now())
	}
	logLeft(l)
}

// endGroup ends the box's job group from here, timed from asked, when the job
// was first asked to end: SIGCONT first — a stopped process never runs again to
// handle SIGTERM — then SIGTERM, until [JobStopGrace] past asked for the group
// to go, SIGKILL, and until [JobKillWait] past it for the kernel to take it.
//
// Each signal re-reads the job's identity ([signalJob]) rather than reusing one
// reading: the group may end between two of them, and its pid is then free to
// be reissued to a stranger before the next.
func endGroup(ctx context.Context, l boxLayout, asked time.Time) {
	if !signalLogged(l, "continue", procgroup.Continue) {
		return
	}
	signalLogged(l, "terminate", procgroup.Terminate)
	graced, cancelGrace := context.WithDeadline(ctx, asked.Add(JobStopGrace))
	defer cancelGrace()
	awaitJobExit(graced, l)
	// Whether or not it went: SIGKILL reaches nothing on a group that is
	// already gone, and the alternative is a tree left running because the
	// grace expired.
	if signalLogged(l, "kill", procgroup.Kill) {
		// Waited for again: a teardown's removal of the box races the dying
		// wrapper's last writes exactly as Kill's does, and a read after a
		// kill reads what the wrapper last wrote.
		taken, cancelTaken := context.WithDeadline(ctx, asked.Add(JobKillWait))
		defer cancelTaken()
		awaitJobExit(taken, l)
	}
}

// jobGroup is the box's recorded job group when that group is still the job,
// and false when there is none to act on.
//
// THREE ANSWERS. False with a nil error is definitive: no record (no job
// started), a record this engine did not write, or a group that has ended or
// passed to a later process. An error means the record ([readRecord], a
// non-regular file included) or the kernel could not be read: it neither
// proves the job alive nor licenses a signal, so the orphan reaper keeps the
// box and every signal is withheld. A record that does not parse is logged and
// read as no job: a direct job runs as the engine's user beside its records,
// so the content is input, and a bare pid lacks the start time
// [procgroup.ParseLeader] requires.
func jobGroup(l boxLayout) (procgroup.Leader, bool, error) {
	leader, found, err := readJobRecord(l)
	if err != nil || !found {
		return leader, false, err
	}
	current, err := leader.Current()
	if err != nil {
		return leader, false, err
	}
	return leader, current, nil
}

// readJobRecord is the job identity a box recorded, false when it recorded
// none it can use. See [jobGroup] for which failures are which answer.
func readJobRecord(l boxLayout) (procgroup.Leader, bool, error) {
	raw, err := readRecord(l, pidRecord)
	if absent(err) {
		return procgroup.Leader{}, false, nil
	}
	if err != nil {
		return procgroup.Leader{}, false, fmt.Errorf("reading the job record %s: %w", l.pidFile(), err)
	}
	leader, err := procgroup.ParseLeader(strings.TrimSpace(string(raw)))
	if err != nil {
		localLog.Warn("local_sandbox_job_record_unreadable", "sandbox_id", l.id,
			"path", l.pidFile(), "error", err.Error(),
			"detail", "the box's job record is not a process group identity, so no signal "+
				"is sent through it and the box counts as having no running job")
		return procgroup.Leader{}, false, nil
	}
	return leader, true, nil
}

// signalJob sends one signal to the box's job group, but only to a group that
// is still the job.
//
// Every signal a box sends goes through here, so none of them can reach a
// recycled pid. Reports whether the group was current, which is what tells a
// teardown whether there is anything to wait for, and a [signalError] for a
// signal that did not reach it. No job left to signal is no error.
func signalJob(l boxLayout, what string, send func(pid int) error) (bool, error) {
	leader, current, err := jobGroup(l)
	if err != nil {
		return false, &signalError{box: l.id, signal: what, pgid: leader.PID, withheld: true, err: err}
	}
	if !current {
		return false, nil
	}
	if err := send(leader.PID); err != nil {
		return true, &signalError{box: l.id, signal: what, pgid: leader.PID, err: err}
	}
	return true, nil
}

// signalLogged is [signalJob] for a caller with nothing to return a signal's
// failure to (a teardown, a kill, a resume), which logs it ([signalError.log]).
// A pause answers its own ([directBox.Pause]).
func signalLogged(l boxLayout, what string, send func(pid int) error) bool {
	current, err := signalJob(l, what, send)
	var failed *signalError
	if errors.As(err, &failed) {
		failed.log()
	}
	return current
}

// signalError is a signal [signalJob] did not deliver to a box's job group.
type signalError struct {
	box, signal string
	pgid        int
	// withheld is a signal not sent, since whether the group is still the
	// job could not be read ([jobGroup]): it may be a stranger's by now.
	// Otherwise the kernel refused it.
	withheld bool
	err      error
}

func (e *signalError) Error() string {
	if e.withheld {
		return fmt.Sprintf("sandbox: the %s signal to box %s's job was not sent, since whether its "+
			"process group is still the job could not be read: %v", e.signal, e.box, e.err)
	}
	return fmt.Sprintf("sandbox: the %s signal to box %s's job group %d failed: %v",
		e.signal, e.box, e.pgid, e.err)
}

func (e *signalError) Unwrap() error { return e.err }

// log writes the line a signal that did not reach its group leaves:
// local_sandbox_signal_withheld, or [logSignal]'s for one the kernel refused.
func (e *signalError) log() {
	if !e.withheld {
		logSignal(e.signal, e.pgid, e.err)
		return
	}
	localLog.Warn("local_sandbox_signal_withheld", "sandbox_id", e.box, "signal", e.signal,
		"pgid", e.pgid, "error", e.err.Error(),
		"detail", "whether the job's process group is still the job could not be read, so "+
			"the signal is not sent: it may no longer be this box's job")
}

// ---------------------------------------------------------------------
// provider
// ---------------------------------------------------------------------

// LocalOptions configures a [Local].
type LocalOptions struct {
	// Placement is Direct (default) or Container. It is the ONE thing that
	// differs between the two cells, which is why one backend serves both:
	// everything else (the box root, the reap, the process group, the box's
	// bin directory) is identical.
	Placement Placement

	// StateDir is where boxes are created: [BoxRoot] of it.
	StateDir string

	// Engine is the one this backend makes its boxes for, recorded on each: the
	// boxes of another engine under one root are never listed as this one's.
	Engine EngineID

	// Image is the container image. REQUIRED for Container, and it must have
	// the harness installed: there is no sensible default, and a box
	// without the harness fails only once an agent tries to use it.
	Image string

	// Runtime is "auto" (default; docker then podman), "docker" or "podman".
	Runtime string

	// Network is passed to the runtime's --network.
	Network string

	// RunArgs are extra arguments spliced into the container run.
	RunArgs []string

	// RuntimeEnv is what the operator DECLARED for the container runtime's own
	// harness, references resolved, laid over the fixed rule every runtime call
	// carries ([hostbox.ContainerRuntime]): what a registry credential helper
	// reads to pull the image (a cloud role, profile or key file). It never
	// reaches a box: that is `role.sandbox.env`.
	RuntimeEnv map[string]string

	// HostGrace is the orphan reaper's stamp cutoff ([Local.reapOrphans]): the
	// manager's [Manager.HostGrace], one value for every box on this root
	// whichever box's Create runs the sweep. Zero takes [DefaultHostGrace].
	HostGrace time.Duration

	// Homes is told each cached home's build that cached less than it was
	// given ([Local.CreateProvisioned]). Nil records nothing.
	Homes HomeMeter

	// Home, where set, is the one box's home at exactly this absolute path:
	// the helper inside a kubernetes box (ADR-0192), whose pod gives it the
	// protocol's home empty, so a command naming that path reaches the files
	// a route does. Direct alone; the backend then makes one box.
	Home string
}

// Local mints sandboxes on the engine host, directly or in a container.
//
// It exists so a role can do real code work with the harness the operator
// already logged in to — no account, no API key, no token minting. The run
// reads the same credential directory `crewlet llm login` wrote.
type Local struct {
	opts LocalOptions
	root string
	cli  containerCLI // the resolved runtime; its path is "" in direct mode
	// credentialSteps observes every login write-back this backend's boxes
	// make ([hostbox.CredentialSteps]): nil in production, set by the suite
	// before a box is made (export_test.go's ObserveCredentialWrites), and
	// carried to each teardown on the box's layout.
	credentialSteps hostbox.CredentialSteps
	// loginStep observes each step of a change of the login a box of this backend
	// holds ([holdLogin]): nil in production, a test's ending the box there.
	loginStep func(step string)
	// opening observes each directory a removal of a box of this backend opens
	// ([openDirs]): nil in production, a test's link swapped in there.
	opening func(dir string)
	// stampEvery is how often a box of this backend is stamped while it is built
	// or filled ([keepStamped]): zero, for [provisionRefresh], in production, and
	// shorter in a test that waits for a stamp.
	stampEvery time.Duration
	// groups is where this machine counts what each container box uses.
	groups boxGroups
}

var _ Provider = (*Local)(nil)

// NewLocal validates the options and resolves the container runtime once,
// rather than on every Create.
//
// A HOST WITHOUT A RUNTIME HOLDS THE CONTAINER CELL ALL THE SAME, and every box of it
// is refused there until one is installed ([lateRuntime]). The cell of one machine is
// no fault of the company's: refused here, it would keep the node from every agent
// that runs in another, and no agent that needs this one is given to the node
// (internal/engine's seatlacks.go).
func NewLocal(opts LocalOptions) (*Local, error) {
	if opts.Placement == "" {
		opts.Placement = Direct
	}
	if opts.HostGrace == 0 {
		opts.HostGrace = DefaultHostGrace
	}
	if opts.Placement != Direct && opts.Placement != Container {
		return nil, localErrorf("the local backend runs %q or %q, not %q",
			Direct, Container, opts.Placement)
	}
	if opts.Home != "" && (opts.Placement != Direct || !filepath.IsAbs(opts.Home) ||
		filepath.Clean(opts.Home) != opts.Home) {
		return nil, localErrorf("the local backend keeps a box's home at a fixed path only in the %q "+
			"cell, and only at a clean absolute path, not %q", Direct, opts.Home)
	}
	abs, err := absBoxRoot(opts.StateDir)
	if err != nil {
		return nil, err
	}
	local := &Local{opts: opts, root: abs}
	if opts.Placement == Container {
		if strings.TrimSpace(opts.Image) == "" {
			return nil, localErrorf("run_in %q requires providers.sandbox.local.image, an image "+
				"that has the harness installed — there is no sensible default, and a "+
				"box without the harness fails only once an agent tries to use it", Container)
		}
		// CLONED, so the options map a caller built — and may reuse for the
		// next apply — is never the one every runtime call reads.
		if local.cli, err = newContainerCLI(opts.Runtime, maps.Clone(opts.RuntimeEnv)); err != nil {
			return nil, err
		}
	}
	return local, nil
}

// layout is where one box's files live.
//
// AN EMPTY ID IS REFUSED: joining "" gives the boxes directory itself, whose
// Close or Kill would os.RemoveAll every box on the host. It is reachable: a
// run's row exists before its box is attached, so a poll in that window
// connects to "".
func (l *Local) layout(id string) (boxLayout, error) {
	if err := checkBoxID(id); err != nil {
		return boxLayout{}, err
	}
	return l.layoutOf(id), nil
}

// layoutOf is [Local.layout] of an id known to be a box's.
func (l *Local) layoutOf(id string) boxLayout {
	layout := boxLayout{id: id, root: filepath.Join(l.root, "boxes", id), fixedHome: l.opts.Home,
		credentialSteps: l.credentialSteps, loginStep: l.loginStep, opening: l.opening,
		stampEvery: l.stampEvery}
	if l.opts.Placement == Container {
		layout.seenHome = DefaultHome
	}
	return layout
}

// checkBoxID refuses an id that names no one entry of a directory of boxes, or
// whose processes could not be found by their mark.
func checkBoxID(id string) error {
	if strings.TrimSpace(id) == "" {
		return localErrorf("local sandbox: an empty sandbox id names no box " +
			"(it would resolve to the directory holding every box)")
	}
	if strings.ContainsAny(id, `/\`) || id == "." || id == ".." {
		// Ids are minted here and never come from config, but the same
		// join is what a traversal would exploit, and the check is one
		// comparison on a path that is about to be deleted from.
		return localErrorf("local sandbox: %q is not a usable box id", id)
	}
	if strings.Contains(id, "=") {
		// The box's processes are found by BoxMarkVar=<id>, which
		// procgroup.WithEnv refuses for a value holding '=' (no reading
		// tells it from two variables): such a box could not be ended.
		return localErrorf("local sandbox: %q is not a usable box id: it holds '='", id)
	}
	return nil
}

func (l *Local) containerName(id string) string { return ContainerPrefix + id }

// EngineHost is the name the engine host answers to inside every box this
// backend makes, known before one exists ([Manager.EngineHost]): a
// container's is its runtime's alias, as the box itself answers
// ([containerBox.EngineHost]); a direct box shares the host's network, "".
func (l *Local) EngineHost() string {
	if l.opts.Placement != Container {
		return ""
	}
	return l.cli.hostAlias()
}

// BoxHome is the directory every box this backend makes keeps its home at or
// under, known before one exists ([Manager.BoxHome]): a container's fixed
// home; a direct box's fixed one where set, else the directory its boxes are
// made in, as the host resolves it (each box's home lies below it).
func (l *Local) BoxHome() string {
	if l.opts.Placement == Container {
		return DefaultHome
	}
	if l.opts.Home != "" {
		return l.opts.Home
	}
	return resolvedPath(filepath.Join(l.root, "boxes"))
}

// resolvedPath is path with every link of its longest existing ancestor
// resolved, the rest of it joined on as written: a directory not yet made
// resolves as the one it will be made in.
func resolvedPath(path string) string {
	rest := ""
	for at := filepath.Clean(path); ; at = filepath.Dir(at) {
		if real, err := filepath.EvalSymlinks(at); err == nil {
			return filepath.Join(real, rest)
		}
		if filepath.Dir(at) == at {
			return filepath.Clean(path)
		}
		rest = filepath.Join(filepath.Base(at), rest)
	}
}

// Create mints a box and, in container mode, starts the container behind it.
func (l *Local) Create(ctx context.Context, spec Spec) (Sandbox, error) {
	return l.create(ctx, spec, createOptions{})
}

// createOptions is what [Local.CreateProvisioned] asks of a create beyond
// [Local.Create].
type createOptions struct {
	// fill fills the new box's home: after its own directories are made and
	// before a login is seeded, so nothing it copies overwrites the seat's
	// login. The box is kept stamped while it runs, which may be a build of
	// minutes.
	fill func(layout boxLayout) error
	// build makes a cached home's build box, recorded as one ([boxRun]) for the
	// orphan reaper to take where a crash left it.
	build bool
}

func (l *Local) create(ctx context.Context, spec Spec, opts createOptions) (Sandbox, error) {
	if l.opts.Home != "" {
		// ONE HOME, ONE BOX: a second box would share the first one's files.
		if held, err := os.ReadDir(filepath.Join(l.root, "boxes")); err == nil && len(held) > 0 {
			return nil, localErrorf("local sandbox: this backend keeps its box's home at %s and "+
				"already holds a box there", l.opts.Home)
		}
	}
	// BEFORE ANYTHING IS MADE, as is what follows: a box that does not say whose it is
	// stays for good.
	if err := l.cli.missing(); err != nil {
		return nil, err
	}
	maker, err := l.maker()
	if err != nil {
		return nil, localErrorf("could not make a local sandbox: %v", err)
	}
	id := uuid.NewString()
	id = strings.ReplaceAll(id, "-", "")[:16]
	layout, err := l.layout(id)
	if err != nil {
		return nil, err
	}

	// THE BOX'S OWN DIRECTORIES BY PATH — its root, its home and its
	// records are the roots every later access is made through — and what
	// is IN the home through the home ([boxLayout.mkdirHome]).
	if err = os.MkdirAll(layout.root, hostbox.DirMode); err != nil {
		return nil, localErrorf("could not create local sandbox %s at %s: %v", id, layout.root, err)
	}
	if err = os.MkdirAll(layout.home(), hostbox.DirMode); err != nil {
		return nil, localErrorf("could not create local sandbox %s at %s: %v", id, layout.root, err)
	}
	if err = layout.mkdirHome(WorkspaceSubdir); err != nil {
		return nil, localErrorf("could not create local sandbox %s at %s: %v", id, layout.root, err)
	}
	// MkdirAll honours umask, so the mode is asserted rather than requested:
	// a box holds a credential and must not be group- or world-readable on a
	// host that runs other services.
	if err = os.Chmod(layout.root, hostbox.DirMode); err != nil {
		return nil, localErrorf("could not secure local sandbox %s at %s: %v", id, layout.root, err)
	}
	if err = layout.mkdirHome(filepath.Base(layout.tmp())); err != nil {
		return nil, localErrorf("could not create local sandbox %s tmpdir: %v", id, err)
	}
	if err = os.MkdirAll(layout.records(), hostbox.DirMode); err != nil {
		return nil, localErrorf("could not create local sandbox %s records at %s: %v",
			id, layout.records(), err)
	}

	if err = writeMaker(layout, maker); err != nil {
		discardBox(layout)
		return nil, localErrorf("could not record what made local sandbox %s: %v", id, err)
	}

	if opts.fill != nil {
		stop := keepStamped(layout)
		err = opts.fill(layout)
		stop()
		if err != nil {
			discardBox(layout)
			return nil, err
		}
	}
	l.reapOrphans(ctx, l.opts.HostGrace)
	layout.handing = spec.Handing
	seeded, err := seedCredentials(ctx, layout, spec.CredentialFiles, spec.CredentialRules)
	if err != nil {
		discardBox(layout)
		return nil, localErrorf("could not seed local sandbox %s with its login: %v", id, err)
	}
	made := boxRun{TurnID: spec.TurnID, Check: spec.Check, Placement: l.opts.Placement, Seat: spec.Seat}
	if opts.build {
		made = boxRun{Build: true, Placement: l.opts.Placement}
	}
	if err = recordRun(layout, made); err != nil {
		// NO BOX WITHOUT IT: until its job starts nothing else says whose the
		// box is, so one left by a crash would stand unclaimed.
		discardBox(layout)
		return nil, localErrorf("could not record what local sandbox %s is made for: %v", id, err)
	}
	touchAlive(layout)
	if opts.build {
		// Its start too, which may pull the image: its stamp alone says that a
		// build is at work ([Local.reapOrphans]).
		defer keepStamped(layout)()
	}

	if l.opts.Placement == Direct {
		localLog.Info("local_sandbox_created", "sandbox_id", id, "placement", string(Direct), "home", layout.home())
		return &directBox{layout: layout, env: spec.boxEnv(), credentials: seeded}, nil
	}

	name := l.containerName(id)
	result, err := runHost(ctx, l.cli.command(0, l.runArgv(ctx, layout, name, l.opts.Image)...))
	if err != nil || result.ExitCode != 0 {
		// A RUN THAT FAILED MAY STILL HAVE MADE ITS CONTAINER, created and never
		// started or started as its CLI was cut off, which only this box's record
		// names: removed with the box, or keeping it ([containerBox.discard]).
		(&containerBox{layout: layout, cli: l.cli, container: name}).discard(ctx)
		if cancelledBy(ctx) {
			// THIS NODE CANCELLED THE LAUNCH, which says nothing about the image:
			// classed as an image failure, a drain would read as a setup to fix.
			return nil, fmt.Errorf("sandbox: starting container sandbox %s was "+
				"abandoned: %w", id, ctx.Err())
		}
		detail := strings.TrimSpace(result.Stderr)
		if detail == "" {
			detail = strings.TrimSpace(result.Stdout)
		}
		if err != nil {
			detail = err.Error()
		}
		// THE WHOLE DETAIL: the runtime's own account of why the image would not
		// start (platform, pull, mount), of which the operator has no other copy.
		//
		// CLASSED BY WHETHER THE IMAGE IS HERE, asked of the runtime rather than
		// read from its words: present and refused is the configuration's; absent is
		// a failed pull, which a retry may outlast.
		return nil, localRefusedf(startFailure(ctx, l.cli, l.opts.Image),
			"could not start sandbox container from image %q: %s", l.opts.Image, detail)
	}
	box := &containerBox{
		layout: layout, cli: l.cli, container: name,
		env: spec.boxEnv(), credentials: seeded, secrets: spec.handedNow(),
	}
	// PROVEN BEFORE THE BOX IS HANDED OUT. Both properties this mode rests
	// on fail silently and only much later — see verifyMount — so the box is
	// torn down here rather than returned to do half its job.
	if err := verifyMount(ctx, box, layout); err != nil {
		// The caller hears the mount's failure; a container left is discard's.
		box.discard(ctx)
		return nil, err
	}
	l.recordVolumes(ctx, layout, name)
	localLog.Info("local_sandbox_created",
		"sandbox_id", id, "placement", string(Container), "image", l.opts.Image, "container", name)
	return box, nil
}

// runArgv is the container-run command line for one box from image, after the
// binary: the configured image, or a kept box's own made again ([Local.TakeBox]).
//
// Separated from Create so the argument order is assertable without a running
// daemon: what an operator's own run_args may override is a function of where
// they are spliced, and nothing else says it.
func (l *Local) runArgv(ctx context.Context, layout boxLayout, name, image string) []string {
	argv := []string{
		"run", "-d",
		"--name", name,
		"-v", layout.home() + ":" + DefaultHome,
		"-w", DefaultHome + "/" + WorkspaceSubdir,
		"-e", "HOME=" + DefaultHome,
		// A reaping PID 1. A launch's detached job is backgrounded inside an
		// `exec`, so without an init that reaps it, a finished job lingers as
		// a zombie — which `kill -0` reports as ALIVE, hanging the runner's
		// completion check on a job that already died.
		"--init",
	}
	argv = append(argv, containerUserArgs(ctx, l.cli)...)
	// The engine host by name, for the addresses the engine hands the box
	// in its own network ([EngineAddress]).
	argv = append(argv, l.cli.hostAliasArgs()...)
	if l.opts.Network != "" {
		argv = append(argv, "--network", l.opts.Network)
	}
	// AHEAD OF THE ENGINE FOR THE KERNEL'S OOM KILLER ([boxOOMScore]), for every
	// process in the box: both runtimes start an `exec` from the container's
	// process spec, this value included (Docker's daemon/exec.go, Podman's
	// libpod/oci_conmon_exec_common.go). Neither raises it unasked: Docker runs a
	// container at 0, Podman at its harness's value, the engine's. It orders
	// the box against the engine only on a shared kernel; in a VM (Docker
	// Desktop) it orders within the VM. Before run_args, so an operator's own
	// --oom-score-adj wins.
	if score, ok := boxOOMScore(); ok {
		argv = append(argv, "--oom-score-adj", strconv.Itoa(score))
	}
	// LAST, so an operator's own flags win. Both runtimes take the final
	// occurrence of a repeated flag, which makes run_args the escape hatch
	// for an image that genuinely needs its own user (`--user 0:0`) without
	// a config knob whose only job is to undo the line above.
	argv = append(argv, l.opts.RunArgs...)
	// PID 1 exists only to hold the namespace open; every command is an
	// `exec` into it, which is what makes a launch's detached job survive the
	// turn that started it.
	return append(argv, image, "sleep", "infinity")
}

// Connect reattaches to an existing box by id, live or paused.
//
// It AUTO-RESUMES, as [Provider.Connect] promises: a paused box the
// coordinator reattaches to must be runnable immediately. That is exactly why
// the pause reaper must use Kill instead.
func (l *Local) Connect(ctx context.Context, sandboxID string) (Sandbox, error) {
	box, err := l.reattach(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	switch b := box.(type) {
	case *directBox:
		b.resume()
	case *containerBox:
		b.unpause(ctx)
	}
	return box, nil
}

// Attach implements [Provider]: the box as it is, never resumed.
//
// A DIRECT BOX IS READ WHILE STOPPED: its files are the host's and its probe
// asks the kernel about a host pid, so a paused direct box is handed back
// paused. A PAUSED CONTAINER IS REFUSED: its probe is an exec, which a paused
// container refuses, so a reader would report a finished job as unreadable.
// Paused is the runtime's answer, read without changing it; a runtime that
// cannot say is not taken for a pause, since the files stay readable and the
// probe's own error is the honest report.
func (l *Local) Attach(ctx context.Context, sandboxID string) (Sandbox, error) {
	box, err := l.reattach(ctx, sandboxID)
	if err != nil {
		return nil, err
	}
	if b, ok := box.(*containerBox); ok && b.paused(ctx) {
		return nil, boxPaused{localErrorf("container sandbox %q is paused, and a paused container "+
			"cannot be read without unpausing it", sandboxID)}
	}
	return box, nil
}

// reattach is a box by id, rebuilt from its own directory, with nothing about
// its job changed.
func (l *Local) reattach(ctx context.Context, sandboxID string) (Sandbox, error) {
	layout, err := l.layout(sandboxID)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(layout.root)
	switch {
	case errors.Is(err, fs.ErrNotExist) || (err == nil && !info.IsDir()):
		return nil, boxGone{localErrorf("local sandbox %q is gone (its box directory %s no longer "+
			"exists on this host) — a local box lives on the engine host that made it, the host "+
			"was rebuilt, or the box was reaped", sandboxID, layout.root)}
	case err != nil:
		// NOT "gone": a directory that could not be inspected may well
		// still hold a running job, and answering it as gone would settle
		// a run whose box is merely unreadable for the moment.
		return nil, localErrorf("local sandbox %q could not be inspected at %s: %v", sandboxID, layout.root, err)
	}
	// Rebuild the credential map from the box's own record, so a reconnected
	// teardown still writes a refreshed login back.
	credentials := readCredentialMap(layout)
	if l.opts.Placement == Direct {
		return &directBox{layout: layout, credentials: credentials}, nil
	}
	if err := l.reaches(layout, l.held(ctx)); err != nil {
		return nil, err
	}
	return &containerBox{
		layout: layout, cli: l.cli,
		container: l.containerName(sandboxID), credentials: credentials,
	}, nil
}

// Kill terminates a box by id WITHOUT resuming it.
//
// The pause reaper's primitive: Connect resumes, so reclaiming a paused box
// through it would restart the work purely to stop it. A box already gone is
// not an error; a container its runtime keeps is, and the box is left whole,
// its record with it, for the caller's next reclaim ([containerBox.remove]).
// So is a box that ended and whose files could not all be deleted, which no
// reclaim finds again ([ErrBoxFilesLeft]).
func (l *Local) Kill(ctx context.Context, sandboxID string) error {
	layout, err := l.layout(sandboxID)
	if err != nil {
		// Nothing to reclaim, and refusing is what stops the join below
		// resolving to the directory that holds every box.
		localLog.Warn("local_sandbox_kill_refused", "sandbox_id", sandboxID, "error", err.Error())
		return nil
	}
	if l.opts.Placement == Container {
		// ITS FILES GONE BY HAND, nothing says which runtime held it and nothing is
		// left to lose: this one is asked all the same.
		if _, err := os.Stat(layout.root); !absent(err) {
			if err := l.reaches(layout, l.held(ctx)); err != nil {
				return err
			}
		}
		box := &containerBox{layout: layout, cli: l.cli, container: l.containerName(sandboxID)}
		if err := box.remove(ctx); err != nil {
			return err
		}
	} else {
		// SIGKILL alone, with NO SIGCONT first: SIGKILL takes a stopped process
		// directly, and waking the group would let a paused run execute again on
		// its way out, which this method exists to prevent.
		//
		// WHAT IS BELOW THE SUPERVISOR FIRST, and the group, which holds the
		// supervisor, after: once it is gone an orphan is nobody's.
		killBelow(ctx, layout, JobStopGrace)
		signalLogged(layout, "kill", procgroup.Kill)
		// And WAIT for it to go: the kernel takes the process down moments after
		// delivery, and until then the wrapper still writes its exit code and
		// marker, so removing the tree under it fails non-empty and leaves the box
		// for a later reclaim.
		awaitJobExit(ctx, layout)
		endMarked(ctx, layout, 0)
		logLeft(layout)
	}
	// A teardown like any other: the box may hold a login the run refreshed,
	// and collecting it needs no resume. Nothing in the box runs after SIGKILL or
	// `docker rm -f`, so a harness keeping its login in a database has it on disk
	// only as far as its runner exported it, which is why such a runner exports
	// while the run works (executor's OpenCode).
	seeded := readCredentialMap(layout)
	unwritten := layout.collectCredentials(ctx, seeded)
	if l.opts.Placement == Direct {
		sweepPlaced(layout)
	}
	localLog.Debug("local_sandbox_killed", "sandbox_id", sandboxID)
	return layout.removeEnded(ctx, seeded, unwritten)
}

// awaitJobExit waits for a signalled job group to actually be gone.
//
// Bounded by [JobStopGrace] and by the caller's context: a group that will not go
// is not a reason to hold a teardown open forever, and the caller proceeds
// either way. A record the kernel will not give counts as still there, so the
// wait runs its course rather than racing a removal against a live tree.
func awaitJobExit(ctx context.Context, l boxLayout) {
	deadline := time.Now().Add(JobStopGrace)
	for time.Now().Before(deadline) {
		if _, current, err := jobGroup(l); err == nil && !current {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(exitPollInterval):
		}
	}
}

// exitPollInterval is how often a teardown asks whether a signalled group has
// gone. Short, because the answer is usually yes on the first ask and the
// caller is holding a turn open.
const exitPollInterval = 20 * time.Millisecond

// ---------------------------------------------------------------------
// the boxes on this host, and whose they are
// ---------------------------------------------------------------------

// boxRun is a box's record of the one thing it was made for — a run's turn, a
// check's attempt ([Spec.Check]), or the build of a cached home — and the cell
// it is in: which of this host's two backends reaches it, since both keep their
// boxes under one root.
type boxRun struct {
	TurnID string `json:"turn_id,omitempty"`
	Check  string `json:"check,omitempty"`
	// Build is whether the box is a cached home's build's.
	Build     bool      `json:"build,omitempty"`
	Placement Placement `json:"placement"`

	// Seat is the agent id of the run's seat ([Spec.Seat]), for what the box uses to
	// be told as whose ([BoxUse]). Kept is whether that run is over and the box waits
	// for its conversation's next turn ([Local.KeepBox]).
	Seat string `json:"seat,omitempty"`
	Kept bool   `json:"kept,omitempty"`
}

// recordRun writes the box's record of what it was made for. A box made for
// none of the three records nothing.
func recordRun(l boxLayout, run boxRun) error {
	if run.purposes() == 0 {
		return nil
	}
	blob, err := json.Marshal(run)
	if err != nil {
		return fmt.Errorf("encoding the box's run: %w", err)
	}
	if err := writeRecord(l, runRecord, blob); err != nil {
		return fmt.Errorf("writing %q: %w", l.runFile(), err)
	}
	return nil
}

// purposes is how many of the things a box is made for run names: one, in any
// record [recordRun] writes.
func (run boxRun) purposes() int {
	n := 0
	for _, made := range []bool{run.TurnID != "", run.Check != "", run.Build} {
		if made {
			n++
		}
	}
	return n
}

// recordedRun is what a box records it was made for ([recordRun]), and false
// where it records nothing it can use: no record, or one unreadable or naming
// not exactly one purpose in a known cell, which the error says.
// THE ONE READING, so the boxes its host's sweep reclaims ([Local.RunBoxes]),
// those its node's check runner reclaims ([Local.CheckBoxes]) and those the
// orphan reaper judges ([Local.reapOrphans]) part the host's boxes.
func recordedRun(l boxLayout) (boxRun, bool, error) {
	blob, err := readRecord(l, runRecord)
	if absent(err) {
		return boxRun{}, false, nil
	}
	var run boxRun
	if err == nil {
		err = json.Unmarshal(blob, &run)
	}
	if err == nil && (run.purposes() != 1 || !run.Placement.Valid()) {
		err = fmt.Errorf("the record names turn %q, check %q and build %t in cell %q", run.TurnID, run.Check,
			run.Build, run.Placement)
	}
	if err != nil {
		return boxRun{}, false, err
	}
	return run, true, nil
}

// HostBox is one box on this node's host and the run it was made for.
type HostBox struct {
	SandboxID string
	TurnID    string
	Placement Placement
}

// CheckBox is one box on this node's host and the check attempt it was made
// for, as its caller spelled it ([Spec.Check]).
type CheckBox struct {
	SandboxID string
	Check     string
	Placement Placement
}

// RunBoxes lists the boxes under this backend's root that record the run
// they were made for ([boxRun]), each with the cell its record names.
//
// BOTH CELLS' BOXES, since both keep them under one root: each answers
// for the cell its own record names, never for the backend that listed it.
// THIS ENGINE'S ALONE ([EngineID]): another's run is in no row it can read.
// A box with no record of its run — one a launch did not make, or one whose
// record was lost — is not listed: nothing can say whose it is, and the
// orphan reaper is what bounds it ([Local.reapOrphans]), as it does one whose
// record cannot be read, which is said as well ([LeftBoxes]).
func (l *Local) RunBoxes(context.Context) ([]HostBox, error) {
	records, err := l.ownBoxes()
	var out []HostBox
	for _, r := range records {
		if r.run.TurnID != "" {
			out = append(out, HostBox{SandboxID: r.layout.id, TurnID: r.run.TurnID, Placement: r.run.Placement})
		}
	}
	return out, err
}

// CheckBoxes lists the boxes under this backend's root that record the check
// attempt they were made for ([boxRun]), each with the cell its record names,
// as [Local.RunBoxes] lists a run's. A box whose record cannot be used is not
// listed.
func (l *Local) CheckBoxes(context.Context) ([]CheckBox, error) {
	records, err := l.ownBoxes()
	var out []CheckBox
	for _, r := range records {
		if r.run.Check != "" {
			out = append(out, CheckBox{SandboxID: r.layout.id, Check: r.run.Check, Placement: r.run.Placement})
		}
	}
	return out, err
}

// recordedBox is a box under this backend's root and what it records it was
// made for.
type recordedBox struct {
	layout boxLayout
	run    boxRun
}

// recordedBoxes is every box under this backend's root with a record it can
// use ([recordedRun]); an error is a root that could not be listed.
func (l *Local) recordedBoxes() ([]recordedBox, error) {
	names, err := l.boxNames()
	if err != nil {
		return nil, err
	}
	var out []recordedBox
	for _, id := range names {
		layout := l.layoutOf(id)
		if run, recorded, _ := recordedRun(layout); recorded {
			out = append(out, recordedBox{layout: layout, run: run})
		}
	}
	return out, nil
}

// ---------------------------------------------------------------------
// orphan reaping
// ---------------------------------------------------------------------

// reapOrphans removes the boxes left behind that record neither a run nor a check
// ([recordedRun]), whose reclaimers ask a row, and that nothing stamped ([lastSeen])
// for a whole host grace ([LocalOptions.HostGrace]). ONLY WHAT THIS CELL CAN TELL OF
// ([Local.tells]); one whose record cannot be read, only if this engine made it.
//
// A BUILD BOX goes on its stamp alone, kept fresh to the build's end
// ([keepStamped]): its container runs until removed, a crash or not. Any other
// must also have NOTHING RUNNING IN IT, asked of the OS: its own job's live
// process group (direct), or an existing container. Age alone is no sign: the
// root's mtime is its birth, and a long run would lose its checkout.
func (l *Local) reapOrphans(ctx context.Context, olderThan time.Duration) {
	boxes := filepath.Join(l.root, "boxes")
	entries, err := os.ReadDir(boxes)
	if err != nil {
		return
	}
	engine, engineErr := l.opts.Engine.id()
	held := l.held(ctx)
	cutoff := time.Now().Add(-max(minReapAge, olderThan))
	var builds, candidates []boxLayout
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		layout := l.layoutOf(entry.Name())
		if !lastSeen(layout).Before(cutoff) {
			continue
		}
		switch run, recorded, runErr := recordedRun(layout); {
		case !l.tells(layout, recorded, held):
		case runErr != nil && (engineErr != nil || !madeByEngine(layout, engine)):
		case !recorded:
			candidates = append(candidates, layout)
		case run.Build:
			builds = append(builds, layout)
		}
		// Any other is its host's sweep's or its check runner's, whatever its
		// job and stamp say.
	}
	for _, layout := range builds {
		if ctx.Err() != nil {
			return
		}
		if !lastSeen(layout).Before(cutoff) {
			continue // Another launch took it while this one removed those before.
		}
		// STAMPED WHILE IT GOES, which the runtime may take longer over than a
		// grace: no launch beside this one removes it too, and what stays is
		// tried again a grace later.
		stop := keepStamped(layout)
		box := &containerBox{layout: layout, cli: l.cli, container: l.containerName(layout.id)}
		removed := box.discard(ctx)
		stop()
		if !removed {
			continue
		}
		localLog.Info("local_sandbox_orphan_reaped", "sandbox_id", layout.id)
	}
	if len(candidates) == 0 {
		// The common case, and the reason age is tested first: this runs on
		// Create, which an agent is waiting on, so a fleet with nothing stale
		// pays no liveness call at all.
		return
	}

	var live map[string]bool
	if l.opts.Placement == Container {
		if live, err = held(); err != nil {
			// Cannot tell what is alive, so reap nothing: deleting a live
			// box's checkout is unrecoverable, a lingering directory is not.
			localLog.Warn("local_sandbox_reap_listing_failed", "error", err.Error())
			return
		}
	}
	for _, layout := range candidates {
		if l.boxIsAlive(layout, live) {
			continue
		}
		seeded := readCredentialMap(layout)
		unwritten := layout.collectCredentials(ctx, seeded)
		if l.opts.Placement == Direct {
			sweepPlaced(layout)
		}
		if err := layout.removeEnded(ctx, seeded, unwritten); err != nil {
			saysUnremoved(layout, err)
			markSeen(layout) // A grace later again, not at every create from now on.
			continue
		}
		localLog.Info("local_sandbox_orphan_reaped", "sandbox_id", layout.id)
	}
}

// madeAt is when this box was made: its directory's own mtime, which nothing done
// in it later moves.
func madeAt(l boxLayout) (time.Time, error) {
	info, err := os.Stat(l.root)
	if err != nil {
		return time.Time{}, err
	}
	return info.ModTime(), nil
}

// lastSeen is when this box was last known to be in use: the keepalive stamp
// when there is one, else when it was made.
func lastSeen(l boxLayout) time.Time {
	if records, err := l.openRecords(); err == nil {
		info, err := records.Stat(aliveRecord)
		_ = records.Close()
		if err == nil {
			return info.ModTime()
		}
	}
	if made, err := madeAt(l); err == nil {
		return made
	}
	// Vanished mid-scan. Report it as brand new so this pass leaves it alone
	// rather than racing whatever is deleting it.
	return time.Now()
}

// markSeen makes now when the box was last known to be in use, where [lastSeen]
// reads it: its stamp, or its directory where it has none. It makes nothing, so
// a box deleted meanwhile stays deleted.
func markSeen(l boxLayout) {
	now := time.Now()
	if records, err := l.openRecords(); err == nil {
		err = records.Chtimes(aliveRecord, now, now)
		_ = records.Close()
		if err == nil {
			return
		}
	}
	_ = os.Chtimes(l.root, now, now)
}

// boxIsAlive reports whether this box still has something running in it.
func (l *Local) boxIsAlive(layout boxLayout, live map[string]bool) bool {
	if l.opts.Placement == Container {
		return live[l.containerName(layout.id)]
	}
	_, current, err := jobGroup(layout)
	if err != nil {
		// Cannot tell, so keep it: deleting a live box's checkout is
		// unrecoverable, a lingering directory is not.
		localLog.Warn("local_sandbox_reap_liveness_unknown", "sandbox_id", layout.id,
			"error", err.Error())
		return true
	}
	return current
}

// liveContainers names every crewlet container this runtime still has.
//
// One listing per pass over boxes ([Local.held]), rather than an inspect per box:
// the reap runs on the Create path, which an agent is waiting on.
func (l *Local) liveContainers(ctx context.Context) (map[string]bool, error) {
	result, err := runHost(ctx, l.cli.command(0,
		"ps", "-a", "--filter", "name="+ContainerPrefix, "--format", "{{.Names}}"))
	if err != nil || result.ExitCode != 0 {
		detail := strings.TrimSpace(result.Stderr)
		if err != nil {
			detail = err.Error()
		}
		// WRAPPED, with the detail: the runtime down, unreachable or refusing are
		// three different operator actions.
		if err != nil {
			return nil, fmt.Errorf("listing sandbox containers: %w", err)
		}
		return nil, localErrorf("listing sandbox containers failed with exit %d: %s",
			result.ExitCode, detail)
	}
	names := map[string]bool{}
	for line := range strings.SplitSeq(result.Stdout, "\n") {
		if name := strings.TrimSpace(line); name != "" {
			names[name] = true
		}
	}
	return names, nil
}

// logSignal reports a signal that did not reach its process group.
//
// Every caller is on a teardown, kill or resume path, where there is nothing to
// return the failure to and nothing useful to do about it — but a kill that
// silently did not land leaves a harness running on the engine host,
// which is the one outcome an operator has to be able to find. An empty group
// is not a failure and never reaches here: procgroup answers ESRCH as success.
func logSignal(what string, pid int, err error) {
	if err == nil {
		return
	}
	localLog.Warn("local_sandbox_signal_failed", "signal", what, "pgid", pid, "error", err.Error())
}

// startFailure classes a container that would not start from image: the
// configuration's when the runtime holds the image and refused to run it, the
// image source's when the image is not here, so the failure was fetching it.
func startFailure(ctx context.Context, cli containerCLI, image string) Why {
	result, err := runHost(ctx, cli.command(0, "image", "inspect", image))
	if err == nil && result.ExitCode == 0 {
		return WhyConfiguration
	}
	return WhyProviderUnavailable
}
