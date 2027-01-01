package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	apiOperator "github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/backupschedule"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/keyring"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// Taking a backup over HTTP.
//
// A route rather than a command, because what has to be copied is only
// reachable, consistently, from inside the running engine. The store is two
// files this process holds an exclusive lock on, and the coordination estate
// is a broker embedded in this process whose store directory it holds too —
// so a CLI run while the engine is UP can open neither. With the engine down a
// command could reach the coordination store (engine.OpenFleetStore), but a
// backup is the store, the streams and the estate taken together, and only
// the engine that writes them can snapshot them as one.
//
// `crewlet backup` is a client of this route.

// backupTaker is the slice of the backup subsystem this route needs.
//
// Declared here, by the consumer. It only TAKES them, because a route that could
// also READ a backup back would be a route that can serve the company's sealed
// credentials over HTTP.
type backupTaker interface {
	// Take takes one into dir.
	Take(ctx context.Context, dir string) (backup.Manifest, error)
	// TakeNow takes one beside the node's scheduled backups, and answers where it
	// went, or was to go: [backupschedule.ErrOff] on a node that runs no schedule.
	TakeNow(ctx context.Context) (string, backup.Manifest, error)
}

// destination is where a backup goes and whose choice that was, which is whose a
// bad one is to fix.
type destination struct {
	// dir is empty for beside the node's scheduled backups.
	dir string
	// setting is the Tier A field that named it, and empty where the caller did.
	setting string
}

// takenBackup is what POST /backup answers: the manifest as the directory holds
// it, and which directory that is, on this node's host.
type takenBackup struct {
	Dir string `json:"dir"`
	backup.Manifest
}

// serveBackup answers POST /backup.
//
// `?dir=` is the destination ON THE ENGINE'S HOST, not the caller's. Left out, the
// backup goes beside the node's scheduled ones, and in time as those do; a node that
// runs no schedule refuses that, since a default of this route's own would put a
// company's whole state somewhere nobody chose. An EMPTY one is refused too: it is
// what a script sends whose variable is unset.
//
// SYNCHRONOUS, however long the copy takes: the only durable place a job could
// record itself is the very store being copied. Being cut off is safe: a backup is
// one only once its manifest is written, so what is left is an unfinished directory,
// never a false one.
func (a *App) serveBackup(w http.ResponseWriter, r *http.Request) {
	if _, ok := auth.Caller(w, r); !ok {
		return
	}
	query := r.URL.Query()
	to := destination{dir: query.Get("dir")}
	switch {
	case to.dir != "":
	case query.Has("dir"):
		noDestination(w, "the directory is empty; name an absolute one, or leave it out to put "+
			"the backup beside this node's scheduled ones")
		return
	default:
		to.setting = "backup.dir"
	}
	// WHO ASKED, in the three halves every record names a caller by — the
	// author, its kind and the credential — read through the one function
	// every surface attributes a write with, so the audit row and the log
	// line below cannot name two different people.
	if dir, manifest, ok := a.takeBackup(w, r, auth.AttributionOf(r.Context()), to); ok {
		writeJSON(w, http.StatusOK, takenBackup{Dir: dir, Manifest: manifest})
	}
}

// noDestination answers a backup with nowhere to go, saying why in detail.
func noDestination(w http.ResponseWriter, detail string) {
	httpjson.FailWith(w, http.StatusBadRequest, httpjson.CodeNoDestination, map[string]string{
		"detail": detail,
		"hint":   "it is created on the engine's host, not the caller's",
	})
}

