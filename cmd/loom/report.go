package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/teerakarna/loom/internal/ingest"
	"github.com/teerakarna/loom/internal/ledger"
)

// defaultProjectsRoot is where Claude Code writes session transcripts.
func defaultProjectsRoot() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude", "projects"), nil
}

// resolveRoot is filepath.Abs plus symlink resolution, used everywhere a
// projects root is normalised for storage or comparison (issue #88). Abs
// alone is purely textual, so two spellings of the same real directory - a
// symlinked ~/.claude, say - compared unequal and ingested as two different
// roots, each producing its own row for the same file. EvalSymlinks closes
// that, but it is stricter than Abs in one way that matters here: it stats
// every path component and fails if any does not exist yet, where a missing
// projects root is a normal new-install state Abs never objected to and
// ingest.Walk's own caller (rootIsAbsent) already handles gracefully. So a
// not-yet-existing root falls back to the plain absolute path instead of
// erroring - there is nothing in the ledger to be confused about a spelling
// for, since nothing has ever been ingested from a root that has never
// existed. Any other EvalSymlinks failure (a permission error partway
// through the chain) is real and returned rather than silently swallowed.
func resolveRoot(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err == nil {
		return resolved, nil
	}
	if os.IsNotExist(err) {
		return abs, nil
	}
	return "", err
}

// defaultLedgerPath is where Loom's own SQLite ledger lives.
func defaultLedgerPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".loom")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return filepath.Join(dir, "loom.db"), nil
}

func runReport(args []string) error {
	by, args, err := takeBy(args)
	if err != nil {
		return err
	}
	db, lane, err := ingestFromArgs(args, "usage: loom report [path] [--lane <lane>] [--by day|week|month]", true)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	summary, err := db.Report()
	if lane != "" {
		summary, err = db.ReportForLane(lane)
	}
	if err != nil {
		return err
	}
	if lane != "" {
		fmt.Printf("Lane:            %s\n", ingest.LaneDisplay(lane))
		if summary.TotalRuns == 0 {
			fmt.Println("No runs in that lane. `loom report` with no filter lists the lanes it knows.")
			return nil
		}
	}
	printReport(summary)
	if by != "" {
		periods, undated, err := db.CostByPeriod(lane, periodKey(by))
		if err != nil {
			return err
		}
		printPeriods(by, periods, undated, summary.TotalWeightedCost)
	}
	return nil
}

