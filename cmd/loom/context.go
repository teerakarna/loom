package main

import (
	"cmp"
	"fmt"
	"os"
	"slices"

	"github.com/teerakarna/loom/internal/ingest"
	"github.com/teerakarna/loom/internal/ledger"
)

// runContext reports on context occupancy: what filled the window, and what
// compaction cost (docs/design.md, B7b). Deliberately read-only, same reason
// as `loom status` - this answers "what does the ledger already know",
// never "go find out"; run `loom report` first to ingest.
func runContext(args []string) error {
	// issue #94: shared parseArgs (cmd/loom/args.go), replacing this
	// command's own loop, which silently ignored anything that wasn't
	// "--lane" instead of rejecting it - a typo'd flag ran the command as
	// if it had been given no lane at all, with no error.
	_, _, flags, err := parseArgs(args, "usage: loom context [--lane <lane>]", false,
		map[string]string{"--lane": "see `loom status` for the lanes in your ledger"}, "--lane")
	if err != nil {
		return err
	}
	lane := flags["--lane"]

	ledgerPath, err := defaultLedgerPath()
	if err != nil {
		return err
	}
	db, err := ledger.Open(ledgerPath)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	r, err := db.Occupancy()
	if lane != "" {
		r, err = db.OccupancyForLane(lane)
	}
	if err != nil {
		return err
	}
	var src *breakdownSource
	if lane != "" {
		s := newBreakdownSource(db.UsageSummary, func() (map[string]bool, error) {
			l, err := db.BuildAssetLookup()
			return l.Paths, err
		})
		src = &s
	}
	printOccupancy(r, lane, src)
	return nil
}

func printOccupancy(r ledger.OccupancyReport, lane string, src *breakdownSource) {
	if lane != "" {
		fmt.Printf("Lane: %s\n\n", ingest.LaneDisplay(lane))
	}

	if len(r.ByTool) == 0 && r.CompactionCount == 0 && r.Context.Sessions == 0 {
		fmt.Println("Nothing recorded yet. Run `loom report` to ingest.")
		return
	}

	if len(r.ByTool) == 0 {
		fmt.Println("Tool output: none recorded.")
	} else {
		fmt.Println("Tool output, by bucket:")
		for _, b := range r.ByBucket {
			fmt.Printf("  %-14s %8d calls  %12s%s\n", b.ToolName, b.Calls, formatBytes(b.ResultBytes), mediaNote(b))
		}

		fmt.Println()
		fmt.Println("Tool output, by tool (top 10):")
		n := len(r.ByTool)
		if n > 10 {
			n = 10
		}
		for _, t := range r.ByTool[:n] {
			fmt.Printf("  %-30s %8d calls  %12s%s\n", t.ToolName, t.Calls, formatBytes(t.ResultBytes), mediaNote(t))
		}
	}

	fmt.Println()
	printContextSize(r.Context)
	printStartingContext(r.Context, lane)
	if lane != "" && src != nil && len(r.Context.Starts) > 0 {
		all := groupStarts(r.Context.Starts, func(ledger.SessionStart) string { return "all" })[0]
		first, last := startRange(r.Context.Starts)
		if err := printBreakdown(os.Stdout, lane, all.median(), first, last, *src); err != nil {
			fmt.Printf("\n  Breakdown: unavailable, %v\n", err)
		}
	}

	fmt.Println()
	if r.CompactionCount == 0 {
		fmt.Println("Compaction: none recorded.")
		return
	}
	fmt.Printf("Compaction: %d event(s), %s dropped, %s wall clock\n",
		r.CompactionCount, formatTokens(r.CompactionDroppedTokens), formatDuration(r.CompactionWallClockMs))
	fmt.Println("  (dropped tokens are as reported per event, pre minus post - see")
	fmt.Println("   docs/design.md, B7b, for why the host's own cumulative figure is not summed)")
}

// mediaNote says how much of a row is images and documents, which stay in
// context and are re-read on every later turn, so a reader can tell a large
// file from a large screenshot. Empty when there is none.
func mediaNote(r ledger.ToolOutputRow) string {
	if r.MediaBytes == 0 {
		return ""
	}
	return fmt.Sprintf("  (of which %s images/documents)", formatBytes(r.MediaBytes))
}

// formatBytes renders a byte count for display - a measured figure, never a
// token estimate (docs/design.md, B7b: "bytes are not tokens" stays true at
// the display edge too, so this never silently becomes a token count).
func formatBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// formatTokens is a plain grouped-free integer - no unit conversion, unlike
// formatBytes, because a token count really is a token count here (reported
// directly by the host's own compactMetadata, not derived from bytes).
func formatTokens(n int64) string {
	return fmt.Sprintf("%d tokens", n)
}

func formatDuration(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	s := float64(ms) / 1000
	if s < 60 {
		return fmt.Sprintf("%.1fs", s)
	}
	return fmt.Sprintf("%.1fmin", s/60)
}

