package companyexport

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync/atomic"

	"github.com/crewlet/crewlet/internal/artifacts"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/eventfan"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/worklet"
)

// gapped is a section that may hold less than it was asked for, and says so
// in the manifest once its entries are written.
type gapped interface {
	Gaps() []LeftOut
}

// lines is an entry's content written as JSON lines, one page at a time:
// page answers the next page's values, and false once none are left. Built as
// it is read, so a long room or a long history is never held whole.
func lines(page func(ctx context.Context) ([]any, bool, error)) func(ctx context.Context) (io.ReadCloser, error) {
	return func(ctx context.Context) (io.ReadCloser, error) {
		pr, pw := io.Pipe()
		go func() {
			enc := json.NewEncoder(pw)
			for {
				values, more, err := page(ctx)
				if err != nil {
					pw.CloseWithError(err)
					return
				}
				for _, v := range values {
					if err := enc.Encode(v); err != nil {
						pw.CloseWithError(err)
						return
					}
				}
				if !more {
					_ = pw.Close()
					return
				}
			}
		}()
		return pr, nil
	}
}

// Chat is the rooms every seat may read, as the chat domain answers them.
type Chat interface {
	SharedRooms(ctx context.Context, after string, fresh statelog.Freshness) (chatlet.SharedRoomsPage, error)
	SharedRoomMessages(ctx context.Context, roomID string, after int64,
		fresh statelog.Freshness) (chatlet.SharedMessagesPage, error)
}

type chatSection struct {
	chat Chat
	// unreadable counts the rooms and messages a newer build wrote, left out.
	unreadable atomic.Int64
}

// ChatSection is `chat/<room>/`: each room every seat of the company may read
// (public and unit rooms, by the chat domain's one rule), as `room.json` and
// its messages, oldest first, as `messages.jsonl`. Private rooms, groups and
// direct conversations are never read. A room or message a newer build wrote
// is left out, and the manifest's `left_out` counts them.
func ChatSection(c Chat) Section { return &chatSection{chat: c} }

func (*chatSection) Name() string { return "chat" }

func (s *chatSection) Gaps() []LeftOut {
	n := s.unreadable.Load()
	if n == 0 {
		return nil
	}
	return []LeftOut{{What: fmt.Sprintf("%d chat rooms or messages", n),
		Why: "A newer build of the engine wrote them, and the node that built the archive cannot read them."}}
}

func (s *chatSection) Entries(ctx context.Context, emit func(Entry) error) error {
	after := ""
	for {
		page, err := s.chat.SharedRooms(ctx, after, read)
		if err != nil {
			return err
		}
		s.unreadable.Add(int64(page.Unreadable))
		for _, room := range page.Rooms {
			raw, err := json.MarshalIndent(room, "", "  ")
			if err != nil {
				return fmt.Errorf("encode room %s: %w", room.ID, err)
			}
			if err = emit(text(room.ID+"/room.json", room.CreatedAt, raw)); err != nil {
				return err
			}
			id := room.ID
			var seq int64
			err = emit(Entry{Path: id + "/messages.jsonl", Modified: room.CreatedAt,
				Open: lines(func(ctx context.Context) ([]any, bool, error) {
					messages, readErr := s.chat.SharedRoomMessages(ctx, id, seq, read)
					if readErr != nil {
						return nil, false, readErr
					}
					s.unreadable.Add(int64(messages.Unreadable))
					seq = messages.Next
					out := make([]any, len(messages.Messages))
					for i := range messages.Messages {
						out[i] = messages.Messages[i]
					}
					return out, seq != 0, nil
				})})
			if err != nil {
				return err
			}
		}
		if page.Next == "" {
			return nil
		}
		after = page.Next
	}
}

// Work is the company's work items, as the tracker reads them.
type Work interface {
	EveryTaskID(ctx context.Context, after string, fresh statelog.Freshness) ([]string, string, error)
	Task(ctx context.Context, idOrKey string, want worklet.DetailWants, fresh statelog.Freshness) (worklet.TaskDetail, error)
}

type workSection struct{ work Work }

// WorkSection is `work/<project>/<key>.json`: every live work item with its
// comments and its history.
func WorkSection(w Work) Section { return workSection{work: w} }

func (workSection) Name() string { return "work" }

