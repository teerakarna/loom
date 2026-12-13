package ingest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newContextSummary(kind, path string) *RunSummary {
	return &RunSummary{Kind: kind, Path: path, countedMessages: map[string]struct{}{}, Daily: map[string]Usage{}}
}

// resp is one assistant response of the given context size, all of it fresh input.
func resp(id, session, model string, size int64) Event {
	return Event{Type: "assistant", MessageID: id, SessionID: session, Model: model, Usage: &Usage{InputTokens: size}}
}

func totalResponses(rs *RunSummary) int64 {
	rs.finalizeContext()
	var n int64
	for _, b := range rs.ContextBands {
		n += b.Responses
	}
	return n
}

func TestContextBandEdges(t *testing.T) {
	// A size on an edge belongs to the band above it, one below does not.
	for _, c := range []struct {
		size int64
		want int
	}{
		{0, 0}, {24_999, 0}, {25_000, 1}, {49_999, 1}, {50_000, 2}, {99_999, 2}, {100_000, 3},
		{150_000, 4}, {200_000, 5}, {300_000, 6}, {499_999, 6}, {500_000, 7}, {975_395, 7}, {5_000_000, 7},
	} {
		if got := ContextBand(c.size); got != c.want {
			t.Errorf("ContextBand(%d) = %d, want %d", c.size, got, c.want)
		}
	}
	if NumContextBands != 8 {
		t.Errorf("NumContextBands = %d, want 8", NumContextBands)
	}
	if got := ContextBandLabel(0) + " " + ContextBandLabel(1) + " " + ContextBandLabel(7); got != "0-25k 25k-50k 500k+" {
		t.Errorf("labels = %q", got)
	}
}

func TestContextSizeSumsEverythingSent(t *testing.T) {
	u := Usage{InputTokens: 3, CacheReadInputTokens: 50_000, CacheCreationInputTokens: 700, OutputTokens: 9_999}
	if got := u.ContextSize(); got != 50_703 {
		t.Errorf("ContextSize = %d, want 50703 (input + cache read + cache creation, output is not context)", got)
	}
}

func TestRecordContextBandsPeakAndCost(t *testing.T) {
	rs := newContextSummary("session", "/p/own.jsonl")
	for i, size := range []int64{10_000, 30_000, 31_000, 700_000} {
		applyEvent(rs, resp(fmt.Sprintf("m%d", i), "own", "claude-opus-5-5", size))
	}
	rs.finalizeContext()
	if rs.ContextBands[0].Responses != 1 || rs.ContextBands[1].Responses != 2 || rs.ContextBands[7].Responses != 1 {
		t.Errorf("bands = %+v, want 1 in band 0, 2 in band 1, 1 in band 7", rs.ContextBands)
	}
	if rs.PeakContext != 700_000 {
		t.Errorf("PeakContext = %d, want 700000", rs.PeakContext)
	}
	if want := WeightedCost(Usage{InputTokens: 700_000}); rs.ContextBands[7].WeightedCost != want {
		t.Errorf("band 7 cost = %v, want %v", rs.ContextBands[7].WeightedCost, want)
	}
	// The sibling: the bands agree with the run's own totals, so nothing is lost or invented.
	var cost float64
	for _, b := range rs.ContextBands {
		cost += b.WeightedCost
	}
	if want := WeightedCost(rs.Usage); cost != want {
		t.Errorf("sum of band cost = %v, want the run's weighted cost %v", cost, want)
	}
}

func TestRecordContextCountsAResponseOnceAcrossItsLines(t *testing.T) {
	rs := newContextSummary("session", "/p/own.jsonl")
	// One response written as three lines, each repeating the same usage.
	for i := 0; i < 3; i++ {
		applyEvent(rs, resp("same", "own", "m", 60_000))
	}
	if got := totalResponses(rs); got != 1 {
		t.Errorf("responses = %d, want 1 for one message.id on three lines", got)
	}
	// And the opposite: three distinct responses are three.
	rs = newContextSummary("session", "/p/own.jsonl")
	for i := 0; i < 3; i++ {
		applyEvent(rs, resp(fmt.Sprintf("d%d", i), "own", "m", 60_000))
	}
	if got := totalResponses(rs); got != 3 {
		t.Errorf("responses = %d, want 3 for three message ids", got)
	}
}

func TestRecordContextLeavesOutSyntheticResponses(t *testing.T) {
	rs := newContextSummary("session", "/p/own.jsonl")
	applyEvent(rs, Event{Type: "assistant", MessageID: "s1", SessionID: "own", Model: syntheticModel, Usage: &Usage{}})
	if totalResponses(rs) != 0 || rs.PeakContext != 0 {
		t.Errorf("a synthetic response was banded: %+v peak %d", rs.ContextBands, rs.PeakContext)
	}
	// The opposite: a real response of size 0 is not synthetic, and is counted.
	applyEvent(rs, resp("r1", "own", "claude-opus-5-5", 0))
	rs.finalizeContext()
	if rs.ContextBands[0].Responses != 1 {
		t.Errorf("a real response was left out: %+v", rs.ContextBands)
	}
}

