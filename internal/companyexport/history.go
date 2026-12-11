package companyexport

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sync/atomic"
	"time"

	"github.com/crewlet/crewlet/internal/artifactdata"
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
					return values(messages.Messages), seq != 0, nil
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
	Activity(ctx context.Context, q worklet.ActivityQuery, now time.Time) (worklet.ActivityAnswer, error)
	FlowHistory(ctx context.Context, id, cursor string, fresh statelog.Freshness) ([]worklet.FlowEntry, string, error)
}

type workSection struct{ work Work }

// WorkSection is `work/<project>/<key>/`: every live work item as `item.json`
// with its links, and its comments, history and flow records, each newest first,
// as `comments.jsonl`, `history.jsonl` and `flow.jsonl`, read a page at a time.
// An item whose key another claimed first is under its id.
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
			if err := s.item(ctx, id, emit); err != nil {
				return err
			}
		}
		if next == "" {
			return nil
		}
		after = next
	}
}

// item emits one work item's files.
func (s workSection) item(ctx context.Context, id string, emit func(Entry) error) error {
	detail, err := s.work.Task(ctx, id, worklet.DetailWants{Links: true}, read)
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(detail, "", "  ")
	if err != nil {
		return fmt.Errorf("encode item %s: %w", id, err)
	}
	name := detail.Task.Key
	if name == "" || detail.KeyCollision {
		name = detail.Task.ID
	}
	dir, at := detail.Task.Project+"/"+name+"/", detail.Task.UpdatedAt
	comments, history, flow := "", "", ""
	for _, e := range []Entry{text(dir+"item.json", at, raw),
		{Path: dir + "comments.jsonl", Modified: at, Open: lines(func(ctx context.Context) ([]any, bool, error) {
			page, err := s.work.Task(ctx, id, worklet.DetailWants{Comments: true, CommentCursor: comments,
				CommentLimit: worklet.MaxCommentPage}, read)
			if err != nil {
				return nil, false, err
			}
			comments = page.CommentsCursor
			return newestFirst(page.Comments), comments != "", nil
		})},
		{Path: dir + "history.jsonl", Modified: at, Open: lines(func(ctx context.Context) ([]any, bool, error) {
			page, err := s.work.Activity(ctx, worklet.ActivityQuery{Task: id, Cursor: history,
				Limit: worklet.MaxActivityRows, Level: read.Level}, time.Now())
			if err != nil {
				return nil, false, err
			}
			history = page.NextCursor
			return values(page.Records), history != "", nil
		})},
		{Path: dir + "flow.jsonl", Modified: at, Open: lines(func(ctx context.Context) ([]any, bool, error) {
			page, next, err := s.work.FlowHistory(ctx, id, flow, read)
			if err != nil {
				return nil, false, err
			}
			flow = next
			return values(page), flow != "", nil
		})},
	} {
		if err := emit(e); err != nil {
			return err
		}
	}
	return nil
}

// values is a page as [lines] writes it.
func values[T any](page []T) []any {
	out := make([]any, len(page))
	for i := range page {
		out[i] = page[i]
	}
	return out
}

// newestFirst is a thread page, which reads in written order, as [lines]
// writes it after the newer pages before it.
func newestFirst(page []worklet.Comment) []any {
	out := values(page)
	slices.Reverse(out)
	return out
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
// every phase's record whole, newest first, as long as the event logs keep
// them ([store.EventHistory]), read by today's handles. A node that did not
// answer is named in the manifest's `left_out` (the package doc says why the
// payloads are whole).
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
			out := values(page.Rows)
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
	Assets(ctx context.Context, id artifacts.ID) ([]artifactsdomain.Asset, error)
}

type artifactsSection struct {
	artifacts Artifacts
	data      artifactdata.ExportSource
	names     artifactdata.Names
	store     *objstore.Store
}

// ArtifactsSection is `artifacts/<id>/`: every live artifact's head version,
// its files as published, its assets under their ids, each datastore
// collection but a private one as `data/<collection>.csv` (its CSV export, a
// person cell named by names), and `artifact.json` naming it and its assets.
func ArtifactsSection(a Artifacts, data artifactdata.ExportSource, names artifactdata.Names,
	store *objstore.Store) Section {
	return artifactsSection{artifacts: a, data: data, names: names, store: store}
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
			if err := s.artifact(ctx, h, emit); err != nil {
				return err
			}
		}
		if next == "" {
			return nil
		}
		after = next
	}
}

// exportedAsset is an asset as `artifact.json` names it.
type exportedAsset struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

// artifact emits one live artifact's files.
func (s artifactsSection) artifact(ctx context.Context, h artifactsdomain.LiveHead, emit func(Entry) error) error {
	v, err := s.artifacts.Version(ctx, h.ID, h.Head)
	if err != nil {
		return err
	}
	assets, err := s.artifacts.Assets(ctx, h.ID)
	if err != nil {
		return err
	}
	schema, err := s.data.Schema(ctx, h.ID)
	if err != nil {
		return err
	}
	id := h.ID.String()
	named := make([]exportedAsset, len(assets))
	for i, a := range assets {
		named[i] = exportedAsset{ID: a.ID.String(), Name: a.Name, ContentType: a.ContentType, Size: a.Object.Size}
	}
	about, err := json.MarshalIndent(map[string]any{"id": id, "title": h.Title, "version": h.Head,
		"assets": named}, "", "  ")
	if err != nil {
		return err
	}
	entries := []Entry{text(id+"/artifact.json", v.CreatedAt, about)}
	for _, f := range v.Manifest.Files {
		entries = append(entries, s.object(id+"/files/"+f.Path, v.CreatedAt, f.Object))
	}
	for _, a := range assets {
		entries = append(entries, s.object(id+"/assets/"+a.ID.String(), a.AddedAt, a.Object))
	}
	for _, c := range schema {
		if c.Read == artifacts.ReadPrivate {
			continue
		}
		name := c.Name
		entries = append(entries, Entry{Path: id + "/data/" + name + ".csv", Modified: v.CreatedAt,
			Open: func(ctx context.Context) (io.ReadCloser, error) {
				pr, pw := io.Pipe()
				go func() {
					pw.CloseWithError(artifactdata.Export(ctx, s.data, h.ID, datastoreReading, name, s.names, pw))
				}()
				return pr, nil
			}})
	}
	for _, e := range entries {
		if err := emit(e); err != nil {
			return err
		}
	}
	return nil
}

// datastoreReading reads every row of a collection but a private one, which
// is each writer's alone: an editor's reading, naming nobody's own rows.
var datastoreReading = artifactdata.Reading{Role: artifacts.RoleEditor, Fresh: read}

// object is an entry holding an object's bytes.
func (s artifactsSection) object(path string, modified time.Time, o objstore.Object) Entry {
	return Entry{Path: path, Modified: modified,
		Open: func(ctx context.Context) (io.ReadCloser, error) { return s.store.Open(ctx, o) }}
}
