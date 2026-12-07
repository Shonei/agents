package cmd

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Shonei/agents/pkg/config"
	"github.com/Shonei/agents/pkg/skill"
)

var (
	flagSkillInstallFrom  string
	flagSkillInstallForce bool
)

var skillsCmd = &cobra.Command{
	Use:   "skills",
	Short: "Manage and list discovered local and global skills",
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

var skillsInstallCmd = &cobra.Command{
	Use:   "install",
	Short: "Install a skill into the global skills directory",
	RunE: func(_ *cobra.Command, _ []string) error {
		workDir, err := os.Getwd()
		if err != nil {
			return err
		}

		cfg, err := config.Load(flagConfigPath, workDir)
		if err != nil {
			return err
		}

		res, err := skill.InstallFromDir(flagSkillInstallFrom, cfg.SkillsDir, skill.InstallOptions{
			Force: flagSkillInstallForce,
		})
		if err != nil {
			return err
		}

		action := "Installed"
		if res.Overwritten {
			action = "Updated"
		}

		fileNote := ""
		if len(res.Files) > 0 {
			fileNote = fmt.Sprintf(" (%d bundled file(s))", len(res.Files))
		}

		fmt.Printf("%s skill %q -> %s%s\n", action, res.Skill.Name, res.DestDir, fileNote)

		return nil
	},
}

func init() {
	skillsInstallCmd.Flags().StringVarP(&flagSkillInstallFrom, "from", "f", "", "Path to a local skill directory or SKILL.md file")
	skillsInstallCmd.Flags().BoolVar(&flagSkillInstallForce, "force", false, "Overwrite an existing installed skill with the same name")
	_ = skillsInstallCmd.MarkFlagRequired("from")

	skillsCmd.AddCommand(skillsInstallCmd)
}
