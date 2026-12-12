package ingest

import (
	"fmt"
	"path/filepath"
	"strings"
)

// contextBandEdges are the upper bounds of the context-size bands, in tokens.
// They are absolute on purpose: the window size is not in the transcript, so a
// band that was a share of it could not be computed. Band i holds sizes from
// edge i-1 (inclusive) up to edge i (exclusive), so 25,000 is in the second
// band. The last band has no upper bound; it exists because sessions on a large
// window run well past 500k (issue #163). Changing an edge changes what every
// stored row means, so it needs a CurrentFeatureVersion bump with it.
var contextBandEdges = [...]int64{25_000, 50_000, 100_000, 150_000, 200_000, 300_000, 500_000}

// NumContextBands is how many bands there are, one more than there are edges.
const NumContextBands = len(contextBandEdges) + 1

// ContextBand returns the band a context size falls in.
func ContextBand(tokens int64) int {
	for i, edge := range contextBandEdges {
		if tokens < edge {
			return i
		}
	}
	return len(contextBandEdges)
}

// ContextBandLabel names band i for display: "0-25k", "25k-50k", ... "500k+".
func ContextBandLabel(i int) string {
	k := func(n int64) string { return fmt.Sprintf("%dk", n/1000) }
	switch {
	case i <= 0:
		return "0-" + k(contextBandEdges[0])
	case i >= len(contextBandEdges):
		return k(contextBandEdges[len(contextBandEdges)-1]) + "+"
	default:
		return k(contextBandEdges[i-1]) + "-" + k(contextBandEdges[i])
	}
}

// ContextSize is how much the model was sent for this response: everything
// that went in, whether it was fresh, read from the cache or written to it. It
// is the figure the session's occupancy is read from. docs/transcript-schema.md,
// "Context size per response".
func (u Usage) ContextSize() int64 {
	return u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
}

// BandUsage is what one context band holds for one run: how many responses were
// made at that size, and what they cost. Integers and a weighted figure, no
// content (constraint 6).
type BandUsage struct {
	Responses    int64
	WeightedCost float64
}

// ownSessionID is the session id this file is the transcript of, which the host
// uses as its file name. Empty when the path says nothing.
func (rs *RunSummary) ownSessionID() string {
	// filepath.Base answers "." for an empty path, which would read as a session
	// named "." and drop every response as a replay.
	if rs.Path == "" {
		return ""
	}
	base := filepath.Base(rs.Path)
	if base == "." || base == string(filepath.Separator) {
		return ""
	}
	return strings.TrimSuffix(base, ".jsonl")
}

// recordContext adds one response to the run's context bands and peak. It is
// only for sessions: a subagent's occupancy is its own and says nothing about a
// session's. It leaves out two kinds of response that are not this run's work.
//
//   - A "<synthetic>" response is the host's own status line, with a usage
//     object that is all zeros. Counted, it would sit at size 0 and pull the
//     lowest band and the distribution toward nothing.
//   - A response replayed from the session this one resumed. The replay carries
//     the original's sessionId, not this file's, so it can be recognised inside
//     the one file with no lookup across files. Counted, it would sit in two
//     runs, and a file that is only a replay would report a peak for work it did
//     not do. A line with no sessionId is counted: nothing says it is not ours.
func (rs *RunSummary) recordContext(ev Event) {
	if rs.Kind != "session" || ev.Usage == nil || ev.Model == syntheticModel {
		return
	}
	if own := rs.ownSessionID(); own != "" && ev.SessionID != "" && ev.SessionID != own {
		return
	}
	size := ev.Usage.ContextSize()
	b := ContextBand(size)
	rs.ContextBands[b].Responses++
	rs.ContextBands[b].WeightedCost += WeightedCost(*ev.Usage)
	if size > rs.PeakContext {
		rs.PeakContext = size
	}
}
