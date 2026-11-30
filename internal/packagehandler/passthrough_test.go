package packagehandler

import (
	"strings"
	"testing"
)

func TestGeneratePassthroughWrapperShape(t *testing.T) {
	w := GeneratePassthroughWrapper("hello-dz", "git.greatape.dev/dilly/hello-dz", "sha256:"+strings.Repeat("ab", 32))
	for _, want := range []string{
		"# dropzone-wrapper hello-dz sha256:" + strings.Repeat("ab", 32) + " transport=apple-container",
		`exec container run --rm --user "$(id -u):$(id -g)"`,
		`-v "$PWD:$PWD" -w "$PWD"`,
		`-v "$HOME:$HOME"`,
		"git.greatape.dev/dilly/hello-dz@sha256:",
	} {
		if !strings.Contains(w, want) {
			t.Errorf("wrapper missing %q:\n%s", want, w)
		}
	}
	// Digest-pinned: the tag must NOT appear (exact bytes only).
	if strings.HasSuffix(strings.TrimSpace(w), "latest") {
		t.Errorf("wrapper not digest-pinned:\n%s", w)
	}
}

func TestWrapperIsPassthroughDetection(t *testing.T) {
	w := GeneratePassthroughWrapper("x", "r/x", "sha256:"+strings.Repeat("ab", 32))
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
