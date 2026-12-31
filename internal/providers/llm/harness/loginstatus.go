package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/redact"
)

// LoginState is what a harness's own status command says of the login an entry
// keeps in its credential files.
type LoginState string

const (
	// LoginSignedIn is a status command that exited 0, or whose JSON says so
	// (status_fields.signed_in): the harness holds a login it takes for its own.
	LoginSignedIn LoginState = "signed_in"
	// LoginSignedOut is a status command that exited 1, which a harness whose
	// exit is the answer gives when it holds no login, or whose JSON says so.
	LoginSignedOut LoginState = "signed_out"
	// LoginUnknown is any other answer: another exit, a command that ran
	// out of time, or one whose output something it left running still held.
	LoginUnknown LoginState = "unknown"
)

// Valid reports whether s is one of the three states.
func (s LoginState) Valid() bool {
	switch s {
	case LoginSignedIn, LoginSignedOut, LoginUnknown:
		return true
	}
	return false
}

// LoginStatus is what the harness said of its login when it was last asked
// ([Provider.LoginStatus]).
type LoginStatus struct {
	// State is the answer, read off the command's exit.
	State LoginState
	// Method is how the harness is signed in, as the harness names it ("claude.ai"),
	// where the profile's status_fields read one out of the command's JSON.
	Method string
	// Account is who the harness is signed in as (an email, an organisation),
	// read the same way, at most [maxStatusAccount] bytes.
	Account string
	// Detail is the first line the harness wrote on stderr for an unknown
	// answer, or what kept it from answering, scrubbed of anything shaped
	// like a credential and at most [maxStatusDetail] bytes. Empty for the
	// other two states.
	Detail string
	// CheckedAt is when the command answered, in UTC.
	CheckedAt time.Time
}

// loginStatusTimeout bounds one status command.
//
// A status command reads the harness's own credential file and prints it, and
// most call no network (Claude Code's `auth status` and Codex's `login status`
// answer offline); Grok Build's whoami asks Cursor who it is and refreshes an
// expired token, in under 0.2 s against a stand-in (2.0.25). What it costs is
// the runtime starting, about the half second [auxiliaryTimeout] measures, so
// ten seconds is an order of magnitude of headroom on a busy host, and short
// enough that a wedged one is unknown long before the next check is due.
const loginStatusTimeout = 10 * time.Second

// maxStatusAccount bounds [LoginStatus.Account]: an email address is at most
// 254 bytes by its RFC, and every one a person uses is far shorter; 120 keeps
// any real one whole while a harness that printed something else there cannot
// carry a page of it into every place the status is shown.
const maxStatusAccount = 120

// maxStatusMethod bounds [LoginStatus.Method], a short word in every harness
// measured ("claude.ai", "console", "api_key").
const maxStatusMethod = 64

// maxStatusDetail bounds [LoginStatus.Detail]: one sentence of the harness's own,
// which is what a person reading why the answer is unknown needs.
const maxStatusDetail = 200

// LoginStatus asks the harness whether it holds a login, and as whom, by its profile's
// status_args run in the entry's login home ([Provider.Status] is the same, in words).
//
// THE EXIT IS THE ANSWER: 0 is [LoginSignedIn], 1 [LoginSignedOut], anything else
// [LoginUnknown] with the first stderr line as detail; the JSON's status_fields add
// how and as whom, or, naming signed_in, answer instead ([Provider.readStatusDocument]).
// It runs IN THE LOGIN HOME, as `crewlet llm status` does, as a command that makes no
// login ([syncRefresh]): a refreshed token goes back only over the one it was seeded from.
// AN ERROR IS A STATUS THAT COULD NOT BE ASKED, never an answer: no status command
// ([ErrNoLoginCommand]), the login home held, a harness or home that failed. A command
// that ran and did not say is [LoginUnknown]. Bounded by [loginStatusTimeout], and by
// more for a harness that prepares a new home first ([Provider.startLimit]).
func (p *Provider) LoginStatus(ctx context.Context) (LoginStatus, error) {
	return p.loginStatus(ctx, p.startLimit(loginStatusTimeout))
}

