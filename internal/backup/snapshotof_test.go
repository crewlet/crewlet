package backup_test

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"testing"

	"github.com/klauspost/compress/s2"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats-server/v2/server/archive"
)

// snapshotOf is a snapshot as nats-server writes one, with the consumers readers and one message of so many bytes that don't compress.
func snapshotOf(t *testing.T, size int, readers map[string]server.SnapshotConsumerState) []byte {
	t.Helper()
	var snapshot bytes.Buffer
	compressed := s2.NewWriter(&snapshot)
	entries := archive.NewWriter(compressed)
	write := func(header archive.Header, content []byte) {
		t.Helper()
		header.PayloadSize = int64(len(content))
		if err := entries.WriteHeader(&header); err != nil {
			t.Fatal(err)
		}
		if _, err := entries.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	encoded := func(what any) []byte {
		t.Helper()
		content, err := json.Marshal(what)
		if err != nil {
			t.Fatal(err)
		}
		return content
	}
	write(archive.Header{Name: "state.json"}, encoded(server.StreamState{Msgs: 1, FirstSeq: 1, LastSeq: 1, Consumers: len(readers)}))
	for name, is := range readers {
		write(archive.Header{Name: "consumers/" + name}, encoded(is))
	}
	message := make([]byte, size)
	random := rand.NewChaCha8([32]byte{})
	_, _ = random.Read(message)
	write(archive.Header{Name: "subject", Sequence: 1}, message)
	write(archive.Header{}, nil)
	for _, done := range []func() error{entries.Close, compressed.Close} {
		if err := done(); err != nil {
			t.Fatal(err)
		}
	}
	return snapshot.Bytes()
}
