package asset

import (
	"bufio"
	"os"
	"regexp"
	"strings"
)

// frontmatter is the subset of a Markdown file's YAML frontmatter Loom
// actually uses. Design doc constraint 3 (schema-tolerant): this is a
// deliberately shallow, line-based reader, not a YAML parser, it reads
// whatever "key: value" pairs exist at the top level and ignores everything
// else (nested maps, lists). The one multi-line shape it does read is a
// description or when_to_use continued on indented lines, block scalar or
// plain, because skills commonly write them so. Missing fields come back as
// empty strings, never an error, because different asset conventions in
// the wild use different frontmatter shapes and Loom must not assume one.
type frontmatter struct {
	Name        string
	Description string
	WhenToUse   string
}

// blockScalarRe matches a YAML block scalar header, such as ">-" or "|2",
// with an optional trailing comment. The text is on the lines after it.
var blockScalarRe = regexp.MustCompile(`^[>|][-+0-9]*(\s+#.*)?$`)

// readFrontmatter reads the "---" delimited YAML frontmatter block at the top
// of path, if any. Returns a zero frontmatter (not an error) when the file
// has no frontmatter, is unreadable, or the block never closes, discovery
// must never fail on a file it doesn't understand.
func readFrontmatter(path string) frontmatter {
	f, err := os.Open(path)
	if err != nil {
		return frontmatter{}
	}
	defer func() { _ = f.Close() }()

	sc := bufio.NewScanner(f)
	if !sc.Scan() || strings.TrimSpace(sc.Text()) != "---" {
		return frontmatter{}
	}

	var fm frontmatter
	var open *string // the text field indented lines still belong to
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "---" {
			fm.Description = strings.Trim(fm.Description, `"'`)
			fm.WhenToUse = strings.Trim(fm.WhenToUse, `"'`)
			return fm
		}
		indented := strings.TrimLeft(line, " \t") != line
		if open != nil && (indented || line == "") {
			*open = strings.TrimSpace(*open + " " + strings.TrimSpace(line))
			continue
		}
		open = nil
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		var field *string
		switch strings.TrimSpace(key) {
		case "name":
			fm.Name = strings.Trim(value, `"'`)
		case "description":
			field = &fm.Description
		case "when_to_use":
			field = &fm.WhenToUse
		}
		if field == nil {
			continue
		}
		if blockScalarRe.MatchString(value) {
			value = ""
		}
		*field = value
		if !indented {
			open = field
		}
	}
	return frontmatter{} // block never closed, treat as no frontmatter
}

// headingScanLimit bounds how far into a file firstHeading reads before
// giving up, real headings sit near the top; a file with none within this
// many lines is treated as having no fallback description rather than
// scanning arbitrarily large files for one.
const headingScanLimit = 50

// firstHeading returns the text of the first level-1 Markdown heading
// ("# Title") in path, or "" if none appears within headingScanLimit lines.
// Used as a description fallback for assets with no frontmatter at all,
// a real case (see internal/asset tests, and skills observed in the
// wild), not a hypothetical one: design doc constraint 3 says frontmatter is
// schema-tolerant, and "no frontmatter, just a heading" is one more schema
// to tolerate.
func firstHeading(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()

	sc := bufio.NewScanner(f)
	for i := 0; i < headingScanLimit && sc.Scan(); i++ {
		line := strings.TrimSpace(sc.Text())
		if after, ok := strings.CutPrefix(line, "# "); ok {
			return strings.TrimSpace(after)
		}
	}
	return ""
}

// firstBodyLine returns the first non-empty line of path after its frontmatter
// block, or of the whole file when it has no closed block.
func firstBodyLine(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(b), "\n")
	if strings.TrimSpace(lines[0]) == "---" {
		for i, l := range lines[1:] {
			if strings.TrimSpace(l) == "---" {
				lines = lines[i+2:]
				break
			}
		}
	}
	for _, l := range lines {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}
