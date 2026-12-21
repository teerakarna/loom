package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/teerakarna/loom/internal/asset"
	"github.com/teerakarna/loom/internal/ledger"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fixture builds root/home/cwd under one temp dir.
func fixture(t *testing.T) breakdownSource {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	cwd := filepath.Join(root, "home", "proj")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	return breakdownSource{root: root, home: home, cwd: cwd, usage: usageOf(nil), tracked: trackedOf()}
}

func usageOf(m map[string]ledger.AssetUsageSummary) func() (map[string]ledger.AssetUsageSummary, error) {
	return func() (map[string]ledger.AssetUsageSummary, error) { return m, nil }
}

func trackedOf(paths ...string) func() (map[string]bool, error) {
	m := map[string]bool{}
	for _, p := range paths {
		m[p] = true
	}
	return func() (map[string]bool, error) { return m, nil }
}

func breakdown(t *testing.T, lane string, measured int64, src breakdownSource) string {
	t.Helper()
	var b bytes.Buffer
	if err := printBreakdown(&b, lane, measured, "2026-12-01", "2026-12-07", src); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestBreakdownMatchingLaneGetsOne(t *testing.T) {
	src := fixture(t)
	write(t, filepath.Join(src.home, ".claude", "CLAUDE.md"), strings.Repeat("a", 400))
	out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src)
	for _, want := range []string{"Breakdown for this lane", "measured", "2026-12-01 to 2026-12-07", "estimates", "100  instructions:", "900  host and tools, not attributable"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestBreakdownOtherLaneGetsOnlyAPointer(t *testing.T) {
	src := fixture(t)
	write(t, filepath.Join(src.home, ".claude", "CLAUDE.md"), strings.Repeat("a", 400))
	out := breakdown(t, "-some-other-lane", 1000, src)
	if strings.Contains(out, "instructions:") || strings.Contains(out, "not attributable") {
		t.Errorf("other lane got a breakdown:\n%s", out)
	}
	if !strings.Contains(out, "from that lane's directory") {
		t.Errorf("no pointer in:\n%s", out)
	}
}

func TestBreakdownMissingClaudeMdSkippedPresentCounted(t *testing.T) {
	src := fixture(t)
	write(t, filepath.Join(src.cwd, "CLAUDE.md"), strings.Repeat("b", 80))
	write(t, filepath.Join(src.cwd, ".claude", "CLAUDE.md"), strings.Repeat("c", 40))
	out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src)
	if !strings.Contains(out, filepath.Join(src.cwd, "CLAUDE.md")) || !strings.Contains(out, filepath.Join(src.cwd, ".claude", "CLAUDE.md")) {
		t.Errorf("present files not counted:\n%s", out)
	}
	if strings.Contains(out, filepath.Join(src.home, ".claude", "CLAUDE.md")) || strings.Contains(out, filepath.Join(src.root, "CLAUDE.md")) {
		t.Errorf("missing files listed:\n%s", out)
	}
	if !strings.Contains(out, "970  host") {
		t.Errorf("remainder should be 1000-20-10:\n%s", out)
	}
}

func TestBreakdownChainWalksRootToCwdWithoutDoubleCounting(t *testing.T) {
	src := fixture(t)
	write(t, filepath.Join(src.root, "CLAUDE.md"), "x")
	write(t, filepath.Join(src.home, ".claude", "CLAUDE.md"), "y")
	chain := instructionChain(src.root, src.home, src.cwd)
	n := 0
	for _, p := range chain {
		if p == filepath.Join(src.home, ".claude", "CLAUDE.md") {
			n++
		}
	}
	if n != 1 || chain[0] != filepath.Join(src.home, ".claude", "CLAUDE.md") || chain[1] != filepath.Join(src.root, "CLAUDE.md") {
		t.Errorf("chain = %v", chain)
	}
}

func TestBreakdownSkillCountsNameAndDescriptionNotBody(t *testing.T) {
	src := fixture(t)
	skill := filepath.Join(src.home, ".claude", "skills", "demo", "SKILL.md")
	write(t, skill, "---\nname: demo\ndescription: "+strings.Repeat("d", 96)+"\n---\n"+strings.Repeat("BODY", 5000))
	src.usage = usageOf(map[string]ledger.AssetUsageSummary{skill: {Uses: 7}})
	out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src)
	if !strings.Contains(out, "25  skill: demo  (7 use(s), all lanes)") {
		t.Errorf("want 25 tokens (100 chars) and 7 uses:\n%s", out)
	}
	if strings.Contains(out, "5000") || strings.Contains(out, "skill: demo  (0 use") {
		t.Errorf("body counted or use count lost:\n%s", out)
	}
}

