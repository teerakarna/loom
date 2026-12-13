package ledger

import "github.com/teerakarna/loom/internal/ingest"

// ReplaceContext writes runID's peak and starting context size and its bands, replacing
// whatever the run owned before, so a re-ingest of a grown file rebuilds them
// cleanly (issue #163). A run with no response of its own writes no row at all:
// the absence is how "unknown" is told apart from a peak of 0. A start of 0 is
// stored as NULL for the same reason.
func (d *DB) ReplaceContext(runID int64, peak, start int64, bands [ingest.NumContextBands]ingest.BandUsage) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DELETE FROM context_bands WHERE run_id = ?`, runID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM run_context WHERE run_id = ?`, runID); err != nil {
		return err
	}
	owned := false
	for b, u := range bands {
		if u.Responses == 0 {
			continue
		}
		owned = true
		if _, err := tx.Exec(`
			INSERT INTO context_bands (run_id, band, responses, weighted_cost) VALUES (?, ?, ?, ?)`,
			runID, b, u.Responses, u.WeightedCost); err != nil {
			return err
		}
	}
	if owned {
		if _, err := tx.Exec(`INSERT INTO run_context (run_id, peak_tokens, start_tokens) VALUES (?, ?, NULLIF(?, 0))`, runID, peak, start); err != nil {
			return err
		}
	}
	return tx.Commit()
}
