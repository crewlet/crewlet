package httpx

import (
	"encoding/pem"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A FILE OF AUTHORITIES IS A REGULAR ONE WITHIN ITS BOUND: a pipe or a device
// named by mistake adds none, as a missing file does, and never holds the call
// or fills the memory.
//
// Mutation: read the file with os.ReadFile, and the pipe is waited on for ever.
func TestAFileOfAuthoritiesIsARegularOneWithinItsBound(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(nil)
	t.Cleanup(server.Close)
	authority := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	sized := func(size int) string {
		at := filepath.Join(t.TempDir(), "ca.pem")
		if err := os.WriteFile(at, append(authority, strings.Repeat("\n", size-len(authority))...), 0o600); err != nil {
			t.Fatal(err)
		}
		return at
	}
	pipe := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		file string
		adds bool
	}{
		"a pipe nobody writes":   {pipe, false},
		"a device without end":   {"/dev/zero", false},
		"a missing file":         {pipe + "-none", false},
		"a file at the bound":    {sized(maxCertificates), true},
		"a file past the bound":  {sized(maxCertificates + 1), false},
		"a file of its own size": {sized(len(authority)), true},
	} {
		if roots := RootsIn(map[string]string{"SSL_CERT_FILE": tc.file}); (roots != nil) != tc.adds {
			t.Errorf("%s adds authorities: %t, want %t", name, roots != nil, tc.adds)
		}
	}
}
