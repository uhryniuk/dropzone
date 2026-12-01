package app

// dz start/stop (#57): the detached lifecycle for lane-B passthrough
// servers. Foreground stays the default (the wrapper itself); start
// creates the persistent container (EXPOSE ports published 1:1 — the
// runtime fails naming the port if occupied); stop force-removes it.

import (
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"github.com/uhryniuk/dropzone/internal/localstore"
)

func containerName(name string) string { return "dz-" + name }

func (a *App) registryURL(meta localstore.PackageMetadata) string {
	if reg, err := a.RegistryManager.Get(meta.Registry); err == nil && reg.URL != "" {
		return reg.URL
	}
	return meta.Registry
}

func (a *App) newContainerStartCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "start <name>",
		Short: "Start a passthrough server in the background",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			meta, err := a.PackageHandler.Store().GetMetadata(name)
			if err != nil {
				return err
			}
			if meta.Transport == "" {
				return fmt.Errorf("%s is a native package — nothing to start", name)
			}
			full := a.registryURL(*meta) + "/" + meta.Image
			publish := ""
			for _, p := range meta.Ports {
				publish += fmt.Sprintf(" -p %s:%s", p, p)
			}
			ref := fmt.Sprintf("%s@%s", full, meta.IndexDigest)
			// Foreground-equivalent flags, detached: same mounts, same
			// mapping, named so start/stop have a stable handle.
			runArgs := []string{"run", "-d", "--name", containerName(name),
				"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getegid()),
				"-v", os.Getenv("HOME") + ":" + os.Getenv("HOME")}
			runArgs = append(runArgs, strings.Fields(publish)...)
			runArgs = append(runArgs, ref)
			out, err := exec.Command("container", runArgs...).CombinedOutput()
			if err != nil {
				return fmt.Errorf("start %s: %s", name, strings.TrimRight(string(out), "\n"))
			}
			if len(meta.Ports) > 0 {
				ports := append([]string{}, meta.Ports...)
				sort.Strings(ports)
				fmt.Fprintf(cmd.OutOrStdout(), "Started %s (ports %s on this host)\n", name, strings.Join(ports, ", "))
			} else {
				fmt.Fprintf(cmd.OutOrStdout(), "Started %s\n", name)
			}
			return nil
		},
	}
}

func (a *App) newContainerStopCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "stop <name>",
		Short: "Stop a detached passthrough server",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			w := exec.Command("container", "rm", "-f", containerName(args[0]))
			out, err := w.CombinedOutput()
			if err != nil {
				return fmt.Errorf("stop %s: %s", args[0], strings.TrimRight(string(out), "\n"))
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Stopped %s\n", args[0])
			return nil
		},
	}
}
