// Package docs checks the repository's markdown: every relative link names a file that exists,
// and every anchor a heading of its target (specs/onboarding TASK-OB04). The README's sections
// moved to docs/, and a link to an anchor that is gone would fail silently on GitHub.
package docs

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

var (
	linkPattern = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	codeSpan    = regexp.MustCompile("`[^`]*`")
)

func TestMarkdownLinks(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "*.md").Output()
	if err != nil {
		t.Skipf("git ls-files: %v", err) // no repository (a source archive): nothing to check
	}
	anchors := map[string]map[string]bool{}
	for _, rel := range strings.Split(strings.TrimRight(string(out), "\x00"), "\x00") {
		if rel == "" {
			continue
		}
		file := filepath.Join(root, rel)
		lines, err := markdownLines(file)
		if err != nil {
			continue // listed but deleted in the working tree
		}
		for _, l := range lines {
			for _, m := range linkPattern.FindAllStringSubmatch(codeSpan.ReplaceAllString(l.text, ""), -1) {
				target := m[1]
				if strings.Contains(target, ":") && !strings.HasPrefix(target, "#") {
					continue // a URL (https:, mailto:)
				}
				path, anchor, _ := strings.Cut(target, "#")
				dest := file
				if path != "" {
					dest = filepath.Join(filepath.Dir(file), filepath.FromSlash(path))
					if _, err := os.Stat(dest); err != nil {
						t.Errorf("%s:%d: %s: no such file", rel, l.n, target)
						continue
					}
				}
				if anchor == "" || !strings.HasSuffix(dest, ".md") {
					continue
				}
				if anchors[dest] == nil {
					anchors[dest] = headingAnchors(dest)
				}
				if !anchors[dest][anchor] {
					t.Errorf("%s:%d: %s: no such heading", rel, l.n, target)
				}
			}
		}
	}
}

type line struct {
	n    int
	text string
}

// markdownLines are a file's lines outside fenced code blocks.
func markdownLines(path string) ([]line, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []line
	fence := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for n := 1; sc.Scan(); n++ {
		text := sc.Text()
		if strings.HasPrefix(strings.TrimSpace(text), "```") {
			fence = !fence
			continue
		}
		if !fence {
			out = append(out, line{n, text})
		}
	}
	return out, sc.Err()
}

var headingPattern = regexp.MustCompile(`^#{1,6} (.+)$`)

// headingAnchors are the anchors GitHub gives a file's headings: lower case, punctuation but
// '-' and '_' dropped, spaces as '-', a repeated one suffixed -1, -2, ...
func headingAnchors(path string) map[string]bool {
	lines, _ := markdownLines(path)
	seen := map[string]int{}
	out := map[string]bool{}
	for _, l := range lines {
		m := headingPattern.FindStringSubmatch(l.text)
		if m == nil {
			continue
		}
		var b strings.Builder
		for _, r := range strings.ToLower(strings.TrimSpace(m[1])) {
			switch {
			case r == ' ':
				b.WriteRune('-')
			case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r):
				b.WriteRune(r)
			}
		}
		s := b.String()
		if n := seen[s]; n > 0 {
			out[s+"-"+strconv.Itoa(n)] = true
		} else {
			out[s] = true
		}
		seen[s]++
	}
	return out
}