// takeBackup takes a backup for by and audits it, answering it where it did not
// finish: the one path POST /backup and the operate surface's backup share.
func (a *App) takeBackup(w http.ResponseWriter, r *http.Request, by iam.Actor,
	to destination) (dir string, manifest backup.Manifest, ok bool) {
	// WithoutCancel: a backup that has begun copying should finish and
	// leave one coherent artifact rather than a directory abandoned
	// halfway because the client hung up. The pieces already written are
	// not harmful — without a manifest they are visibly unfinished — but a
	// half-copied store file left where a complete one was about to land
	// is worth the few seconds it takes to finish.
	ctx := context.WithoutCancel(r.Context())
	var err error
	if dir = to.dir; dir != "" {
		manifest, err = a.backup.Take(ctx, dir)
	} else {
		dir, manifest, err = a.backup.TakeNow(ctx)
	}
	if errors.Is(err, backupschedule.ErrOff) {
		noDestination(w, "this node takes no backups on a schedule to put one beside; "+
			"name an absolute directory")
		return "", backup.Manifest{}, false
	}
	// AUDITED EITHER WAY, once the copy was attempted: a backup is every
	// credential the company holds written to a directory somebody named,
	// and the one that failed halfway left files there too. A request
	// refused before the copy began wrote nothing and is not recorded — and
	// a DESTINATION refusal is exactly that: backup.ErrBadDestination is
	// returned only before a byte is copied, and a refusal that arrives with
	// an estate already in the directory is returned without it (see its
	// doc), so it is audited as the failed backup it is.
	// Recorded, a mistyped path read as a failed backup in the history and
	// in the failures a person counts, beside the field that said why. A
	// backup refused because another is running is the same: refused before
	// anything was written (backup.ErrBackupRunning), and no failed backup.
	if !errors.Is(err, backup.ErrBadDestination) && !errors.Is(err, backup.ErrBackupRunning) {
		a.auditBackup(r, by, dir, manifest, err)
	}
	if err != nil {
		// The reason goes to the LOG rather than the body, like every
		// other route here — except the two an operator can actually act
		// on, which are their own fault and are named.
		log.WarnContext(r.Context(), "api_backup_failed", "by", by.Name, "operator", by.OperatorID,
			"dir", dir, logging.Remote(auth.ClientOf(r)), "error", err)
		// THE DETAIL IS RETURNED ONLY FOR THE CALLER'S OWN MISTAKE.
		// Everywhere else on this surface the internal reason goes to
		// the log alone, and that holds here: a copy that failed on the
		// engine's disk says "backup_failed" and nothing more. A
		// destination the caller named badly is the exception, because
		// the thing to fix is in their command rather than in this
		// process, and sending them to the engine's logs to find it
		// would be the wrong instruction.
		refusal := backupRefusal(err)
		if to.setting != "" && errors.Is(err, backup.ErrBadDestination) {
			refusal = badSetting(to.setting)
		}
		var short *backup.NoRoomError
		switch {
		case errors.As(err, &short):
			httpjson.FailWithFields(w, http.StatusInsufficientStorage, httpjson.CodeBackupNoRoom,
				noRoomDetail(short, to))
		case refusal.retryAfter > 0:
			// A STATE THAT CLEARS, with the wait it clears in: a 503
			// carrying its Retry-After, through the one writer that sets
			// the header and the envelope together.
			httpjson.UnavailableWith(w, refusal.code, refusal.retryAfter,
				httpjson.Detail{"hint": refusal.hint})
		case refusal.status == http.StatusBadRequest:
			httpjson.FailWith(w, refusal.status, refusal.code,
				map[string]string{"detail": err.Error()})
		case refusal.hint != "":
			httpjson.FailWith(w, refusal.status, refusal.code,
				map[string]string{"hint": refusal.hint})
		default:
			httpjson.Fail(w, refusal.status, refusal.code)
		}
		return "", backup.Manifest{}, false
	}
	log.InfoContext(r.Context(), "backup_taken", "by", by.Name, "operator", by.OperatorID, "dir", dir,
		logging.Remote(auth.ClientOf(r)), "streams", len(manifest.Streams))
	return dir, manifest, true
}

// refusal is how POST /backup answers a backup it did not finish: a status, a
// code, and — for a state of the fleet with a remedy the engine knows — a
// fixed hint saying what to do. The hint is a sentence of this route's own,
// never the error's text, which names files, objects and positions and is the
// log's.
type refusal struct {
	status int
	code   httpjson.Code
	hint   string
	// retryAfter is the seconds a 503 tells its caller to wait, and zero
	// for every refusal waiting cannot clear.
	retryAfter int
}

