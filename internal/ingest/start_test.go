package ingest

import "testing"

func startOf(evs ...Event) int64 {
	rs := newContextSummary("session", "/p/own.jsonl")
	for _, ev := range evs {
		applyEvent(rs, ev)
	}
	rs.finalizeContext()
	return rs.StartContext
}

func TestStartContextIsTheFirstResponseNotTheLargest(t *testing.T) {
	if got := startOf(resp("a", "own", "m", 40_000), resp("b", "own", "m", 90_000)); got != 40_000 {
		t.Errorf("StartContext = %d, want 40000", got)
	}
}

func TestStartContextSkipsASidechainResponse(t *testing.T) {
	side := resp("s", "own", "m", 9_000)
	side.Sidechain = true
	if got := startOf(side, resp("a", "own", "m", 40_000)); got != 40_000 {
		t.Errorf("StartContext = %d, want 40000, past the sidechain line", got)
	}
}

func TestStartContextIsUnknownWithNoUsageLine(t *testing.T) {
	if got := startOf(Event{Type: "user", SessionID: "own"}); got != 0 {
		t.Errorf("StartContext = %d, want 0 (unknown)", got)
	}
}

func TestStartContextLeavesOutAResumedSession(t *testing.T) {
	replayed := resp("r", "original", "m", 80_000)
	own := resp("n", "own", "m", 106_000)
	if got := startOf(replayed, own); got != 0 {
		t.Errorf("StartContext = %d for a resumed session, want 0", got)
	}
	// The opposite: the same two responses under one id are an ordinary session.
	replayed.SessionID = "own"
	if got := startOf(replayed, own); got != 80_000 {
		t.Errorf("StartContext = %d, want 80000", got)
	}
}

func TestStartContextLeavesOutASessionOpenedOnASummary(t *testing.T) {
	summary := Event{Type: "user", SessionID: "own", CompactSummary: true}
	first := resp("a", "own", "m", 70_000)
	if got := startOf(summary, first); got != 0 {
		t.Errorf("StartContext = %d for a session opened on a summary, want 0", got)
	}
	// A sidechain response before the summary does not make it a fresh start.
	side := resp("s", "own", "m", 9_000)
	side.Sidechain = true
	if got := startOf(side, summary, first); got != 0 {
		t.Errorf("StartContext = %d after a sidechain line and a summary, want 0", got)
	}
	// The opposite: a compaction later in the session says nothing about its start.
	if got := startOf(first, summary, resp("b", "own", "m", 80_000)); got != 70_000 {
		t.Errorf("StartContext = %d, want 70000", got)
	}
}

func TestParseLineReadsTheContinuationFlags(t *testing.T) {
	ev, ok := ParseLine([]byte(`{"type":"user","isSidechain":true,"isCompactSummary":true}`))
	if !ok || !ev.Sidechain || !ev.CompactSummary {
		t.Errorf("flags = sidechain %v, summary %v", ev.Sidechain, ev.CompactSummary)
	}
	ev, ok = ParseLine([]byte(`{"type":"user"}`))
	if !ok || ev.Sidechain || ev.CompactSummary {
		t.Errorf("absent flags read as set: %+v", ev)
	}
}
