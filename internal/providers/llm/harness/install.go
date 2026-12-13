package harness

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// A LOGIN'S INSTALL RECORD names one login of an entry's credential files:
//   - WHICH SIGN-IN. A sit-out belongs to the account the harness is signed in
//     as ([SignInID]), which changes only when a person signs in again. Files
//     change on every token refresh (workspace.go), so keyed by bytes each
//     refresh would read as a new account and lift a sit-out the vendor holds.
//   - WHICH IS NEWER. A bundle restored only into an empty directory never
//     replaced a stale login; restored whenever it differs, it would
//     overwrite a later login made on this node.
//
// Every write that INSTALLS a login mints a record; a bundle restore writes
// the BUNDLE's, so nodes restoring one bundle answer one [SignInID]. A logout
// removes it, a refresh leaves it.

// loginInstallFile is the install record's file in the credentials directory.
//
// WRITTEN IN THE SAME COMMITTED STEP AS THE LOGIN ([Workspace.installLoginLocked]):
// as a second step, a write killed between the two left a new login under the
// old one's record, and a carry retried after its login landed would mint a
// second record for one sign-in. It is not one of the profile's credential
// paths, so no harness is handed it; a bundle carries it in its manifest
// ([bundleManifest]).
const loginInstallFile = harnessprofile.LoginInstallFile

// LoginInstall is one login's install record: a random id and when the login
// was installed. The zero value is "no install record": a directory with no login,
// or one written before install records existed, which counts as older than any
// install record ([LoginInstall.Newer]).
type LoginInstall struct {
	// ID is 128 random bits in hex.
	ID string `json:"id"`
	// At is when the login was installed, on the fleet's time.
	At fleettime.Happened `json:"at"`
}

// Stamper stamps when a login is installed on the fleet's time: the engine's
// FleetTime(), or the CLI's stamp from a running node (GET /fleet/time), or its
// own clock where no node runs. Handed only to the methods that install a login;
// a carry installs the stamp its command minted ([generation.Installed]).
type Stamper interface {
	Happened(ctx context.Context) (fleettime.Happened, error)
}

// IsZero reports whether g names no install record.
func (g LoginInstall) IsZero() bool { return g.ID == "" }

// Newer reports whether g should replace held: a different login installed
// surely later, past both stamps' error, or any recorded login over one with
// no record. Equal ids are one login however their instants read, so a bundle
// restored twice is restored once; two within the error of each other keep
// the login held. On the fleet's time, because a bundle stamped on a clock an
// hour ahead replaced every login made after it for that hour.
func (g LoginInstall) Newer(held LoginInstall) bool {
	return !g.IsZero() && g.ID != held.ID && (held.IsZero() || g.At.SurelyAfter(held.At))
}

// errNoStamper is a login installed with nothing to stamp it: a wiring fault,
// since every method that installs one is handed a [Stamper].
var errNoStamper = errors.New("harness: a login was installed with no clock to stamp it on " +
	"the fleet's time")

// newLoginInstall mints the install record of a login installed now, stamped
// by stamp: refused rather than stamped on this host's own clock where the
// stamp fails, since a record another node misorders replaces a newer login.
func newLoginInstall(ctx context.Context, stamp Stamper) (LoginInstall, error) {
	if stamp == nil {
		return LoginInstall{}, errNoStamper
	}
	at, err := stamp.Happened(ctx)
	if err != nil {
		return LoginInstall{}, fmt.Errorf("harness: stamping the login's install record on the "+
			"fleet's time: %w", err)
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return LoginInstall{}, fmt.Errorf("harness: minting a login install record: %w", err)
	}
	return LoginInstall{ID: hex.EncodeToString(id[:]), At: at}, nil
}

// check refuses an install record no install wrote: an id that is not 128 bits
// in hex, or no instant. Asked of a bundle's, the one record read from outside
// this host: a record that cannot be ordered against another cannot say which
// login is the newer. The one on disk was written here, so it is read as it
// stands.
func (g LoginInstall) check() error {
	if len(g.ID) != 32 || strings.Trim(g.ID, "0123456789abcdef") != "" {
		return fmt.Errorf("its id %q is not 128 bits in lowercase hex", g.ID)
	}
	if g.At.IsZero() {
		return errors.New("it names no instant")
	}
	return nil
}

// LoginInstall is the install record of the login the credentials directory
// holds, zero when it holds none or one installed before install records existed.
//
// Read without the shared login's lock: the file is replaced whole, so a reader
// sees one install record or the other. A write committed and not yet put in
// place (a disk that refused a file) is read as the record before it until the
// next reader of the login finishes it; a caller that has to agree with the
// login it read takes the lock and reads both in one hold
// ([Workspace.loginAndInstallLocked]).
func (w *Workspace) LoginInstall() (LoginInstall, error) {
	path := filepath.Join(w.CredentialsDir(), loginInstallFile)
	raw, err := os.ReadFile(path) //nolint:gosec // path is inside the state dir
	if errors.Is(err, fs.ErrNotExist) {
		return LoginInstall{}, nil
	}
	if err != nil {
		return LoginInstall{}, fmt.Errorf("harness: reading the login's install record %q: %w", path, err)
	}
	var g LoginInstall
	err = json.Unmarshal(raw, &g)
	if err == nil && g.IsZero() {
		err = errors.New("it names no login")
	}
	if err != nil {
		return LoginInstall{}, fmt.Errorf("harness: %q does not hold a login install record "+
			"this build can read; remove it, and the login counts as older than any other: %w", path, err)
	}
	return g, nil
}

// loginAndInstallLocked reads the shared login and its install record in one
// hold of the shared login's lock the caller holds, so the record is the one
// committed with the login read ([Workspace.readLoginLocked] finishes a write
// left standing before either is read).
func (w *Workspace) loginAndInstallLocked() (map[string][]byte, LoginInstall, error) {
	login, err := w.readLoginLocked()
	if err != nil {
		return nil, LoginInstall{}, err
	}
	g, err := w.LoginInstall()
	if err != nil {
		return nil, LoginInstall{}, err
	}
	return login, g, nil
}

// installLoginLocked makes the shared login EXACTLY login, as
// [Workspace.writeLoginLocked] does, and its install record g, in the SAME
// committed step: the record is one more name of the journal's write. A zero g
// removes the record with the login it named, which is a logout's write and a
// restore of a bundle that carries none.
//
// Under the shared login's lock the caller holds.
func (w *Workspace) installLoginLocked(ctx context.Context, who string, login map[string][]byte, g LoginInstall) error {
	files := maps.Clone(login)
	if files == nil {
		files = map[string][]byte{}
	}
	if !g.IsZero() {
		raw, err := json.Marshal(g)
		if err != nil {
			return fmt.Errorf("harness: encoding the login's install record: %w", err)
		}
		files[loginInstallFile] = append(raw, '\n')
	}
	return w.commitLoginLocked(ctx, who, append(w.loginNames(), loginInstallFile), files)
}
