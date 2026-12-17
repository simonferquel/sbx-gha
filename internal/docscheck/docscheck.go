// Package docscheck verifies that the Markdown documentation of a repository is
// consistent: relative links resolve, and the documentation map in AGENTS.md
// lists exactly the pages under docs/.
package docscheck

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	agentsFile  = "AGENTS.md"
	docsDir     = "docs"
	mapHeading  = "## Documentation map"
	fenceMarker = "```"
)

var skippedDirectories = map[string]bool{".git": true, "testdata": true, "vendor": true}

var (
	inlineLink = regexp.MustCompile(`\[[^\]]*\]\(([^)\s]+)(?:\s+"[^"]*")?\)`)
	urlScheme  = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
)

// Problem is one inconsistency found in the documentation.
type Problem struct {
	File    string
	Message string
}

func (p Problem) String() string {
	return p.File + ": " + p.Message
}

// Check scans the repository rooted at root. The returned error reports
// failures to read the tree, not documentation problems.
func Check(root string) ([]Problem, error) {
	var problems []Problem
	var docPages []string

	err := filepath.WalkDir(root, func(p string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if entry.IsDir() {
			if skippedDirectories[entry.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(rel, ".md") {
			if strings.HasPrefix(rel, docsDir+"/") {
				docPages = append(docPages, rel)
			}
			linkProblems, err := checkLinks(root, rel)
			if err != nil {
				return err
			}
			problems = append(problems, linkProblems...)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	mapProblems, err := checkMap(root, docPages)
	if err != nil {
		return nil, err
	}
	problems = append(problems, mapProblems...)

	slices.SortFunc(problems, func(a, b Problem) int { return strings.Compare(a.String(), b.String()) })
	return problems, nil
}

func checkLinks(root, file string) ([]Problem, error) {
	content, err := os.ReadFile(filepath.Join(root, file))
	if err != nil {
		return nil, err
	}
	var problems []Problem
	for _, target := range linkTargets(string(content)) {
		resolved := resolveLink(file, target)
		if resolved == "" {
			continue
		}
		if escapesRoot(resolved) {
			problems = append(problems, Problem{file, fmt.Sprintf("link %q points outside the repository", target)})
			continue
		}
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(resolved))); err != nil {
			problems = append(problems, Problem{file, fmt.Sprintf("link %q points to %q, which does not exist", target, resolved)})
		}
	}
	return problems, nil
}

// linkTargets returns the targets of the inline links outside fenced code blocks.
func linkTargets(markdown string) []string {
	var targets []string
	inFence := false
	for _, line := range strings.Split(markdown, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), fenceMarker) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		for _, match := range inlineLink.FindAllStringSubmatch(line, -1) {
			targets = append(targets, match[1])
		}
	}
	return targets
}

// resolveLink returns the root-relative path a link points to, or "" when the
// link is not a file reference (external URL or same-page anchor).
func resolveLink(file, target string) string {
	if urlScheme.MatchString(target) {
		return ""
	}
	target, _, _ = strings.Cut(target, "#")
	if target == "" {
		return ""
	}
	if rooted, ok := strings.CutPrefix(target, "/"); ok {
		return path.Clean(rooted)
	}
	return path.Join(path.Dir(file), target)
}

func escapesRoot(rootRelative string) bool {
	return rootRelative == ".." || strings.HasPrefix(rootRelative, "../")
}

func checkMap(root string, docPages []string) ([]Problem, error) {
	content, err := os.ReadFile(filepath.Join(root, agentsFile))
	if os.IsNotExist(err) {
		return []Problem{{agentsFile, "file is missing"}}, nil
	}
	if err != nil {
		return nil, err
	}

	section, found := documentationMap(string(content))
	if !found {
		return []Problem{{agentsFile, fmt.Sprintf("section %q is missing", mapHeading)}}, nil
	}

	listed := map[string]bool{}
	for _, target := range linkTargets(section) {
		if resolved := resolveLink(agentsFile, target); resolved != "" {
			listed[resolved] = true
		}
	}

	var problems []Problem
	for _, page := range docPages {
		if !listed[page] {
			problems = append(problems, Problem{page, "page is not listed in the " + agentsFile + " documentation map"})
		}
	}
	for page := range listed {
		if escapesRoot(page) {
			problems = append(problems, Problem{agentsFile, fmt.Sprintf("documentation map lists %q, which is outside the repository", page)})
			continue
		}
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(page))); err != nil {
			problems = append(problems, Problem{agentsFile, fmt.Sprintf("documentation map lists %q, which does not exist", page)})
		}
	}
	return problems, nil
}

// documentationMap returns the text between the map heading and the next level-2 heading.
func documentationMap(markdown string) (string, bool) {
	var section []string
	inSection := false
	for _, line := range strings.Split(markdown, "\n") {
		switch {
		case strings.TrimSpace(line) == mapHeading:
			inSection = true
		case inSection && strings.HasPrefix(line, "## "):
			return strings.Join(section, "\n"), true
		case inSection:
			section = append(section, line)
		}
	}
	return strings.Join(section, "\n"), inSection
}
