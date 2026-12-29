package jsapi

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/crewlet/crewlet/internal/jsprovision"
)

// ONLY THE LEADER'S ANSWER SAYS ANYTHING OF WHAT THE LEADER SENT. Asked behind a message
// read across a link, while a group elects, the other members refuse the question or
// answer it from their own copies: neither leaves the leader's queue, so neither tells
// whether the message is on its way. Both are waited out, as in any small read.
//
// Mutation: take any answer ([behind.Ask]), and the message is asked for again
// while the election runs.
func TestOnlyTheLeadersAnswerPresumesARequestLost(t *testing.T) {
	t.Parallel()
	reply := func(v any) *nats.Msg {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return &nats.Msg{Data: data}
	}
	info := server.ApiResponse{Type: server.JSApiStreamInfoResponseType}
	stating := func(leader string) *nats.Msg {
		return reply(server.JSApiStreamInfoResponse{ApiResponse: info,
			StreamInfo: &server.StreamInfo{Config: server.StreamConfig{Storage: server.FileStorage},
				Cluster: &server.ClusterInfo{Leader: leader}}})
	}
	refusal := info
	refusal.Error = server.NewJSClusterNotAvailError()
	message := reply(server.JSApiMsgGetResponse{
		ApiResponse: server.ApiResponse{Type: server.JSApiMsgGetResponseType},
		Message:     &server.StoredMsg{Subject: "log.a", Sequence: 1, Data: []byte("record")}})
	for name, other := range map[string]*nats.Msg{
		"a member refuses":              reply(server.JSApiStreamInfoResponse{ApiResponse: refusal}),
		"a member names no leader":      stating(""),
		"the meta leader knows no such": reply(server.JSApiStreamInfoResponse{ApiResponse: server.ApiResponse{Type: info.Type, Error: server.NewJSStreamNotFoundError()}}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				const elected = 20 * time.Second
				start := time.Now()
				var asked atomic.Int32
				var again time.Duration
				l := (&Leader{stream: "LOG", msgGet: "get", info: "info", timeout: time.Minute, paged: new(atomic.Int64), proof: new(Proof),
					conn: requests(func(ctx context.Context, subject string) (*nats.Msg, error) {
						if subject == "info" {
							if time.Since(start) < elected {
								return other, nil
							}
							return stating("LEADER"), nil
						}
						if asked.Add(1) > 1 {
							again = time.Since(start)
							return message, nil
						}
						<-ctx.Done()
						return nil, ctx.Err()
					})}).Carrying(1<<20, 30*time.Second)
				msg, err := l.At(t.Context(), "log.a", 1)
				if errored := name == "the meta leader knows no such"; errored {
					// An answer about no stream is none about the reply: the read waits
					// its term out.
					if again < l.Term() {
						t.Errorf("asked again after %v, inside its term of %v", again, l.Term())
					}
					return
				}
				if err != nil || string(msg.Data) != "record" {
					t.Fatalf("the read answered (%q, %v), want the record", msg.Data, err)
				}
				if again < elected || again > elected+2*(jsprovision.ReadTerm+jsprovision.ReAsk)+4*time.Second {
					t.Errorf("the record was asked for again after %v, want within seconds of the leader "+
						"answering at %v", again, elected)
				}
			})
		})
	}
}
