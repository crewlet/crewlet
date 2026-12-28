package engine

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/jsapi"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/statelog"
)

// restoredEnds is where each restored log ends, by its stream.
type restoredEnds struct {
	ends map[string]statelog.Position
	// ours says that this restore brought the logs back. A cluster's own restore can hold a later generation
	// than its records still show, so there a claim's generation stands.
	ours bool
}

// reach is what is left of a claim to everything up to at ([kv.LogReach]). BY GENERATION FIRST: one from a reanchor that
// the log doesn't know would outlast any number.
func (r restoredEnds) reach(at statelog.Position) statelog.Position {
	end, known := r.ends[at.Stream]
	if !known || at.Generation < end.Generation {
		return at
	}
	if r.ours {
		at.Generation = end.Generation
	}
	at.Seq = min(at.Seq, end.Seq)
	return at
}

// holdToLogs brings back what the restored coordination store says of more than its logs hold
// ([kv.FleetStore.HoldToLogs]), and answers how many records it changed. ON EVERY RESTORE: a cluster's own copies the
// logs and the store one after another too, and on a log that nobody restored nothing stands past the end.
func holdToLogs(ctx context.Context, b *config.Bootstrap, broker *jetstream.Coordination, m backup.Manifest) (int, error) {
	timing := jsprovision.Clustered(clusteredStream(b)).Timing()
	fleet, err := openRestoredFleet(ctx, b, broker)
	if err != nil {
		return 0, err
	}
	restored := restoredEnds{ends: map[string]statelog.Position{}, ours: len(m.Streams) > 0}
	for _, entry := range register() {
		stream := entry.Domain.Stream().Name
		if _, placed := m.Domains[stream]; !placed {
			continue
		}
		if restored.ends[stream], err = restoredEnd(ctx, broker, timing, entry, m.Domains[stream].Generation); err != nil {
			return 0, fmt.Errorf("engine: read where the restored log %s ends: %w", stream, err)
		}
	}
	chat := chatlet.Domain{}.Stream().Name
	changed, err := fleet.HoldToLogs(ctx, func(at coord.Position) coord.Position {
		held := restored.reach(statelog.Position{Stream: at.Stream, Generation: at.Generation, Seq: at.Seq})
		return coord.Position{Stream: held.Stream, Generation: held.Generation, Seq: held.Seq}
	}, func(cursor int64) int64 { return restored.reach(statelog.Unpack(chat, cursor)).Packed() })
	if err != nil {
		return changed, fmt.Errorf("engine: hold the restored coordination store to its logs: %w", err)
	}
	return changed, nil
}

// restoredEnd is where entry's log ends, in the newest generation that a record on it opened or, with none above it, in
// gen, the backup's: its database was copied before the log, and a reanchor can lie between.
func restoredEnd(ctx context.Context, broker *jetstream.Coordination, timing jsprovision.Timing, entry registration,
	gen uint32) (statelog.Position, error) {

	spec := entry.Domain.Stream()
	end := statelog.Position{Stream: spec.Name, Generation: gen}
	leader, err := jsapi.NewLeader(broker.JetStream(), spec.Name)
	if err != nil {
		return end, err
	}
	ctx, cancel := timing.Ceiling(ctx, timing.Lookup)
	defer cancel()
	opener, keeps := entry.Generation.GenerationSubject(1)
	if !keeps {
		info, infoErr := leader.Info(ctx)
		if infoErr != nil {
			return end, infoErr
		}
		end.Seq = info.State.LastSeq
		return end, nil
	}
	opened := end.Generation
	last, err := leader.SubjectsSince(ctx, topics.LogSubject(spec.SubjectPrefix, opener.Kind, ">"),
		func(page map[string]uint64) error {
			for subject := range page {
				n, numErr := strconv.ParseUint(subject[strings.LastIndex(subject, ".")+1:], 10, 32)
				if numErr != nil {
					return fmt.Errorf("the generation record %s names no generation: %w", subject, numErr)
				}
				opened = max(opened, uint32(n))
			}
			return nil
		})
	if err != nil {
		return end, err
	}
	end.Seq, end.Generation = last, opened
	return end, nil
}
