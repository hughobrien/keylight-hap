package bridge

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/brutella/hap"

	"github.com/hughobrien/keylight-hap/internal/discover"
	"github.com/hughobrien/keylight-hap/internal/elgato"
)

func TestLightAccessory_WriteAndSync(t *testing.T) {
	d := elgato.NewFakeDevice()
	defer d.Close()
	c := elgato.New(d.HostPort())
	ctx := context.Background()

	la := newLightAccessory(ctx, 2, "Desk", "Elgato Key Light",
		elgato.Info{ProductName: "Elgato Key Light", SerialNumber: "S1"},
		elgato.State{On: true, Brightness: 20, Temperature: 213}, c, hap.NewFsStore(t.TempDir()))

	if err := la.onBrightnessWrite(70); err != nil {
		t.Fatalf("onBrightnessWrite: %v", err)
	}
	if err := la.onPowerWrite(false); err != nil {
		t.Fatalf("onPowerWrite: %v", err)
	}
	if err := la.onTemperatureWrite(280); err != nil {
		t.Fatalf("onTemperatureWrite: %v", err)
	}
	st, err := c.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.On || st.Brightness != 70 || st.Temperature != 280 {
		t.Fatalf("device state = %+v, want On=false Brightness=70 Temperature=280", st)
	}

	la.a.A.IdentifyFunc(nil)
	if d.IdentifyCount() != 1 {
		t.Fatalf("IdentifyCount = %d, want 1", d.IdentifyCount())
	}

	// sync() reflects an out-of-band device change onto the characteristics.
	la.sync(elgato.State{On: true, Brightness: 70, Temperature: 300})
	if la.ct.Value() != 300 {
		t.Fatalf("ct value = %d, want 300", la.ct.Value())
	}
}

func TestLightAccessory_WriteErrorPropagates(t *testing.T) {
	d := elgato.NewFakeDevice()
	c := elgato.New(d.HostPort())
	d.Close()

	la := newLightAccessory(context.Background(), 2, "Desk", "Elgato Key Light",
		elgato.Info{ProductName: "Elgato Key Light", SerialNumber: "S1"},
		elgato.State{On: true, Brightness: 20, Temperature: 213}, c, hap.NewFsStore(t.TempDir()))

	if err := la.onPowerWrite(false); err == nil {
		t.Fatal("expected error from onPowerWrite when device offline")
	}
	if err := la.onBrightnessWrite(50); err == nil {
		t.Fatal("expected error from onBrightnessWrite when device offline")
	}
	if err := la.onTemperatureWrite(250); err == nil {
		t.Fatal("expected error from onTemperatureWrite when device offline")
	}
}

func TestPollWriteRace_StalePollDiscarded(t *testing.T) {
	d := elgato.NewFakeDevice()
	defer d.Close()
	c := elgato.New(d.HostPort())
	ctx := context.Background()

	la := newLightAccessory(ctx, 2, "Desk", "Elgato Key Light",
		elgato.Info{ProductName: "Elgato Key Light", SerialNumber: "S1"},
		elgato.State{On: true, Brightness: 20, Temperature: 213}, c, hap.NewFsStore(t.TempDir()))

	gen := la.currentWriteGen()
	if err := la.onPowerWrite(false); err != nil {
		t.Fatalf("onPowerWrite: %v", err)
	}
	la.on.SetValue(false)

	// A stale poll that started before onPowerWrite must be discarded.
	if la.syncIfFresh(elgato.State{On: true, Brightness: 20, Temperature: 213}, gen) {
		t.Fatal("expected stale poll to be discarded")
	}
	if la.on.Value() {
		t.Fatal("stale poll reverted power state")
	}

	// A fresh poll captured after the write succeeds.
	gen2 := la.currentWriteGen()
	if !la.syncIfFresh(elgato.State{On: false, Brightness: 33, Temperature: 213}, gen2) {
		t.Fatal("expected fresh poll to be applied")
	}
	if la.bright.Value() != 33 {
		t.Fatalf("brightness = %d, want 33", la.bright.Value())
	}
}

