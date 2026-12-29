package jsapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// WHAT A STREAM'S LEADER REMOVES, ASKED AS ITS READS ARE. A member that wrongly knows no leader
// refuses a removal the leader is making, so a caller that took its word was told of a failure
// about messages that had gone (crewlet/crewlet#4008). A repeat removes nothing more, so both are
// asked again with the requests before still out, as a read is.

// Delete removes the message at seq, or finds the leader holding none there: a removal asked for
// twice, or made by a peer, is done. The leader commits it as it does a write, so it waits as long
// as a read of l's does.
func (l *Leader) Delete(ctx context.Context, seq uint64) error {
	req, err := json.Marshal(server.JSApiMsgDeleteRequest{Seq: seq, NoErase: true})
	if err != nil {
		return fmt.Errorf("jsapi: encode the removal: %w", err)
	}
	_, err = ask(ctx, l.conn, l.remove, req, jsprovision.Clustered(false).Timing(), l.timeout, func(reply *nats.Msg) (struct{}, error) {
		var resp server.JSApiMsgDeleteResponse
		if badErr := json.Unmarshal(reply.Data, &resp); badErr != nil {
			return struct{}{}, fmt.Errorf("decode the answer: %w", badErr)
		}
		if goneAlready(resp.Error) {
			return struct{}{}, nil
		}
		return struct{}{}, removed(resp.Error, resp.Success)
	})
	if err != nil {
		return fmt.Errorf("jsapi: remove %d from %s: %w", seq, l.stream, err)
	}
	return nil
}

// Purge removes every message on filter below the sequence before, or every one there where before
// is zero, and says how many the leader's answer counted: none for what an earlier request of this
// call removed, where only the later one's answer came. It is a metadata write, asked at t's terms
// and within ctx's deadline or t's budget, whichever is sooner.
func (l *Leader) Purge(ctx context.Context, t jsprovision.Timing, filter string, before uint64) (uint64, error) {
	req, err := json.Marshal(server.JSApiStreamPurgeRequest{Subject: filter, Sequence: before})
	if err != nil {
		return 0, fmt.Errorf("jsapi: encode the purge: %w", err)
	}
	purged, err := ask(ctx, l.conn, l.purge, req, t.Repeatable(), t.Budget, func(reply *nats.Msg) (uint64, error) {
		var resp server.JSApiStreamPurgeResponse
		if badErr := json.Unmarshal(reply.Data, &resp); badErr != nil {
			return 0, fmt.Errorf("decode the answer: %w", badErr)
		}
		return resp.Purged, removed(resp.Error, resp.Success)
	})
	if err != nil {
		return 0, fmt.Errorf("jsapi: purge %s: %w", l.stream, err)
	}
	return purged, nil
}

// goneAlready reports the leader's refusal to remove a message it holds no more, which it words in
// two ways: by a code of its own, or, where the message's whole file has gone, by its store's error
// in the general one's description (nats-server v2.15.4, isMsgAlreadyDeletedErr).
func goneAlready(refusal *server.ApiError) bool {
	return refusal != nil && (server.IsNatsErr(refusal, server.JSSequenceNotFoundErrF) ||
		server.IsNatsErr(refusal, server.JSStreamMsgDeleteFailedF) &&
			strings.Contains(refusal.Description, server.ErrStoreMsgNotFound.Error()))
}

// removed is why the leader's answer to a removal says none was made, nil where it says one was.
func removed(refusal *server.ApiError, done bool) error {
	switch {
	case refusal != nil:
		return ClientError(refusal)
	case !done:
		return errors.New("the leader answered with neither success nor an error")
	}
	return nil
}