// runIngest is runReport without the report: bring the ledger up to date and
// print nothing on success, so a hook can call it. Warnings still go to stderr.
func runIngest(args []string) error {
	db, _, err := ingestFromArgs(args, "usage: loom ingest [path]", false)
	if err != nil {
		// No projects directory yet (a fresh machine, before any session has
		// run) means nothing to ingest, not a failure a hook should surface.
		// Only for the default root: a path the caller typed that does not
		// exist is still an error.
		if len(args) == 0 && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	return db.Close()
}

// ingestFromArgs is the walk-and-ingest half shared by report and ingest: it
// resolves the root, opens the ledger, ingests, and returns the open ledger
// (the caller closes it) with the --lane filter when withLane allows one.
func ingestFromArgs(args []string, usage string, withLane bool) (*ledger.DB, string, error) {
	defaultRoot, err := defaultProjectsRoot()
	if err != nil {
		return nil, "", err
	}
	// Resolved for the same reason root is below, and it is not redundant:
	// os.UserHomeDir returns $HOME unvalidated, so a relative HOME makes every
	// filepath.Rel against this error out, and outsideRoot answers false on error
	// by contract - which would send the whole corpus down the "inside the
	// default" branch with a relative lane root and lose every lane.
	defaultRoot, err = resolveRoot(defaultRoot)
	if err != nil {
		return nil, "", err
	}
	// `loom report --lane <lane>` narrows to one project directory; a bare
	// argument is still the projects root, as before (issue #94: shared
	// parseArgs, see cmd/loom/args.go).
	var knownFlags []string
	hints := map[string]string{}
	if withLane {
		knownFlags = []string{"--lane"}
		hints["--lane"] = "see `loom report` for the lanes in your ledger"
	}
	positional, positionalGiven, flags, err := parseArgs(args, usage, true, hints, knownFlags...)
	if err != nil {
		return nil, "", err
	}
	root := defaultRoot
	if positionalGiven {
		root = positional
	}
	lane := flags["--lane"]
	// Resolved, always. The walked path is what gets stored as runs.path, so a
	// relative root writes relative rows, and every later comparison against
	// them is textual: `loom report .claude/projects` then `loom status
	// ~/.claude/projects` reported the same ingested, unchanged file as both
	// "never ingested" and "in ledger, outside root". Normalising at the two
	// entry points is what makes the ledger's paths comparable at all - and,
	// since resolveRoot, comparable even across two spellings of the same
	// symlinked directory (issue #88), not just across relative vs absolute.
	root, err = resolveRoot(root)
	if err != nil {
		return nil, "", err
	}

	ledgerPath, err := defaultLedgerPath()
	if err != nil {
		return nil, "", err
	}
	db, err := ledger.Open(ledgerPath)
	if err != nil {
		return nil, "", err
	}

	// root == defaultRoot is the whole-corpus test, stated rather than inferred.
	// Both sides are absolutised above, so this is a straight text compare, and
	// the cases where it answers false wrongly - a case variant of the real path
	// on a case-insensitive filesystem, a symlinked home - all fail in the
	// direction that skips supersession, which is the direction that cannot
	// destroy a row.
	if err := ingestAll(db, root, laneRootFor(defaultRoot, root), root == defaultRoot); err != nil {
		_ = db.Close()
		return nil, "", err
	}
	return db, lane, nil
}

// laneRootFor picks the root that lanes are derived from, given the machine's
// default projects root and the root this invocation was told to walk. An empty
// return means "do not attribute lanes on this walk" - LaneFromPath then yields
// "" for every file, and the COALESCE on lane keeps whatever the ledger already
// knows.
//
// A lane is the project directory a transcript sits in, so it is only meaningful
// relative to the projects root - never relative to whatever root this
// particular invocation happened to walk. Resolved at the entry point rather
// than inside ingestAll so the HOME lookup stays there and the tests can drive
// ingestAll with a fixture root.
//
// Two wrong versions preceded this, and the shape of both is why the third
// refuses to answer rather than guessing. Deriving lanes from the walked root
// meant `loom report <root>/<one-project>` filed every nested transcript under a
// session UUID - measured on a real ledger, 82 of 85 runs. Substituting the
// default unconditionally fixed that and lost every lane for any root that is
// not this machine's own: a restored backup, another machine's export, a
// relocated CLAUDE_CONFIG_DIR, a case variant of the real path on a
// case-insensitive filesystem.
//
// The third attempt returned root for those, on the reasoning that it is "the
// only projects root on offer". That was the same first defect again: a walk
// narrowed *inside* an alternate root is indistinguishable from a walk of one,
// so `loom report /mnt/backup/projects/proj-a` went straight back to filing
// transcripts under session UUIDs, permanently, since those are first inserts
// with no stored lane for the COALESCE to keep and the feature version is
// stamped current. There is no signal that tells the two apart: only the machine
// whose projects root it is knows where the corpus begins.
//
// So the only honest answer for a root outside the default is none. That fails
// in the direction the COALESCE was built to absorb - an empty lane cannot
// displace a stored one - rather than writing a plausible wrong value that
// nothing will ever correct. A ledger walked from an alternate root keeps the
// lanes it has and gains none, which reads as unattributed and is at least true.
func laneRootFor(defaultRoot, root string) string {
	if outsideRoot(defaultRoot, root) {
		return ""
	}
	return defaultRoot
}

// laneOf reads a path's lane, honouring laneRootFor's empty answer explicitly
// rather than leaning on what LaneFromPath happens to do with an empty root.
// It does return "" there today, but only by way of filepath.Rel("." , path)
// failing, which it only does for an absolute path - a relative one would come
// back with its own first segment as the lane. Every walked path is absolute in
// production, so the shortcut would work; it would also be one refactor away
// from writing invented lanes across a whole ledger, and the silence of that
// failure is the entire reason laneRootFor answers "" in the first place.
func laneOf(laneRoot, path string) string {
	if laneRoot == "" {
		return ""
	}
	return ingest.LaneFromPath(laneRoot, path)
}

// ingestAll walks root, ingests every transcript file not already in the
// ledger, and inserts one run per file. Reconciliation matching (attaching a
// session's reported <usage> figures to the corresponding agent run) happens
// after every file in the batch has been read, since a session file can
// reference an agent whose own file is discovered in any order during the
// walk.
// laneRoot is the projects root, which root may be narrower than: `loom report
// <root>/<one-project>` walks one project but its transcripts still belong to
// the lane that project directory names. Deriving the lane from root instead
// made a narrowed report rewrite lanes to whatever directory came first under
// it - measured on a real ledger, one narrowed report moved 82 of 85 runs off
// their project and onto two session UUIDs, and NeedsIngest then vetoed every
// later read that could have corrected them. Empty means "attribute no lane on
// this walk"; see laneRootFor for when that is the only honest answer.
// wholeCorpus says whether this walk saw every transcript the ledger could know
// about, which is what planRelativeSupersessions needs and what makes deleting a
// row on the strength of the walk safe. It is a separate parameter because an
// earlier version inferred it from laneRoot == root, and that inference went
// wrong the moment laneRootFor stopped always returning the default: for any root
// outside it the two were equal, so a *narrowed* walk of an alternate root read
// as whole-corpus and the fourth data-loss path planRelativeSupersessions
// documents at length became reachable again through a different door.
func ingestAll(db *ledger.DB, root string, laneRoot string, wholeCorpus bool) error {
	// Journals before the walk, deliberately. The prune reads the ledger and
	// touches no file, so making it wait behind a walk that can fail means the one
	// remedy `loom status` names for these rows does not run in the states where
	// the walk errors - including a projects root that does not exist, where status
	// names a remedy and report exits on an lstat before reaching this line.
	// Unconditional is safe here and only here: a journal was never a transcript,
	// so no walk will ever return it, nothing is waiting to replace it, and it owns
	// no child rows to lose.
	if err := pruneJournalRows(db); err != nil {
		return err
	}

	paths, err := ingest.Walk(root)
	if err != nil {
		return err
	}

	// The relative rows only now, once the walk has actually produced the files
	// that replace them - and planned here, committed further down once those
	// files have been read successfully. That ordering is the whole fix; see
	// planRelativeSupersessions and commitSupersessions for why "delete it, the
	// walk will bring it back" was three separate kinds of wrong when it ran above
	// the walk.
	//
	// known is fetched once, only when it can matter, and shared by both plan
	// calls below (found by code review: two independent db.KnownRuns() calls
	// ran the same query twice on every report). Both already no-op on
	// !wholeCorpus, so a narrowed report skips the query entirely rather than
	// fetching a slice neither of them will use.
	var known []ledger.KnownRun
	if wholeCorpus {
		known, err = db.KnownRuns()
		if err != nil {
			return err
		}
	}
	superseded := planRelativeSupersessions(known, paths, wholeCorpus)
	// Same reasoning, same ordering, for issue #88's absolute-but-differently-
	// spelled rows - see planSymlinkSupersessions. The two migrations partition
	// known by filepath.IsAbs, so they never compete for the same row.
	symlinkSuperseded := planSymlinkSupersessions(known, paths, wholeCorpus)

	// Size is what decides: a transcript that has grown since it was last
	// ingested must be re-read, or a live session's cost stays frozen at
	// whatever it was the first time loom looked (see ledger.NeedsIngest).
	sizes := map[string]int64{}
	var toInsert []string
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "loom: skipping %s: %v\n", p, err)
			continue
		}
		sizes[p] = fi.Size()
		needs, err := db.NeedsIngest(p, fi.Size())
		if err != nil {
			return err
		}
		// A planned supersession overrides NeedsIngest rather than being consulted
		// after it: the file whose relative row is about to go usually has an
		// absolute row of the same size already, which is exactly the case
		// NeedsIngest answers "no" to. Without the override the runs row survives
		// and its child rows never come back. Same override, same reason, for a
		// symlink supersession (issue #88).
		if needs || len(superseded[p]) > 0 || len(symlinkSuperseded[p]) > 0 {
			toInsert = append(toInsert, p)
		}
	}
	if len(toInsert) == 0 {
		return nil
	}

	summaries := make(map[string]ingest.RunSummary, len(toInsert))
	for _, p := range toInsert {
		rs, err := ingest.IngestFile(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "loom: skipping %s: %v\n", p, err)
			continue
		}
		if rs.OversizeLines > 0 {
			fmt.Fprintf(os.Stderr, "loom: %s: dropped %d line(s) over the size limit; this run's figures may be short\n", p, rs.OversizeLines)
		}
		summaries[p] = rs
	}

	// Commit the supersessions only for files that actually read, and only now
	// that they have. The delete has to precede the inserts below - tool_use ids
	// and compaction uuids are globally unique and first-seen-wins, so the child
	// rows cannot be re-attached while the old row still holds them - but it must
	// not precede the read. Deleting first and finding out afterwards that the
	// file was unreadable or unparseable left the child rows gone with nothing
	// holding them and no way back: the surviving row's size already matched, so
	// NeedsIngest vetoed every later attempt. A file that fails to read simply
	// keeps its old relative row, which is a stale figure rather than no figure.
	if err := commitSupersessions(db, superseded, summaries); err != nil {
		return err
	}
	// Same commit, same reason, for issue #88's rows - a separate call, not a
	// merged map, since the two migrations already partition KnownRuns and a
	// merge would only add complexity without changing what gets deleted.
	if err := commitSupersessions(db, symlinkSuperseded, summaries); err != nil {
		return err
	}

	// Reconciliation figures reported by any session in this batch, keyed by
	// agent id, regardless of which session file reported them.
	reported := map[string]ingest.AgentUsage{}
	for _, rs := range summaries {
		for taskID, u := range rs.AgentReconciliations {
			reported[taskID] = u
		}
	}

	// Fetched once for the whole batch, not once per run: the assets
	// table does not change mid-batch, and it is small (design doc
	// "Ledger"). See ledger.BuildAssetLookup.
	lookup, err := db.BuildAssetLookup()
	if err != nil {
		return err
	}

	for path, rs := range summaries {
		rec := ledger.RunRecord{
			Path:                path,
			SizeBytes:           sizes[path],
			SessionID:           rs.SessionID,
			Kind:                rs.Kind,
			Model:               rs.Model,
			Lane:                laneOf(laneRoot, path),
			AgentType:           rs.AgentType,
			Effort:              rs.Effort,
			StartedAt:           rs.StartedAt,
			EndedAt:             rs.EndedAt,
			InputTokens:         rs.Usage.InputTokens,
			OutputTokens:        rs.Usage.OutputTokens,
			CacheReadTokens:     rs.Usage.CacheReadInputTokens,
			CacheCreationTokens: rs.Usage.CacheCreationInputTokens,
			WeightedCost:        rs.WeightedCost,
			ToolUseCount:        rs.ToolUseCount,
			DenialCount:         rs.DenialCount,
			FeedbackCount:       rs.FeedbackCount,
		}
		if rs.Kind == "agent" {
			if id, ok := ingest.AgentIDFromPath(path); ok {
				if u, ok := reported[id]; ok {
					rec.ReportedSubagentTokens = ptr(u.SubagentTokens)
					rec.ReportedToolUses = ptr(u.ToolUses)
					rec.ReportedDurationMs = ptr(u.DurationMs)
				}
			}
		}
		if err := db.InsertRun(rec); err != nil {
			fmt.Fprintf(os.Stderr, "loom: failed to record %s: %v\n", path, err)
			continue
		}
		if err := recordOccupancyAndUsage(db, path, lookup, rs); err != nil {
			fmt.Fprintf(os.Stderr, "loom: failed to record occupancy/usage for %s: %v\n", path, err)
			// The runs row above is already stored with the current size and feature
			// version, so on its own this failure is permanent: NeedsIngest answers
			// "no" from here on and the child rows never arrive. Mark the row for a
			// re-read instead. Non-fatal in turn - a report that cannot record the
			// child rows and cannot ask for a retry either is still a report.
			if err := db.InvalidateRun(path); err != nil {
				fmt.Fprintf(os.Stderr, "loom: could not mark %s for re-read: %v\n", path, err)
			}
		}
	}
	return nil
}

