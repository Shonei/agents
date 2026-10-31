package skills

import (
	"fmt"

	"github.com/spf13/cobra"

	pkgskills "github.com/Shonei/agents/pkg/skills"
	"github.com/Shonei/agents/pkg/utils"
)

type installCommand struct {
	force bool
}

// NewInstallCommand implements `agents skills install <path>`.
func NewInstallCommand() *cobra.Command {
	ic := &installCommand{}

	cmd := &cobra.Command{
		Use:   "install <path>",
		Short: "Install a skill directory into the global skills folder (~/agents/skills)",
		Args:  cobra.ExactArgs(1),
		Run:   ic.Run,
	}

	cmd.Flags().BoolVarP(&ic.force, "force", "f", false, "Overwrite existing global skill if already installed")

	return cmd
}

func (ic *installCommand) Run(cmd *cobra.Command, args []string) {
	srcPath := args[0]

	installed, err := pkgskills.Install(srcPath, pkgskills.DefaultGlobalDir(), ic.force)
	if err != nil {
		utils.NewExitError().WithMessage("failed to install skill").WithReason(err).Done()
	}

	fmt.Printf("Installed skill %q to %s\n", installed.Name, installed.Dir)
}