func TestBreakdownMemoryIndexOnlyNotBodies(t *testing.T) {
	src := fixture(t)
	dir := filepath.Join(src.home, ".claude", "projects", asset.ProjectSlug(src.cwd), "memory")
	write(t, filepath.Join(dir, "MEMORY.md"), strings.Repeat("m", 200))
	write(t, filepath.Join(dir, "body.md"), strings.Repeat("z", 40000))
	out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src)
	if !strings.Contains(out, "50  memory index:") || strings.Contains(out, "body.md") || !strings.Contains(out, "950  host") {
		t.Errorf("memory:\n%s", out)
	}
}

func TestBreakdownNegativeRemainderShownNotClamped(t *testing.T) {
	src := fixture(t)
	write(t, filepath.Join(src.home, ".claude", "CLAUDE.md"), strings.Repeat("a", 4000))
	out := breakdown(t, asset.ProjectSlug(src.cwd), 600, src)
	if !strings.Contains(out, "-400  host and tools") || !strings.Contains(out, "estimates exceed the measurement") {
		t.Errorf("negative remainder:\n%s", out)
	}
}

func TestBreakdownPositiveRemainderHasNoNegativeNote(t *testing.T) {
	src := fixture(t)
	write(t, filepath.Join(src.home, ".claude", "CLAUDE.md"), strings.Repeat("a", 400))
	out := breakdown(t, asset.ProjectSlug(src.cwd), 600, src)
	if strings.Contains(out, "exceed") {
		t.Errorf("unexpected note:\n%s", out)
	}
}

func TestBreakdownSymlinkedHomeCountsFileOnce(t *testing.T) {
	src := fixture(t)
	write(t, filepath.Join(src.home, ".claude", "CLAUDE.md"), strings.Repeat("a", 400))
	link := filepath.Join(src.root, "linkhome")
	if err := os.Symlink(src.home, link); err != nil {
		t.Fatal(err)
	}
	src.home = link
	out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src)
	if n := strings.Count(out, "instructions:"); n != 1 {
		t.Errorf("one file reached by two paths counted %d times:\n%s", n, out)
	}
}

func TestBreakdownDistinctFilesWithSameContentBothCounted(t *testing.T) {
	src := fixture(t)
	write(t, filepath.Join(src.home, ".claude", "CLAUDE.md"), "same")
	write(t, filepath.Join(src.cwd, "CLAUDE.md"), "same")
	out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src)
	if n := strings.Count(out, "instructions:"); n != 2 {
		t.Errorf("two files counted %d times:\n%s", n, out)
	}
}

func TestBreakdownHomeLaneListsEachSkillOnce(t *testing.T) {
	src := fixture(t)
	src.cwd = src.home
	write(t, filepath.Join(src.home, ".claude", "skills", "demo", "SKILL.md"), "---\nname: demo\ndescription: d\n---\n")
	out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src)
	if n := strings.Count(out, "skill: demo"); n != 1 {
		t.Errorf("skill listed %d times from the home lane:\n%s", n, out)
	}
}