func ptr[T any](v T) *T { return &v }

// recordOccupancyAndUsage writes rs's tool_usage, compaction, and
// asset_usage rows (B7b, B7a/#39). One RunIDByPath lookup shared across
// all three, rather than a separate lookup per table for a row InsertRun
// just wrote a moment earlier in this same loop iteration - found by code
// review as a redundant-query smell, not a correctness bug, but free to fix
// in the same pass.
func recordOccupancyAndUsage(db *ledger.DB, path string, lookup ledger.AssetLookup, rs ingest.RunSummary) error {
	runID, err := db.RunIDByPath(path)
	if err != nil {
		return err
	}
	if err := db.ReplaceToolUsage(runID, rs.ToolUsage); err != nil {
		return err
	}
	if err := db.ReplaceDailyUsage(runID, rs.Daily); err != nil {
		return err
	}
	if err := db.ReplaceContext(runID, rs.PeakContext, rs.StartContext, rs.ContextBands); err != nil {
		return err
	}
	if err := db.InsertCompactions(runID, rs.Compactions); err != nil {
		return err
	}
	// A skill invoked under a name discovery has not seen, or a file outside
	// any known asset's path, resolves to nothing - this answers "was a
	// known asset used", not "what files exist". Requires discovery to
	// have found something at least once (an empty lookup resolves every
	// signal to nothing), the same precondition #38's staleness check
	// already has.
	touches := lookup.Resolve(rs.SkillTouches, rs.FileTouches)
	return db.ReplaceAssetUsage(runID, touches)
}

