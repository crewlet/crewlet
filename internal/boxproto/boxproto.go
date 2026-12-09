// Package boxproto is the remote box protocol: the HTTP API through which an
// engine asks a box service it does not run to make, drive, pause and remove
// the boxes its seats' executors run in (ADR-0188). The engine's client is
// internal/sandbox's Remote backend (the `remote` cell); a reference service
// over any backend is internal/sandbox/remotetest. docs/reference/box-protocol.md
// is the page a service's author reads.
//
// # Why a protocol of its own, and this shape
//
// A box is internal/sandbox's Sandbox interface and nothing more: commands,
// detached jobs, whole and partial file reads, staged writes, a keepalive, a
// pause and a removal. Each route here is one method of it, so a service that
// answers every route is a box backend the engine drives exactly as it drives
// its own, and the engine's own contract suites certify the client against the
// reference service. The protocol names no runtime or scheduler: how a
// service isolates a box is its own decision.
//
// # Authentication
//
// Every request carries `Authorization: Bearer <token>`, the credential the
// engine is configured with (providers.sandbox.remote.token). A service answers
// a missing or wrong one 401 and one it knows but will not serve 403. The token
// names the engine to the service, never a run: what a box may reach of the
// engine is decided by the per-run tokens it is handed in its environment. A
// box belongs to the account whose token made it: any other is told it is gone
// ([CodeBoxGone]) and lists none of it. The engine follows no redirect.
//
// # Who reclaims a box nobody touches
//
// A box is made with two leases ([CreateBox.LeaseSeconds],
// [CreateBox.PausedLeaseSeconds]): the service removes a running box no request
// has touched for the first, and a paused one for the second. They bound what a
// node that left for good leaves on the service, as the orphan reaper bounds a
// local box root.
//
// # Errors
//
// Every refusal is one envelope ([Problem]) whose code ([Code]) the client acts
// on; the status alone decides only for a code this build does not know: 429 and
// 5xx clear with a wait, other 4xx do not. No word a service writes leaves the
// engine's client: its errors name the route, the status, and the code, a
// file's kind ([FileKindSaid]) or a state only where this build knows them.
package boxproto

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/hostbox"
)

// Version is the protocol's version, the first segment of every route.
const Version = "v1"

// ServiceURL is raw as a box service's base URL, or why it cannot be one:
// absolute, https, or http to this machine alone ([PlainHTTPHost]), since every
// request carries the engine's token and every box is made with its run's
// credentials.
func ServiceURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err == nil {
		raw = u.Redacted()
	}
	switch {
	case err != nil:
		// The parser's own error quotes the URL, which may hold a password.
		var parse *url.Error
		if errors.As(err, &parse) {
			err = parse.Err
		}
		return nil, fmt.Errorf("the box service URL does not parse: %w", err)
	case u.Host == "" || (u.Scheme != "https" && u.Scheme != "http"):
		return nil, fmt.Errorf("the box service URL %q is not an absolute http or https URL", raw)
	case u.Scheme == "http" && !PlainHTTPHost(u.Hostname()):
		return nil, fmt.Errorf("the box service URL %q is plain http to a host that is not a loopback "+
			"address or localhost, which would send the engine's token and every run's credentials in "+
			"the clear: use https", raw)
	case u.RawQuery != "" || u.Fragment != "" || u.User != nil:
		return nil, fmt.Errorf("the box service URL %q carries a query, a fragment or a user, which "+
			"the protocol's routes would not keep", raw)
	}
	u.Path = strings.TrimSuffix(u.Path, "/")
	return u, nil
}