func TestBreakdownProjectAndHomeSkillsBothListed(t *testing.T) {
	src := fixture(t)
	write(t, filepath.Join(src.home, ".claude", "skills", "a", "SKILL.md"), "---\nname: a\ndescription: d\n---\n")
	write(t, filepath.Join(src.cwd, ".claude", "skills", "b", "SKILL.md"), "---\nname: b\ndescription: d\n---\n")
	out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src)
	if !strings.Contains(out, "skill: a") || !strings.Contains(out, "skill: b") {
		t.Errorf("want both skills:\n%s", out)
	}
}

func TestBreakdownOtherSlugGetsNoBreakdown(t *testing.T) {
	src := fixture(t)
	if out := breakdown(t, asset.ProjectSlug(src.cwd)+"-other", 1000, src); strings.Contains(out, "Breakdown for this lane") {
		t.Errorf("a different lane got a breakdown:\n%s", out)
	}
}

func TestBreakdownSourceErrorIsReturnedNotPrinted(t *testing.T) {
	src := fixture(t)
	src.err = os.ErrNotExist
	var b bytes.Buffer
	if err := printBreakdown(&b, asset.ProjectSlug(src.cwd), 1000, "", "", src); err == nil || b.Len() != 0 {
		t.Errorf("err = %v, out = %q", err, b.String())
	}
}

func TestBreakdownUsageNotReadForOtherLane(t *testing.T) {
	src := fixture(t)
	read := false
	src.usage = func() (map[string]ledger.AssetUsageSummary, error) { read = true; return nil, nil }
	breakdown(t, "-somewhere-else", 1000, src)
	if read {
		t.Error("usage was read for a lane that gets no breakdown")
	}
}

func TestBreakdownSymlinkedProjectSkillsDirListedOnce(t *testing.T) {
	src := fixture(t)
	home := filepath.Join(src.home, ".claude", "skills")
	write(t, filepath.Join(home, "demo", "SKILL.md"), "---\nname: demo\ndescription: d\n---\n")
	if err := os.MkdirAll(filepath.Join(src.cwd, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(home, filepath.Join(src.cwd, ".claude", "skills")); err != nil {
		t.Fatal(err)
	}
	out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src)
	if n := strings.Count(out, "skill: demo"); n != 1 {
		t.Errorf("skill listed %d times through a symlinked dir:\n%s", n, out)
	}
}

func TestBreakdownHomeSkillsBeforeProjectSkills(t *testing.T) {
	src := fixture(t)
	src.cwd = filepath.Join(src.root, "aaa")
	write(t, filepath.Join(src.home, ".claude", "skills", "h", "SKILL.md"), "---\nname: h\ndescription: d\n---\n")
	write(t, filepath.Join(src.cwd, ".claude", "skills", "p", "SKILL.md"), "---\nname: p\ndescription: d\n---\n")
	out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src)
	if h, p := strings.Index(out, "skill: h"), strings.Index(out, "skill: p"); h < 0 || p < 0 || h > p {
		t.Errorf("want home skill before project skill:\n%s", out)
	}
}

func TestBreakdownUsageErrorStillShowsEstimates(t *testing.T) {
	src := fixture(t)
	write(t, filepath.Join(src.cwd, "CLAUDE.md"), "x")
	src.usage = func() (map[string]ledger.AssetUsageSummary, error) { return nil, errors.New("locked") }
	out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src)
	if !strings.Contains(out, "instructions:") || !strings.Contains(out, "use counts unavailable, locked") {
		t.Errorf("want estimates plus a usage note:\n%s", out)
	}
}

func TestBreakdownUsageReadHasNoUnavailableNote(t *testing.T) {
	src := fixture(t)
	if out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src); strings.Contains(out, "unavailable") {
		t.Errorf("unexpected unavailable note:\n%s", out)
	}
}

func occupancyWithStart(lane string) ledger.OccupancyReport {
	var r ledger.OccupancyReport
	r.Context.Sessions = 1
	r.Context.Starts = []ledger.SessionStart{{Lane: lane, Day: "2026-12-01", Tokens: 1000}}
	return r
}

