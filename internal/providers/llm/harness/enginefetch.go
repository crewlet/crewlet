package harness

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/webgate"
	"github.com/crewlet/crewlet/internal/research"
	"github.com/crewlet/crewlet/internal/tools/argval"
)

// fetchTool is the engine's web fetch, offered on the crewlet server to a run
// whose harness's own is off ([harnessprofile.FetchEngine]).
const fetchTool = "fetch_web_page"

// pageReader reads one part of a public page.
type pageReader interface {
	Read(ctx context.Context, address string, from int) (research.Page, error)
}

// notRead is what a call is answered for an address the engine's fetch does not
// read, on the public internet or not.
const notRead = "Crewlet refused this address: it reads public pages over https on port 443 alone, " +
	"and follows no redirect to anything else. Another try is refused too."

// publicPages is the process's reader: a page is anybody's, so its cache is every
// seat's.
var publicPages = sync.OnceValue(newPageReader)

// newPageReader is a reader of public pages with a cache of its own.
func newPageReader() pageReader {
	return research.New(httpx.GuardedOffHost(research.Timeout), time.Now)
}

// ownTools is the backend's tools for a run with tools
// ([llm.ServeOptions.Own]): the engine's web fetch, where the profile says it
// stands in for the harness's.
func (p *Provider) ownTools(ctx context.Context) []llm.BackendTool {
	if !p.profile.FetchesThroughEngine() {
		return nil
	}
	pages := p.pages
	if pages == nil {
		pages = publicPages()
	}
	return []llm.BackendTool{p.fetchPages(ctx, pages)}
}

// fetchPages is the engine's web fetch over pages, for a call made under ctx.
func (p *Provider) fetchPages(ctx context.Context, pages pageReader) llm.BackendTool {
	return llm.BackendTool{
		Def: llm.ToolDef{
			Name: fetchTool,
			Description: "Fetch one page of the public internet and read it as text, a part at a time. " +
				"It reaches nothing on the engine's own machine or network.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"url":  map[string]any{"type": "string", "description": "The page's whole address."},
					"from": map[string]any{"type": "integer", "description": "Where to read on from: the number the part before ended with. Leave it out to read from the start."},
				},
				"required": []any{"url"}, "additionalProperties": false,
			},
		},
		Run: func(call context.Context, b provenance.Boundary, args map[string]any) (string, error) {
			out, cause := readPage(call, pages, b, args)
			if cause == nil {
				return out, nil
			}
			var refusal string
			switch {
			case errors.Is(cause, httpx.ErrNotPublic):
				refusal = webgate.Refusal
			case errors.Is(cause, research.ErrNotPublic):
				refusal = notRead
			default:
				return fetchTool + " failed: " + cause.Error(), cause
			}
			// THE HOST AND PORT ALONE, as the proxy logs a refusal, and no reason
			// beside it: the error's quotes the address whole.
			address := ""
			if u, parsed := url.Parse(overTLS(asText(args["url"]))); parsed == nil {
				address = webgate.AddressOf(u)
			}
			log.WarnContext(ctx, "harness_web_refused", "provider", p.key, "agent", p.harness,
				"seat", llm.SeatOf(ctx), "address", address)
			return refusal, cause
		},
	}
}

// readPage answers one call: the part of the page asked for, fenced as words
// from outside, and where the next begins. Its error carries the call's class.
func readPage(ctx context.Context, pages pageReader, b provenance.Boundary, args map[string]any) (string, error) {
	address := overTLS(asText(args["url"]))
	if address == "" {
		return "", mcp.Classify(mcp.RefusalInvalid, errors.New("url is empty: give the page's whole address"))
	}
	from := 0
	if given := args["from"]; given != nil {
		var whole bool
		if from, whole = argval.Whole(given); !whole || from < 0 {
			return "", mcp.Classify(mcp.RefusalInvalid,
				errors.New("from is not a whole number from 0: give the one the part before ended with"))
		}
	}
	page, err := pages.Read(ctx, address, from)
	switch {
	case errors.Is(err, httpx.ErrNotPublic), errors.Is(err, research.ErrNotPublic), errors.Is(err, research.ErrNotPage):
		// The address is wrong, as Ask Crewlet's page read says of the same.
		return "", mcp.Classify(mcp.RefusalInvalid, err)
	case err != nil:
		return "", mcp.Classify(mcp.RefusalUnavailable, err)
	}
	text := page.Text
	if page.Title != "" && page.From == 0 {
		text = page.Title + "\n\n" + text
	}
	out := provenance.Fence(b, provenance.SourceWebPage, provenance.TrustExternal, nil, text)
	if page.Next > 0 {
		out += fmt.Sprintf("\nThis is up to byte %d of %d. Read on with from: %d.", page.Next, page.Length, page.Next)
	}
	return out, nil
}

// overTLS is address with http upgraded to https, as a harness's own fetch asks
// for one.
func overTLS(address string) string {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || u.Scheme != "http" {
		return strings.TrimSpace(address)
	}
	u.Scheme = "https"
	if u.Port() == "80" {
		u.Host = strings.TrimSuffix(u.Host, ":80")
	}
	return u.String()
}

// asText is an argument that is a string, "" for any other.
func asText(value any) string {
	text, _ := value.(string)
	return text
}
