// Package pisup carries the files the pi-sup binary ships with: the supervisor skill, the /pi
// command and the setup guide. They live in the binary so that a machine with only pi-sup on it
// gets the instructions that match its version.
package pisup

import "embed"

//go:embed integrations/claude-code/pi-supervisor/SKILL.md integrations/claude-code/pi-supervisor/reference.md integrations/claude-code/commands/pi.md docs/agent-setup.md
var Files embed.FS

const (
	SkillPath     = "integrations/claude-code/pi-supervisor/SKILL.md"
	ReferencePath = "integrations/claude-code/pi-supervisor/reference.md"
	CommandPath   = "integrations/claude-code/commands/pi.md"
	GuidePath     = "docs/agent-setup.md"
)