// PlainHTTPHost reports whether host may be reached over plain http: a loopback
// IP literal, or exactly localhost. Not a name under localhost, which nothing
// guarantees resolves to loopback, and which a proxy from the environment
// would be sent.
func PlainHTTPHost(host string) bool {
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Routes, as Go 1.22 patterns, relative to the service's base URL. Each is one
// method of a box; the box and job ids are the service's, opaque to the engine.
const (
	RouteService   = "GET /" + Version + "/service"
	RouteCreate    = "POST /" + Version + "/boxes"
	RouteList      = "GET /" + Version + "/boxes"
	RouteBox       = "GET /" + Version + "/boxes/{box}"
	RouteRemove    = "DELETE /" + Version + "/boxes/{box}"
	RouteResume    = "POST /" + Version + "/boxes/{box}/resume"
	RoutePause     = "POST /" + Version + "/boxes/{box}/pause"
	RouteTouch     = "POST /" + Version + "/boxes/{box}/touch"
	RouteExec      = "POST /" + Version + "/boxes/{box}/exec"
	RouteStartJob  = "POST /" + Version + "/boxes/{box}/jobs"
	RouteJob       = "GET /" + Version + "/boxes/{box}/jobs/{job}"
	RouteEndJob    = "POST /" + Version + "/boxes/{box}/jobs/{job}/end"
	RouteKillJob   = "POST /" + Version + "/boxes/{box}/jobs/{job}/kill"
	RouteWriteFile = "PUT /" + Version + "/boxes/{box}/files"
	RouteReadFile  = "GET /" + Version + "/boxes/{box}/files"
)

// Routes are every route a service serves, in the order the reference page
// lists them.
var Routes = []string{
	RouteService, RouteCreate, RouteList, RouteBox, RouteRemove, RouteResume, RoutePause,
	RouteTouch, RouteExec, RouteStartJob, RouteJob, RouteEndJob, RouteKillJob,
	RouteWriteFile, RouteReadFile,
}

// Path is route's path with its wildcards filled in order, as they are.
func Path(route string, segments ...string) string { return fill(route, segments, nil) }

// EscapedPath is route's path with its wildcards filled in order, each escaped
// once as one path segment: what travels, so an id holding a slash or a space
// stays one segment.
func EscapedPath(route string, segments ...string) string {
	return fill(route, segments, url.PathEscape)
}

// fill fills route's wildcards left to right, each searched for only in the
// route's own text past the last one filled, so a segment holding braces is
// never mistaken for a wildcard.
func fill(route string, segments []string, escape func(string) string) string {
	_, rest, _ := strings.Cut(route, " ")
	var b strings.Builder
	for _, s := range segments {
		start := strings.IndexByte(rest, '{')
		end := strings.IndexByte(rest, '}')
		if start < 0 || end < start {
			break
		}
		if escape != nil {
			s = escape(s)
		}
		b.WriteString(rest[:start])
		b.WriteString(s)
		rest = rest[end+1:]
	}
	b.WriteString(rest)
	return b.String()
}

// Query parameters.
const (
	// ParamOwner filters [RouteList] to the boxes made with that owner.
	ParamOwner = "owner"
	// ParamPath names the file of [RouteWriteFile] and [RouteReadFile]: an
	// absolute path in the box.
	ParamPath = "path"
	// ParamMax asks [RouteReadFile] for the whole file, refused
	// [CodeFileTooLarge] where it holds more than this many bytes.
	ParamMax = "max"
	// ParamTail asks [RouteReadFile] for at most this many bytes from the end.
	ParamTail = "tail"
	// ParamOffset and ParamLength ask [RouteReadFile] for at most length bytes
	// from offset.
	ParamOffset = "offset"
	ParamLength = "length"
)

// OutputBytes is the most of each output stream an exec answers: a service
// clips stdout and stderr each to their first OutputBytes bytes.
const OutputBytes = 256 << 10

// HeaderFileSize answers every [RouteReadFile] with the file's whole size when
// it was opened: 0 for a missing file, whose body is empty.
const HeaderFileSize = "Box-File-Size"

// HeaderFileIdentity answers every [RouteReadFile] with the open it read, as
// sandbox.FileIdentity's text names it: the file's device, inode, size,
// modification and change times in nanoseconds and link count, dot-separated,
// or `absent` for a missing file. The engine reads a file again, and asks
// what became of it, by a later read of the same path whose identity names
// the same file, so an answer without one is refused: a service older than
// this protocol cannot say whether what it served was one version of a file.
const HeaderFileIdentity = "Box-File-Identity"

// HeaderFileChange is every [RouteReadFile]'s trailer, declared in its
// `Trailer` header and sent after the body: what became of the file the read
// opened by the end of the read, `unchanged`, `appended` (grown past the size
// it was opened at) or `changed` (cut, or written within that size). The
// engine takes a body ending without it as `changed`: a read cut short, or a
// path that lost the trailer, stands for no version of the file.
const HeaderFileChange = "Box-File-Change"

// Service is [RouteService]'s answer: the protocol versions the service speaks.
type Service struct {
	Versions []string `json:"versions"`
}

// Speaks reports whether the service speaks [Version].
func (s Service) Speaks() bool { return slices.Contains(s.Versions, Version) }

// CreateBox is [RouteCreate]'s request.
type CreateBox struct {
	// Owner is the engine node that made the box and alone drives it; a node
	// lists its own boxes by it ([RouteList]).
	Owner string `json:"owner"`
	// Turn is the run the box is made for. Exactly one of Turn and Check is set.
	Turn string `json:"turn,omitempty"`
	// Check is the check attempt the box is made for.
	Check string `json:"check,omitempty"`
	// Harness names the coding CLI the box's image is to hold, empty for a
	// check. A service may refuse one it cannot run ([CodeInvalid]).
	Harness string `json:"harness,omitempty"`
	// Env is the box's environment: every command and job runs with it, a
	// command's own [Command.Env] laid over it. It may hold credentials.
	Env map[string]string `json:"env,omitempty"`
	// LeaseSeconds is how long a running box may go untouched before the
	// service removes it.
	LeaseSeconds float64 `json:"lease_seconds"`
	// PausedLeaseSeconds is how long a paused box may go untouched before the
	// service removes it.
	PausedLeaseSeconds float64 `json:"paused_lease_seconds"`
}

// BoxState is whether a box runs or is paused.
type BoxState string

const (
	// StateRunning is a box that takes commands.
	StateRunning BoxState = "running"
	// StatePaused is a frozen box: its processes stopped, its files kept. It
	// takes no command until resumed, and is read only where its service can
	// read it without waking it.
	StatePaused BoxState = "paused"
)

// BoxStates are the states this build knows.
var BoxStates = []BoxState{StateRunning, StatePaused}

// Valid reports whether this build knows s.
func (s BoxState) Valid() bool { return slices.Contains(BoxStates, s) }

// Box is one box, as [RouteCreate], [RouteBox], [RouteResume] and [RouteList]
// answer it.
type Box struct {
	ID    string   `json:"id"`
	State BoxState `json:"state"`
	// Home is the absolute path of the box's home: [Home] in every box.
	Home  string `json:"home"`
	Owner string `json:"owner"`
	Turn  string `json:"turn,omitempty"`
	Check string `json:"check,omitempty"`
	// Usage is what the box has used so far, on [RouteBox] alone and only
	// from a service that reads it; nil where it does not.
	Usage *Usage `json:"usage,omitempty"`
}

// Usage is what one box has used of its resources since it was made, each
// zero where the service could not read it.
type Usage struct {
	// MemoryPeakBytes is the most memory the box held at once: its working
	// set, the page cache the kernel may reclaim left out, where its cgroup
	// accounts for that cache, else all it held.
	MemoryPeakBytes int64 `json:"memory_peak_bytes,omitempty"`
	// CPUPeakMillicores is the box's highest CPU use, averaged over each
	// [UsageCPUWindow] it ran, in thousandths of a core.
	CPUPeakMillicores int64 `json:"cpu_peak_millicores,omitempty"`
}

// UsageCPUWindow is the span a box's CPU use is averaged over: long enough
// that a burst its limit absorbs does not read as the box's need, short
// enough that a build's minutes of work does.
const UsageCPUWindow = time.Minute

// Home is every remote box's home, the path a container box's is mounted at,
// so a setup step, an image and the docs name one home whichever cell a box
// is in.
const Home = hostbox.ContainerHome

// BoxList is [RouteList]'s answer.
type BoxList struct {
	Boxes []Box `json:"boxes"`
}

// Command is [RouteExec]'s and [RouteStartJob]'s request: a shell command line
// the box runs with `sh -c`.
type Command struct {
	Command string            `json:"command"`
	Env     map[string]string `json:"env,omitempty"`
	// Cwd is the working directory: absolute, or relative to the home. Empty
	// is the box's workspace, `workspace` under its home.
	Cwd string `json:"cwd,omitempty"`
	// TimeoutSeconds bounds [RouteExec]'s command; 0 is the service's own
	// bound. A job takes none.
	TimeoutSeconds float64 `json:"timeout_seconds,omitempty"`
}

// ExecResult is [RouteExec]'s answer: the command ran, whatever it exited.
type ExecResult struct {
	ExitCode int    `json:"exit_code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
}

// JobState is a detached job's state, as internal/sandbox's JobState reads it.
type JobState string

const (
	// JobRunning is a job still working.
	JobRunning JobState = "running"
	// JobEnded is a job seen to end.
	JobEnded JobState = "ended"
	// JobLost is a job that ended with nothing to see it go, such as with a
	// restart of the service's own agent in the box.
	JobLost JobState = "lost"
)

// JobStates are the states this build knows.
var JobStates = []JobState{JobRunning, JobEnded, JobLost}

// Valid reports whether this build knows s.
func (s JobState) Valid() bool { return slices.Contains(JobStates, s) }

// Job is [RouteStartJob]'s and [RouteJob]'s answer.
type Job struct {
	ID    string   `json:"id"`
	State JobState `json:"state"`
}

// EndJob is [RouteEndJob]'s request: SIGUSR1 to the process PID of the job,
// which its script answers by ending its harness and packing its session.
type EndJob struct {
	PID int `json:"pid"`
}

// Code is a refusal's machine-readable reason.
type Code string

const (
	// CodeUnauthorized is a missing or wrong token (401).
	CodeUnauthorized Code = "unauthorized"
	// CodeForbidden is a token the service knows and will not serve (403).
	CodeForbidden Code = "forbidden"
	// CodeInvalid is a request the service will not run as written (400).
	CodeInvalid Code = "invalid"
	// CodeBoxGone is a box that no longer exists (404).
	CodeBoxGone Code = "box_gone"
	// CodeBoxPaused is a read of a paused box the service cannot serve without
	// waking it (409).
	CodeBoxPaused Code = "box_paused"
	// CodeJobGone is a job the box does not know (404), which the engine reads
	// as lost: nothing saw it end.
	CodeJobGone Code = "job_gone"
	// CodeAtCapacity is a box the service cannot make now (429).
	CodeAtCapacity Code = "at_capacity"
	// CodeFileTooLarge is a whole read past its [ParamMax] (413), with the
	// file's size in [Problem.Size].
	CodeFileTooLarge Code = "file_too_large"
	// CodeNotRegularFile is a read or write of something other than a regular
	// file (409).
	CodeNotRegularFile Code = "not_regular_file"
	// CodeOutsideHome is a path outside the box's home (400).
	CodeOutsideHome Code = "outside_home"
	// CodeNotJobProcess is an end sent to no living process of the job (409).
	CodeNotJobProcess Code = "not_job_process"
	// CodeNoJobGroup is a kill of a job whose process group the box does not
	// know (409).
	CodeNoJobGroup Code = "no_job_group"
	// CodeUnavailable is a failure on the service's side that a wait may
	// clear (503).
	CodeUnavailable Code = "unavailable"
)

// Codes are every code this build knows.
var Codes = []Code{
	CodeUnauthorized, CodeForbidden, CodeInvalid, CodeBoxGone, CodeBoxPaused, CodeJobGone,
	CodeAtCapacity, CodeFileTooLarge, CodeNotRegularFile, CodeOutsideHome, CodeNotJobProcess,
	CodeNoJobGroup, CodeUnavailable,
}

// Valid reports whether this build knows c.
func (c Code) Valid() bool { return slices.Contains(Codes, c) }

// Status is the HTTP status a service answers c with.
func (c Code) Status() int {
	switch c {
	case CodeUnauthorized:
		return 401
	case CodeForbidden:
		return 403
	case CodeBoxGone, CodeJobGone:
		return 404
	case CodeBoxPaused, CodeNotRegularFile, CodeNotJobProcess, CodeNoJobGroup:
		return 409
	case CodeFileTooLarge:
		return 413
	case CodeAtCapacity:
		return 429
	case CodeUnavailable:
		return 503
	}
	return 400
}

// FileKinds are the kinds a refusal of a path that is not a regular file may
// name ([ProblemBody.Kind]), the words the engine's own boxes use.
var FileKinds = []string{
	"a directory", "a named pipe", "a character device", "a block device", "a socket", "a symbolic link",
}

// FileKindOther stands for any kind outside [FileKinds].
const FileKindOther = "something other than a file"

// FileKindSaid is kind where it is one of [FileKinds], else [FileKindOther]:
// a service's own word is never repeated.
func FileKindSaid(kind string) string {
	if slices.Contains(FileKinds, kind) {
		return kind
	}
	return FileKindOther
}

// Problem is every refusal's body.
type Problem struct {
	Error ProblemBody `json:"error"`
}

// ProblemBody is a refusal's code and the service's own sentence. The engine
// acts on the code, size and kind alone, and never repeats the message: it is
// for the service's own logs and a person reading the wire.
type ProblemBody struct {
	Code    Code   `json:"code"`
	Message string `json:"message"`
	// Size is the file's size, on [CodeFileTooLarge] alone.
	Size int64 `json:"size,omitempty"`
	// Kind is what the path is, one of [FileKinds], on [CodeNotRegularFile]
	// alone; OnTheWay is whether it is a component on the way to the file
	// rather than the file.
	Kind     string `json:"kind,omitempty"`
	OnTheWay bool   `json:"on_the_way,omitempty"`
}
