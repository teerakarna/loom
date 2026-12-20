package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/teerakarna/loom/internal/asset"
	"github.com/teerakarna/loom/internal/ledger"
)

// breakdownSource is where the starting-context breakdown looks. root, home and
// cwd are injected so a test never reads the real machine. err is why the
// source could not be resolved; usage is read only once the lane matches.
type breakdownSource struct {
	root, home, cwd string
	err             error
	usage           func() (map[string]ledger.AssetUsageSummary, error)
}

type breakdownRow struct {
	label  string
	chars  int
	suffix string
}

func estTokens(chars int) int { return chars / 4 }

// instructionChain lists the CLAUDE.md files a session started in cwd reads:
// the user-global one, then each directory from root down to cwd.
func instructionChain(root, home, cwd string) []string {
	paths := []string{filepath.Join(home, ".claude", "CLAUDE.md")}
	dirs := []string{cwd}
	for d := cwd; d != root && filepath.Dir(d) != d; {
		d = filepath.Dir(d)
		dirs = append(dirs, d)
	}
	slices.Reverse(dirs)
	for _, d := range dirs {
		for _, p := range []string{filepath.Join(d, "CLAUDE.md"), filepath.Join(d, ".claude", "CLAUDE.md")} {
			if !slices.Contains(paths, p) {
				paths = append(paths, p)
			}
		}
	}
	return paths
}

func fileChars(path string) (int, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	return len([]rune(string(b))), true
}

// printBreakdown writes the per-part estimate under the starting-context
// section. lane is the lane asked for; measured is its median starting size.
// Lanes are compared as whole slugs and never turned back into a path.
func printBreakdown(w io.Writer, lane string, measured int64, first, last string, src breakdownSource) error {
	if src.err != nil {
		return src.err
	}
	if lane != asset.ProjectSlug(src.cwd) {
		_, _ = fmt.Fprintf(w, "\n  Breakdown: run `loom context --lane %s` from that lane's directory to see one.\n", lane)
		return nil
	}

	var rows []breakdownRow
	var sum int
	add := func(r breakdownRow) {
		rows = append(rows, r)
		sum += estTokens(r.chars)
	}
	for _, p := range distinctExisting(instructionChain(src.root, src.home, src.cwd)) {
		if n, ok := fileChars(p); ok {
			add(breakdownRow{label: "instructions: " + p, chars: n})
		}
	}

	usage, usageErr := src.usage()
	locs := asset.DefaultLocations(src.home, src.cwd)
	skills, err := asset.Discover(asset.Locations{SkillDirs: distinctExisting(locs.SkillDirs)})
	if err != nil {
		return err
	}
	for _, a := range skills {
		if a.Kind != asset.KindSkill {
			continue
		}
		suffix := "  (uses unknown)"
		if usageErr == nil {
			suffix = fmt.Sprintf("  (%d use(s), all lanes)", usesOf(a.Path, usage))
		}
		add(breakdownRow{
			label:  "skill: " + a.Name,
			chars:  len([]rune(a.Name)) + len([]rune(a.Description)),
			suffix: suffix,
		})
	}

	for _, d := range locs.MemoryDirs {
		p := filepath.Join(d, "MEMORY.md")
		if n, ok := fileChars(p); ok {
			add(breakdownRow{label: "memory index: " + p, chars: n})
		}
	}

	_, _ = fmt.Fprintf(w, "\n  Breakdown for this lane: median %d tokens, measured, sessions %s\n", measured, dateRange(first, last))
	_, _ = fmt.Fprintln(w, "  (parts are estimates, chars/4, as of now from current files, not from when those sessions ran)")
	for _, r := range rows {
		_, _ = fmt.Fprintf(w, "    %8d  %s%s\n", estTokens(r.chars), r.label, r.suffix)
	}
	rest := int(measured) - sum
	_, _ = fmt.Fprintf(w, "    %8d  host and tools, not attributable (measured median minus the estimates above)\n", rest)
	if rest < 0 {
		_, _ = fmt.Fprintln(w, "    (negative: the estimates exceed the measurement)")
	}
	if usageErr != nil {
		_, _ = fmt.Fprintf(w, "    (use counts unavailable, %v)\n", usageErr)
	}
	return nil
}

// distinctExisting keeps the paths that exist, in order, dropping any that
// reach a file or directory already kept through another path (a symlink).
func distinctExisting(paths []string) []string {
	var kept []string
	var seen []os.FileInfo
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil || slices.ContainsFunc(seen, func(s os.FileInfo) bool { return os.SameFile(s, fi) }) {
			continue
		}
		seen = append(seen, fi)
		kept = append(kept, p)
	}
	return kept
}

// usesOf sums the uses recorded under path and under any other path that
// reaches the same file, since the ledger may have attributed a skill to the
// path that distinctExisting dropped.
func usesOf(path string, usage map[string]ledger.AssetUsageSummary) int {
	fi, err := os.Stat(path)
	if err != nil {
		return usage[path].Uses
	}
	n := 0
	for p, u := range usage {
		if p == path {
			n += u.Uses
		} else if other, err := os.Stat(p); err == nil && os.SameFile(fi, other) {
			n += u.Uses
		}
	}
	return n
}

func dateRange(first, last string) string {
	if first == "" {
		return "undated"
	}
	if first == last {
		return first
	}
	return first + " to " + last
}

// startRange is the earliest and latest dated session start in starts.
func startRange(starts []ledger.SessionStart) (first, last string) {
	for _, s := range starts {
		if s.Day == "" {
			continue
		}
		if first == "" || s.Day < first {
			first = s.Day
		}
		if s.Day > last {
			last = s.Day
		}
	}
	return first, last
}

func newBreakdownSource(usage func() (map[string]ledger.AssetUsageSummary, error)) breakdownSource {
	src := breakdownSource{root: string(filepath.Separator), usage: usage}
	if src.home, src.err = os.UserHomeDir(); src.err != nil {
		return src
	}
	src.cwd, src.err = os.Getwd()
	return src
}