// printContextSize shows how context size is spread over sessions: where they
// peaked, where their responses and cost fell, and where compactions fired. A
// band is an absolute size, so it does not depend on the window.
func printContextSize(c ledger.ContextReport) {
	if c.Sessions == 0 {
		fmt.Println("Context size: no sessions recorded. Run `loom report` to ingest.")
		return
	}
	var responses int64
	var cost float64
	var compactions int
	for i := 0; i < ingest.NumContextBands; i++ {
		responses += c.Responses[i]
		cost += c.WeightedCost[i]
		compactions += c.Compactions[i]
	}
	fmt.Printf("Context size, %d session(s): median peak %d tokens, largest %d\n", c.Sessions, c.PeakMedian, c.PeakMax)
	fmt.Println("  (input + cache read + cache write per response; sessions whose transcript was gone before this was first read are not counted)")
	fmt.Printf("  %-10s %9s %10s %10s %10s %12s\n", "band", "peak here", "responses", "% of resp", "% of cost", "compactions")
	for i := 0; i < ingest.NumContextBands; i++ {
		fmt.Printf("  %-10s %9d %10d %10s %10s %12d\n", ingest.ContextBandLabel(i),
			c.PeakByBand[i], c.Responses[i],
			share(float64(c.Responses[i]), float64(responses)), share(c.WeightedCost[i], cost), c.Compactions[i])
	}
	fmt.Printf("  %-10s %9d %10d %10s %10s %12d\n", "total", c.Sessions, responses, share(float64(responses), float64(responses)), share(cost, cost), compactions)
	fmt.Println("  (shares are rounded, so a column can miss 100% by a point; compactions are those with a recorded size, and include sessions whose transcript is gone)")
	fmt.Println("  (shares are volume across every model, and cost is relative units, not price:")
	fmt.Println("   see docs/design.md. A resumed session's replayed history is not counted twice; a fork's copied history is.)")
}

func share(part, whole float64) string {
	if whole == 0 {
		return "-"
	}
	return fmt.Sprintf("%.0f%%", 100*part/whole)
}

// Caps on the two starting-context tables (constraint 10).
const (
	startLanesShown = 10
	startWeeksShown = 12
)

// startGroup is the starting context of the sessions under one label.
type startGroup struct {
	label  string
	tokens []int64 // sorted
}

func (g startGroup) median() int64 {
	n := len(g.tokens)
	if n%2 == 1 {
		return g.tokens[n/2]
	}
	return (g.tokens[n/2-1] + g.tokens[n/2]) / 2
}

// groupStarts collects starting sizes by key, each group's sizes sorted. Groups
// come back in no particular order.
func groupStarts(starts []ledger.SessionStart, key func(ledger.SessionStart) string) []startGroup {
	byKey := map[string][]int64{}
	for _, s := range starts {
		k := key(s)
		byKey[k] = append(byKey[k], s.Tokens)
	}
	groups := make([]startGroup, 0, len(byKey))
	for k, v := range byKey {
		slices.Sort(v)
		groups = append(groups, startGroup{label: k, tokens: v})
	}
	return groups
}

// printStartingContext shows what sessions had in context before any work: per
// lane, and per week so that a step change shows. With --lane the lane table
// would be the total again, so it is left out.
func printStartingContext(c ledger.ContextReport, lane string) {
	if c.Sessions == 0 {
		return
	}
	fmt.Println()
	if len(c.Starts) == 0 {
		fmt.Println("Starting context: none recorded. Run `loom report` to ingest.")
		return
	}
	row := func(label string, g startGroup) {
		fmt.Printf("  %-40s %9d %9d %9d %9d\n", label, len(g.tokens), g.median(), g.tokens[0], g.tokens[len(g.tokens)-1])
	}
	head := func(label string) {
		fmt.Printf("  %-40s %9s %9s %9s %9s\n", label, "sessions", "median", "min", "max")
	}

	all := groupStarts(c.Starts, func(ledger.SessionStart) string { return "all" })[0]
	fmt.Printf("Starting context, %d session(s): measured tokens in the first response's input\n", len(all.tokens))
	fmt.Println("  (most of it is the host's own prompt and tool definitions; resumed and compacted-into sessions are left out,")
	fmt.Println("   as are those whose transcript was gone before this was first read. A fork counts with its parent's start.)")
	head("")
	row("all", all)

	if lane == "" {
		lanes := groupStarts(c.Starts, func(s ledger.SessionStart) string { return s.Lane })
		slices.SortFunc(lanes, func(a, b startGroup) int {
			return cmp.Or(cmp.Compare(len(b.tokens), len(a.tokens)), cmp.Compare(a.label, b.label))
		})
		fmt.Println()
		head("lane")
		for i, g := range lanes {
			if i == startLanesShown {
				fmt.Printf("  (%d more lane(s) not shown; --lane shows one)\n", len(lanes)-i)
				break
			}
			row(ingest.LaneDisplay(g.label), g)
		}
	}

	weeks, undated, earlier := weekStarts(c.Starts)
	fmt.Println()
	head("week (UTC)")
	if earlier > 0 {
		fmt.Printf("  (%d earlier week(s) not shown)\n", earlier)
	}
	for _, g := range weeks {
		row(g.label, g)
	}
	if undated != nil {
		row(undated.label, *undated)
	}
}

// weekStarts groups starting sizes by ISO week, oldest first, keeping the
// latest startWeeksShown and counting the rest. Sessions with no date are not a
// week, so they come back on their own and are never counted as an old one.
func weekStarts(starts []ledger.SessionStart) (weeks []startGroup, undated *startGroup, earlier int) {
	week := periodKey("week")
	groups := groupStarts(starts, func(s ledger.SessionStart) string {
		if s.Day == "" {
			return ""
		}
		return week(s.Day)
	})
	for _, g := range groups {
		if g.label == "" {
			g.label = "(undated)"
			undated = &g
			continue
		}
		weeks = append(weeks, g)
	}
	slices.SortFunc(weeks, func(a, b startGroup) int { return cmp.Compare(a.label, b.label) })
	if n := len(weeks) - startWeeksShown; n > 0 {
		earlier, weeks = n, weeks[n:]
	}
	return weeks, undated, earlier
}
