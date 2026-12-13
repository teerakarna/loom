package ledger

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/teerakarna/loom/internal/ingest"
)

func TestContextReportStartsLeaveOutUnknown(t *testing.T) {
	db := openTestDB(t)
	bands := bandsOf(map[int]ingest.BandUsage{2: {Responses: 1}})
	known := insertLaneRun(t, db, "/p/known.jsonl", "lane-a")
	unknown := insertLaneRun(t, db, "/p/unknown.jsonl", "lane-a")
	if err := db.ReplaceContext(known, 60_000, 55_000, bands); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceContext(unknown, 60_000, 0, bands); err != nil {
		t.Fatal(err)
	}
	r, err := db.Occupancy()
	if err != nil {
		t.Fatal(err)
	}
	if r.Context.Sessions != 2 {
		t.Errorf("Sessions = %d, want both to keep their peak", r.Context.Sessions)
	}
	if len(r.Context.Starts) != 1 || r.Context.Starts[0].Tokens != 55_000 || r.Context.Starts[0].Lane != "lane-a" {
		t.Errorf("Starts = %+v, want only the known one", r.Context.Starts)
	}
	other, err := db.OccupancyForLane("lane-b")
	if err != nil {
		t.Fatal(err)
	}
	if len(other.Context.Starts) != 0 {
		t.Errorf("Starts for another lane = %+v", other.Context.Starts)
	}
}

func TestMigrateRunContextAddsStartTokens(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`
		CREATE TABLE run_context (run_id INTEGER PRIMARY KEY, peak_tokens INTEGER NOT NULL);
		INSERT INTO run_context VALUES (1, 500);`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(path)
	if err != nil {
		t.Fatalf("Open on a ledger without start_tokens failed: %v", err)
	}
	defer func() { _ = db.Close() }()
	var start sql.NullInt64
	if err := db.sql.QueryRow(`SELECT start_tokens FROM run_context WHERE run_id = 1`).Scan(&start); err != nil {
		t.Fatalf("start_tokens column missing after migrate: %v", err)
	}
	if start.Valid {
		t.Errorf("an old row got start_tokens %d, want NULL (unknown)", start.Int64)
	}
}