// badSetting answers a destination Tier A's setting named that cannot take a
// backup: the deployment's to fix, never the caller's, and no path in the body,
// which is this host's.
func badSetting(setting string) refusal {
	return refusal{status: http.StatusInternalServerError, code: httpjson.CodeBackupFailed,
		hint: setting + " on this node cannot take a backup; this node's log says why"}
}

// takenAnew is how soon a backup may be taken again that the next take does better
// by itself (a log gap, known or not, files that began to move): AT ONCE, since nothing has to
// happen in between — a second, the smallest wait a Retry-After carries, because
// zero would tell the caller not to come back at all.
const takenAnew = time.Second

// backupRefusal separates the caller's mistakes and the fleet's states from
// the engine's failures.
// A destination that is occupied, relative or one this host cannot prepare is
// a 400: a 500 would send an operator looking at the engine, not their command.
// A backup while another runs on this node is a 409, as are the refusals A
// ROLLING UPGRADE, a keyring rotation or a rebuilt log makes (a record this
// build cannot read, one signed under a key this node lacks, a copy keyed to an
// earlier instance of a log) and rows that can't say how far they have a log: another node takes the backup. A record whose
// signature no key opens is not among them: no fleet node wrote it, a 500.
// A copy naming objects the object store did not answer for is a 503, as is a
// log a restore could not replay to the snapshot: both clear with time.
// EVERY OTHER FAILURE IS A 500, whose reason is in this node's log alone.
func backupRefusal(err error) refusal {
	switch {
	case errors.Is(err, backup.ErrBadDestination):
		return refusal{status: http.StatusBadRequest, code: httpjson.CodeBackupFailed}
	case errors.Is(err, backup.ErrBackupRunning):
		return refusal{status: http.StatusConflict, code: httpjson.CodeBackupRunning,
			hint: "a backup is already running on this node; take this one when it finishes"}
	case errors.Is(err, objstore.ErrRecordUnreadable):
		return refusal{status: http.StatusConflict, code: httpjson.CodeRecordUnreadable,
			hint: "a log this backup replays holds a record a newer build wrote, which may " +
				"name a file this node's build cannot read; take the backup from a node " +
				"running that build, or from this one once it is upgraded"}
	case errors.Is(err, statelog.ErrRecordUnverified):
		return refusal{status: http.StatusConflict, code: httpjson.CodeRecordUnverified,
			hint: "a log this backup replays holds a record signed under a key this " +
				"node does not hold, which may name a file the backup would not carry; " +
				"take the backup from a node that holds the key, or give it to this " +
				"one: " + keyring.Shut}
	case errors.Is(err, statelog.ErrStreamRecreated):
		return refusal{status: http.StatusConflict, code: httpjson.CodeLogRecreated,
			hint: "this node's copy is keyed to an earlier instance of a log that has " +
				"since been recreated; take the backup once this node has re-keyed to the " +
				"live log, or from a node that has"}
	case errors.Is(err, statelog.ErrNoPlace):
		// A copy says how far it has each log, or a restore can't bring what came after.
		return refusal{status: http.StatusConflict, code: httpjson.CodeBackupFailed,
			hint: "this node's database can't say what its rows have of one of its logs, so a copy of it would not " +
				"say what a restore has to read after it, and asking again here finds the same. The alarm " +
				"`log_stopped` names the log and what ends that; until then take the backup from another data node"}
	case errors.Is(err, backup.ErrObjectsUnreachable):
		// THE FLEET'S STATE, NOT THIS NODE'S: named by a code and a
		// fixed hint, never the list of objects, which is the log's. The
		// wait is the broker's own election: the default object store is
		// the data nodes' NATS bucket, which answers again no sooner than
		// its group elects a leader, and an S3 bucket that did not answer
		// is a blip of no longer scale.
		return refusal{status: http.StatusServiceUnavailable,
			code:       httpjson.CodeObjectsUnreachable,
			retryAfter: httpjson.RetrySeconds(statelog.ElectionRetryHint),
			hint: "the company's files name objects the object store did not answer for; " +
				"check that this node reaches the store they are in (an S3 bucket, or " +
				"the data nodes' NATS bucket) and take the backup again"}
	case errors.Is(err, backup.ErrObjectsMoved):
		return refusal{status: http.StatusServiceUnavailable, code: httpjson.CodeObjectsMoved,
			retryAfter: httpjson.RetrySeconds(takenAnew),
			hint: "the company's files began to move to another object store while the backup was taken; " +
				"take it again, and it copies each file by itself"}
	case errors.Is(err, backup.ErrLogGap):
		return refusal{status: http.StatusServiceUnavailable, code: httpjson.CodeLogGap,
			retryAfter: httpjson.RetrySeconds(takenAnew),
			hint: "a log a restore would replay from the store copy no longer holds every " +
				"record the copy needs; take the backup again, whose copy stands past them, " +
				"and if it is refused the same way look for " + statelog.HoldNotRenewedEvent +
				" in this node's log"}
	case errors.Is(err, statelog.ErrRemovedUnstated):
		return refusal{status: http.StatusServiceUnavailable, code: httpjson.CodeLogGapUnknown,
			retryAfter: httpjson.RetrySeconds(takenAnew),
			hint: fmt.Sprintf("nothing says whether the usage log lost records that the copy needs or only holds newer "+
				"ones, since the trim's row on it is missing or damaged; take the backup again, whose copy stands "+
				"past them, and if it is refused the same way, once the trim has written that row anew, which it "+
				"does as its node starts and every %d minutes", int(statelog.TrimInterval.Minutes()))}
	}
	return refusal{status: http.StatusInternalServerError, code: httpjson.CodeBackupFailed}
}