func TestRecordContextLeavesOutReplayedResponses(t *testing.T) {
	// A resumed session's file opens with the original's responses, carrying the
	// original's sessionId. They are the original run's work. The file's own id is
	// seen on its own user line, so the name can be trusted.
	rs := newContextSummary("session", "/p/resumed.jsonl")
	applyEvent(rs, resp("r1", "original", "m", 80_000))
	applyEvent(rs, resp("r2", "original", "m", 87_000))
	applyEvent(rs, Event{Type: "user", SessionID: "resumed"})
	if totalResponses(rs) != 0 || rs.PeakContext != 0 {
		t.Errorf("a pure replay was banded: %+v peak %d, want nothing and no peak", rs.ContextBands, rs.PeakContext)
	}
	// Its own new work after the replay is counted, and only that.
	applyEvent(rs, resp("n1", "resumed", "m", 106_000))
	if totalResponses(rs) != 1 || rs.PeakContext != 106_000 {
		t.Errorf("own work after a replay: %+v peak %d, want 1 response and peak 106000", rs.ContextBands, rs.PeakContext)
	}
}

// A transcript that was renamed or copied no longer has its session id as a file
// name, so the name says nothing about which responses are its own. Dropping them
// all would make a real session vanish; it counts them all instead.
func TestRecordContextCountsEverythingWhenTheFileNameIsNotTheSession(t *testing.T) {
	rs := newContextSummary("session", "/p/backup-of-abc.jsonl")
	applyEvent(rs, resp("a", "abc", "m", 60_000))
	applyEvent(rs, resp("b", "abc", "m", 90_000))
	if got := totalResponses(rs); got != 2 || rs.PeakContext != 90_000 {
		t.Errorf("renamed file: %d responses peak %d, want 2 and 90000", got, rs.PeakContext)
	}
	// The opposite: the same lines in a file that IS named for another session
	// whose own id is on a line are replays, and are left out.
	rs = newContextSummary("session", "/p/other.jsonl")
	applyEvent(rs, resp("a", "abc", "m", 60_000))
	applyEvent(rs, resp("b", "abc", "m", 90_000))
	applyEvent(rs, Event{Type: "user", SessionID: "other"})
	if got := totalResponses(rs); got != 0 {
		t.Errorf("replay in a file whose own id is present: %d responses, want 0", got)
	}
}

func TestRecordContextCountsALineWithNoSessionID(t *testing.T) {
	// Nothing says it is not ours, so it is counted. The cost of guessing the
	// other way is silently dropping real work.
	rs := newContextSummary("session", "/p/own.jsonl")
	applyEvent(rs, resp("a", "", "m", 40_000))
	if totalResponses(rs) != 1 {
		t.Errorf("a response with no sessionId was dropped")
	}
	// A path that names no session leaves nothing to compare against.
	rs = newContextSummary("session", "")
	applyEvent(rs, resp("a", "whatever", "m", 40_000))
	if totalResponses(rs) != 1 {
		t.Errorf("a response was dropped though the path names no session")
	}
}

func TestRecordContextIsSessionsOnly(t *testing.T) {
	agent := newContextSummary("agent", "/p/subagents/agent-1.jsonl")
	applyEvent(agent, resp("a", "agent-1", "m", 90_000))
	if totalResponses(agent) != 0 || agent.PeakContext != 0 {
		t.Errorf("an agent run was banded: %+v peak %d", agent.ContextBands, agent.PeakContext)
	}
	// Its usage still counts toward its cost: only the occupancy is withheld.
	if agent.Usage.InputTokens != 90_000 {
		t.Errorf("agent usage = %+v, the occupancy rule must not touch cost", agent.Usage)
	}
	session := newContextSummary("session", "/p/s1.jsonl")
	applyEvent(session, resp("a", "s1", "m", 90_000))
	if totalResponses(session) != 1 {
		t.Errorf("a session run was not banded")
	}
}

// TestIngestFileContextEndToEnd reads a real file from disk, so the file name
// is what the own-session rule compares against, as in use.
func TestIngestFileContextEndToEnd(t *testing.T) {
	line := func(session, id, model string, input int) string {
		return fmt.Sprintf(`{"type":"assistant","sessionId":%q,"timestamp":"2026-01-01T00:00:05Z","message":{"id":%q,"model":%q,"content":[{"type":"text","text":"x"}],"usage":{"input_tokens":%d,"output_tokens":5}}}`,
			session, id, model, input)
	}
	lines := []string{
		line("orig-1", "replay-1", "claude-opus-5-5", 80_000), // replayed from the original
		line("sess-2", "own-1", "claude-opus-5-5", 90_000),
		line("sess-2", "own-1", "claude-opus-5-5", 90_000), // second line of the same response
		line("sess-2", "syn-1", "<synthetic>", 0),
		line("sess-2", "own-2", "claude-opus-5-5", 120_000),
	}
	path := filepath.Join(t.TempDir(), "sess-2.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rs, err := IngestFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if rs.Kind != "session" {
		t.Fatalf("Kind = %q", rs.Kind)
	}
	if rs.ContextBands[2].Responses != 1 || rs.ContextBands[3].Responses != 1 || totalResponses(&rs) != 2 {
		t.Errorf("bands = %+v, want one response in 50k-100k and one in 100k-150k and no others", rs.ContextBands)
	}
	if rs.PeakContext != 120_000 {
		t.Errorf("PeakContext = %d, want 120000", rs.PeakContext)
	}
}
