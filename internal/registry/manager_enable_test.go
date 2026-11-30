package registry

import (
	"testing"

	"github.com/uhryniuk/dropzone/internal/config"
)

// --- #47: enable/disable + sweep ordering (design §3/§4) ---

func boolPtr(b bool) *bool { return &b }
func intPtr(i int) *int    { return &i }

func TestSetEnabledPersistsAndCarries(t *testing.T) {
	m := seedManager(t, config.RegistryConfig{Name: "greata", URL: "git.greatape.dev/dilly"})
	if err := m.SetEnabled("greata", false); err != nil {
		t.Fatalf("SetEnabled(false): %v", err)
	}
	got, err := m.Get("greata")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Enabled {
		t.Errorf("Enabled: got true, want false after disable")
	}
	// Config entry carries the soft state; still configured (not removed).
	rc, ok := m.cfg.FindRegistry("greata")
	if !ok {
		t.Fatalf("disabled entry vanished from config")
	}
	if rc.IsEnabled() {
		t.Errorf("IsEnabled: got true, want false")
	}
	if err := m.SetEnabled("greata", true); err != nil {
		t.Fatalf("SetEnabled(true): %v", err)
	}
	if rc, _ = m.cfg.FindRegistry("greata"); !rc.IsEnabled() {
		t.Errorf("IsEnabled after re-enable: got false, want true")
	}
}

func TestSetEnabledUnknownErrors(t *testing.T) {
	m := seedManager(t)
	if err := m.SetEnabled("nope", false); err == nil {
		t.Errorf("SetEnabled(unknown): want error")
	}
	if err := m.Move("nope", "up"); err == nil {
		t.Errorf("Move(unknown): want error")
	}
}

func TestListSweepOrder(t *testing.T) {
	m := seedManager(t,
		config.RegistryConfig{Name: "aaa", URL: "a.example", Priority: intPtr(200)},
		config.RegistryConfig{Name: "zzz", URL: "z.example"}, // no priority → 100+idx
	)
	regs := m.List()
	// fixture (100+0=100), zzz (100+1=101), aaa (200) — disabled ones included, in order.
	want := []string{"dz-smoke", "chainguard", "zzz", "aaa"}
	if len(regs) != len(want) {
		t.Fatalf("List len: got %d, want %d", len(regs), len(want))
	}
	for i, w := range want {
		if regs[i].Name != w {
			t.Errorf("List[%d]: got %q, want %q", i, regs[i].Name, w)
		}
	}
}

func TestSweepOrderExcludesDisabled(t *testing.T) {
	cfg, _ := config.DefaultConfig()
	disabled := false
	cfg.Registries[0].Enabled = &disabled // dz-smoke off
	ordered := cfg.SweepOrder()
	if len(ordered) != 1 || ordered[0].Name != "chainguard" {
		t.Errorf("SweepOrder: got %d entries (%v), want only chainguard", len(ordered), ordered)
	}
}

func TestMoveReordersAndRenumbers(t *testing.T) {
	m := seedManager(t, config.RegistryConfig{Name: "greata", URL: "git.greatape.dev/dilly"})
	names := func() []string {
		var out []string
		for _, r := range m.List() {
			out = append(out, r.Name)
		}
		return out
	}
	if err := m.Move("greata", "top"); err != nil {
		t.Fatalf("Move top: %v", err)
	}
	got := names()
	if got[0] != "greata" {
		t.Errorf("after move top: first is %q, want greata (full order %v)", got[0], got)
	}
	// Renumbered 100+i in new order.
	for i, r := range m.List() {
		rc, _ := m.cfg.FindRegistry(r.Name)
		if p := rc.PriorityOrDefault(i); p != 100+i {
			t.Errorf("%s priority: got %d, want %d (renumbered)", r.Name, p, 100+i)
		}
	}
	if err := m.Move("greata", "down"); err != nil {
		t.Fatalf("Move down: %v", err)
	}
	if got = names(); got[0] != "dz-smoke" || got[1] != "greata" {
		t.Errorf("after move down: %v, want dz-smoke, greata first two", got)
	}
	if err := m.Move("greata", "up"); err != nil {
		t.Fatalf("Move up: %v", err)
	}
	if got = names(); got[0] != "greata" {
		t.Errorf("after move up: first is %q, want greata", got[0])
	}
}

func TestMoveBoundaryErrors(t *testing.T) {
	m := seedManager(t)
	if err := m.Move("dz-smoke", "up"); err == nil {
		t.Errorf("Move(first, up): want error")
	}
	if err := m.Move("chainguard", "down"); err == nil {
		t.Errorf("Move(last, down): want error")
	}
	if err := m.Move("dz-smoke", "top"); err == nil {
		t.Errorf("Move(first, top): want error")
	}
	if err := m.Move("dz-smoke", "sideways"); err == nil {
		t.Errorf("Move(bad direction): want error")
	}
}

func TestNilEnabledMeansEnabled(t *testing.T) {
	rc := config.RegistryConfig{Name: "x", URL: "y"}
	if !rc.IsEnabled() {
		t.Errorf("IsEnabled(nil): got false, want true (default enabled)")
	}
	if rc.PriorityOrDefault(3) != 103 {
		t.Errorf("PriorityOrDefault(3): got %d, want 103", rc.PriorityOrDefault(3))
	}
}

func TestExplicitEnabledFalseSurvivesRuntimeRoundTrip(t *testing.T) {
	m := seedManager(t, config.RegistryConfig{Name: "off", URL: "x.example", Enabled: boolPtr(false)})
	regs := m.List()
	var off *Registry
	for _, r := range regs {
		if r.Name == "off" {
			off = r
		}
	}
	if off == nil {
		t.Fatalf("off missing from List")
	}
	if off.Enabled {
		t.Errorf("runtime Enabled: got true, want false")
	}
	// Sweep excludes it even though List includes it.
	if ordered := m.cfg.SweepOrder(); len(ordered) != 2 {
		t.Errorf("SweepOrder: got %d entries, want 2 (dz-smoke, chainguard)", len(ordered))
	}
}
