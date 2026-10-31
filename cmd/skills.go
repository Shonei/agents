package cmd

import (
	"github.com/spf13/cobra"

	"github.com/Shonei/agents/cmd/skills"
	"github.com/Shonei/agents/pkg/config"
)

// NewSkills wires skills-related subcommands under `agents skills`.
func NewSkills(c *config.ConfigFactory) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "skills",
		Short: "Manage and inspect AI skills",
	}

	cmd.AddCommand(skills.NewInstallCommand())
	cmd.AddCommand(skills.NewListCommand(c))

	return cmd
}