func printReport(s ledger.Summary) {
	fmt.Printf("Runs ingested:   %d (%d sessions, %d agents)\n", s.TotalRuns, s.SessionRuns, s.AgentRuns)
	fmt.Printf("Weighted cost:   %.0f (relative units - see docs/design.md, not real currency)\n", s.TotalWeightedCost)
	printCostByKind(s)
	fmt.Printf("Tool uses:       %d\n", s.TotalToolUses)
	fmt.Printf("Tool denials:    %d\n", s.TotalDenials)
	fmt.Printf("User feedback:   %d\n", s.TotalFeedback)

	// Concentration first: it changes how every breakdown below should be
	// read. If a handful of runs are nearly all the cost, the averages are
	// describing the tail, not the typical case.
	if len(s.Concentration) > 0 && s.TotalRuns > 1 {
		fmt.Println()
		fmt.Println("Cost concentration:")
		for _, c := range s.Concentration {
			if c.N >= s.TotalRuns {
				break
			}
			fmt.Printf("  top %-2d of %d runs   %5.1f%% of total\n", c.N, s.TotalRuns, c.Share*100)
		}
	}

	printGroup(s, "By model:", modelBlindNote, len(s.ByModel), func(i int) (string, int, float64, float64) {
		m := s.ByModel[i]
		model := m.Model
		if model == "" {
			// Matches "By agent type:" below rather than a blank row a reader
			// could mistake for a rendering bug (issue #86).
			model = "(unattributed)"
		}
		return model, m.Runs, m.WeightedCost, m.PerRun
	})

	if len(s.ByLane) > 1 {
		printGroup(s, "By lane:", "", len(s.ByLane), func(i int) (string, int, float64, float64) {
			l := s.ByLane[i]
			return ingest.LaneDisplay(l.Lane), l.Runs, l.WeightedCost, l.PerRun
		})
	}

	if len(s.ByAgentType) > 0 {
		printGroup(s, "By agent type:", "", len(s.ByAgentType), func(i int) (string, int, float64, float64) {
			a := s.ByAgentType[i]
			name := a.AgentType
			if name == "" {
				name = "(unattributed)"
			}
			return name, a.Runs, a.WeightedCost, a.PerRun
		})
	}

	if len(s.TopRuns) > 0 && s.TotalRuns > 1 {
		fmt.Println()
		fmt.Println("Most expensive runs:")
		fmt.Println(modelBlindNote)
		for _, r := range s.TopRuns {
			model := r.Model
			if model == "" {
				model = "(unattributed)"
			}
			label := model
			if r.AgentType != "" {
				label = r.AgentType + " / " + model
			}
			fmt.Printf("  %5.1f%%  %-30s %12.0f  %s\n", r.Share*100, label, r.WeightedCost, filepath.Base(r.Path))
			if d := describeRun(r); d != "" {
				fmt.Printf("          %s\n", d)
			}
		}
	}

	if s.AgentRuns > 0 {
		fmt.Println()
		fmt.Printf("%d/%d agent runs have a reported subagent_tokens figure from their parent's\n", s.UnreconciledAgents, s.AgentRuns)
		fmt.Println("task-notification. This is NOT reconciled against the weighted cost above -")
		fmt.Println("see docs/transcript-schema.md, \"Reconciliation does NOT hold\".")
	}
}

