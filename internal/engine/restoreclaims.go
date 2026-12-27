package engine

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/kv"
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
	openCtx, cancel := context.WithTimeout(ctx, jsprovision.Clustered(clusteredStream(b)).SequenceBudget())
	defer cancel()
	fleet, err := kv.OpenFleet(openCtx, broker.JetStream(), coordinationStoresOf(b).fleet)
	if err != nil {
		return 0, fmt.Errorf("engine: open the restored fleet store: %w", err)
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
	var ask []natsjs.StreamInfoOpt
	opener, keeps := entry.Generation.GenerationSubject(1)
	if keeps {
		ask = append(ask, natsjs.WithSubjectFilter(topics.LogSubject(spec.SubjectPrefix, opener.Kind, ">")))
	}
	info, err := jsprovision.ReadWith(ctx, timing, func(ctx context.Context) (*natsjs.StreamInfo, error) {
		stream, err := broker.JetStream().Stream(ctx, spec.Name)
		if err != nil {
			return nil, err
		}
		return stream.Info(ctx, ask...)
	}, nil)
	if err != nil {
		return end, err
	}
	end.Seq = info.State.LastSeq
	for subject := range info.State.Subjects {
		n, err := strconv.ParseUint(subject[strings.LastIndex(subject, ".")+1:], 10, 32)
		if err != nil {
			return end, fmt.Errorf("the generation record %s names no generation: %w", subject, err)
		}
		end.Generation = max(end.Generation, uint32(n))
	}
	return end, nil
}
