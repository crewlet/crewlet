package coordtest

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/nodejoin"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/repoconfig"
)

// PositionsWidest is one key family of the positions register at its widest:
// every field at the bound its record's Validate holds it to, each byte of
// free text one JSON writes as six. Record is what its writer hands the store,
// Write writes it through a fleet and Past writes it with one field past its
// bound, which every backend refuses before anything is stored.
type PositionsWidest struct {
	// Class is the family's key class, and Key the key Record is written
	// under.
	Class, Key string
	// Bound is the most its class holds (the coord constant the KV
	// backend's holding declares for it).
	Bound int
	// Record is the record, or the value of an opaque family.
	Record any
	// Write and Past write the widest record and one past it.
	Write, Past func(ctx context.Context, f coord.Fleet) error
}

// Stored is how many bytes Record is stored as: the value itself for an
// opaque family, else its JSON as the store encodes it.
func (w PositionsWidest) Stored() int {
	if raw, ok := w.Record.([]byte); ok {
		return len(raw)
	}
	raw, err := json.Marshal(w.Record)
	if err != nil {
		return math.MaxInt32
	}
	return len(raw)
}

// widestAt is an instant at its longest as a record encodes it: UTC, to the
// nanosecond.
var widestAt = time.Date(2026, 11, 24, 10, 0, 0, 123456789, time.UTC)

// escaped is n bytes JSON writes as six each, and plain n it writes as one.
func escaped(n int) string { return strings.Repeat("<", n) }
func plain(n int) string   { return strings.Repeat("a", n) }

// numbered is a plain identifier of n bytes ending in i, so several differ.
func numbered(i, n int) string { return fmt.Sprintf("a%0*d", n-1, i) }

// widestPlanPage is a plan page at its bound as stored: an address whose query
// is `&`, the one byte a URI holds that JSON escapes.
func widestPlanPage() string {
	const prefix = "https://h/?"
	page := prefix + strings.Repeat("&", (coord.MaxPlanPageBytes-len(prefix))/6)
	return page + plain(coord.MaxPlanPageBytes-coord.TextBytes(page))
}

// storedJSON is a JSON value stored as exactly size bytes, every one it can
// escaped.
func storedJSON(size int) json.RawMessage {
	frame := len(`{"d":""}`)
	text := escaped((size-frame)/6) + plain((size-frame)%6)
	raw, err := json.Marshal(map[string]string{"d": text})
	if err != nil || len(raw) != size {
		panic(fmt.Sprintf("coordtest: a JSON value of %d bytes came out as %d (%v)", size, len(raw), err))
	}
	return raw
}

// widestStreams is a position on each of the most logs a record names, each
// under its own stream at its longest.
func widestStreams() map[string]coord.Position {
	out := map[string]coord.Position{}
	for i := range coord.MaxLogDomains {
		stream := numbered(i, coord.MaxStreamNameBytes)
		out[stream] = coord.Position{Stream: stream, Generation: math.MaxUint32, Seq: math.MaxUint64}
	}
	return out
}