// describeRun is the one-line account of why a listed run cost what it did:
// how many tool calls, how long the session stayed alive (resumes included),
// how often it was compacted, and how much of its tool output was images or
// documents. Empty when the run has none of it to say.
func describeRun(r ledger.RunCost) string {
	var parts []string
	if r.ToolUses > 0 {
		parts = append(parts, fmt.Sprintf("%d tool calls", r.ToolUses))
	}
	switch {
	case r.SpanHours >= 48:
		parts = append(parts, fmt.Sprintf("alive %.0f days", r.SpanHours/24))
	case r.SpanHours >= 1.5:
		parts = append(parts, fmt.Sprintf("alive %.0f hours", r.SpanHours))
	case r.SpanHours >= 1:
		parts = append(parts, "alive about an hour")
	}
	if r.Compactions > 0 {
		parts = append(parts, fmt.Sprintf("compacted %dx", r.Compactions))
	}
	if r.MediaBytes > 0 {
		parts = append(parts, fmt.Sprintf("%s images/documents", formatBytes(r.MediaBytes)))
	}
	return strings.Join(parts, ", ")
}

// printCostByKind shows what the headline figure is actually made of. A bare
// nine-digit total has no reference point, and hides the most useful fact
// about a corpus: spend dominated by cheap cached input and spend dominated by
// expensive fresh output look identical in the total and imply opposite
// actions (issue #9).
func printCostByKind(s ledger.Summary) {
	if len(s.CostByKind) == 0 || s.TotalWeightedCost == 0 {
		return
	}
	fmt.Println("  made up of:")
	for _, k := range s.CostByKind {
		if k.Tokens == 0 {
			continue
		}
		fmt.Printf("    %-12s %5.1f%%  %15d tokens x %.2f\n", k.Kind, k.Share*100, k.Tokens, weightFor(k.Kind))
	}
}

// weightFor is display-only, reading the same exported constants the cost
// function uses so the printed multiplier cannot drift from the real one.
func weightFor(kind string) float64 {
	switch kind {
	case "input":
		return ingest.WeightInput
	case "output":
		return ingest.WeightOutput
	case "cache read":
		return ingest.WeightCacheRead
	default:
		return ingest.WeightCacheWrite
	}
}

// modelBlindNote is printed wherever runs of different models are compared or
// ranked. ingest.WeightedCost weights tokens by kind only, identically for every
// model, so these figures compare token volume, not price (issue #141).
const modelBlindNote = "  weighted tokens, same weights for every model: compares volume across models, not price (#141)"

// printGroup renders one grouped breakdown with both the total and the
// per-run figure. Per-run is shown because totals alone conflate "costs more
// each time" with "used more often", and can invert the real ordering when
// run counts differ (issue #10).
//
// note, when set, is printed under the heading. The by-model group uses it to say
// its figures are weighted tokens with one set of weights for every model, so a
// model with a higher price per token is under-represented (issue #141).
func printGroup(s ledger.Summary, heading, note string, n int, row func(int) (string, int, float64, float64)) {
	if n == 0 {
		return
	}
	fmt.Println()
	fmt.Println(heading)
	if note != "" {
		fmt.Println(note)
	}
	fmt.Printf("  %-24s %6s %14s %14s\n", "", "runs", "total", "per run")
	for i := range n {
		name, runs, total, per := row(i)
		fmt.Printf("  %-24s %6d %14.0f %14.0f\n", name, runs, total, per)
	}
}

// pruneJournalRows drops rows for workflow orchestration journals. A ledger built
// before ingest.IsTranscript existed holds one run per
// `subagents/workflows/<id>/journal.jsonl`, with no model, no tokens and no tool
// calls. Nothing else removes them - reports, status and the MCP cost summary all
// count `runs` unfiltered, so they keep inflating the totals for as long as the
// ledger lives.
//
// Deliberately keyed on the one known-bad filename rather than on !IsTranscript,
// even though that reads as the more general fix. The complement of a whitelist
// has unbounded blast radius: if the host ever changes the subagent naming
// convention, or a ledger carries rows from a host that used a different one,
// every subagent run under subagents/ would be deleted with its child rows, and
// Walk would skip the same files so nothing would re-ingest them. A phantom row
// that survives is a wrong number; a wrongly deleted row is lost data. The paths
// go to stderr for the same reason - a count alone leaves no way to see what went.
//
// Keyed on the path shape rather than on cost, too: a genuinely zero-cost run
// (a subagent that produced no assistant turn) is real data and must survive.
func pruneJournalRows(db *ledger.DB) error {
	known, err := db.KnownRuns()
	if err != nil {
		return err
	}
	var journals []string
	for _, k := range known {
		if isJournalLedgerPath(k.Path) {
			journals = append(journals, k.Path)
		}
	}
	if len(journals) == 0 {
		return nil
	}
	deleted, err := db.DeleteRuns(journals)
	if err != nil {
		return err
	}
	reportPruned(deleted, "pruned unmatchable ledger row")
	return nil
}

