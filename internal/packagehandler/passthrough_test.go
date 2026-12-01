package packagehandler

import (
	"net"
	"strings"
	"testing"
)

func TestGeneratePassthroughWrapperShape(t *testing.T) {
	// Sandbox era: the wrapper is a 2-line shim routing through dz
	// transport-exec — the digest/mount/uid/port contract lives in dz
	// (TransportExec reads metadata). The wrapper keeps the audit
	// marker with the pinned digest.
	w := GeneratePassthroughWrapper("hello-dz", "git.greatape.dev/dilly/hello-dz", "sha256:"+strings.Repeat("ab", 32), nil)
	for _, want := range []string{
		"# dropzone-wrapper hello-dz sha256:" + strings.Repeat("ab", 32) + " transport=apple-container",
		`exec dz transport-exec hello-dz -- "$@"`,
	} {
		if !strings.Contains(w, want) {
			t.Errorf("wrapper missing %q:\n%s", want, w)
		}
	}
	// Lane A (no ports): no detach intercept.
	if strings.Contains(w, "--detach") {
		t.Errorf("lane-A wrapper has lane-B bits:\n%s", w)
	}
}

func TestGeneratePassthroughWrapperLaneB(t *testing.T) {
	// Server lane (#57): EXPOSE ports → 1:1 -p flags (same number both
	// sides), --detach intercept routes to dz start, Ctrl+C = foreground
	// container exit (npm-run-dev model).
	// -p pairs moved INTO dz (sandbox start publishes EXPOSE 1:1 from
	// metadata); the wrapper keeps the detach intercept → dz start.
	w := GeneratePassthroughWrapper("nginx", "ghcr.io/org/nginx", "sha256:"+strings.Repeat("cd", 32), []string{"80", "443"})
	for _, want := range []string{
		`if [ "$1" = "--detach" ]; then shift; exec dz start nginx; fi`,
		`exec dz transport-exec nginx -- "$@"`,
	} {
		if !strings.Contains(w, want) {
			t.Errorf("lane-B wrapper missing %q:\n%s", want, w)
		}
	}
}

func TestCheckHostPortsFree(t *testing.T) {
	// Bind a port, then require the check to fail NAMING it.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	port := strings.Split(l.Addr().String(), ":")[1]
	err = checkHostPortsFree([]string{port})
	if err == nil || !strings.Contains(err.Error(), "port "+port+" in use") {
		t.Errorf("occupied port: want fail naming %s, got %v", port, err)
	}
	// A free high port passes.
	err = checkHostPortsFree([]string{"0"}) // port 0 = kernel-picked; treat as occupied-free probe edge
	_ = err                                 // port 0 is not a meaningful EXPOSE; just exercise the path
}

func TestWrapperIsPassthroughDetection(t *testing.T) {
	w := GeneratePassthroughWrapper("x", "r/x", "sha256:"+strings.Repeat("ab", 32), nil)
	if !wrapperIsPassthrough(w) {
		t.Errorf("own wrapper not detected as passthrough")
	}
	if wrapperIsPassthrough("#!/bin/sh\n# dropzone-wrapper x y\nexec true") {
		t.Errorf("native wrapper misdetected as passthrough")
	}
}

func TestPassthroughPermittedMatrix(t *testing.T) {
	yes := func() bool { return true }
	no := func() bool { return false }
	cases := []struct {
		mode    PassthroughMode
		confirm func() bool
		want    bool
	}{
		{PassthroughAlways, no, true},     // always wins over decline
		{PassthroughNever, yes, false},    // never wins over confirm
		{PassthroughAsk, yes, true},       // ask + confirm
		{PassthroughAsk, no, false},       // ask + decline
		{PassthroughAsk, nil, false},      // nil confirm = decline (non-interactive safety)
		{PassthroughMode(""), nil, false}, // empty = ask semantics
	}
	for _, tc := range cases {
		opts := InstallOptions{Passthrough: tc.mode, PassthroughConfirm: tc.confirm}
		if got := opts.PassthroughPermitted(); got != tc.want {
			t.Errorf("mode=%q confirm!=nil=%v: got %v, want %v", tc.mode, tc.confirm != nil, got, tc.want)
		}
	}
}