func TestNew_BuildsServerWithPin(t *testing.T) {
	d := elgato.NewFakeDevice()
	defer d.Close()

	b, err := New(context.Background(), Options{
		StateDir:     t.TempDir(),
		BridgeName:   "test-bridge",
		Port:         0,
		PollInterval: 20 * time.Millisecond,
		Lights:       []Target{{Name: "Desk", Client: elgato.New(d.HostPort())}},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if len(b.Pin) != 8 {
		t.Fatalf("pin: %q", b.Pin)
	}
	if b.Server == nil {
		t.Fatal("nil server")
	}
	if len(b.lights) != 1 {
		t.Fatalf("lights: %d", len(b.lights))
	}
}

func TestNew_StartsFromCachedLightsWhenOffline(t *testing.T) {
	dir := t.TempDir()
	d := elgato.NewFakeDevice()
	hp := d.HostPort()

	// Seed lights.json via a normal bridge startup.
	_, err := New(context.Background(), Options{
		StateDir:     dir,
		BridgeName:   "test-bridge",
		PollInterval: time.Second,
		Lights:       []Target{{Name: "Elgato Key Light C998", Client: elgato.New(hp)}},
	})
	if err != nil {
		t.Fatalf("seed New: %v", err)
	}
	d.Close()

	// Now start with no discovered lights (simulating unplugged light at boot).
	b, err := New(context.Background(), Options{
		StateDir:     dir,
		BridgeName:   "test-bridge",
		PollInterval: time.Second,
	})
	if err != nil {
		t.Fatalf("offline New: %v", err)
	}
	if len(b.lights) != 1 {
		t.Fatalf("lights = %d, want 1", len(b.lights))
	}
	if b.lights[0].a.A.Id != 2 {
		t.Fatalf("aid = %d, want 2", b.lights[0].a.A.Id)
	}
	if !b.lights[0].initiallyOffline {
		t.Fatal("expected initiallyOffline = true")
	}
}

func TestPollLoop_SyncsAndReResolvesIP(t *testing.T) {
	d1 := elgato.NewFakeDevice()
	d2 := elgato.NewFakeDevice()
	defer d2.Close()

	bval := 77
	if _, err := elgato.New(d2.HostPort()).Set(context.Background(), elgato.Patch{Brightness: &bval}); err != nil {
		t.Fatalf("seed d2: %v", err)
	}

	b, err := New(context.Background(), Options{
		StateDir:     t.TempDir(),
		BridgeName:   "test-bridge",
		PollInterval: 10 * time.Millisecond,
		Lights:       []Target{{Name: "Elgato Key Light C998", Client: elgato.New(d1.HostPort())}},
		Resolve: func(context.Context) ([]discover.Light, error) {
			return []discover.Light{{Name: "Elgato Key Light C998", HostPort: d2.HostPort()}}, nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Simulate DHCP IP change: d1 goes away, d2 is at the new address.
	d1.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.pollLoop(ctx, b.lights[0])

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if b.lights[0].client.HostPort() == d2.HostPort() && b.lights[0].bright.Value() == 77 {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("pollLoop did not re-resolve and sync: hostPort=%q brightness=%d",
		b.lights[0].client.HostPort(), b.lights[0].bright.Value())
}

func TestPollLoop_RecoverAndCooldown(t *testing.T) {
	d := elgato.NewFakeDevice()
	hp := d.HostPort()

	var (
		mu      sync.Mutex
		calls   []LightTarget
		acted   = true
		recover = atomic.Int32{}
	)

	b, err := New(context.Background(), Options{
		StateDir:        t.TempDir(),
		BridgeName:      "test-bridge",
		PollInterval:    15 * time.Millisecond,
		Lights:          []Target{{Name: "Elgato Key Light C998", Client: elgato.New(hp)}},
		RecoverAfter:    40 * time.Millisecond,
		RecoverCooldown: 300 * time.Millisecond,
		Recover: func(_ context.Context, target LightTarget) (bool, error) {
			recover.Add(1)
			mu.Lock()
			calls = append(calls, target)
			a := acted
			mu.Unlock()
			return a, nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	d.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.pollLoop(ctx, b.lights[0])

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && recover.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if recover.Load() != 1 {
		t.Fatalf("recover calls = %d, want 1", recover.Load())
	}

	// During RecoverCooldown, additional poll failures must not re-trigger Recover.
	time.Sleep(100 * time.Millisecond)
	if recover.Load() != 1 {
		t.Fatalf("recover fired during cooldown: calls = %d", recover.Load())
	}

	mu.Lock()
	got := calls[0]
	mu.Unlock()
	if got.MAC != "AA:BB:CC:DD:EE:01" || got.HostPort != hp {
		t.Fatalf("unexpected LightTarget: %+v", got)
	}
}

func TestPollLoop_RecoverNotAssociatedDoesNotSpam(t *testing.T) {
	d := elgato.NewFakeDevice()
	hp := d.HostPort()
	var recoverCalls atomic.Int32

	b, err := New(context.Background(), Options{
		StateDir:        t.TempDir(),
		BridgeName:      "test-bridge",
		PollInterval:    15 * time.Millisecond,
		Lights:          []Target{{Name: "Elgato Key Light C998", Client: elgato.New(hp)}},
		RecoverAfter:    20 * time.Millisecond,
		RecoverCooldown: 30 * time.Minute,
		Recover: func(context.Context, LightTarget) (bool, error) {
			recoverCalls.Add(1)
			return false, nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	d.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.pollLoop(ctx, b.lights[0])

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && recoverCalls.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(120 * time.Millisecond)
	if got := recoverCalls.Load(); got != 1 {
		t.Fatalf("recover calls = %d, want 1 (must not spam every poll tick)", got)
	}
}
