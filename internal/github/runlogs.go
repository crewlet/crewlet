package github

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/crewlet/crewlet/internal/httpx"
)

// A workflow run's logs, as a check searches them: GitHub answers
// GET /repos/{owner}/{repo}/actions/runs/{run_id}/logs (Actions, Read-only)
// with a redirect to a zip archive at an address it signs. The archive is
// fetched without the token, through the public-address guard in production,
// since a redirect names a remote party's address (ADR-0072). It is searched
// in memory, and no log text leaves this file: only whether the literal was found.

// The bounds of a log search.
const (
	// maxRunLogArchive bounds a run's log archive, refused past it rather
	// than cut: a search of a part is no answer about the whole.
	maxRunLogArchive = 8 << 20
	// maxRunLogText bounds the text an archive unpacks to. Deflate shrinks a
	// CI log about eightfold, so an archive at its cap fits; a zip bomb, whose
	// ratio runs to a thousand, stops here.
	maxRunLogText = 8 * maxRunLogArchive
	// runLogsTimeout bounds the archive's download: an archive at its cap
	// within a minute needs 1.1 Mbit/s, and the signed address lapses in one.
	runLogsTimeout = time.Minute
	// logScanChunk is how much text one read of an archive's file searches.
	logScanChunk = 64 << 10
)

// ErrLogsTooLarge is a run whose logs are past what a check searches.
var ErrLogsTooLarge = errors.New("github: the run's logs are larger than a check searches")

// runLogs is the zip archive of run's logs in repo, at most
// [maxRunLogArchive] bytes, downloaded through fetch from where GitHub's
// redirect points.
func (r installationReader) runLogs(ctx context.Context, repo string, runID int64, fetch *http.Client) ([]byte, error) {
	run := strconv.FormatInt(runID, 10)
	at, err := r.app.redirect(ctx, r.token, inventoryPath(repo)+"/actions/runs/"+run+"/logs")
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, at.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("github: build the download of run %s's logs: %w", run, unaddressed(err))
	}
	res, err := fetch.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github: download run %s's logs: %w", run, unaddressed(err))
	}
	defer func() { _ = res.Body.Close() }()
	switch {
	case res.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("github: run %s's log archive answered %d", run, res.StatusCode)
	case res.ContentLength > maxRunLogArchive:
		return nil, fmt.Errorf("%w: run %s's archive is %d bytes, past %d", ErrLogsTooLarge, run,
			res.ContentLength, maxRunLogArchive)
	}
	archive, err := io.ReadAll(io.LimitReader(res.Body, maxRunLogArchive+1))
	switch {
	case err != nil:
		return nil, fmt.Errorf("github: download run %s's logs: %w", run, unaddressed(err))
	case len(archive) > maxRunLogArchive:
		return nil, fmt.Errorf("%w: run %s's archive is past %d bytes", ErrLogsTooLarge, run, maxRunLogArchive)
	}
	return archive, nil
}

// redirect is where GitHub's answer to a GET of path redirects, the redirect
// itself not followed.
func (c *AppClient) redirect(ctx context.Context, bearer, path string) (*url.URL, error) {
	req, err := c.request(ctx, bearer, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	// A COPY, so the client keeps following redirects everywhere else.
	hc := *c.http
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github: GET %s: %w", path, err)
	}
	defer func() { _ = res.Body.Close() }()
	switch {
	case res.StatusCode >= http.StatusBadRequest:
		return nil, &APIError{Method: http.MethodGet, Path: path, Status: res.StatusCode,
			Detail: httpx.ReadRefusal(res), RateLimited: rateLimited(res)}
	case res.StatusCode < http.StatusMultipleChoices:
		return nil, fmt.Errorf("github: GET %s answered %d, not a redirect", path, res.StatusCode)
	}
	at, err := res.Location()
	if err != nil {
		return nil, fmt.Errorf("github: GET %s redirected nowhere: %w", path, unaddressed(err))
	}
	return at, nil
}

// unaddressed is err without the address a [url.Error] names, which for a
// log archive carries GitHub's signature.
func unaddressed(err error) error {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		return ue.Err
	}
	return err
}

// logsContain reports whether any file of a log archive holds text, reading
// at most limit bytes of text: past it the search is refused rather than
// answered "not found".
func logsContain(archive []byte, text string, limit int64) (bool, error) {
	if text == "" {
		return false, errors.New("github: a log search needs a literal to find")
	}
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return false, fmt.Errorf("github: the log archive is not a zip: %w", err)
	}
	needle := []byte(text)
	buf := make([]byte, len(needle)-1+logScanChunk)
	left := limit
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return false, fmt.Errorf("github: open a file of the log archive: %w", err)
		}
		// ONE BYTE PAST WHAT IS LEFT, to tell text that ends at the bound
		// from text that runs past it.
		src := &io.LimitedReader{R: rc, N: left + 1}
		found, err := contains(src, needle, buf)
		_ = rc.Close()
		left = src.N - 1
		switch {
		case err != nil:
			return false, fmt.Errorf("github: read a file of the log archive: %w", err)
		case found:
			return true, nil
		case left < 0:
			return false, fmt.Errorf("%w: they unpack past %d bytes", ErrLogsTooLarge, limit)
		}
	}
	return false, nil
}

// contains reports whether r holds needle, read into buf a chunk at a time
// with the last chunk's tail kept, so a match across two reads is found.
func contains(r io.Reader, needle, buf []byte) (bool, error) {
	keep := 0
	for {
		n, err := r.Read(buf[keep:])
		window := buf[:keep+n]
		if bytes.Contains(window, needle) {
			return true, nil
		}
		keep = min(len(needle)-1, len(window))
		copy(buf, window[len(window)-keep:])
		switch {
		case errors.Is(err, io.EOF):
			return false, nil
		case err != nil:
			return false, err
		}
	}
}