func (s workSection) Entries(ctx context.Context, emit func(Entry) error) error {
	after := ""
	for {
		ids, next, err := s.work.EveryTaskID(ctx, after, read)
		if err != nil {
			return err
		}
		for _, id := range ids {
			detail, err := s.work.Task(ctx, id, worklet.DetailWants{Comments: true, History: true}, read)
			if err != nil {
				return err
			}
			raw, err := json.MarshalIndent(detail, "", "  ")
			if err != nil {
				return fmt.Errorf("encode item %s: %w", id, err)
			}
			name := detail.Task.Project + "/" + detail.Task.Key + ".json"
			if err := emit(text(name, detail.Task.UpdatedAt, raw)); err != nil {
				return err
			}
		}
		if next == "" {
			return nil
		}
		after = next
	}
}

// History is each seat's turns, as the fleet's event logs answer them.
type History interface {
	SeatPhases(ctx context.Context, agentID string, before *store.Cursor) (eventfan.Listing, eventfan.Coverage, error)
}

type historySection struct {
	history History
	company *config.Company
	gaps    []LeftOut
}

// HistorySection is `history/<handle>/turns.jsonl`: each agent seat's turns,
// every phase's record, newest first, as long as the event logs keep them (30
// days). A node that did not answer is named in the manifest's `left_out`.
func HistorySection(h History, company *config.Company) Section {
	return &historySection{history: h, company: company}
}

func (*historySection) Name() string { return "history" }

func (s *historySection) Gaps() []LeftOut { return s.gaps }

func (s *historySection) Entries(ctx context.Context, emit func(Entry) error) error {
	for role := range s.company.EachRole() {
		if role.Kind == org.KindHuman {
			continue
		}
		handle := role.Handle
		if handle == "" {
			handle = org.Slugify(role.Name)
		}
		agentID, ok := org.DeriveAgentID(s.company.Name, handle)
		if !ok {
			continue
		}
		var before *store.Cursor
		err := emit(Entry{Path: handle + "/turns.jsonl", Open: lines(func(ctx context.Context) ([]any, bool, error) {
			page, coverage, err := s.history.SeatPhases(ctx, agentID.String(), before)
			if err != nil {
				return nil, false, err
			}
			if !coverage.Complete {
				s.gaps = append(s.gaps, LeftOut{What: "part of " + handle + "'s history",
					Why: "A node holding some of its turns did not answer while the archive was built."})
			}
			out := make([]any, len(page.Rows))
			for i := range page.Rows {
				out[i] = page.Rows[i]
			}
			if len(page.Rows) == 0 || !page.More {
				return out, false, nil
			}
			last := page.Rows[len(page.Rows)-1]
			before = &store.Cursor{Time: last.Time, ID: last.ID}
			return out, true, nil
		})})
		if err != nil {
			return err
		}
	}
	return nil
}

// Artifacts is the company's artifacts, as the artifacts domain reads them.
type Artifacts interface {
	LiveHeads(ctx context.Context, after string, fresh statelog.Freshness) ([]artifactsdomain.LiveHead, string, error)
	Version(ctx context.Context, id artifacts.ID, number int) (artifactsdomain.Version, error)
}

type artifactsSection struct {
	artifacts Artifacts
	store     *objstore.Store
}

// ArtifactsSection is `artifacts/<id>/`: every live artifact's head version,
// its files as published and `artifact.json` naming it.
func ArtifactsSection(a Artifacts, store *objstore.Store) Section {
	return artifactsSection{artifacts: a, store: store}
}

func (artifactsSection) Name() string { return "artifacts" }

func (s artifactsSection) Entries(ctx context.Context, emit func(Entry) error) error {
	after := ""
	for {
		heads, next, err := s.artifacts.LiveHeads(ctx, after, read)
		if err != nil {
			return err
		}
		for _, h := range heads {
			v, err := s.artifacts.Version(ctx, h.ID, h.Head)
			if err != nil {
				return err
			}
			id := h.ID.String()
			about, err := json.MarshalIndent(map[string]any{"id": id, "title": h.Title, "version": h.Head}, "", "  ")
			if err != nil {
				return err
			}
			if err := emit(text(id+"/artifact.json", v.CreatedAt, about)); err != nil {
				return err
			}
			for _, f := range v.Manifest.Files {
				object := f.Object
				err := emit(Entry{Path: id + "/files/" + f.Path, Modified: v.CreatedAt,
					Open: func(ctx context.Context) (io.ReadCloser, error) { return s.store.Open(ctx, object) }})
				if err != nil {
					return err
				}
			}
		}
		if next == "" {
			return nil
		}
		after = next
	}
}
