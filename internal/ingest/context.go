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

// contextAcc is one sessionId's share of a file's occupancy. A file mostly holds
// one, but a resumed session's file also holds the replayed history of the one
// before it, under that one's id.
type contextAcc struct {
	bands [NumContextBands]BandUsage
	peak  int64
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

// recordContext adds one response to the occupancy of the sessionId it carries.
// It is only for sessions: a subagent's occupancy is its own and says nothing
// about a session's. It leaves out a "<synthetic>" response, the host's own
// status line, whose usage is all zeros: counted, it would sit at size 0 and pull
// the lowest band and the distribution toward nothing. Which sessionIds are this
// run's own is decided once the file is read, by finalizeContext.
func (rs *RunSummary) recordContext(ev Event) {
	if rs.Kind != "session" || ev.Usage == nil || ev.Model == syntheticModel {
		return
	}
	if rs.ctxBySession == nil {
		rs.ctxBySession = map[string]*contextAcc{}
	}
	a := rs.ctxBySession[ev.SessionID]
	if a == nil {
		a = &contextAcc{}
		rs.ctxBySession[ev.SessionID] = a
	}
	size := ev.Usage.ContextSize()
	if rs.firstContext == 0 && !ev.Sidechain {
		rs.firstContext = size
	}
	b := ContextBand(size)
	a.bands[b].Responses++
	a.bands[b].WeightedCost += WeightedCost(*ev.Usage)
	if size > a.peak {
		a.peak = size
	}
}

// finalizeContext sets ContextBands and PeakContext from what the file held, once
// all of it has been read. A response replayed from the session this one resumed
// carries the original's sessionId, not this file's, so it is recognised inside
// the one file with no lookup across files. Counted, it would sit in two runs, and
// a file holding only a replay would report a peak for work it did not do.
//
// That rests on the file name being the session id. So it is trusted only when
// the file's own id appears on some line: if it appears on none (a transcript
// that was renamed or copied), nothing says which responses are ours and all of
// them are counted, rather than every response being dropped as a replay. A
// response with no sessionId is counted for the same reason.
//
// StartContext is the first response in the file, unless the session continues
// an earlier one: it then starts with that one's history, so its size says
// nothing about the setup. That is a file holding replayed responses, or one that
// opens on a compaction summary.
func (rs *RunSummary) finalizeContext() {
	own := rs.ownSessionID()
	trust := own != "" && rs.sawOwnID
	rs.ContextBands = [NumContextBands]BandUsage{}
	rs.PeakContext = 0
	continued := rs.openedSummary
	for id, a := range rs.ctxBySession {
		if trust && id != "" && id != own {
			continued = true
			continue
		}
		for i, b := range a.bands {
			rs.ContextBands[i].Responses += b.Responses
			rs.ContextBands[i].WeightedCost += b.WeightedCost
		}
		if a.peak > rs.PeakContext {
			rs.PeakContext = a.peak
		}
	}
	rs.StartContext = 0
	if !continued {
		rs.StartContext = rs.firstContext
	}
}
