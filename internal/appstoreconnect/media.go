package appstoreconnect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/growth"
)

// media is how a read's answer is read, by the media type its shape gives
// (package doc, "Scope").
type media int

const (
	// mediaJSONAPI is a JSON:API document, cut to the seat's apps.
	mediaJSONAPI media = iota
	// mediaJSON is Apple's own JSON (metrics, diagnostic logs).
	mediaJSON
	// mediaReport is a team's gzip tab-separated report.
	mediaReport
	// mediaText is text, such as one-time offer codes' CSV.
	mediaText
)

// mediaOf is how an answer of media type accept is read; false for a type the
// engine does not read.
func mediaOf(accept string) (media, bool) {
	switch {
	case accept == "" || accept == "application/json":
		return mediaJSONAPI, true
	case strings.HasSuffix(accept, "+json"):
		return mediaJSON, true
	case accept == "application/a-gzip":
		return mediaReport, true
	case accept == "text/csv":
		return mediaText, true
	}
	return 0, false
}

// whole is an answer no app cut reads, shown as it is only where it is about
// the one app or owned resource m's path names, which placement held to the
// seat's apps; one about anything else may hold another app's.
func whole(m made, kind media, body []byte) ([]byte, error) {
	typ, id := typeAndID(m.path)
	if id == "" || (typ != "apps" && !topology().owned[typ]) {
		return nil, growth.Refuse(growth.RefusedForbidden, fmt.Sprintf("%s answers a document the engine cannot "+
			"cut to this agent's apps, and its path names none of them. Nothing is shown.", m.op.ID))
	}
	if (kind == mediaJSON && !json.Valid(body)) || !utf8.Valid(body) {
		return nil, fmt.Errorf("appstoreconnect: %s answered a document that does not read as its media type", m.op.ID)
	}
	return body, nil
}

// The columns a report names a row's app by: its app's Apple ID, or its own
// Apple ID and its parent app's SKU (rowApp).
const (
	colAppID  = "App Apple ID"
	colID     = "Apple Identifier"
	colParent = "Parent Identifier"
)

// cutReport is a team's gzip report unzipped to its tab-separated text and
// cut to the rows of the seat's apps by the report's own app column. A report
// naming no such column is refused whole.
func (p *Product) cutReport(ctx context.Context, seat *config.RoleAppStoreConnect, m made, gz []byte) ([]byte,
	error) {
	rep, err := unzipReport(bytes.NewReader(gz))
	if errors.Is(err, ErrReportTooLarge) {
		return nil, growth.Refuse(growth.RefusedInvalid, fmt.Sprintf("%s answered a report that unzips past %d "+
			"MiB, more than one read takes: ask for a shorter period or a narrower report. Nothing is shown.",
			m.op.ID, maxReportBytes>>20))
	}
	if err != nil {
		return nil, err
	}
	_, byApp := rep.col[colAppID]
	_, byID := rep.col[colID]
	_, byParent := rep.col[colParent]
	var mine func(f []string) bool
	switch {
	case byApp:
		mine = func(f []string) bool { return slices.Contains(seat.Apps, rep.get(f, colAppID)) }
	case byID && byParent:
		bySKU, err := p.skusOf(ctx, m.team, m.key.client, seat.Apps)
		if err != nil {
			return nil, said(err)
		}
		mine = func(f []string) bool {
			_, ok := rowApp(rep.get(f, colID), rep.get(f, colParent), seat.Apps, bySKU)
			return ok
		}
	default:
		return nil, growth.Refuse(growth.RefusedForbidden, fmt.Sprintf("%s answered a report of the team's apps "+
			"that names no column a row's app is read from (%s, or %s with %s), so it cannot be cut to this "+
			"agent's apps. Nothing is shown.", m.op.ID, colAppID, colID, colParent))
	}
	var out strings.Builder
	out.WriteString(rep.header + "\n")
	for _, line := range rep.lines {
		if mine(strings.Split(line, "\t")) {
			out.WriteString(line + "\n")
		}
	}
	return []byte(out.String()), nil
}