// noRoomDetail is how a backup with no room is answered: which disk is short
// and by how much, in words and in bytes. NEVER A PATH, which is the log's. Where
// it could go instead is the caller's to choose, the deployment's, or either's.
func noRoomDetail(short *backup.NoRoomError, to destination) httpjson.Detail {
	needs, free := short.Sizes()
	elsewhere := "name a directory on another disk"
	switch {
	case to.dir == "":
		elsewhere += ", or point " + to.setting + " at one"
	case to.setting != "":
		elsewhere = "point " + to.setting + " at another disk"
	}
	detail := httpjson.Detail{"free_bytes": short.Free}
	if short.Needs == 0 {
		full := "the disk the backup goes to"
		if short.Temporary {
			full += ", or the one this node's temporary files go to,"
		}
		detail["hint"] = fmt.Sprintf("%s ran out of room part-way, and what was written is removed; "+
			"the backup's disk had %s free when it began; make room there, or %s", full, free, elsewhere)
		return detail
	}
	detail["needed_bytes"] = short.Needs
	if short.Database != "" {
		detail["hint"] = fmt.Sprintf("the disk this node keeps its databases on has %s free, and "+
			"copying them holds back about %s of log there while it runs; make room on it, or "+
			"take the backup while the node writes less", free, needs)
		return detail
	}
	detail["hint"] = fmt.Sprintf("the backup needs %s free on the disk it goes to, which has %s; "+
		"make room there, or %s", needs, free, elsewhere)
	return detail
}

// auditBackup publishes the backup's runtime audit record: who asked, through
// which credential, where, and whether it finished.
//
// WHICH NODE'S DISK is the envelope's `node`, which the queue stamps on the
// way out — and the queue this publishes through is this node's own, the node
// that just took the copy. Naming it here as well would state one fact twice.
//
// THROUGH THE OPERATOR SURFACE'S [apiOperator.Audit], so the envelope's source
// and the detached, logged-not-answered publish are decided once for every
// runtime audit record rather than once per route.
func (a *App) auditBackup(r *http.Request, by iam.Actor, dir string,
	manifest backup.Manifest, err error) {

	record := types.BackupRequested{
		ActorName:  by.Name,
		ActorKind:  string(by.Kind),
		OperatorID: by.OperatorID,
		Dir:        dir,
		Remote:     a.guard.Client(r),
		Outcome:    types.AuditApplied,
		Streams:    len(manifest.Streams),
	}
	if err != nil {
		record.Outcome, record.Streams = types.AuditFailed, 0
	}
	apiOperator.Audit(r.Context(), a.audit, types.NewBackupRequested(record))
}