// planRelativeSupersessions works out which ledger rows stored under a relative
// path this walk has demonstrably replaced, keyed by the walked path that
// replaces them. It deletes nothing; commitSupersessions does that, once the
// replacements have been read.
//
// `loom report <relative root>` used to store whatever it walked, and paths are
// compared as text everywhere, so now that both entry points absolutise, such a
// row can never match a walked file again: it reads as unseen and unexplained at
// once, and the next report inserts a second row for the same file under its
// absolute name. It has to go, and it cannot be repaired in place instead - the
// working directory it was relative to is not recorded anywhere, and resolving it
// against whatever the cwd happens to be now is precisely the inference this
// command spent several rounds removing.
//
// What separates this from the journal prune is that the row is a full transcript
// with tool_usage, compaction and asset_usage rows hanging off it, so "delete it,
// the walk will bring it back" is an assumption and not a fact. An earlier version
// of this ran before the walk and stated that premise as though it were free.
// Measured, it was wrong three ways, and the worst of them is silent:
//
//   - Once one report has run since the root was absolutised, the ledger holds two
//     rows for the same file and every child row is still attached to the relative
//     one - tool_use_id and boundary_uuid are globally unique and insert with ON
//     CONFLICT DO NOTHING, so the second row's inserts were all no-ops. Deleting
//     the relative row takes those children with it, and NeedsIngest then vetoes
//     re-reading the file because the absolute row's size already matches. The
//     occupancy and asset-usage data is gone for good, across any number of later
//     reports, and nothing says so. Losing asset_usage is worse than losing a
//     number: propose.retireStaleAssets falls back to first_seen when an asset has
//     no usage row, so it starts offering live assets for retirement as never-used.
//   - A narrowed root (`loom report <root>/one-project`) deleted the relative rows
//     of every other project, which it was never going to walk or re-ingest.
//   - A root that is absent or on an unmounted volume deleted every relative row
//     and then failed on the lstat, leaving nothing to restore them from. That one
//     also broke a promise made two lines apart in `loom status`, which says an
//     unreadable row means "not data loss".
//
// So the delete needs a positive signal, and the signal is the walk itself: a
// walked path that ends in this row's path. Matched against the walk rather than
// against the filesystem because the walk is the thing that does the replacing,
// and a suffix is sound here - a relative row's text is whatever Walk handed back
// under a relative root, which is always a tail of that file's real absolute path.
// Ambiguity is left alone rather than guessed at: if two walked files could both be
// this row, nothing here can say which, so the row survives and `loom status` goes
// on reporting it.
//
// wholeCorpus is what makes that ambiguity check mean anything, and skipping it is
// a fourth way to lose the same data. The count is taken over the walk, so a walk
// that covers one project can see one candidate where the corpus holds two: given
// <root>/dup/sess.jsonl and <root>/old/dup/sess.jsonl, a relative row dup/sess.jsonl
// is correctly kept under the full root and would be confidently mismatched under
// `loom report <root>/old` - deleted, with its child rows, and its history credited
// to a file that already has a row of its own. A narrowed walk is not evidence about
// the corpus, so it does not get to supersede anything. It still walks and ingests
// normally; the migration is simply a full-root job.
//
// The matched paths are returned rather than deleted here, so the caller can read
// the replacements first and commit only the ones that read - see
// commitSupersessions. Both halves are needed: deleting without the forced re-read
// leaves the child rows gone, which is the first bullet above.
// known is fetched once by the caller and passed to both this and
// planSymlinkSupersessions, rather than each querying it independently
// (found by code review: ingestAll was running the same
// `SELECT path, size_bytes, feature_version FROM runs` query twice on every
// report).
func planRelativeSupersessions(known []ledger.KnownRun, walked []string, wholeCorpus bool) map[string][]string {
	if !wholeCorpus {
		return nil
	}

	// Keyed on the replacement, valued on the rows it replaces: the caller needs
	// the walked path to force a re-read, and the commit needs the rows to delete.
	//
	// A slice rather than a single row, because one walked path can legitimately
	// replace more than one: two relative spellings of the same file (`p/s.jsonl`
	// and `s.jsonl`, written from two different working directories) are both tails
	// of it. A plain map dropped all but the last, and since child rows are
	// first-seen-wins it was usually the row *holding* the tool calls that
	// survived, so the forced re-read attached nothing and the occupancy stayed
	// orphaned until some later report happened to plan the survivor on its own.
	superseded := map[string][]string{}
	for _, k := range known {
		if filepath.IsAbs(k.Path) {
			continue
		}
		replacement, ok := soleWalkedPathEndingIn(walked, k.Path)
		if !ok {
			continue
		}
		superseded[replacement] = append(superseded[replacement], k.Path)
	}
	return superseded
}

