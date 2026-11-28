package bridge

import (
	"testing"

	"github.com/hughobrien/keylight-hap/internal/elgato"
)

func TestRegistry_MissingFileReturnsEmpty(t *testing.T) {
	lights, err := LoadSavedLights(t.TempDir())
	if err != nil {
		t.Fatalf("LoadSavedLights: %v", err)
	}
	if len(lights) != 0 {
		t.Fatalf("len(lights) = %d, want 0", len(lights))
	}
}

func TestRegistry_AssignsAndPreservesStableAIDs(t *testing.T) {
	dir := t.TempDir()
	reg, err := loadRegistry(dir)
	if err != nil {
		t.Fatalf("loadRegistry: %v", err)
	}

	infoA := elgato.Info{SerialNumber: "SER-A", DisplayName: "Desk A"}
	infoB := elgato.Info{SerialNumber: "SER-B", DisplayName: "Desk B"}

	a, changed := reg.upsert("SER-A", "Light A", "192.168.1.10:9123", infoA)
	if !changed || a.AID != 2 {
		t.Fatalf("first light = %+v, changed=%v, want AID=2", a, changed)
	}
	b, changed := reg.upsert("SER-B", "Light B", "192.168.1.11:9123", infoB)
	if !changed || b.AID != 3 {
		t.Fatalf("second light = %+v, changed=%v, want AID=3", b, changed)
	}
	if err := reg.save(); err != nil {
		t.Fatalf("save: %v", err)
	}

	// Reload and upsert in reverse order with a new IP for B.
	reg2, err := loadRegistry(dir)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	b2, changed := reg2.upsert("SER-B", "Light B", "192.168.1.99:9123", infoB)
	if !changed || b2.AID != 3 {
		t.Fatalf("reloaded B = %+v, changed=%v, want AID=3", b2, changed)
	}
	a2, changed := reg2.upsert("SER-A", "Light A", "192.168.1.10:9123", infoA)
	if changed || a2.AID != 2 {
		t.Fatalf("reloaded A = %+v, changed=%v, want AID=2 unchanged", a2, changed)
	}

	if !reg2.updateHostPort("SER-A", "Light A", "192.168.1.50:9123") {
		t.Fatal("expected updateHostPort to report change")
	}
	if reg2.updateHostPort("SER-A", "Light A", "192.168.1.50:9123") {
		t.Fatal("expected duplicate updateHostPort to report no change")
	}
}
