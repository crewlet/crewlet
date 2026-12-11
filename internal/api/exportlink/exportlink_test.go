package exportlink_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/exportlink"
	"github.com/crewlet/crewlet/internal/companyexport"
	"github.com/crewlet/crewlet/internal/coord"
)

// cutShort is an archive whose store fails part way through.
type cutShort struct{ left int }

func (c *cutShort) Read(p []byte) (int, error) {
	if c.left == 0 {
		return 0, errors.New("the part is not in the store")
	}
	n := min(len(p), c.left)
	c.left -= n
	return n, nil
}

func (*cutShort) Close() error { return nil }

// exports opens one archive of size bytes whose body is body.
type exports struct {
	size int64
	body io.ReadCloser
}

func (exports) Admit(context.Context, uuid.UUID, string) (coord.CompanyExport, error) {
	return coord.CompanyExport{}, nil
}

func (x exports) Open(context.Context, uuid.UUID, string) (companyexport.Download, error) {
	return companyexport.Download{Name: "export.zip", Size: x.size, Body: x.body}, nil
}

// AN ARCHIVE CUT SHORT ABORTS ITS RESPONSE: the status and Content-Length are
// sent, so a body that ends early must never end as if whole, which a browser
// would save as the archive.
//
// Mutation: copy the body and log the failure, and the response ends cleanly.
func TestAnArchiveCutShortAbortsItsResponse(t *testing.T) {
	t.Parallel()
	const size = 3 << 20
	mux := http.NewServeMux()
	exportlink.Service{Exports: exports{size: size, body: &cutShort{left: 1 << 20}}}.Mount(mux)
	req := httptest.NewRequest(http.MethodPost, "/export/"+uuid.NewString(),
		strings.NewReader(url.Values{"secret": {"s3cret"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	aborted := func() (raised any) {
		defer func() { raised = recover() }()
		mux.ServeHTTP(rec, req)
		return nil
	}()
	if err, _ := aborted.(error); !errors.Is(err, http.ErrAbortHandler) {
		t.Fatalf("an archive cut short ended with %v; want the response aborted", aborted)
	}
	if rec.Header().Get("Content-Length") != strconv.Itoa(size) || rec.Body.Len() >= size {
		t.Errorf("the response declared %s bytes and carried %d; want fewer than declared",
			rec.Header().Get("Content-Length"), rec.Body.Len())
	}
}