// WidestPositionsRecords is every key family the positions register declares
// a class for at its widest, beside the classes earlier records of their own
// cover (an MCP listing's, definition's and check's, an access review's, a
// seat's access record's, a Home board's, an atlas wake's and a device
// sign-in's).
func WidestPositionsRecords() []PositionsWidest {
	actor, credential := plain(coord.MaxActorBytes), plain(coord.MaxActorBytes)
	seat := uuid.MustParse("01938a6e-7a3e-7cd1-9b2a-0f1e2d3c4b5a")
	var out []PositionsWidest
	add := func(w PositionsWidest) { out = append(out, w) }

	node := coord.NodePositions{NodeID: plain(coord.MaxNodeIDBytes), At: widestAt,
		EngineVersion: plain(coord.MaxEngineVersionBytes), Domains: map[string]coord.DomainPosition{},
		SnapshotBytes: math.MinInt64, SnapshotSkip: plain(coord.MaxSnapshotSkipBytes), AckWithin: math.MaxInt64,
		KeptSince: coord.StoredOn[coord.InPositions](widestAt), KeptTo: coord.StoredOn[coord.InPositions](widestAt),
		LastRan: coord.StoredOn[coord.InPositions](widestAt)}
	for i := range coord.MaxLogDomains {
		node.Domains[numbered(i, coord.MaxDomainNameBytes)] = coord.DomainPosition{
			Seq: math.MaxUint64, Generation: math.MaxUint32, AppliedThrough: math.MaxUint64,
			StreamCreatedAt: widestAt, CheckpointStoredAt: widestAt, OpenerSeq: math.MaxUint64, OpenerStoredAt: widestAt,
			Stood: coord.StoodIn{StreamCreatedAt: widestAt, Generation: math.MaxUint32, Seq: math.MaxUint64,
				StoredAt: widestAt},
			SnapshotSeq:        math.MaxUint64,
			SnapshotGeneration: math.MaxUint32, SnapshotAt: widestAt, Deferred: math.MinInt64,
			LogDiverged: true, Asks: new(false)}
	}
	add(PositionsWidest{Class: coord.PositionClass, Key: coord.PositionKey(node.NodeID),
		Bound: coord.SmallValueBytes, Record: node,
		Write: func(ctx context.Context, f coord.Fleet) error { return f.PutPositions(ctx, node) },
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := node
			past.Domains = map[string]coord.DomainPosition{"past": {}}
			for name, d := range node.Domains {
				past.Domains[name] = d
			}
			return f.PutPositions(ctx, past)
		}})

	hold := coord.TrimHold{Owner: plain(coord.MaxHoldOwnerBytes), Streams: widestStreams(),
		Reason: escaped(coord.MaxHoldReasonBytes)}
	add(PositionsWidest{Class: coord.HoldClass, Key: coord.HoldKey(hold.Owner), Bound: coord.SmallValueBytes,
		Record: hold,
		Write:  func(ctx context.Context, f coord.Fleet) error { return f.PutHold(ctx, hold) },
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := hold
			past.Reason += "<"
			return f.PutHold(ctx, past)
		}})

	floor := coord.TrimFloor{Domain: plain(coord.MaxDomainNameBytes), Generation: math.MaxUint32,
		TrimTo: math.MaxUint64, Floor: math.MaxUint64, Removed: math.MaxUint64, RemovedFrom: widestAt,
		RemovedAt: widestAt, LeftAt: widestAt, OpenedSeq: math.MaxUint64, OpenedAt: widestAt, BlockedBy: plain(coord.MaxTrimTermNameBytes),
		BlockedSince: widestAt, UnpurgedSince: widestAt, At: widestAt, By: plain(coord.MaxNodeIDBytes)}
	for range coord.MaxTrimTerms {
		floor.Terms = append(floor.Terms, coord.TrimTerm{Name: plain(coord.MaxTrimTermNameBytes),
			Seq: math.MaxUint64, Known: true, Absent: true,
			Detail: coord.FitText(escaped(coord.MaxTrimDetailBytes), coord.MaxTrimDetailBytes)})
	}
	add(PositionsWidest{Class: coord.FloorClass, Key: coord.FloorKey(floor.Domain), Bound: coord.SmallValueBytes,
		Record: floor,
		Write:  func(ctx context.Context, f coord.Fleet) error { return SetFloor(ctx, f, floor) },
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := floor
			past.Terms = append(append([]coord.TrimTerm{}, floor.Terms...), floor.Terms[0])
			return SetFloor(ctx, f, past)
		}})

	backup := coord.BackupPoint{Owner: plain(coord.MaxNodeIDBytes), At: provedAt(widestAt), Streams: widestStreams(),
		Dir: escaped(coord.MaxBackupDirBytes), Verified: true, Bytes: math.MinInt64}
	add(PositionsWidest{Class: coord.BackupPointClass, Key: coord.BackupPointKey(backup),
		Bound: coord.SmallValueBytes, Record: backup,
		Write: func(ctx context.Context, f coord.Fleet) error { return f.PutBackupPoint(ctx, backup) },
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := backup
			past.Dir += "<"
			return f.PutBackupPoint(ctx, past)
		}})

	removal := coord.NodeRemoval{Node: plain(coord.MaxNodeIDBytes), By: actor, ByKind: iam.ActorOperator,
		OperatorID: credential, At: widestAt, Now: true, WithoutRoles: plain(coord.MaxNodeRolesBytes), WithoutCopies: true, StaysOut: true,
		OpID:  plain(coord.MaxRemovalOpIDBytes),
		Since: fleettime.New(func() time.Time { return widestAt }, nil).Started(), Copies: math.MaxInt64,
		Waits: escaped(coord.MaxRemovalWaitsBytes/6) + plain(coord.MaxRemovalWaitsBytes%6), Behind: plain(coord.MaxNodeIDBytes)}
	for _, step := range coord.RemovalSteps {
		if len(step) > len(removal.Step) && step != coord.RemovalReturns { // One that is had back doesn't stay out, and takes less in all.
			removal.Step = step
		}
	}
	for _, loss := range coord.RemovalLosses {
		if len(loss) > len(removal.Unless) {
			removal.Unless = loss
		}
	}
	add(PositionsWidest{Class: coord.NodeRemovalClass, Key: coord.NodeRemovalKey(removal.Node),
		Bound: coord.SmallValueBytes, Record: removal,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.SetNodeRemoval(ctx, removal)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := removal
			past.Waits += "a"
			_, _, err := f.SetNodeRemoval(ctx, past)
			return err
		}})

	widest := fleettime.New(func() time.Time { return widestAt }, nil)
	join := coord.NodeJoin{ID: "zzzzzzzz", By: actor, ByKind: iam.ActorOperator,
		OperatorID: credential, At: widestAt, Step: nodejoin.Approved, Until: widest.DeadlineIn(0), AskedAt: widest.Started(),
		Key: make([]byte, nodejoin.PublicKeyBytes), From: plain(coord.MaxJoinFromBytes), Node: plain(coord.MaxNodeIDBytes),
		// A machine's words are checked for what they show, and JSON escapes some of that too.
		Machine: &nodejoin.Machine{Name: strings.Repeat("<", nodejoin.MaxNameBytes), System: strings.Repeat("<", nodejoin.MaxWordBytes),
			Arch: strings.Repeat("<", nodejoin.MaxWordBytes), Version: strings.Repeat("<", nodejoin.MaxWordBytes), Cores: math.MaxInt64,
			Memory: math.MaxUint64}}
	add(PositionsWidest{Class: coord.NodeJoinClass, Key: coord.NodeJoinKey(join.ID), Bound: coord.SmallValueBytes, Record: join,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.SetNodeJoin(ctx, join)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := join.Clone()
			past.Machine.Name += "<"
			_, _, err := f.SetNodeJoin(ctx, past)
			return err
		}})

	stamp := coord.CaptureStampRecord{NodeID: plain(coord.MaxNodeIDBytes), CaptureStampVersion: math.MaxInt64,
		At: widestAt}
	add(PositionsWidest{Class: coord.CaptureStampClass, Key: coord.CaptureStampKey(stamp.NodeID),
		Bound: coord.SmallValueBytes, Record: stamp,
		Write: func(ctx context.Context, f coord.Fleet) error { return f.PutCaptureStamp(ctx, stamp) },
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := stamp
			past.NodeID += "a"
			return f.PutCaptureStamp(ctx, past)
		}})

	reads := coord.RecordReads{Log: plain(coord.MaxDomainNameBytes), NodeID: plain(coord.MaxNodeIDBytes),
		At: widestAt}
	for i := 0; coord.ReadFieldsBytes(reads.Fields) < coord.MaxReadFieldsBytes; i++ {
		reads.Fields = append(reads.Fields, numbered(i, coord.MaxReadFieldBytes))
	}
	slices.Sort(reads.Fields)
	add(PositionsWidest{Class: coord.RecordReadsClass, Key: coord.RecordReadsKey(reads.Log, reads.NodeID),
		Bound: coord.SmallValueBytes, Record: reads,
		Write: func(ctx context.Context, f coord.Fleet) error { return f.PutRecordReads(ctx, reads) },
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := reads
			past.Fields = append(slices.Clone(reads.Fields), "~")
			return f.PutRecordReads(ctx, past)
		}})

	clock := coord.NodeClock{NodeID: plain(coord.MaxNodeIDBytes), At: widestAt, AckWithin: math.MaxInt64,
		LastRan: coord.StoredOn[coord.InPositions](widestAt)}
	add(PositionsWidest{Class: coord.ClockClass, Key: coord.ClockKey(clock.NodeID),
		Bound: coord.SmallValueBytes, Record: clock,
		Write: func(ctx context.Context, f coord.Fleet) error { return f.PutClock(ctx, clock) },
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := clock
			past.NodeID += "a"
			return f.PutClock(ctx, past)
		}})

	mark := coord.FeedMark{Stream: plain(coord.MaxStreamNameBytes), Group: plain(coord.MaxDomainNameBytes),
		Generation: math.MaxUint32, Floor: math.MaxUint64, At: widestAt}
	add(PositionsWidest{Class: coord.FeedMarkClass, Key: coord.FeedMarkKey(mark.Stream, mark.Group),
		Bound: coord.SmallValueBytes, Record: mark,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, err := f.RaiseFeedMark(ctx, mark)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := mark
			past.Group += "a"
			_, err := f.RaiseFeedMark(ctx, past)
			return err
		}})

	pause := coord.SeatPause{Seat: seat, By: actor, ByKind: iam.ActorSystem, OperatorID: credential,
		Reason: escaped(coord.MaxSeatPauseReasonRunes), StopRunning: true, At: widestAt,
		Failure: &coord.SeatFailure{Kind: plain(128), Basis: plain(128)}}
	add(PositionsWidest{Class: coord.SeatPauseClass, Key: coord.SeatPauseKey(seat), Bound: coord.SmallValueBytes,
		Record: pause,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.CreateSeatPause(ctx, pause)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := pause
			past.Reason += "<"
			_, _, err := f.CreateSeatPause(ctx, past)
			return err
		}})

	reading := coord.BoxReading{Seat: seat, Cell: escaped(256), Basis: escaped(256), MemoryBytes: math.MaxInt64,
		Browser: coord.BoxPlaywrightChromium, ContainerRuntime: "podman", At: widestAt}
	add(PositionsWidest{Class: coord.BoxReadingClass, Key: coord.BoxReadingKey(seat, reading.Cell),
		Bound: coord.SmallValueBytes, Record: reading,
		Write: func(ctx context.Context, f coord.Fleet) error { return f.PutBoxReading(ctx, reading) },
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := reading
			past.Cell += "<"
			return f.PutBoxReading(ctx, past)
		}})

	uses := coord.SeatBoxUse{Seat: seat, Runs: coord.RunsUse{CPUSeconds: math.MaxFloat64,
		MemoryMiBSeconds: math.MaxFloat64, Since: widestAt, At: widestAt}}
	for range coord.MaxSeatBoxUses {
		uses.Boxes = append(uses.Boxes, coord.BoxUse{CPUMillicores: math.MaxInt64, CPUAverageMillicores: math.MaxInt64,
			MemoryMiB: math.MaxInt64, At: widestAt})
	}
	add(PositionsWidest{Class: coord.BoxUseClass, Key: coord.BoxUseKey(seat), Bound: coord.SmallValueBytes,
		Record: uses,
		Write:  func(ctx context.Context, f coord.Fleet) error { return f.PutSeatBoxUse(ctx, uses) },
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := uses
			past.Boxes = append(slices.Clone(uses.Boxes), uses.Boxes[0])
			return f.PutSeatBoxUse(ctx, past)
		}})

	meter := coord.BoxMeterShard{Shard: 0, Folded: coord.BoxMeterFigures{BoxMS: math.MaxInt64,
		CPUMilliMS: math.MaxInt64, MemoryMiBMS: math.MaxInt64}}
	for i := 0; len(meter.Boxes) < coord.MaxBoxMeterBoxes; i++ {
		if uid := numbered(i, coord.MaxBoxMeterUID); coord.BoxMeterShardOf(uid) == meter.Shard {
			meter.Boxes = append(meter.Boxes, coord.BoxMeterEntry{UID: uid, BoxMeterFigures: meter.Folded,
				PeakCPUMillicores: math.MaxInt64, PeakMemoryMiB: math.MaxInt64, Sampled: widestAt, Gone: widestAt})
		}
	}
	add(PositionsWidest{Class: coord.BoxMeterClass, Key: coord.BoxMeterKey(meter.Shard),
		Bound: coord.SmallValueBytes, Record: meter,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.PutBoxMeterShard(ctx, meter)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := meter.Clone()
			for i := 0; ; i++ {
				uid := numbered(1_000_000+i, coord.MaxBoxMeterUID)
				if coord.BoxMeterShardOf(uid) == past.Shard {
					past.Boxes = append(past.Boxes, coord.BoxMeterEntry{UID: uid})
					break
				}
			}
			_, _, err := f.PutBoxMeterShard(ctx, past)
			return err
		}})

	homes := coord.BoxHomeMeterShard{Shard: 0, FoldedGiBSec: math.MaxInt64, Passed: widestAt}
	for i := 0; len(homes.Homes) < coord.MaxBoxHomeMeterHomes; i++ {
		if uid := numbered(i, coord.MaxBoxMeterUID); coord.BoxHomeMeterShardOf(uid) == homes.Shard {
			homes.Homes = append(homes.Homes, coord.BoxHomeMeterEntry{UID: uid, HomeGiBSeconds: math.MaxInt64,
				Gone: widestAt})
		}
	}
	add(PositionsWidest{Class: coord.BoxHomeMeterClass, Key: coord.BoxHomeMeterKey(homes.Shard),
		Bound: coord.SmallValueBytes, Record: homes,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.PutBoxHomeMeterShard(ctx, homes)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := homes.Clone()
			for i := 0; ; i++ {
				uid := numbered(1_000_000+i, coord.MaxBoxMeterUID)
				if coord.BoxHomeMeterShardOf(uid) == past.Shard {
					past.Homes = append(past.Homes, coord.BoxHomeMeterEntry{UID: uid})
					break
				}
			}
			_, _, err := f.PutBoxHomeMeterShard(ctx, past)
			return err
		}})

	held := coord.ConversationHold{Seat: seat, Conversation: escaped(coord.MaxConversationIDBytes),
		Kind: escaped(256), Basis: escaped(256), At: widestAt}
	add(PositionsWidest{Class: coord.ConversationHoldClass,
		Key: coord.ConversationHoldKey(seat, held.Conversation), Bound: coord.SmallValueBytes, Record: held,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, err := f.CreateConversationHold(ctx, held)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := held
			past.Conversation += "<"
			_, err := f.CreateConversationHold(ctx, past)
			return err
		}})

	request := []byte(`"` + plain(coord.MaxGrantRequestBytes-2) + `"`)
	add(PositionsWidest{Class: coord.GrantRequestClass, Key: coord.GrantRequestKey("abcdefghij"),
		Bound: coord.MaxGrantRequestBytes, Record: request,
		Write: func(ctx context.Context, f coord.Fleet) error {
			return f.PutGrantRequest(ctx, "abcdefghij", request)
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			return f.PutGrantRequest(ctx, "abcdefghik", append([]byte{' '}, request...))
		}})

	run := []byte(`"` + plain(coord.SmallValueBytes-2) + `"`)
	add(PositionsWidest{Class: coord.WatchRunClass, Key: coord.WatchRunKey("w-1"),
		Bound: coord.SmallValueBytes, Record: run,
		Write: func(ctx context.Context, f coord.Fleet) error { return f.PutWatchRun(ctx, "w-1", run) },
		Past: func(ctx context.Context, f coord.Fleet) error {
			return f.PutWatchRun(ctx, "w-2", append([]byte{' '}, run...))
		}})

	keptHome := coord.KeptHome{Turn: escaped(coord.MaxKeptHomeTurnBytes), Loss: escaped(coord.MaxKeptHomeLossBytes)}
	add(PositionsWidest{Class: coord.KeptHomeClass, Key: coord.KeptHomeKey(keptHome.Turn),
		Bound: coord.SmallValueBytes, Record: keptHome,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, err := f.CreateKeptHome(ctx, keptHome)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := keptHome
			past.Turn += "<"
			_, err := f.CreateKeptHome(ctx, past)
			return err
		}})

	retry := coord.ModelRetry{Key: escaped(coord.MaxModelEntryBytes), Mode: coord.RetryProbe, Ask: seat,
		By: actor, ByKind: iam.ActorOperator, OperatorID: credential}
	add(PositionsWidest{Class: coord.ModelRetryClass, Key: coord.ModelRetryKey(retry.Key),
		Bound: coord.SmallValueBytes, Record: retry,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, err := f.PutModelRetry(ctx, retry)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := retry
			past.Key += "<"
			_, err := f.PutModelRetry(ctx, past)
			return err
		}})

	check := coord.ModelCheck{ID: seat, Entry: escaped(coord.MaxModelEntryBytes), Node: plain(coord.MaxNodeIDBytes),
		Draft: true, Smoke: true, StartedAt: fleetAt(widestAt).Started(), Deadline: fleetAt(widestAt).DeadlineIn(time.Hour),
		EndedAt: fleetAt(widestAt.Add(time.Minute)).Started(), Answer: storedJSON(coord.MaxModelCheckAnswerBytes),
		By: actor, ByKind: iam.ActorOperator, OperatorID: credential}
	add(PositionsWidest{Class: coord.ModelCheckClass, Key: coord.ModelCheckKey(check.Entry),
		Bound: coord.MaxModelCheckBytes, Record: check,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.CreateModelCheck(ctx, check)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := check
			past.Entry += "<"
			_, _, err := f.CreateModelCheck(ctx, past)
			return err
		}})

	accepted := coord.MCPAcceptedTool{Server: escaped(coord.MaxMCPServerNameBytes),
		Tool: escaped(coord.MaxMCPToolNameBytes), Digest: strings.Repeat("f", 64), Auto: true,
		By: escaped(coord.MaxMCPAcceptedByBytes), At: widestAt, Title: escaped(coord.MaxMCPToolTitleBytes),
		Description: escaped(coord.MaxMCPToolDescriptionBytes),
		Hints: coord.MCPToolHints{ReadOnly: coord.HintUnknown, Destructive: coord.HintUnknown,
			Idempotent: coord.HintUnknown, OpenWorld: coord.HintUnknown},
		Parts: coord.MCPToolParts{Title: strings.Repeat("f", coord.MCPToolPartLength),
			Description: strings.Repeat("f", coord.MCPToolPartLength),
			Schema:      strings.Repeat("f", coord.MCPToolPartLength),
			Hints:       strings.Repeat("f", coord.MCPToolPartLength)}}
	add(PositionsWidest{Class: coord.MCPAcceptedClass, Key: coord.MCPAcceptedKey(accepted.Server, accepted.Tool),
		Bound: coord.SmallValueBytes, Record: accepted,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.PutMCPAccepted(ctx, accepted, 0)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := accepted
			past.Server += "<"
			_, _, err := f.PutMCPAccepted(ctx, past, 0)
			return err
		}})

	trust := coord.RepoConfigTrust{Seat: seat,
		RepoKey: repoconfig.RemotePrefix + "h/" + escaped(coord.MaxRepoConfigRepoKeyBytes-len(repoconfig.RemotePrefix)-2),
		Harness: repoconfig.ClaudeCode, Digest: strings.Repeat("f", 64), Repo: escaped(coord.MaxRepoConfigRepoNameBytes),
		Commit: strings.Repeat("f", 64), Branch: escaped(coord.MaxRepoConfigBranchBytes),
		Reason: escaped(coord.MaxRepoConfigReasonBytes), By: escaped(coord.MaxActorBytes), At: widestAt}
	// THE HARNESS WITH FOLDERS OF PLUGINS, as many as a trust names in as many bytes.
	roots := repoconfig.Roots(trust.Harness)
	for i := range repoconfig.MaxPluginRoots {
		roots = append(roots, numbered(i, repoconfig.MaxPluginRootBytes/repoconfig.MaxPluginRoots-len(`""`)))
	}
	for _, root := range roots {
		trust.Roots = append(trust.Roots, coord.RepoConfigRoot{Path: root, Files: repoconfig.MaxFiles / len(roots),
			Bytes: repoconfig.MaxBytes / int64(len(roots))})
	}
	add(PositionsWidest{Class: coord.RepoConfigTrustClass, Key: coord.RepoConfigTrustKey(trust.Ref()),
		Bound: coord.SmallValueBytes, Record: trust,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.PutRepoConfigTrust(ctx, trust, 0)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := trust
			past.RepoKey += "<"
			_, _, err := f.PutRepoConfigTrust(ctx, past, 0)
			return err
		}})

	restart := coord.MCPRestart{Server: escaped(coord.MaxMCPServerNameBytes), Seat: seat, Mode: coord.MCPRestartDown,
		At: widestAt, Ask: seat, By: actor, ByKind: iam.ActorOperator, OperatorID: credential}
	add(PositionsWidest{Class: coord.MCPRestartClass, Key: coord.MCPRestartKey(restart.Entry()),
		Bound: coord.SmallValueBytes, Record: restart,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, err := f.PutMCPRestart(ctx, restart)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := restart
			past.Server += "<"
			_, err := f.PutMCPRestart(ctx, past)
			return err
		}})

	ssh := coord.SSHTest{Host: plain(coord.MaxSSHHostBytes),
		Authority:  "SHA256:" + plain(coord.MaxSSHAuthorityBytes-len("SHA256:")),
		HostDigest: plain(coord.MaxSSHAuthorityBytes), At: widestAt, By: actor, ByKind: iam.ActorOperator,
		OperatorID: credential}
	for range 8 {
		ssh.Steps = append(ssh.Steps, coord.SSHTestStep{ID: plain(64),
			Detail: coord.FitText(escaped(coord.MaxSSHTestDetailBytes), coord.MaxSSHTestDetailBytes)})
	}
	add(PositionsWidest{Class: coord.SSHTestClass,
		Key: coord.SSHTestKey(coord.SSHTestEntry(ssh.Host, ssh.Authority)), Bound: coord.SmallValueBytes,
		Record: ssh,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, err := f.PutSSHTest(ctx, ssh)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := ssh
			past.Host += "a"
			_, err := f.PutSSHTest(ctx, past)
			return err
		}})

	report := coord.IssueReport{Fingerprint: strings.Repeat("f", 64),
		Class: "a." + plain(coord.MaxCatalogueClassBytes-2), Status: coord.IssueReportDuplicate,
		FirstAt: widestAt, ClaimedAt: widestAt, Issue: escaped(coord.MaxIssueReportAddressBytes),
		Payload: storedJSON(coord.MaxIssueReportPayloadBytes)}
	anyOpen := func(coord.IssueReport) bool { return true }
	add(PositionsWidest{Class: coord.IssueReportClass, Key: coord.IssueReportKey(report.Fingerprint),
		Bound: coord.SmallValueBytes, Record: report,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.ClaimIssueReport(ctx, report, anyOpen)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := report
			past.Fingerprint = strings.Repeat("e", 64)
			past.Class += "a"
			_, _, err := f.ClaimIssueReport(ctx, past, anyOpen)
			return err
		}})

	insight := coord.InsightRecord{Class: "a." + plain(coord.MaxCatalogueClassBytes-2), Week: "2026-W48",
		Status: coord.InsightScheduled, Day: "2026-11-24", SendAt: widestAt, Attempts: math.MaxInt,
		ClaimedAt: widestAt, Answer: 599, Payload: storedJSON(coord.MaxInsightPayloadBytes)}
	anyInsight := func(coord.InsightRecord) bool { return true }
	add(PositionsWidest{Class: coord.InsightRecordClass,
		Key: coord.InsightRecordKey(coord.InsightEntry(insight.Class, insight.Week)), Bound: coord.SmallValueBytes,
		Record: insight,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.ClaimInsightRecord(ctx, insight, anyInsight)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := insight
			past.Class += "a"
			_, _, err := f.ClaimInsightRecord(ctx, past, anyInsight)
			return err
		}})

	// AT ITS WIDEST AS REWRITTEN, carrying the queued instant the register
	// stamped; queued, it is written with none, which is narrower.
	mail := coord.PlatformMail{Key: plain(coord.MaxPlatformMailKeyBytes), Template: "a" + plain(63),
		Sealed: plain(coord.MaxPlatformMailSealedBytes), QueuedAt: coord.StoredOn[coord.InPositions](widestAt),
		DeadlineAfter: math.MaxInt64, NextAfter: math.MaxInt64, Attempts: math.MaxInt, Answer: 599}
	queuedMail := mail
	queuedMail.QueuedAt = coord.Stored[coord.InPositions]{}
	add(PositionsWidest{Class: coord.PlatformMailClass, Key: coord.PlatformMailKey(mail.Key),
		Bound: coord.SmallValueBytes, Record: mail,
		Write: func(ctx context.Context, f coord.Fleet) error {
			if _, _, err := f.QueuePlatformMail(ctx, queuedMail); err != nil {
				return err
			}
			read, _, err := f.PlatformMail(ctx, mail.Key)
			if err != nil {
				return err
			}
			rewrite := mail
			rewrite.QueuedAt, rewrite.Version = read.QueuedAt, read.Version
			_, _, err = f.UpdatePlatformMail(ctx, rewrite)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := queuedMail
			past.Sealed += "a"
			_, _, err := f.QueuePlatformMail(ctx, past)
			return err
		}})

	// THE WIDEST DEVICE as it is written after its first revision, carrying both
	// instants the register stamped; added, it is written with neither.
	device := coord.PushDevice{ID: strings.Repeat("f", 64), Person: uuid.Max.String(),
		Session: coord.PushSession{Lineage: uuid.Max.String(), Epoch: math.MaxUint64,
			Generation: math.MaxUint64, Start: math.MaxUint64, KeyTag: plain(coord.MaxPushKeyTagBytes)},
		Key: plain(87), Sealed: plain(coord.MaxPushDeviceSealedBytes)}
	for i := range coord.MaxPushDeviceGroups {
		device.Groups = append(device.Groups,
			string(rune('a'+i))+strings.Repeat("g", coord.MaxPushDeviceGroupBytes-1))
	}
	widestDevice := device
	widestDevice.AddedAt = coord.StoredOn[coord.InPositions](widestAt)
	widestDevice.SeenAt = coord.StoredOn[coord.InPositions](widestAt)
	add(PositionsWidest{Class: coord.PushDeviceClass, Key: coord.PushDeviceKey(device.ID),
		Bound: coord.SmallValueBytes, Record: widestDevice,
		Write: func(ctx context.Context, f coord.Fleet) error {
			if _, err := f.AddPushDevice(ctx, device); err != nil {
				return err
			}
			read, _, err := f.PushDevice(ctx, device.ID)
			if err != nil {
				return err
			}
			rewrite := widestDevice
			rewrite.Version = read.Version
			_, err = f.UpdatePushDevice(ctx, rewrite)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := device
			past.Sealed += "a"
			_, err := f.AddPushDevice(ctx, past)
			return err
		}})

	// WHAT ONE PERSON WAS TOLD at both of its bounds, each entry at its longest.
	told := coord.PushTold{Person: uuid.Max.String(), Before: widestAt,
		Dated: map[string]map[string]time.Time{}, Marked: map[string]map[string]int64{}}
	for i := range coord.MaxPushToldSources {
		source := string(rune('a'+i)) + strings.Repeat("s", coord.MaxPushToldSourceBytes-1)
		told.Dated[source], told.Marked[source] = map[string]time.Time{}, map[string]int64{}
		for j := range coord.MaxPushToldDated / coord.MaxPushToldSources {
			told.Dated[source][numbered(j, coord.PushToldEntryBytes)] = widestAt
		}
		for j := range coord.MaxPushToldMarked / coord.MaxPushToldSources {
			told.Marked[source][numbered(j, coord.PushToldEntryBytes)] = math.MinInt64
		}
	}
	add(PositionsWidest{Class: coord.PushToldClass, Key: coord.PushToldKey(told.Person),
		Bound: coord.SmallValueBytes, Record: told,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.PutPushTold(ctx, told)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := told
			past.Marked = maps.Clone(told.Marked)
			for source, entries := range told.Marked {
				past.Marked[source] = maps.Clone(entries)
				past.Marked[source]["pastpast"] = 1
				break
			}
			_, _, err := f.PutPushTold(ctx, past)
			return err
		}})

	// THE WIDEST EXPORT: failed with every part named at its widest, the
	// longest failure, the sealed recipient at its bound and a person's id.
	widestExport := coord.CompanyExport{Seq: math.MaxUint64, ID: uuid.Max, State: coord.CompanyExportFailed,
		Failure: "a" + plain(63), By: uuid.Max.String(), Sealed: plain(coord.MaxCompanyExportSealedBytes),
		Verifier: strings.Repeat("f", 64), Attempts: math.MaxInt, RequestedAt: widestAt,
		EndedAt: widestAt, ExpiresAt: widestAt.Add(time.Hour)}
	for i := range coord.MaxCompanyExportParts {
		widestExport.Parts = append(widestExport.Parts, objstore.Object{
			Key:  objstore.KeyAt(widestAt.Add(time.Duration(i) * time.Millisecond)),
			Hash: objstore.Hash(strings.Repeat("f", 64)), Size: math.MaxInt64})
	}
	add(PositionsWidest{Class: coord.CompanyExportClass, Key: coord.CompanyExportKey(coord.CompanyExportEntry(widestExport.Seq)),
		Bound: coord.SmallValueBytes, Record: widestExport,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.StartCompanyExport(ctx, widestExport)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := widestExport
			past.Parts = append(slices.Clone(past.Parts), past.Parts[0])
			_, _, err := f.StartCompanyExport(ctx, past)
			return err
		}})

	widestLimit := coord.MaxOperatorLimit
	widestStorage := coord.MaxStorageLimit
	// EVERY NOTICE AT ITS WIDEST: the longest kind and severity, an id of
	// plain bytes and a title and body of escaped ones.
	widestNotice := func(i int) coord.OperatorNotice {
		ends := widestAt
		return coord.OperatorNotice{ID: numbered(i, coord.MaxNoticeIDBytes), Kind: coord.NoticeMaintenance,
			Severity: coord.NoticeCritical,
			Title:    escaped(coord.MaxNoticeTitleBytes/6) + plain(coord.MaxNoticeTitleBytes%6),
			Body:     escaped(coord.MaxNoticeBodyBytes/6) + plain(coord.MaxNoticeBodyBytes%6), EndsAt: &ends}
	}
	notices := make([]coord.OperatorNotice, coord.MaxOperatorNotices)
	for i := range notices {
		notices[i] = widestNotice(i)
	}
	limits := coord.OperatorLimits{MaxPeople: &widestLimit, MaxAgentSeats: &widestLimit,
		MaxStorageBytes: &widestStorage, StorageCountsBackups: true, SetAt: widestAt, Notices: notices,
		// THE LONGEST REASON a hold takes, every feature withheld and a plan
		// page of escaped bytes.
		Hold: &coord.OperatorHold{Reason: coord.NoticeMaintenance, Since: widestAt}, Withheld: coord.Features,
		PlanPage: widestPlanPage()}
	add(PositionsWidest{Class: coord.OperatorLimitsClass, Key: coord.OperatorLimitsKey(),
		Bound: coord.SmallValueBytes, Record: limits,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.SetOperatorLimits(ctx, limits)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past, over := limits, coord.MaxOperatorLimit+1
			past.MaxPeople = &over
			_, _, err := f.SetOperatorLimits(ctx, past)
			return err
		},
	})
	add(PositionsWidest{Class: coord.OperatorLimitsClass, Key: coord.OperatorLimitsKey(),
		Bound: coord.SmallValueBytes, Record: limits,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.SetOperatorLimits(ctx, limits)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := limits
			past.Notices = append(slices.Clone(limits.Notices), widestNotice(coord.MaxOperatorNotices))
			_, _, err := f.SetOperatorLimits(ctx, past)
			return err
		},
	})

	lost := coord.EmailLoss{After: widestAt.Add(-time.Nanosecond), Upto: widestAt}
	stop := coord.EmailStop{By: actor, ByKind: iam.ActorOperator, OperatorID: credential,
		Reason: escaped(coord.MaxEmailStopReasonRunes), At: widestAt, Lost: lost}
	add(PositionsWidest{Class: coord.EmailStopClass, Key: coord.EmailStopKey(), Bound: coord.SmallValueBytes,
		Record: stop,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.CreateEmailStop(ctx, stop)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := stop
			past.Reason += "<"
			_, _, err := f.CreateEmailStop(ctx, past)
			return err
		}})

	over := coord.RestoreOver{Restore: uuid.Max, At: widestAt, Streams: map[string]uint64{}}
	for i := range coord.MaxRestoredStreams {
		over.Streams[fmt.Sprintf("%0*d", coord.MaxRestoredStreamName, i)] = math.MaxUint64
	}
	add(PositionsWidest{Class: coord.RestoreOverClass, Key: coord.RestoreOverKey(), Bound: coord.SmallValueBytes,
		Record: over,
		Write:  func(ctx context.Context, f coord.Fleet) error { return f.SetRestoreOver(ctx, over) },
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := over
			past.Streams = maps.Clone(over.Streams)
			past.Streams["one-more"] = 1
			return f.SetRestoreOver(ctx, past)
		}})

	losses := coord.EmailLosses{Runs: slices.Repeat([]coord.EmailLoss{lost}, coord.MaxEmailLosses)}
	add(PositionsWidest{Class: coord.EmailStopClass, Key: coord.EmailLossKey(), Bound: coord.SmallValueBytes,
		Record: losses,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, err := f.SetEmailLosses(ctx, losses)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			_, err := f.SetEmailLosses(ctx, coord.EmailLosses{Runs: append(slices.Clone(losses.Runs), lost)})
			return err
		}})

	// EVERY NODE AWAY AT ITS WIDEST, the longest reason, state and kind, and an engine that
	// failed, or one that runs and can't use the stores that the company's files are in, while
	// the node waits; and beside them as many stopped ones as have room, which say who had each
	// stopped and no more.
	away := coord.NodesAway{Nodes: make([]coord.NodeAway, coord.MaxNodesAway+coord.MaxNodesStopped)}
	until := fleettime.New(func() time.Time { return widestAt }, nil).DeadlineIn(0)
	failed := &coord.NodeFailure{Version: plain(64), Tries: math.MaxInt64, Since: widestAt, NextTry: widestAt,
		Error: escaped(coord.MaxAwayErrorBytes/6) + plain(coord.MaxAwayErrorBytes%6)}
	unopened := &coord.FilesStatus{Version: math.MaxUint64, Puts: math.MaxInt64, Signed: until}
	for range coord.MaxObjectBackends {
		unopened.Unopened = append(unopened.Unopened, coord.UnopenedStore{At: math.MaxInt64, Why: escaped(coord.MaxAwayUnopenedWhyBytes / 6)})
	}
	keys := &coord.KeysStatus{Newest: "0123456789ab", Store: "0123456789ab", Use: math.MaxInt, Shut: []string{"0123456789ab", "ba9876543210"}}
	for i := range away.Nodes {
		n := coord.NodeAway{Node: numbered(i, coord.MaxNodeIDBytes), Boot: plain(coord.MaxIncarnationBytes),
			Reason: coord.AwayStop, State: coord.AwayStopped, By: plain(coord.MaxActorBytes),
			ByKind: iam.ActorOperator, OperatorID: plain(coord.MaxActorBytes), Since: widestAt, Until: until}
		if i < coord.MaxNodesAway {
			n.Reason, n.State = coord.AwayRestart, coord.AwayStarting
			n.InFlight, n.Failed, n.Trying, n.Roles = math.MaxInt64, failed, math.MaxInt64, plain(coord.MaxNodeRolesBytes)
		}
		away.Nodes[i] = n
	}
	waiting := coord.NodesAway{Nodes: slices.Clone(away.Nodes)}
	for i := range coord.MaxNodesAway {
		n := &waiting.Nodes[i]
		n.State, n.Failed, n.Files, n.Keys = coord.AwayWaiting, nil, unopened, keys
		n.Waits = escaped(coord.MaxAwayWaitsBytes/6) + plain(coord.MaxAwayWaitsBytes%6)
	}
	for _, one := range []struct {
		held coord.NodesAway
		like coord.NodeAway
	}{{away, away.Nodes[0]}, {away, away.Nodes[coord.MaxNodesAway]}, {waiting, waiting.Nodes[0]}} {
		add(PositionsWidest{Class: coord.NodesAwayClass, Key: coord.NodesAwayKey(),
			Bound: coord.MaxNodesAwayBytes, Record: one.held,
			Write: func(ctx context.Context, f coord.Fleet) error {
				_, _, err := f.SetNodesAway(ctx, one.held)
				return err
			},
			Past: func(ctx context.Context, f coord.Fleet) error {
				past, more := one.held, one.like
				more.Node = numbered(len(one.held.Nodes), coord.MaxNodeIDBytes)
				past.Nodes = append(slices.Clone(one.held.Nodes), more)
				_, _, err := f.SetNodesAway(ctx, past)
				return err
			},
		})
	}

	// THE FLEET'S SETTINGS AT THEIR MOST, and how far each of as many as a state names has come.
	set := coord.FleetSettings{Settings: storedJSON(coord.MaxFleetSettingsBytes), By: actor,
		ByKind: iam.ActorOperator, OperatorID: credential, At: widestAt}
	add(PositionsWidest{Class: coord.FleetSettingsClass, Key: coord.FleetSettingsKey(),
		Bound: coord.SmallValueBytes, Record: set,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.SetFleetSettings(ctx, set)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := set
			past.Settings = storedJSON(coord.MaxFleetSettingsBytes + 1)
			_, _, err := f.SetFleetSettings(ctx, past)
			return err
		},
	})
	growth := coord.FleetGrowth{ID: plain(coord.MaxFleetGrowthIDBytes), Keeper: plain(coord.MaxNodeIDBytes), Port: 65535, Now: true, By: actor,
		ByKind: iam.ActorOperator, OperatorID: credential, At: widestAt, Since: fleettime.New(func() time.Time { return widestAt }, nil).Started(),
		Waits: escaped(coord.MaxFleetGrowthSaysBytes/6) + plain(coord.MaxFleetGrowthSaysBytes%6),
		Why:   escaped(coord.MaxFleetGrowthSaysBytes/6) + plain(coord.MaxFleetGrowthSaysBytes%6)}
	for i := range coord.FleetGrowthServers {
		node := plain(coord.MaxNodeIDBytes)
		growth.Servers = append(growth.Servers, coord.FleetGrowthServer{Node: node[:len(node)-i], Address: plain(coord.MaxFleetGrowthAddressBytes)})
	}
	for _, step := range coord.FleetGrowthSteps {
		if len(step) > len(growth.Step) {
			growth.Step = step
		}
	}
	add(PositionsWidest{Class: coord.FleetGrowthClass, Key: coord.FleetGrowthKey(), Bound: coord.SmallValueBytes, Record: growth,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.SetFleetGrowth(ctx, growth)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := growth
			past.Waits += "a"
			_, _, err := f.SetFleetGrowth(ctx, past)
			return err
		}})

	come := coord.FleetSettingsState{Of: math.MaxUint64, Settings: map[string]coord.FleetSettingState{},
		Node: plain(coord.MaxNodeIDBytes), At: widestAt}
	widestSetting := coord.FleetSettingState{Is: json.RawMessage(`"` + plain(coord.MaxFleetSettingIsBytes-2) + `"`),
		Streams: math.MaxInt64, Done: math.MaxInt64, Since: widestAt,
		Waits: escaped(coord.MaxFleetSettingWaitsBytes/6) + plain(coord.MaxFleetSettingWaitsBytes%6)}
	for i := range coord.MaxFleetSettingStates {
		come.Settings[numbered(i, coord.MaxFleetSettingPathBytes)] = widestSetting
	}
	add(PositionsWidest{Class: coord.FleetSettingsStateClass, Key: coord.FleetSettingsStateKey(),
		Bound: coord.SmallValueBytes, Record: come,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.SetFleetSettingsState(ctx, come)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := come
			past.Settings = maps.Clone(come.Settings)
			past.Settings[numbered(coord.MaxFleetSettingStates, coord.MaxFleetSettingPathBytes)] = widestSetting
			_, _, err := f.SetFleetSettingsState(ctx, past)
			return err
		},
	})

	// THE FILES IN AS MANY STORES AS THERE MAY BE, each with its settings at their most, and what a put asks of that.
	store := coord.ObjectBackend{Settings: storedJSON(coord.MaxObjectBackendBytes), Told: true}
	files := coord.ObjectBackends{In: store, Also: slices.Repeat([]coord.ObjectBackend{store}, coord.MaxObjectBackends-2),
		Next: &store, Closed: true, Emptying: &coord.Emptying{From: until, Through: math.MaxUint64}}
	add(PositionsWidest{Class: coord.ObjectBackendsClass, Key: coord.ObjectBackendsKey(),
		Bound: coord.SmallValueBytes, Record: files,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.SetObjectBackends(ctx, files)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := files
			past.In.Settings = storedJSON(coord.MaxObjectBackendBytes + 1)
			_, _, err := f.SetObjectBackends(ctx, past)
			return err
		},
	})

	// HOW FAR THEY HAVE COME, as many of each kind named as there may be.
	name := escaped(coord.MaxFilesNamedBytes/6) + plain(coord.MaxFilesNamedBytes%6)
	some := coord.FilesFound{Count: math.MaxInt64, First: slices.Repeat([]string{name}, coord.MaxFilesNamed)}
	most := coord.FilesAmount{Files: math.MaxInt64, Bytes: math.MaxInt64}
	waits := escaped(coord.MaxFilesMoveWaitsBytes/6) + plain(coord.MaxFilesMoveWaitsBytes%6)
	moved := coord.FilesMove{Of: math.MaxUint64, Record: math.MaxUint64, Since: widestAt, Waits: waits,
		Emptying: &coord.FilesEmptying{Bytes: math.MaxInt64, From: until, Waits: waits},
		Pass: &coord.FilesPass{Record: math.MaxUint64, Held: most, Copied: most, Damaged: some, Failed: some,
			Lost: some, Ended: widestAt},
		Node: plain(coord.MaxNodeIDBytes), At: widestAt}
	add(PositionsWidest{Class: coord.FilesMoveClass, Key: coord.FilesMoveKey(),
		Bound: coord.SmallValueBytes, Record: moved,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.SetFilesMove(ctx, moved)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := moved
			past.Waits += "a"
			_, _, err := f.SetFilesMove(ctx, past)
			return err
		},
	})

	// A USE OF A KEY OF THE FLEET UNDER AS MANY OF THE FILES' AS IT MAY BE, each of the longest name.
	at := fleettime.New(func() time.Time { return widestAt }, nil).Started()
	key := coord.FleetKey{ID: strings.Repeat("f", 12), Rank: math.MaxInt, MadeAt: at, By: plain(coord.MaxNodeIDBytes),
		SignsOut: plain(coord.MaxFleetKeySignsOutBytes), After: strings.Repeat("e", 12), Use: math.MaxInt, UsedSince: at, Store: strings.Repeat("f", 12),
		Sealed: slices.Repeat([]string{plain(coord.MaxFleetKeySealBytes)}, coord.MaxFleetKeySeals)}
	add(PositionsWidest{Class: coord.FleetKeyClass, Key: coord.FleetKeyKey(key.Name()), Bound: coord.SmallValueBytes, Record: key,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.CreateFleetKey(ctx, key)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := key
			past.Sealed = append(slices.Clone(key.Sealed), "a")
			_, _, err := f.CreateFleetKey(ctx, past)
			return err
		},
	})

	// AS MANY MARKS AS A RECORD KEEPS, in a store with the longest name.
	marks := coord.CollectorMarks{Store: escaped(coord.MaxObjectBackendBytes / 6), Marks: make([]uuid.UUID, coord.MaxCollectorMarks)}
	for i := range marks.Marks {
		marks.Marks[i] = uuid.New()
	}
	add(PositionsWidest{Class: coord.CollectorMarksClass, Key: coord.CollectorMarksKey(coord.CollectorMarksEntry(marks.Store)),
		Bound: coord.SmallValueBytes, Record: marks,
		Write: func(ctx context.Context, f coord.Fleet) error {
			_, _, err := f.SetCollectorMarks(ctx, marks)
			return err
		},
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := marks
			past.Marks = append(slices.Clone(marks.Marks), uuid.New())
			_, _, err := f.SetCollectorMarks(ctx, past)
			return err
		},
	})

	series := coord.UsageTotalsSeries{
		Source: coord.UsageTotalsMark{Value: escaped(coord.MaxUsageTotalsSource), MintedAt: widestAt},
		Epoch:  coord.UsageTotalsMark{Value: plain(coord.MaxUsageTotalsEpoch), MintedAt: widestAt},
	}
	// THE EPOCH AT ITS WIDEST is the larger entry: every meter the contract
	// admits, each at its longest name and largest total.
	widestEpoch := series.Epoch
	widestEpoch.Generation, widestEpoch.Sequence = math.MaxUint32, math.MaxUint64
	widestEpoch.Totals = map[string]int64{}
	for i := range coord.MaxUsageMeters {
		widestEpoch.Totals[fmt.Sprintf("m%0*d", coord.MaxUsageMeterName-1, i)] = math.MaxInt64
	}
	widestEpoch.Agents = map[string]int64{}
	for i := range coord.MaxUsageAgents {
		widestEpoch.Agents[fmt.Sprintf("00000000-0000-4000-8000-%012d", i)] = math.MaxInt64
	}
	writeEpoch := func(ctx context.Context, f coord.Fleet, epoch coord.UsageTotalsMark) error {
		held, err := f.AgreeUsageTotals(ctx, series)
		if err != nil {
			return err
		}
		epoch.Version = held.Epoch.Version
		_, _, err = f.SetUsageTotalsEpoch(ctx, epoch)
		return err
	}
	add(PositionsWidest{Class: coord.UsageTotalsClass,
		Key:   coord.UsageTotalsEntryKey(coord.UsageTotalsEpochEntry),
		Bound: coord.MaxUsageTotalsBytes, Record: widestEpoch,
		Write: func(ctx context.Context, f coord.Fleet) error { return writeEpoch(ctx, f, widestEpoch) },
		Past: func(ctx context.Context, f coord.Fleet) error {
			past := widestEpoch
			past.Totals = maps.Clone(widestEpoch.Totals)
			past.Totals["past"] = 1
			return writeEpoch(ctx, f, past)
		},
	})

	for _, fam := range coord.GrantFamilies {
		grant, signIn := widestGrant(), widestSignIn()
		add(PositionsWidest{Class: fam.GrantClass, Key: fam.GrantKey(grant.Name), Bound: coord.MaxOAuthGrantBytes,
			Record: grant,
			Write: func(ctx context.Context, f coord.Fleet) error {
				_, _, err := f.CreateOAuthGrant(ctx, fam, grant)
				return err
			},
			Past: func(ctx context.Context, f coord.Fleet) error {
				past := grant
				past.Scopes = append(append([]string{}, grant.Scopes[1:]...), escaped(coord.MaxGrantScopeBytes+1))
				_, _, err := f.CreateOAuthGrant(ctx, fam, past)
				return err
			}})
		add(PositionsWidest{Class: fam.SignInClass, Key: fam.SignInKey(signIn.Name), Bound: coord.MaxOAuthSignInBytes,
			Record: signIn,
			Write: func(ctx context.Context, f coord.Fleet) error {
				_, _, err := f.CreateOAuthSignIn(ctx, fam, signIn)
				return err
			},
			Past: func(ctx context.Context, f coord.Fleet) error {
				past := signIn
				past.Sealed += "a"
				_, _, err := f.CreateOAuthSignIn(ctx, fam, past)
				return err
			}})
	}
	return out
}

