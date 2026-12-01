package packagehandler

// Transport sandbox (#57 follow-up, operator-requested): booting a fresh
// apple-container VM per invocation is ~1.3s+ — a pain for repeated
// command usage. Instead: per-tool LONG-LIVED sandbox containers
// (dzrt-<name>), started on demand, exec'd for every invocation
// (~100-300ms), and reaped after 30 minutes of idleness.
//
// No daemon (DESIGN pillar): reaping is LAZY — every transport-exec
// pass reaps any dzrt-* sandbox whose last-use marker is older than the
// keep-alive window. Containers linger only if you never run anything
// again, and dz stop still force-removes on demand.
//
// Naming: dzrt-<name> (reapable runtime sandbox) vs dz-<name> (dz
// start/stop managed, sticky — lane B detached servers are never
// auto-reaped).

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/uhryniuk/dropzone/internal/util"
)

const (
	sandboxPrefix    = "dzrt-"
	sandboxKeepAlive = 30 * time.Minute
)

// sandboxLastUsePath marks the keep-alive window per package under the
// LOCAL STORE (respects LocalStorePath, so tests and --global overrides
// stay contained).
func (h *PackageHandler) sandboxLastUsePath(name string) string {
	return filepath.Join(h.store.BasePath(), "tmp", "transport", name+".last")
}

func (h *PackageHandler) touchLastUse(name string) {
	p := h.sandboxLastUsePath(name)
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = os.WriteFile(p, []byte(time.Now().UTC().Format(time.RFC3339)), 0o644)
}

func (h *PackageHandler) lastUseAge(name string) time.Duration {
	fi, err := os.Stat(h.sandboxLastUsePath(name))
	if err != nil {
		return 0 // no marker = brand new; never stale on first use
	}
	return time.Since(fi.ModTime())
}

func containerRunning(name string) bool {
	out, err := exec.Command("container", "ls", "--all", "--quiet").Output()
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.TrimSpace(line) == name {
			return true
		}
	}
	return false
}

func removeContainer(name string) {
	_ = exec.Command("container", "rm", "-f", name).Run()
}

// reapStaleSandboxes removes dzrt-* sandboxes idle beyond the keep-alive
// window. Called opportunistically on every transport-exec (lazy reaping
// — no daemon). dz-<name> containers (dz start/stop) are never touched.
func (h *PackageHandler) reapStaleSandboxes() {
	out, err := exec.Command("container", "ls", "--all", "--quiet").Output()
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(out), "\n") {
		name := strings.TrimSpace(line)
		if !strings.HasPrefix(name, sandboxPrefix) {
			continue
		}
		pkg := strings.TrimPrefix(name, sandboxPrefix)
		if h.lastUseAge(pkg) >= sandboxKeepAlive {
			removeContainer(name)
		}
	}
}

// TransportExec runs argv inside the package's sandbox: start-on-demand,
// fast exec when warm, lazy reap when stale. This is the wrapper's
// entrypoint for apple-container packages — repeated commands skip the
// VM boot entirely.
func (h *PackageHandler) TransportExec(name string, argv []string) error {
	meta, err := h.store.GetMetadata(name)
	if err != nil {
		return err
	}
	if meta.Transport != TransportAppleContainer {
		return fmt.Errorf("%s is not an apple-container package (transport=%q)", name, meta.Transport)
	}

	sandbox := sandboxPrefix + name

	// Stale or foreign-state sandbox: recycle before deciding.
	if containerRunning(sandbox) && h.lastUseAge(name) >= sandboxKeepAlive {
		removeContainer(sandbox)
	}
	h.reapStaleSandboxes()

	if !containerRunning(sandbox) {
		full := h.registryURLFor(*meta) + "/" + meta.Image
		digest := meta.IndexDigest
		if digest == "" {
			digest = meta.Digest
		}
		args := []string{"run", "-d", "--name", sandbox,
			"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getegid()),
			"-v", os.Getenv("HOME") + ":" + os.Getenv("HOME")}
		for _, p := range meta.Ports {
			args = append(args, "-p", p+":"+p) // lane B: 1:1, fail-if-taken
		}
		args = append(args, full+"@"+digest)
		if out, err := exec.Command("container", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("sandbox start: %s", strings.TrimRight(string(out), "\n"))
		}
		util.LogDebug("sandbox %s started", sandbox)
	}

	entry := meta.Entrypoint
	if len(entry) == 0 {
		entry = []string{"/bin/sh", "-c"} // degenerate config: shell fallback
	}
	cmd := exec.Command("container", append([]string{"exec", "--interactive", sandbox}, append(entry, argv...)...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = cmd.Run()
	h.touchLastUse(name) // use ⇒ keep-alive window restarts
	return err
}
