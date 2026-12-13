package ledger

import (
	"strings"
	"testing"

	"github.com/teerakarna/loom/internal/ingest"
)

func bandsOf(m map[int]ingest.BandUsage) [ingest.NumContextBands]ingest.BandUsage {
	var b [ingest.NumContextBands]ingest.BandUsage
	for i, u := range m {
		b[i] = u
	}
	return b
}

func insertLaneRun(t *testing.T, db *DB, path, lane string) int64 {
	t.Helper()
	if err := db.InsertRun(RunRecord{Path: path, Kind: "session", Model: "claude-sonnet-5", Lane: lane}); err != nil {
		t.Fatal(err)
	}
	id, err := db.RunIDByPath(path)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// A re-ingest of a grown file rewrites the run's bands whole; it must not add
// the new figures on top of the old ones.
func TestReplaceContextReplacesNotAccumulates(t *testing.T) {
	db := openTestDB(t)
	id := insertTestRun(t, db, "a.jsonl")

	if err := db.ReplaceContext(id, 30_000, 0, bandsOf(map[int]ingest.BandUsage{1: {Responses: 2, WeightedCost: 10}})); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceContext(id, 120_000, 0, bandsOf(map[int]ingest.BandUsage{3: {Responses: 5, WeightedCost: 50}})); err != nil {
		t.Fatal(err)
	}
	occ, err := db.Occupancy()
	if err != nil {
		t.Fatal(err)
	}
	c := occ.Context
	if c.Sessions != 1 || c.PeakMax != 120_000 {
		t.Errorf("Sessions %d PeakMax %d, want 1 and 120000 (the second call's peak, not the larger of two)", c.Sessions, c.PeakMax)
	}
	if c.Responses[1] != 0 || c.Responses[3] != 5 {
		t.Errorf("Responses = %v, want band 1 empty and band 3 = 5: the first call's bands must be gone", c.Responses)
	}
}

// A session with nothing of its own has no peak at all. Unknown is not 0, or a
// pure replay or a transcript that is gone would read as a tiny session.
func TestReplaceContextWritesNothingForARunWithNoResponses(t *testing.T) {
	db := openTestDB(t)
	id := insertTestRun(t, db, "replay.jsonl")
	if err := db.ReplaceContext(id, 0, 0, bandsOf(nil)); err != nil {
		t.Fatal(err)
	}
	occ, err := db.Occupancy()
	if err != nil {
		t.Fatal(err)
	}
	if occ.Context.Sessions != 0 || occ.Context.PeakByBand[0] != 0 {
		t.Errorf("Context = %+v, want no sessions and nothing in the lowest band", occ.Context)
	}
	// And a run that does have responses is counted, so the rule above is not
	// simply "nothing is ever recorded".
	id2 := insertTestRun(t, db, "real.jsonl")
	if err := db.ReplaceContext(id2, 10_000, 0, bandsOf(map[int]ingest.BandUsage{0: {Responses: 1}})); err != nil {
		t.Fatal(err)
	}
	occ, _ = db.Occupancy()
	if occ.Context.Sessions != 1 || occ.Context.PeakByBand[0] != 1 {
		t.Errorf("Context = %+v, want the one real session in the lowest band", occ.Context)
	}
}

// Re-ingesting a run that has since become a pure replay clears what it had.
func TestReplaceContextClearsARunThatNoLongerOwnsAnything(t *testing.T) {
	db := openTestDB(t)
	id := insertTestRun(t, db, "a.jsonl")
	if err := db.ReplaceContext(id, 90_000, 0, bandsOf(map[int]ingest.BandUsage{2: {Responses: 3}})); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceContext(id, 0, 0, bandsOf(nil)); err != nil {
		t.Fatal(err)
	}
	occ, _ := db.Occupancy()
	if occ.Context.Sessions != 0 || occ.Context.Responses[2] != 0 {
		t.Errorf("Context = %+v, want it cleared", occ.Context)
	}
}

func TestContextReportDistributionAndLane(t *testing.T) {
	db := openTestDB(t)
	// Three sessions in lane x, peaks 20k, 60k, 700k; one in lane y at 140k.
	for i, p := range []struct {
		lane string
		peak int64
		band int
	}{{"x", 20_000, 0}, {"x", 60_000, 2}, {"x", 700_000, 7}, {"y", 140_000, 3}} {
		id := insertLaneRun(t, db, "run-"+string(rune('a'+i))+".jsonl", p.lane)
		if err := db.ReplaceContext(id, p.peak, 0, bandsOf(map[int]ingest.BandUsage{p.band: {Responses: 4, WeightedCost: 8}})); err != nil {
			t.Fatal(err)
		}
	}
	all, err := db.Occupancy()
	if err != nil {
		t.Fatal(err)
	}
	if all.Context.Sessions != 4 || all.Context.PeakMax != 700_000 {
		t.Errorf("all lanes: %+v", all.Context)
	}
	if all.Context.PeakMedian != 100_000 { // sorted 20k 60k 140k 700k: the two middle, 60k and 140k, averaged
		t.Errorf("PeakMedian = %d, want 100000", all.Context.PeakMedian)
	}
	if all.Context.PeakByBand[7] != 1 || all.Context.Responses[7] != 4 || all.Context.WeightedCost[7] != 8 {
		t.Errorf("band 7 = peaks %d responses %d cost %v", all.Context.PeakByBand[7], all.Context.Responses[7], all.Context.WeightedCost[7])
	}

	x, err := db.OccupancyForLane("x")
	if err != nil {
		t.Fatal(err)
	}
	if x.Context.Sessions != 3 || x.Context.PeakByBand[3] != 0 {
		t.Errorf("lane x: %+v, want 3 sessions and nothing from lane y's 140k", x.Context)
	}
	y, _ := db.OccupancyForLane("y")
	if y.Context.Sessions != 1 || y.Context.PeakMax != 140_000 || y.Context.PeakByBand[7] != 0 {
		t.Errorf("lane y: %+v", y.Context)
	}
}

// A compaction is placed on the same scale as a response, by the size it fired at.
func TestContextReportBinsCompactionsByPreTokens(t *testing.T) {
	db := openTestDB(t)
	id := insertTestRun(t, db, "a.jsonl")
	if err := db.InsertCompactions(id, []ingest.CompactionEvent{
		{UUID: "c1", PreTokens: 980_411, PostTokens: 12_982},
		{UUID: "c2", PreTokens: 160_000, PostTokens: 9_000},
	}); err != nil {
		t.Fatal(err)
	}
	occ, err := db.Occupancy()
	if err != nil {
		t.Fatal(err)
	}
	if occ.Context.Compactions[7] != 1 || occ.Context.Compactions[4] != 1 {
		t.Errorf("Compactions by band = %v, want one in 500k+ and one in 150k-200k", occ.Context.Compactions)
	}
	// postTokens must not be what places it: 12,982 would be the lowest band.
	if occ.Context.Compactions[0] != 0 {
		t.Errorf("a compaction was placed by its post size: %v", occ.Context.Compactions)
	}
}

// A row under band edges this build does not have is skipped, not a panic.
func TestContextReportSkipsABandOutOfRange(t *testing.T) {
	db := openTestDB(t)
	id := insertTestRun(t, db, "a.jsonl")
	if _, err := db.sql.Exec(`INSERT INTO context_bands (run_id, band, responses, weighted_cost) VALUES (?, 99, 7, 1)`, id); err != nil {
		t.Fatal(err)
	}
	occ, err := db.Occupancy()
	if err != nil {
		t.Fatal(err)
	}
	var n int64
	for _, r := range occ.Context.Responses {
		n += r
	}
	if n != 0 {
		t.Errorf("an out-of-range band was placed: %v", occ.Context.Responses)
	}
	// The opposite: an in-range row on the same run is placed.
	if _, err := db.sql.Exec(`INSERT INTO context_bands (run_id, band, responses, weighted_cost) VALUES (?, 2, 5, 1)`, id); err != nil {
		t.Fatal(err)
	}
	occ, _ = db.Occupancy()
	if occ.Context.Responses[2] != 5 {
		t.Errorf("an in-range band was not placed: %v", occ.Context.Responses)
	}
}

// With an odd number of sessions the median is the middle one, not an average.
func TestContextReportMedianOfAnOddCount(t *testing.T) {
	db := openTestDB(t)
	for i, p := range []int64{20_000, 60_000, 700_000} {
		id := insertTestRun(t, db, "odd-"+string(rune('a'+i))+".jsonl")
		if err := db.ReplaceContext(id, p, 0, bandsOf(map[int]ingest.BandUsage{ingest.ContextBand(p): {Responses: 1}})); err != nil {
			t.Fatal(err)
		}
	}
	occ, _ := db.Occupancy()
	if occ.Context.PeakMedian != 60_000 {
		t.Errorf("PeakMedian = %d, want 60000", occ.Context.PeakMedian)
	}
}

// The compactions column describes the same runs as the rest of the table, which
// are sessions, and only compactions whose size was recorded.
func TestContextReportCompactionsAreSessionsWithASize(t *testing.T) {
	db := openTestDB(t)
	sess := insertTestRun(t, db, "s.jsonl")
	if err := db.InsertRun(RunRecord{Path: "agent.jsonl", Kind: "agent", Model: "claude-sonnet-5"}); err != nil {
		t.Fatal(err)
	}
	agent, err := db.RunIDByPath("agent.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.InsertCompactions(sess, []ingest.CompactionEvent{
		{UUID: "s1", PreTokens: 180_000},
		{UUID: "s0", PreTokens: 0}, // no recorded size
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.InsertCompactions(agent, []ingest.CompactionEvent{{UUID: "a1", PreTokens: 180_000}}); err != nil {
		t.Fatal(err)
	}
	occ, err := db.Occupancy()
	if err != nil {
		t.Fatal(err)
	}
	var total int
	for _, n := range occ.Context.Compactions {
		total += n
	}
	if total != 1 || occ.Context.Compactions[4] != 1 {
		t.Errorf("Compactions by band = %v, want exactly the session's one at 150k-200k (not the agent's, not the one with no size)", occ.Context.Compactions)
	}
	// The overall compaction count is not narrowed by this: all three are still events.
	if occ.CompactionCount != 3 {
		t.Errorf("CompactionCount = %d, want 3", occ.CompactionCount)
	}
}

// Deleting a run takes its occupancy rows with it, and only its own: a kept run
// keeps its peak and bands. DeleteRuns' own test covers tool_usage; these two
// tables were added later and would otherwise be left pointing at a missing run.
func TestDeleteRunsRemovesContextRows(t *testing.T) {
	db := openTestDB(t)
	gone := insertTestRun(t, db, "gone.jsonl")
	kept := insertTestRun(t, db, "kept.jsonl")
	for _, id := range []int64{gone, kept} {
		if err := db.ReplaceContext(id, 90_000, 0, bandsOf(map[int]ingest.BandUsage{2: {Responses: 3, WeightedCost: 5}})); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.DeleteRuns([]string{"gone.jsonl"}); err != nil {
		t.Fatal(err)
	}
	count := func(table string, id int64) int {
		var n int
		if err := db.sql.QueryRow(`SELECT count(*) FROM `+table+` WHERE run_id = ?`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, table := range []string{"run_context", "context_bands"} {
		if n := count(table, gone); n != 0 {
			t.Errorf("%s still has %d row(s) for the deleted run", table, n)
		}
		if n := count(table, kept); n != 1 {
			t.Errorf("%s has %d row(s) for the kept run, want 1", table, n)
		}
	}
}

// The band layout is stored by index, so changing an edge changes what every
// stored row means without changing the rows. This pins the layout: a failure
// here means the edges moved. Bump CurrentFeatureVersion in run.go so every
// session is re-read under the new edges, then update the expected string.
func TestContextBandLayoutIsPinned(t *testing.T) {
	var labels []string
	for i := 0; i < ingest.NumContextBands; i++ {
		labels = append(labels, ingest.ContextBandLabel(i))
	}
	const want = "0-25k 25k-50k 50k-100k 100k-150k 150k-200k 200k-300k 300k-500k 500k+"
	if got := strings.Join(labels, " "); got != want {
		t.Errorf("band layout is %q, want %q: stored bands keep their old numbers, so bump CurrentFeatureVersion and update this test", got, want)
	}
	if CurrentFeatureVersion < 5 {
		t.Errorf("CurrentFeatureVersion = %d, the bands were introduced at 5", CurrentFeatureVersion)
	}
}