// widestGrant is a grant at its widest.
func widestGrant() coord.OAuthGrant {
	g := coord.OAuthGrant{Name: plain(coord.MaxGrantNameBytes),
		Grant: uuid.MustParse("01938a6e-7a3e-7cd1-9b2a-0f1e2d3c4b5b"), Client: plain(16),
		ClientID: escaped(coord.MaxGrantAddressBytes), Issuer: escaped(coord.MaxGrantAddressBytes),
		Resource: escaped(coord.MaxGrantAddressBytes), Redirect: escaped(coord.MaxGrantAddressBytes),
		By:     plain(coord.MaxActorBytes),
		ByKind: iam.ActorOperator, OperatorID: plain(coord.MaxActorBytes), At: widestAt,
		Expiry: &widestAt, Rolls: true, Fixed: true, Failure: escaped(coord.MaxGrantWords), FailedAt: &widestAt}
	for range coord.MaxGrantScopes {
		g.Scopes = append(g.Scopes, escaped(coord.MaxGrantScopeBytes))
	}
	return g
}

// widestSignIn is a sign-in at its widest.
func widestSignIn() coord.OAuthSignIn {
	return coord.OAuthSignIn{ID: uuid.MustParse("01938a6e-7a3e-7cd1-9b2a-0f1e2d3c4b5c"),
		Name: plain(coord.MaxGrantNameBytes), Status: coord.OAuthSignInCompleting,
		Detail: escaped(coord.MaxGrantWords), StartedAt: fleetAt(widestAt).Started(),
		ExpiresAt: fleetAt(widestAt).DeadlineIn(time.Hour),
		Sealed:    plain(coord.MaxOAuthSealedBytes), By: plain(coord.MaxActorBytes), ByKind: iam.ActorOperator,
		OperatorID: plain(coord.MaxActorBytes), Credential: plain(coord.MaxActorBytes)}
}

// widestPositionsCases hold every backend to each positions family's widest
// record: written whole, and with one field past its bound refused before
// anything is stored, so a twin and the KV backend agree on every record the
// register's classes take.
//
// Mutation: drop a field's bound from its record's Validate (a hold's reason,
// a window's participants), and its past case is written.
var widestPositionsCases = []fleetCase{
	{"every positions family's widest record is written, and one past a field's bound is refused", func(h *fleetHarness) {
		for _, w := range WidestPositionsRecords() {
			if err := w.Write(h.ctx, h.f); err != nil {
				h.t.Errorf("%s's widest record, %d bytes as stored = %v, want it written", w.Class, w.Stored(), err)
			}
			if err := w.Past(h.ctx, h.f); err == nil {
				h.t.Errorf("%s's record with a field past its bound was written, want it refused", w.Class)
			}
		}
	}},
}
