package cmd

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Shonei/agents/pkg/config"
	"github.com/Shonei/agents/pkg/skill"
)

var skillsCmd = &cobra.Command{
	Use:   "skills",
	Short: "List discovered local and global skills",
	RunE: func(_ *cobra.Command, _ []string) error {
		workDir, err := os.Getwd()
		if err != nil {
			return err
		}

		cfg, err := config.Load(flagConfigPath, workDir)
		if err != nil {
			return err
		}

		reg, err := skill.NewRegistry(skill.DefaultSources(workDir, cfg.SkillsDir)...)
		if err != nil {
			return err
		}

		list := reg.List()
		if len(list) == 0 {
			fmt.Println("No skills discovered.")

			return nil
		}

		for _, s := range list {
			flags := s.Scope
			if s.AlwaysOn {
				flags += ", always_on"
			}
			tags := ""
			if len(s.Tags) > 0 {
				tags = fmt.Sprintf(" [%s]", strings.Join(s.Tags, ", "))
			}
			fmt.Printf("  %-20s (%s)%s — %s\n", s.Name, flags, tags, s.Description)
		}

		return nil
	},
}
