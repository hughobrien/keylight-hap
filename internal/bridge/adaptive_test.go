package bridge

import (
	"context"
	"testing"
	"time"

	"github.com/brutella/hap"
	"github.com/brutella/hap/adaptive"

	"github.com/hughobrien/keylight-hap/internal/elgato"
)

func newALTestLight(t *testing.T) (*lightAccessory, *elgato.Client, *elgato.FakeDevice) {
	t.Helper()
	d := elgato.NewFakeDevice()
	c := elgato.New(d.HostPort())
	ctx := context.Background()
	info, err := c.Info(ctx)
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	st, err := c.Get(ctx)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	la := newLightAccessory(ctx, 2, "Test", "Test", info, st, c, hap.NewFsStore(t.TempDir()))
	return la, c, d
}

func TestAdaptiveLightingDrivesDevice(t *testing.T) {
	la, c, d := newALTestLight(t)
	defer d.Close()
	defer la.al.Stop()

	la.bright.SetValue(100)
	adaptive.EnableForTest(la.al, la.ct.C.Id, la.bright.C.Id, 250)

	if !la.al.IsActive() {
		t.Fatal("expected AL active after enable")
	}
	got, err := c.Get(context.Background())
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Temperature != 250 {
		t.Fatalf("device temperature = %d, want 250 (AL should have driven it)", got.Temperature)
	}
}

func TestAdaptiveLightingDisablesOnExternalChange(t *testing.T) {
	la, _, d := newALTestLight(t)
	defer d.Close()
	defer la.al.Stop()

	la.bright.SetValue(100)
	adaptive.EnableForTest(la.al, la.ct.C.Id, la.bright.C.Id, 250)
	if !la.al.IsActive() {
		t.Fatal("expected AL active after enable")
	}

	// Simulate the poll loop observing an external temperature far from the
	// last AL-commanded value (250). This must disable AL.
	la.sync(elgato.State{On: true, Brightness: 100, Temperature: 143})
	if la.al.IsActive() {
		t.Fatal("expected AL disabled after external temperature change")
	}
}

func TestAdaptiveLightingIgnoresMatchingPoll(t *testing.T) {
	la, _, d := newALTestLight(t)
	defer d.Close()
	defer la.al.Stop()

	la.bright.SetValue(100)
	adaptive.EnableForTest(la.al, la.ct.C.Id, la.bright.C.Id, 250)

	// A poll reporting the AL-commanded value (within tolerance) must NOT disable.
	la.sync(elgato.State{On: true, Brightness: 100, Temperature: 250})
	if !la.al.IsActive() {
		t.Fatal("AL should stay active when the poll matches the commanded temperature")
	}
}

func TestAdaptiveLightingSkipsWriteWhenOffAndAppliesOnPowerOn(t *testing.T) {
	la, c, d := newALTestLight(t)
	defer d.Close()
	defer la.al.Stop()

	// Turn light off; device starts at temp 213.
	if err := la.onPowerWrite(false); err != nil {
		t.Fatalf("onPowerWrite: %v", err)
	}
	la.on.SetValue(false)
	la.bright.SetValue(100)

	adaptive.EnableForTest(la.al, la.ct.C.Id, la.bright.C.Id, 280)
	if !la.al.IsActive() {
		t.Fatal("expected AL active while off")
	}
	got, err := c.Get(context.Background())
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Temperature != 213 {
		t.Fatalf("device temperature = %d, want 213 (should not write while off)", got.Temperature)
	}

	// Polling while off must not disable AL.
	la.sync(elgato.State{On: false, Brightness: 100, Temperature: 213})
	if !la.al.IsActive() {
		t.Fatal("AL should stay active when polled off")
	}

	// Turning the light on re-applies the AL curve temperature.
	if err := la.onPowerWrite(true); err != nil {
		t.Fatalf("onPowerWrite(true): %v", err)
	}
	la.on.SetValue(true)
	la.al.HandleBrightnessChanged()

	got, err = c.Get(context.Background())
	if err != nil {
		t.Fatalf("get after power on: %v", err)
	}
	if got.Temperature != 280 {
		t.Fatalf("device temperature = %d, want 280 after power on", got.Temperature)
	}
}

func TestAdaptiveLightingExternalPowerOnResyncs(t *testing.T) {
	la, c, d := newALTestLight(t)
	defer d.Close()
	defer la.al.Stop()

	if err := la.onPowerWrite(false); err != nil {
		t.Fatalf("onPowerWrite: %v", err)
	}
	la.on.SetValue(false)
	la.bright.SetValue(100)
	adaptive.EnableForTest(la.al, la.ct.C.Id, la.bright.C.Id, 260)

	// External controller turns light on at an old temperature (143).
	la.sync(elgato.State{On: true, Brightness: 100, Temperature: 143})
	if !la.al.IsActive() {
		t.Fatal("expected AL to remain active on external power-on")
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		got, err := c.Get(context.Background())
		if err == nil && got.Temperature == 260 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("expected AL to push 260 mired after external power-on")
}

func TestAdaptiveLightingManualTempWriteDisablesAL(t *testing.T) {
	la, _, d := newALTestLight(t)
	defer d.Close()
	defer la.al.Stop()

	la.bright.SetValue(100)
	adaptive.EnableForTest(la.al, la.ct.C.Id, la.bright.C.Id, 250)

	if err := la.onTemperatureWrite(190); err != nil {
		t.Fatalf("onTemperatureWrite: %v", err)
	}
	if la.al.IsActive() {
		t.Fatal("expected AL disabled after manual temperature write")
	}
}

func TestAdaptiveLightingPersistsAndRestoresAcrossRestart(t *testing.T) {
	d := elgato.NewFakeDevice()
	defer d.Close()
	c := elgato.New(d.HostPort())
	ctx := context.Background()
	info, err := c.Info(ctx)
	if err != nil {
		t.Fatalf("info: %v", err)
	}
	st, err := c.Get(ctx)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	store := hap.NewFsStore(t.TempDir())

	la1 := newLightAccessory(ctx, 2, "Test", "Test", info, st, c, store)
	la1.bright.SetValue(100)
	adaptive.EnableForTest(la1.al, la1.ct.C.Id, la1.bright.C.Id, 310)
	la1.al.Stop()

	// Reset device temperature to verify Restore drives it again.
	orig := 213
	if _, err := c.Set(ctx, elgato.Patch{Temperature: &orig}); err != nil {
		t.Fatalf("reset temp: %v", err)
	}

	la2 := newLightAccessory(ctx, 2, "Test", "Test", info, st, c, store)
	defer la2.al.Stop()
	la2.restoreAdaptive()

	if !la2.al.IsActive() {
		t.Fatal("expected AL active after restoreAdaptive")
	}
	got, err := c.Get(ctx)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Temperature != 310 {
		t.Fatalf("device temperature = %d, want 310 after restore", got.Temperature)
	}
}
