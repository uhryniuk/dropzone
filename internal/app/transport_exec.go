package app

// dz transport-exec: the internal contract behind apple-container
// wrappers. Hidden from help — users run the TOOL, the wrapper routes
// here. Start-on-demand, warm exec, lazy 30m reap (#57 follow-up).

import (
	"github.com/spf13/cobra"
)

func (a *App) newTransportExecCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "transport-exec <name> [--] [args...]",
		Short:  "Internal: run a passthrough package in its sandbox",
		Hidden: true,
		Args:   cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.PackageHandler.TransportExec(args[0], args[1:])
		},
	}
	// Everything after "--" is the tool's argv; cobra keeps it in args.
	cmd.Flags().SetInterspersed(false)
	return cmd
}
