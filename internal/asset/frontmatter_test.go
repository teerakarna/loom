package asset

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func skillFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "SKILL.md")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadFrontmatterDescriptionShapes(t *testing.T) {
	for _, tc := range []struct{ name, yaml, want string }{
		{"one line", "description: one two", "one two"},
		{"quoted", `description: "one: two"`, "one: two"},
		{"folded block", "description: >-\n  one\n  two: three", "one two: three"},
		{"literal block with a blank line", "description: |\n  one\n\n  two", "one two"},
		{"block header with a comment", "description: > # why\n  one", "one"},
		{"plain, continued", "description: one\n  two", "one two"},
		{"quoted, continued", "description: \"one\n  two\"", "one two"},
		{"text starting with > is not a header", "description: > 5 files", "> 5 files"},
		{"a nested map after it is not swallowed", "description: one\nmetadata:\n  type: x", "one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fm := readFrontmatter(skillFile(t, "---\n"+tc.yaml+"\nname: demo\n---\nbody\n"))
			if fm.Description != tc.want || fm.Name != "demo" {
				t.Errorf("got description %q, name %q; want %q, demo", fm.Description, fm.Name, tc.want)
			}
		})
	}
}

func TestSkillListingTextJoinsWhenToUseAndCaps(t *testing.T) {
	if got := SkillListingText(skillFile(t, "---\ndescription: does x\nwhen_to_use: on y\n---\n")); got != "does x on y" {
		t.Errorf("got %q", got)
	}
	if got := SkillListingText(skillFile(t, "---\ndescription: does x\n---\n")); got != "does x" {
		t.Errorf("got %q", got)
	}
	long := SkillListingText(skillFile(t, "---\ndescription: "+strings.Repeat("d", 1000)+"\nwhen_to_use: "+strings.Repeat("w", 1000)+"\n---\n"))
	if n := len([]rune(long)); n != maxListingRunes {
		t.Errorf("got %d runes, want the cap %d", n, maxListingRunes)
	}
}

func TestStoredDescriptionKeepsItsOwnCap(t *testing.T) {
	a := assetFromFile(skillFile(t, "---\nname: demo\ndescription: "+strings.Repeat("d", 1000)+"\n---\n"), "demo", KindSkill)
	if n := len([]rune(a.Description)); n != maxDescriptionRunes {
		t.Errorf("stored description is %d runes, want %d", n, maxDescriptionRunes)
	}
}

func TestSkillListingTextWithoutDescriptionUsesFirstBodyLine(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"paragraph before a heading", "---\n# a comment\nname: demo\n---\n\nFirst line.\n# Title\n", "First line."},
		{"no frontmatter", "\nFirst line.\n", "First line."},
		{"nothing after the frontmatter", "---\nname: demo\n---\n", ""},
		{"a description wins", "---\ndescription: does x\n---\nFirst line.\n", "does x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SkillListingText(skillFile(t, tc.body)); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}