// commitSupersessions deletes the superseded rows whose replacement actually
// read - shared by both planRelativeSupersessions and (issue #88)
// planSymlinkSupersessions, since neither cares what the old row's path
// looked like once a replacement has been confirmed to read: only that a
// walked file superseded it and that the read succeeded. Split from the
// planning half so the delete cannot outrun the read: see the caller for
// why it has to sit between the read and the inserts rather than before
// either.
func commitSupersessions(db *ledger.DB, superseded map[string][]string, read map[string]ingest.RunSummary) error {
	var rows, replacements []string
	for replacement, replaced := range superseded {
		if _, ok := read[replacement]; !ok {
			continue
		}
		for _, row := range replaced {
			rows = append(rows, row)
			replacements = append(replacements, replacement)
		}
	}
	if len(rows) == 0 {
		return nil
	}
	deleted, err := db.DeleteRuns(rows)
	if err != nil {
		return err
	}
	// Names both paths. An earlier version printed only the deleted relative row
	// next to the words "re-reading", so the line named the row that had just
	// stopped existing and never named the file being read - in output whose whole
	// purpose is making a change to the ledger explainable.
	gone := map[string]bool{}
	for _, p := range deleted {
		gone[p] = true
	}
	for i, row := range rows {
		if gone[row] {
			fmt.Fprintf(os.Stderr, "loom: replaced ledger row %s with %s, re-reading\n", row, replacements[i])
		}
	}
	return nil
}

// soleWalkedPathEndingIn finds the one walked path that rel is a tail of, and
// reports false when there is no such path or more than one. Zero means the walk
// cannot replace that row, so it must not be deleted; more than one means the row
// is genuinely ambiguous, and a coin toss between two real files is worse than
// leaving a row `loom status` already reports. The count is only as good as the
// walk it is taken over - see planRelativeSupersessions on wholeCorpus.
func soleWalkedPathEndingIn(walked []string, rel string) (string, bool) {
	suffix := string(filepath.Separator) + filepath.Clean(rel)
	var found string
	n := 0
	for _, p := range walked {
		if strings.HasSuffix(p, suffix) {
			found = p
			n++
		}
	}
	return found, n == 1
}

// planSymlinkSupersessions is planRelativeSupersessions' twin for issue #88:
// a projects root reachable by more than one absolute spelling (a
// symlinked ~/.claude, say) produces a second, textually unrelated row for
// the same real file rather than a relative one, so soleWalkedPathEndingIn's
// suffix match can never find it - file identity (os.SameFile) can. Same
// shape, same ambiguity rule, same wholeCorpus gate, and the same two-phase
// plan/commit split for the same reason: deleting a row before its
// replacement has actually read would lose the child rows with nothing to
// re-attach them to if the read then failed.
//
// Only absolute rows the walk did not itself reproduce verbatim are
// candidates - a row the walk returned under the exact same spelling is the
// survivor, not something superseded by its own replacement.
//
// Bucketed by size before any identity check (found by code review): a
// naive per-row scan of the whole walked list turned a report with N
// absolute-but-unwalked rows (a relocated CLAUDE_CONFIG_DIR, a backup
// mount, anything loom status already calls "in ledger, outside root" or
// "unexplained") and M walked transcripts into N*M stat syscalls, every
// report, forever. Two paths naming the same real file are stat-ing the
// same inode, so they always report the same size - grouping walked paths
// by size first is a lossless pre-filter (os.SameFile below still makes the
// real decision) that costs one pass over the walk instead of one pass per
// candidate row, and needs no platform-specific inode field to do it.
func planSymlinkSupersessions(known []ledger.KnownRun, walked []string, wholeCorpus bool) map[string][]string {
	if !wholeCorpus {
		return nil
	}
	walkedSet := map[string]bool{}
	bySize := map[int64][]string{}
	for _, p := range walked {
		walkedSet[p] = true
		if fi, err := os.Stat(p); err == nil {
			bySize[fi.Size()] = append(bySize[fi.Size()], p)
		}
	}

	superseded := map[string][]string{}
	for _, k := range known {
		if !filepath.IsAbs(k.Path) || walkedSet[k.Path] {
			continue
		}
		oldInfo, err := os.Stat(k.Path)
		if err != nil {
			// Nothing to compare identity against, so there is nothing to
			// supersede with - not an error, k.Path simply is not
			// resolvable right now (see loom status's "in ledger,
			// unreadable").
			continue
		}
		replacement, ok := soleAmongSameFile(bySize[oldInfo.Size()], oldInfo)
		if !ok {
			continue
		}
		superseded[replacement] = append(superseded[replacement], k.Path)
	}
	return superseded
}

// soleAmongSameFile is soleWalkedPathEndingIn's twin, keyed on file identity
// (os.SameFile) instead of a path suffix: a symlinked root's two absolute
// spellings share no textual relationship at all, so a suffix match can
// never see the collision a stat can (issue #88). candidates is expected to
// already be narrowed to paths sharing old's size - see
// planSymlinkSupersessions, the only caller - so this only pays for a stat
// per genuine candidate, not per walked path. Same ambiguity rule as its
// sibling: zero or more than one match means old is left alone rather than
// guessed at.
func soleAmongSameFile(candidates []string, old os.FileInfo) (string, bool) {
	var found string
	n := 0
	for _, p := range candidates {
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		if os.SameFile(old, fi) {
			found = p
			n++
		}
	}
	return found, n == 1
}