func TestOccupancyBreakdownErrorPrintsUnavailableAndContinues(t *testing.T) {
	src := fixture(t)
	src.err = errors.New("no cwd")
	out, _ := captureStdout(t, func() error { printOccupancy(occupancyWithStart("-x"), "-x", &src); return nil })
	if !strings.Contains(out, "Breakdown: unavailable, no cwd") || !strings.Contains(out, "Compaction:") {
		t.Errorf("want unavailable line and the rest of the report:\n%s", out)
	}
}

func TestOccupancyBreakdownOKHasNoUnavailableLine(t *testing.T) {
	src := fixture(t)
	lane := asset.ProjectSlug(src.cwd)
	out, _ := captureStdout(t, func() error { printOccupancy(occupancyWithStart(lane), lane, &src); return nil })
	if strings.Contains(out, "unavailable") || !strings.Contains(out, "Breakdown for this lane") || !strings.Contains(out, "Compaction:") {
		t.Errorf("want a breakdown and the rest of the report:\n%s", out)
	}
}

func TestBreakdownUsesRecordedUnderSymlinkedPathAreCounted(t *testing.T) {
	src := fixture(t)
	home := filepath.Join(src.home, ".claude", "skills")
	write(t, filepath.Join(home, "demo", "SKILL.md"), "---\nname: demo\ndescription: d\n---\n")
	if err := os.MkdirAll(filepath.Join(src.cwd, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(src.cwd, ".claude", "skills")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	src.usage = usageOf(map[string]ledger.AssetUsageSummary{filepath.Join(link, "demo", "SKILL.md"): {Uses: 12}})
	if out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src); !strings.Contains(out, "(12 use(s), all lanes)") {
		t.Errorf("uses recorded under the symlinked path were lost:\n%s", out)
	}
}

func TestBreakdownUsesOfAnotherSkillNotCounted(t *testing.T) {
	src := fixture(t)
	skills := filepath.Join(src.home, ".claude", "skills")
	write(t, filepath.Join(skills, "a", "SKILL.md"), "---\nname: a\ndescription: d\n---\n")
	write(t, filepath.Join(skills, "b", "SKILL.md"), "---\nname: b\ndescription: d\n---\n")
	src.usage = usageOf(map[string]ledger.AssetUsageSummary{filepath.Join(skills, "b", "SKILL.md"): {Uses: 5}})
	src.tracked = trackedOf(filepath.Join(skills, "a", "SKILL.md"), filepath.Join(skills, "b", "SKILL.md"))
	out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src)
	if !strings.Contains(out, "skill: a  (0 use(s), all lanes)") || !strings.Contains(out, "skill: b  (5 use(s), all lanes)") {
		t.Errorf("uses leaked between skills:\n%s", out)
	}
}

func TestBreakdownUsageErrorShowsUnknownNotZero(t *testing.T) {
	src := fixture(t)
	write(t, filepath.Join(src.home, ".claude", "skills", "demo", "SKILL.md"), "---\nname: demo\ndescription: d\n---\n")
	src.usage = func() (map[string]ledger.AssetUsageSummary, error) { return nil, errors.New("locked") }
	out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src)
	if !strings.Contains(out, "skill: demo  (uses unknown)") || strings.Contains(out, "0 use(s)") {
		t.Errorf("want uses unknown, not a zero:\n%s", out)
	}
}

func TestBreakdownUntrackedSkillIsNotShownAsZeroUses(t *testing.T) {
	src := fixture(t)
	write(t, filepath.Join(src.home, ".claude", "skills", "demo", "SKILL.md"), "---\nname: demo\ndescription: d\n---\n")
	out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src)
	if !strings.Contains(out, "skill: demo  (uses not tracked)") || !strings.Contains(out, "`loom advise` catalogues it") || strings.Contains(out, "0 use(s)") || strings.Contains(out, "not proof of no use") {
		t.Errorf("want not tracked, not a zero:\n%s", out)
	}
}