// loginStatus is [Provider.LoginStatus] within a budget of the caller's, which
// the suite shortens to watch one run out.
func (p *Provider) loginStatus(ctx context.Context, budget time.Duration) (LoginStatus, error) {
	if len(p.profile.StatusArgs) == 0 {
		return LoginStatus{}, fmt.Errorf("%w: the %q harness has no status command, so whether it "+
			"holds a login can only be seen by using it", ErrNoLoginCommand, p.harness)
	}
	captures, err := p.ws.capturesDir()
	if err != nil {
		return LoginStatus{}, err
	}
	var res *rawResult
	_, err = p.inCredentialHome(ctx, syncRefresh, nil, io.Discard, nil,
		func(ctx context.Context, home string, env []string) error {
			r, runErr := run(ctx, invocation{
				binary: p.profile.Binary, args: p.profile.StatusArgs,
				dir: home, env: env, timeout: budget, grace: p.termGrace,
				outDir: captures, setting: p.stateSetting(), hooks: p.hooks, janitor: &p.janitor,
			})
			res = r
			return runErr
		})
	if err != nil {
		return LoginStatus{}, err
	}
	return p.readLoginStatus(res, budget, time.Now()), nil
}

// readLoginStatus reads the result of a status command run within budget, as
// of at.
func (p *Provider) readLoginStatus(res *rawResult, budget time.Duration, at time.Time) LoginStatus {
	status := LoginStatus{State: LoginUnknown, CheckedAt: at.UTC()}
	switch {
	case res.timedOut:
		status.Detail = fmt.Sprintf("the status command did not answer within %s", budget)
	case res.Unfinished() != "":
		status.Detail = clipBytes("the status command "+res.Unfinished(), maxStatusDetail)
	case p.profile.StatusFields != nil && len(p.profile.StatusFields.SignedIn) > 0:
		p.readStatusDocument(res, &status)
	case res.ExitCode == 0:
		status.State = LoginSignedIn
		status.Method, status.Account = p.statusFields(res.Stdout)
	case res.ExitCode == 1:
		status.State = LoginSignedOut
	default:
		status.Detail = p.unknownStatus(res, nil)
	}
	return status
}

// readStatusDocument answers a status by the boolean its JSON holds at the
// profile's status_fields.signed_in, whatever the exit: Grok Build's whoami
// exits 0 holding no login, and 1 for a refresh that was refused or never
// reached Cursor, which is not a login known to be gone (measured on 2.0.25).
// A document without the boolean is [LoginUnknown].
func (p *Provider) readStatusDocument(res *rawResult, status *LoginStatus) {
	var doc map[string]any
	if json.Unmarshal([]byte(strings.TrimSpace(res.Stdout)), &doc) != nil {
		doc = nil
	}
	signedIn, found := boolAt(doc, p.profile.StatusFields.SignedIn)
	switch {
	case !found:
		status.Detail = p.unknownStatus(res, doc)
	case signedIn:
		status.State = LoginSignedIn
		status.Method, status.Account = p.statusFields(res.Stdout)
	default:
		status.State = LoginSignedOut
	}
}

// unknownStatus says why a status is unknown: the reason the JSON holds at the
// profile's status_fields.detail, else the first line the harness wrote on
// stderr, scrubbed of anything shaped like a credential.
func (p *Provider) unknownStatus(res *rawResult, doc map[string]any) string {
	said := ""
	if fields := p.profile.StatusFields; fields != nil && doc != nil {
		said, _ = firstString(doc, fields.Detail)
	}
	if said == "" {
		said = firstLine(ansiEscape.ReplaceAllString(res.Stderr, ""))
	}
	return clipBytes(fmt.Sprintf("the status command exited %d: %s", res.ExitCode,
		redact.Secrets(said)), maxStatusDetail)
}

// boolAt is the first boolean among paths, and whether any path held one.
func boolAt(doc map[string]any, paths []harnessprofile.Path) (value, found bool) {
	for _, path := range paths {
		if v, ok := lookup(doc, path); ok {
			if b, isBool := v.(bool); isBool {
				return b, true
			}
		}
	}
	return false, false
}

// statusFields reads the sign-in method and the account out of a status
// command's JSON by the profile's status_fields, "" for each it cannot find.
func (p *Provider) statusFields(stdout string) (method, account string) {
	fields := p.profile.StatusFields
	if fields == nil {
		return "", ""
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &doc); err != nil {
		return "", ""
	}
	method, _ = firstString(doc, fields.Method)
	account, _ = firstString(doc, fields.Account)
	return clipBytes(strings.TrimSpace(method), maxStatusMethod),
		clipBytes(strings.TrimSpace(account), maxStatusAccount)
}

// clipBytes cuts s to at most n bytes, at a rune boundary, so a bound never
// leaves half a character behind.
func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