// reportPruned names what was deleted, not what was a candidate. DeleteRuns skips
// a path with no row rather than failing, so the two lists can differ, and
// printing the candidates claims prunes that did not happen - in output whose
// whole purpose is making a drop in the run count explainable.
//
// The reachable cause is a second `loom report` on the same ledger, and it
// involves no lock contention at all: KnownRuns runs outside any transaction,
// DeleteRuns opens its own, and a concurrent prune that commits in that window
// leaves our SELECT with no row to find. (An earlier version of this comment
// claimed the opposite - that such a race would surface as SQLITE_BUSY - and also
// offered a duplicate candidate path as the cause, which runs.path being UNIQUE
// makes impossible. Both wrong.)
func reportPruned(deleted []string, what string) {
	for _, p := range deleted {
		fmt.Fprintf(os.Stderr, "loom: %s %s\n", what, p)
	}
}

// isJournalLedgerPath reports whether a ledger row is a workflow orchestration
// journal. Not conditioned on the path being absolute: a relative journal row is
// doubly unmatchable, and letting the relative pass have it would leave it in the
// ledger forever, since no walk will ever produce the replacement that pass
// requires.
func isJournalLedgerPath(path string) bool {
	return filepath.Base(path) == "journal.jsonl" && !ingest.IsTranscript(path)
}

// isPrunableLedgerPath reports whether a ledger row's path is one no walk can
// match, in either of the two ways. Shared with `loom status`, which tells the
// user a report clears these rows: keying both on one predicate is what keeps
// that claim from drifting. It is not a hypothetical - status's first version
// inferred "not a transcript" from "Walk did not return it", which counted every
// row outside a narrowed root as prunable and pointed them at a remedy that would
// never touch them.
//
// What the two callers do with a true answer is deliberately not the same, and
// status's wording has to stay inside the weaker of the two. A journal is deleted
// outright; a relative row is deleted only once the walk has produced its
// replacement, so under a narrowed root a relative row can classify as prunable
// here and correctly survive the report. Both are still "no walk can match this",
// which is what this predicate answers and all that the label claims.
func isPrunableLedgerPath(path string) bool {
	return isJournalLedgerPath(path) || !filepath.IsAbs(path)
}

// takeBy removes `--by <day|week|month>` from args and returns its value. It is
// taken out before the shared parser so `loom ingest` and `loom status`, which
// share that parser, do not grow a flag that means nothing to them.
func takeBy(args []string) (string, []string, error) {
	var by string
	rest := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] != "--by" {
			rest = append(rest, args[i])
			continue
		}
		if i+1 >= len(args) {
			return "", nil, fmt.Errorf("--by needs a value: day, week or month")
		}
		by = args[i+1]
		i++
		switch by {
		case "day", "week", "month":
		default:
			return "", nil, fmt.Errorf("--by %q: want day, week or month", by)
		}
	}
	return by, rest, nil
}

// periodKey maps a UTC YYYY-MM-DD day to its period label. Labels sort in time
// order: the day itself, an ISO week ("2026-W45"), or a month ("2026-11").
func periodKey(by string) func(string) string {
	switch by {
	case "week":
		return func(day string) string {
			t, err := time.Parse(time.DateOnly, day)
			if err != nil {
				return day
			}
			y, w := t.ISOWeek()
			return fmt.Sprintf("%04d-W%02d", y, w)
		}
	case "month":
		return func(day string) string {
			if len(day) >= 7 {
				return day[:7]
			}
			return day
		}
	default:
		return func(day string) string { return day }
	}
}

// printPeriods renders the roll-up. Shares are of the whole ledger's weighted
// cost, so a dated total that falls short of 100% is the undated part, shown on
// its own line rather than spread over periods it cannot be placed in.
func printPeriods(by string, periods []ledger.PeriodCost, undated ledger.Undated, total float64) {
	fmt.Println()
	fmt.Printf("By %s (UTC):\n", by)
	fmt.Println(modelBlindNote)
	if len(periods) == 0 && undated.WeightedCost == 0 {
		fmt.Println("  no dated usage yet; it fills in as transcripts are read")
		return
	}
	fmt.Printf("  %-12s %6s %14s %7s\n", "", "runs", "weighted", "share")
	share := func(c float64) float64 {
		if total == 0 {
			return 0
		}
		return 100 * c / total
	}
	for _, p := range periods {
		fmt.Printf("  %-12s %6d %14.0f %6.1f%%\n", p.Period, p.Runs, p.WeightedCost, share(p.WeightedCost))
	}
	if undated.WeightedCost > 0 {
		fmt.Printf("  %-12s %6d %14.0f %6.1f%%\n", "undated", undated.Runs, undated.WeightedCost, share(undated.WeightedCost))
		fmt.Println("  undated: runs that span several days and whose transcript was deleted before per-day")
		fmt.Println("  data existed, so their cost cannot be split by day. Shown apart, not spread or guessed.")
	}
}
