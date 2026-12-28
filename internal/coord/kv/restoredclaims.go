package kv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/coord"
)

// LogReach is how far a restored log goes, asked of a claim to everything up to a place on it: that place where the log
// holds it, else the log's end. It answers a place on a log it doesn't know as it is.
type LogReach func(coord.Position) coord.Position

// HoldToLogs brings back each claim of a restored coordination store to everything up to a place that its log ends
// before: the wake feeds' marks, the backup points and the people's read cursors, chat being the log of the last.
// Copied after the logs, they would count records that are written after the restore. IT ANSWERS HOW MANY IT CHANGED.
// No node may be running: every other write only raises these.
//
// A claim that doesn't decode stays as it is, since each of its readers raises it, and so does one that another key than its
// own holds.
func (f *FleetStore) HoldToLogs(ctx context.Context, reach LogReach, chat func(cursor int64) int64) (int, error) {
	var marks []coord.FeedMark
	err := f.eachPositionKey(ctx, coord.FeedMarkClass, "the restored feed marks",
		func(key string, value []byte, _ coord.Stored[coord.InPositions]) error {
			var mark coord.FeedMark
			if unread := json.Unmarshal(value, &mark); unread != nil {
				return nil //nolint:nilerr // its readers raise it
			}
			at := coord.Position{Stream: mark.Stream, Generation: mark.Generation, Seq: mark.Floor}
			if held := reach(at); held != at && key == coord.FeedMarkKey(mark.Stream, mark.Group) {
				mark.Generation, mark.Floor = held.Generation, held.Seq
				marks = append(marks, mark)
			}
			return nil
		})
	if err != nil {
		return 0, err
	}
	var points []coord.BackupPoint
	err = f.eachPositionKey(ctx, coord.BackupPointClass, "the restored backup points",
		func(key string, value []byte, _ coord.Stored[coord.InPositions]) error {
			var point coord.BackupPoint
			if unread := json.Unmarshal(value, &point); unread != nil {
				return nil //nolint:nilerr // its readers raise it
			}
			moved := false
			for name, at := range point.Streams {
				held := reach(at)
				moved = moved || held != at
				point.Streams[name] = held
			}
			if moved && key == coord.BackupPointKey(point) {
				points = append(points, point)
			}
			return nil
		})
	if err != nil {
		return 0, err
	}
	done := 0
	for _, mark := range marks {
		key := coord.FeedMarkKey(mark.Stream, mark.Group)
		var body []byte
		body, err = json.Marshal(mark)
		switch {
		case err != nil:
		case mark.Floor == 0:
			err = f.positions.Purge(ctx, key) // it says nothing any more
		default:
			_, err = f.positions.Put(ctx, key, body)
		}
		if err != nil {
			return done, unavailable("hold "+key+" to its restored log", err)
		}
		done++
	}
	for _, point := range points {
		key := coord.BackupPointKey(point)
		var body []byte
		body, err = json.Marshal(point)
		if err == nil {
			_, err = f.positions.Put(ctx, key, body)
		}
		if err != nil {
			return done, unavailable("hold "+key+" to its restored log", err)
		}
		done++
	}
	people, err := f.holdChatReads(ctx, chat)
	return done + people, err
}

// holdChatReads is [FleetStore.HoldToLogs] for the read cursors.
func (f *FleetStore) holdChatReads(ctx context.Context, chat func(int64) int64) (int, error) {
	changed := map[string]coord.ChatReadState{} // by handle
	err := f.eachUnder(ctx, f.chatReads, coord.DocumentFilter(coord.ChatReadClass), "the restored chat read state",
		func(entry jetstream.KeyValueEntry) error {
			handle, ok := chatReadHandle(entry.Key())
			if !ok {
				return nil
			}
			state, err := decodeChatRead(handle, entry)
			if err != nil {
				return nil //nolint:nilerr // its readers raise it
			}
			moved := false
			for _, cursors := range []map[string]int64{state.Cursors, state.ThreadCursors} {
				for id, at := range cursors {
					if held := chat(at); held != at {
						cursors[id], moved = held, true
					}
				}
			}
			if moved {
				changed[handle] = state
			}
			return nil
		})
	if err != nil {
		return 0, err
	}
	done := 0
	for handle, state := range changed {
		raw, err := coord.EncodeChatRead(handle, state)
		if err != nil {
			return done, err
		}
		what := fmt.Sprintf("hold the chat read state for %s to the restored log", handle)
		_, written, err := f.putChatReadAt(ctx, what, coord.ChatReadKey(handle), raw, state.Revision)
		if err == nil && !written {
			err = errors.New("coord: " + what + ": somebody wrote it meanwhile, and no node may run during a restore")
		}
		if err != nil {
			return done, err
		}
		done++
	}
	return done, nil
}
