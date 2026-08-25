package steer

import "testing"

func TestManaged(t *testing.T) {
	yes := []string{
		"AGENTS.md",
		"src/backend/AGENTS.md",
		"CLAUDE.md",
		"deep/nested/dir/CLAUDE.md",
		".claude/skills/foo/SKILL.md",
		".claude/settings.json",
		".cursor/rules/style.mdc",
		".github/copilot-instructions.md",
		".github/instructions/go.instructions.md",
		".github/prompts/review.prompt.md",
		".cursorrules",
		"pkg/.windsurfrules",
	}
	no := []string{
		"main.go",
		"README.md",
		"docs/AGENTS.md.bak",
		".github/workflows/ci.yml",
		"lefthook.yml",
		".husky/pre-commit",
		".vscode/settings.json",
		"src/claude/notes.md",
		".mcp.json",
	}
	for _, p := range yes {
		if !Managed(p) {
			t.Errorf("Managed(%q) = false, want true", p)
		}
	}
	for _, p := range no {
		if Managed(p) {
			t.Errorf("Managed(%q) = true, want false", p)
		}
	}
}
