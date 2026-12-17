package docscheck

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const agentsWithMap = "# Agents\n\n## Documentation map\n\n| Page | About |\n|---|---|\n| [a](docs/a.md) | a |\n\n## Rules\n\nNo docs here.\n"

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	writeFiles(t, root, files)
	return root
}

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		full := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func problemMessages(t *testing.T, root string) []string {
	t.Helper()
	problems, err := Check(root)
	if err != nil {
		t.Fatalf("Check returned an error: %v", err)
	}
	messages := make([]string, len(problems))
	for i, problem := range problems {
		messages[i] = problem.String()
	}
	return messages
}

func requireProblem(t *testing.T, messages []string, wantParts ...string) {
	t.Helper()
	for _, message := range messages {
		matches := true
		for _, part := range wantParts {
			matches = matches && strings.Contains(message, part)
		}
		if matches {
			return
		}
	}
	t.Errorf("no problem containing %q in %q", wantParts, messages)
}

func TestCheckAcceptsConsistentTree(t *testing.T) {
	root := writeTree(t, map[string]string{
		"AGENTS.md":   agentsWithMap,
		"README.md":   "See [agents](AGENTS.md#documentation-map), [the web](https://example.com/x.md), [here](#top).\n",
		"docs/a.md":   "Back to [readme](../README.md) and [map](/AGENTS.md).\n",
		"LICENSE":     "text",
		"src/main.go": "package main\n",
	})

	if messages := problemMessages(t, root); len(messages) != 0 {
		t.Errorf("unexpected problems: %q", messages)
	}
}

func TestCheckReportsBrokenRelativeLink(t *testing.T) {
	root := writeTree(t, map[string]string{
		"AGENTS.md": agentsWithMap,
		"docs/a.md": "See [gone](missing.md).\n",
	})

	messages := problemMessages(t, root)

	if len(messages) != 1 {
		t.Fatalf("problems = %q, want exactly one", messages)
	}
	requireProblem(t, messages, "docs/a.md", `"missing.md"`, "docs/missing.md")
}

func TestCheckReportsBrokenLinkInRootFile(t *testing.T) {
	root := writeTree(t, map[string]string{
		"AGENTS.md": agentsWithMap,
		"README.md": "See [gone](docs/nope.md).\n",
		"docs/a.md": "ok\n",
	})

	requireProblem(t, problemMessages(t, root), "README.md", "docs/nope.md")
}

func TestCheckReportsUnlistedDocsPage(t *testing.T) {
	root := writeTree(t, map[string]string{
		"AGENTS.md":   agentsWithMap,
		"docs/a.md":   "ok\n",
		"docs/b.md":   "ok\n",
		"docs/x/c.md": "ok\n",
	})

	messages := problemMessages(t, root)

	if len(messages) != 2 {
		t.Fatalf("problems = %q, want two", messages)
	}
	requireProblem(t, messages, "docs/b.md", "not listed")
	requireProblem(t, messages, "docs/x/c.md", "not listed")
}

func TestCheckReportsListedButMissingPage(t *testing.T) {
	root := writeTree(t, map[string]string{
		"AGENTS.md": agentsWithMap,
	})

	requireProblem(t, problemMessages(t, root), "AGENTS.md", `lists "docs/a.md"`, "does not exist")
}

func TestCheckIgnoresLinksOutsideTheDocumentationMapSection(t *testing.T) {
	root := writeTree(t, map[string]string{
		"AGENTS.md": agentsWithMap + "See [other](docs/b.md).\n",
		"docs/a.md": "ok\n",
		"docs/b.md": "ok\n",
	})

	requireProblem(t, problemMessages(t, root), "docs/b.md", "not listed")
}

func TestCheckIgnoresLinksInCodeFences(t *testing.T) {
	root := writeTree(t, map[string]string{
		"AGENTS.md": agentsWithMap,
		"docs/a.md": "```md\n[example](nowhere.md)\n```\n",
	})

	if messages := problemMessages(t, root); len(messages) != 0 {
		t.Errorf("unexpected problems: %q", messages)
	}
}

func TestCheckReportsMissingAgentsFile(t *testing.T) {
	root := writeTree(t, map[string]string{"docs/a.md": "ok\n"})

	requireProblem(t, problemMessages(t, root), "AGENTS.md", "missing")
}

func TestCheckReportsMissingDocumentationMapSection(t *testing.T) {
	root := writeTree(t, map[string]string{
		"AGENTS.md": "# Agents\n\n## Rules\n",
		"docs/a.md": "ok\n",
	})

	requireProblem(t, problemMessages(t, root), "AGENTS.md", `section "## Documentation map" is missing`)
}

func TestCheckSkipsGitTestdataAndVendorDirectories(t *testing.T) {
	root := writeTree(t, map[string]string{
		"AGENTS.md":                  agentsWithMap,
		"docs/a.md":                  "ok\n",
		".git/notes/bad.md":          "[broken](nothing.md)\n",
		"internal/x/testdata/bad.md": "[broken](nothing.md)\n",
		"vendor/lib/bad.md":          "[broken](nothing.md)\n",
	})

	if messages := problemMessages(t, root); len(messages) != 0 {
		t.Errorf("unexpected problems: %q", messages)
	}
}

func TestCheckDoesNotRequireNonMarkdownFilesInDocsToBeListed(t *testing.T) {
	root := writeTree(t, map[string]string{
		"AGENTS.md":           agentsWithMap,
		"docs/a.md":           "ok\n",
		"docs/diagram.png":    "binary",
		"docs/assets/data.js": "x",
	})

	if messages := problemMessages(t, root); len(messages) != 0 {
		t.Errorf("unexpected problems: %q", messages)
	}
}

func TestCheckReportsLinksOutsideTheRepository(t *testing.T) {
	for _, target := range []string{"../../outside.md", "/../outside.md"} {
		t.Run(target, func(t *testing.T) {
			parent := t.TempDir()
			writeFiles(t, parent, map[string]string{
				"outside.md":     "exists, but outside the repository\n",
				"repo/AGENTS.md": agentsWithMap,
				"repo/docs/a.md": "See [outside](" + target + ").\n",
			})

			messages := problemMessages(t, filepath.Join(parent, "repo"))

			if len(messages) != 1 {
				t.Fatalf("problems = %q, want exactly one", messages)
			}
			requireProblem(t, messages, "docs/a.md", target, "outside the repository")
		})
	}
}

func TestCheckReportsDocumentationMapEntriesOutsideTheRepository(t *testing.T) {
	parent := t.TempDir()
	writeFiles(t, parent, map[string]string{
		"outside.md":     "exists, but outside the repository\n",
		"repo/AGENTS.md": "## Documentation map\n\n[x](../outside.md)\n",
	})

	requireProblem(t, problemMessages(t, filepath.Join(parent, "repo")), "AGENTS.md", `lists "../outside.md"`, "outside the repository")
}

func TestRepositoryDocumentation(t *testing.T) {
	for _, message := range problemMessages(t, filepath.Join("..", "..")) {
		t.Error(message)
	}
}