func TestBreakdownTrackedSkillWithNoUsesShowsZero(t *testing.T) {
	src := fixture(t)
	skill := filepath.Join(src.home, ".claude", "skills", "demo", "SKILL.md")
	write(t, skill, "---\nname: demo\ndescription: d\n---\n")
	src.tracked = trackedOf(skill)
	out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src)
	if !strings.Contains(out, "skill: demo  (0 use(s), all lanes)") || !strings.Contains(out, "not proof of no use") || strings.Contains(out, "not tracked") {
		t.Errorf("a tracked skill with no recorded uses shows 0 and says what it can miss:\n%s", out)
	}
}

func TestBreakdownSkillTrackedThroughSymlinkShowsZero(t *testing.T) {
	src := fixture(t)
	write(t, filepath.Join(src.home, ".claude", "skills", "demo", "SKILL.md"), "---\nname: demo\ndescription: d\n---\n")
	link := filepath.Join(src.root, "linkhome")
	if err := os.Symlink(src.home, link); err != nil {
		t.Fatal(err)
	}
	src.tracked = trackedOf(filepath.Join(link, ".claude", "skills", "demo", "SKILL.md"))
	if out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src); !strings.Contains(out, "(0 use(s), all lanes)") {
		t.Errorf("want tracked through the symlinked path:\n%s", out)
	}
}

func TestBreakdownTrackedErrorShowsUnknown(t *testing.T) {
	src := fixture(t)
	write(t, filepath.Join(src.home, ".claude", "skills", "demo", "SKILL.md"), "---\nname: demo\ndescription: d\n---\n")
	src.tracked = func() (map[string]bool, error) { return nil, errors.New("locked") }
	out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src)
	if !strings.Contains(out, "(uses unknown)") || strings.Contains(out, "not tracked") {
		t.Errorf("want uses unknown:\n%s", out)
	}
}

func TestBreakdownLongSkillDescriptionCountedPastTheStoredCap(t *testing.T) {
	src := fixture(t)
	write(t, filepath.Join(src.home, ".claude", "skills", "demo", "SKILL.md"), "---\nname: demo\ndescription: "+strings.Repeat("d", 1196)+"\n---\n")
	if out := breakdown(t, asset.ProjectSlug(src.cwd), 1000, src); !strings.Contains(out, "     300  skill: demo") {
		t.Errorf("want 300 tokens (1200 chars):\n%s", out)
	}
}

func TestBreakdownMemoryIndexCountsOnlyWhatLoads(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		cut              bool
	}{
		{"exactly 200 lines", strings.Repeat("abc\n", 200), "     200  memory index:", false},
		{"201 lines", strings.Repeat("abc\n", 201), "     200  memory index:", true},
		{"400 lines", strings.Repeat("abc\n", 400), "     200  memory index:", true},
		{"200 lines, no final newline", strings.Repeat("abc\n", 199) + "abc", "     199  memory index:", false},
		{"few lines over 25KB", strings.Repeat("m", 30000), "    6400  memory index:", true},
		{"both limits", strings.Repeat(strings.Repeat("m", 199)+"\n", 300), "    6400  memory index:", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := fixture(t)
			write(t, filepath.Join(src.home, ".claude", "projects", asset.ProjectSlug(src.cwd), "memory", "MEMORY.md"), tc.body)
			out := breakdown(t, asset.ProjectSlug(src.cwd), 10000, src)
			if !strings.Contains(out, tc.want) || strings.Contains(out, "only the first 200 lines") != tc.cut {
				t.Errorf("want %q, cut note %v:\n%s", tc.want, tc.cut, out)
			}
		})
	}
}

func TestBreakdownSourceResolvesSymlinkedCwd(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, link := filepath.Join(root, "proj"), filepath.Join(root, "link")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	for _, from := range []string{dir, link} {
		t.Chdir(from)
		if src := newBreakdownSource(usageOf(nil), trackedOf()); src.err != nil || src.cwd != dir {
			t.Errorf("from %s: cwd = %q, err = %v, want %q", from, src.cwd, src.err, dir)
		}
	}
}
