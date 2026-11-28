package bridge

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/brutella/hap"
	"github.com/brutella/hap/accessory"

	"github.com/hughobrien/keylight-hap/internal/discover"
	"github.com/hughobrien/keylight-hap/internal/elgato"
)

const (
	defaultPollInterval         = 20 * time.Second
	pollWarnRepeat              = 30 * time.Minute
	resolveCooldown             = 5 * time.Minute
	resolveFailThresh           = 3
	defaultRecoverAfter         = 5 * time.Minute
	defaultRecoverCooldown      = 30 * time.Minute
	defaultRecoverCheckInterval = 5 * time.Minute
)

// Target is a discovered light to expose: a display-name hint and its client.
type Target struct {
	Name   string
	Client *elgato.Client
}

// LightTarget identifies a light for out-of-band recovery hooks.
type LightTarget struct {
	Name     string
	MAC      string
	HostPort string
}

// Options configures the bridge.
type Options struct {
	StateDir        string
	BridgeName      string
	BindAddr        string
	Port            int
	Ifaces          []string
	PollInterval    time.Duration
	Lights          []Target
	Resolve         func(ctx context.Context) ([]discover.Light, error)
	Recover         func(ctx context.Context, target LightTarget) (bool, error)
	RecoverAfter    time.Duration
	RecoverCooldown time.Duration
}

// Bridge holds the assembled HAP server and the light accessories it polls.
type Bridge struct {
	Server *hap.Server
	Pin    string

	lights          []*lightAccessory
	poll            time.Duration
	registry        *registry
	resolve         func(ctx context.Context) ([]discover.Light, error)
	recover         func(ctx context.Context, target LightTarget) (bool, error)
	recoverAfter    time.Duration
	recoverCooldown time.Duration

	resolveMu   sync.Mutex
	lastResolve time.Time
}

// New queries each target for its info + state, merges with persisted light
// metadata for stable AIDs and offline startup, builds one accessory per light
// under a bridge, loads/generates the PIN, and constructs the server.
func New(ctx context.Context, opts Options) (*Bridge, error) {
	poll := opts.PollInterval
	if poll <= 0 {
		poll = defaultPollInterval
	}

	reg, err := loadRegistry(opts.StateDir)
	if err != nil {
		slog.Warn("load light registry failed; starting fresh", "err", err)
	}

	if len(opts.Lights) == 0 && len(reg.snapshot()) == 0 {
		return nil, fmt.Errorf("bridge: no lights")
	}

	recoverAfter := opts.RecoverAfter
	if recoverAfter <= 0 {
		recoverAfter = defaultRecoverAfter
	}
	recoverCooldown := opts.RecoverCooldown
	if recoverCooldown <= 0 {
		recoverCooldown = defaultRecoverCooldown
	}

	b := &Bridge{
		poll:            poll,
		registry:        reg,
		resolve:         opts.Resolve,
		recover:         opts.Recover,
		recoverAfter:    recoverAfter,
		recoverCooldown: recoverCooldown,
	}

	store := hap.NewFsStore(opts.StateDir)
	seen := map[string]bool{}

	for _, t := range opts.Lights {
		info, infoErr := t.Client.Info(ctx)
		var st elgato.State
		var stErr error
		if infoErr == nil {
			st, stErr = t.Client.Get(ctx)
		}

		if infoErr != nil || stErr != nil {
			err := infoErr
			if err == nil {
				err = stErr
			}
			if saved, ok := reg.findByMDNS(t.Name); ok {
				slog.Warn("light unreachable at startup; using cached metadata",
					"light", accessoryName(saved.Info, t.Name), "addr", t.Client.HostPort(), "err", err)
				la := newLightAccessory(ctx, saved.AID, accessoryName(saved.Info, t.Name), t.Name, saved.Info,
					elgato.State{Temperature: elgato.TempMin}, t.Client, store)
				la.initiallyOffline = true
				b.lights = append(b.lights, la)
				seen[saved.key()] = true
				continue
			}
			if len(opts.Lights) == 1 && len(reg.snapshot()) == 0 {
				if infoErr != nil {
					return nil, fmt.Errorf("bridge: info for %s: %w", t.Name, infoErr)
				}
				return nil, fmt.Errorf("bridge: state for %s: %w", t.Name, stErr)
			}
			slog.Warn("skipping unreachable light at startup", "light", t.Name, "addr", t.Client.HostPort(), "err", err)
			continue
		}

		saved, _ := reg.upsert(info.SerialNumber, t.Name, t.Client.HostPort(), info)
		la := newLightAccessory(ctx, saved.AID, accessoryName(info, t.Name), t.Name, info, st, t.Client, store)
		b.lights = append(b.lights, la)
		seen[saved.key()] = true
	}

	for _, saved := range reg.snapshot() {
		if seen[saved.key()] {
			continue
		}
		slog.Warn("cached light not discovered at startup; exposing as offline",
			"light", accessoryName(saved.Info, saved.MDNSName), "addr", saved.HostPort)
		c := elgato.New(saved.HostPort)
		la := newLightAccessory(ctx, saved.AID, accessoryName(saved.Info, saved.MDNSName), saved.MDNSName,
			saved.Info, elgato.State{Temperature: elgato.TempMin}, c, store)
		la.initiallyOffline = true
		b.lights = append(b.lights, la)
	}

	if len(b.lights) == 0 {
		return nil, fmt.Errorf("bridge: no reachable lights")
	}

	sort.Slice(b.lights, func(i, j int) bool {
		return b.lights[i].a.A.Id < b.lights[j].a.A.Id
	})
	children := make([]*accessory.A, 0, len(b.lights))
	for _, la := range b.lights {
		children = append(children, la.a.A)
	}

	if err := reg.save(); err != nil {
		slog.Warn("save light registry failed", "err", err)
	}

	bridgeAcc := accessory.NewBridge(accessory.Info{
		Name:         opts.BridgeName,
		Manufacturer: "keylight-hap",
		Model:        "keylight-hap",
	})

	server, err := hap.NewServer(store, bridgeAcc.A, children...)
	if err != nil {
		return nil, fmt.Errorf("bridge: new server: %w", err)
	}

	pin, err := loadOrGeneratePin(opts.StateDir)
	if err != nil {
		return nil, fmt.Errorf("bridge: pin: %w", err)
	}
	server.Pin = pin
	if opts.BindAddr != "" {
		server.Addr = net.JoinHostPort(opts.BindAddr, strconv.Itoa(opts.Port))
	} else {
		server.Addr = ":" + strconv.Itoa(opts.Port)
	}
	server.Ifaces = opts.Ifaces

	for _, la := range b.lights {
		la.restoreAdaptive()
	}

	b.Server = server
	b.Pin = pin
	return b, nil
}

// accessoryName picks a HomeKit name: device displayName, else the mDNS name.
func accessoryName(info elgato.Info, mdnsName string) string {
	if info.DisplayName != "" {
		return info.DisplayName
	}
	if mdnsName != "" {
		return mdnsName
	}
	return info.ProductName
}

// Run starts the poll loops and serves until ctx is cancelled.
func (b *Bridge) Run(ctx context.Context) error {
	defer func() {
		for _, la := range b.lights {
			if la.al != nil {
				la.al.Stop()
			}
		}
	}()
	for i := range b.lights {
		go b.pollLoop(ctx, b.lights[i])
	}
	return b.Server.ListenAndServe(ctx)
}

func (b *Bridge) pollLoop(ctx context.Context, la *lightAccessory) {
	ticker := time.NewTicker(b.poll)
	defer ticker.Stop()

	unreachable := la.initiallyOffline
	consecFails := 0
	var lastWarn time.Time
	var firstFail time.Time
	var lastRecover time.Time
	lastRecoverActed := false

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			gen := la.currentWriteGen()
			st, err := la.client.Get(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				if firstFail.IsZero() {
					firstFail = time.Now()
				}
				consecFails++
				if !unreachable || time.Since(lastWarn) >= pollWarnRepeat {
					slog.Warn("poll failed", "light", la.name, "addr", la.client.HostPort(), "failures", consecFails, "err", err)
					unreachable = true
					lastWarn = time.Now()
				}
				recovered := false
				if b.resolve != nil && consecFails >= resolveFailThresh {
					if b.tryReResolve(ctx, la) {
						gen = la.currentWriteGen()
						if retrySt, retryErr := la.client.Get(ctx); retryErr == nil {
							slog.Info("light reachable", "light", la.name, "addr", la.client.HostPort())
							unreachable = false
							consecFails = 0
							firstFail = time.Time{}
							la.syncIfFresh(retrySt, gen)
							recovered = true
						}
					}
				}
				if !recovered && b.recover != nil && time.Since(firstFail) >= b.recoverAfter && (b.resolve == nil || consecFails >= resolveFailThresh) {
					wait := b.recoverCooldown
					if !lastRecoverActed && defaultRecoverCheckInterval < wait {
						wait = defaultRecoverCheckInterval
					}
					if lastRecover.IsZero() || time.Since(lastRecover) >= wait {
						lastRecover = time.Now()
						acted, recErr := b.recover(ctx, LightTarget{
							Name:     la.name,
							MAC:      la.mac,
							HostPort: la.client.HostPort(),
						})
						if ctx.Err() != nil {
							return
						}
						lastRecoverActed = acted
						if recErr != nil {
							slog.Warn("light recovery failed", "light", la.name, "addr", la.client.HostPort(), "err", recErr)
						}
					}
				}
				continue
			}
			if unreachable {
				slog.Info("light reachable", "light", la.name, "addr", la.client.HostPort())
				unreachable = false
			}
			consecFails = 0
			firstFail = time.Time{}
			if la.mac == "" {
				if info, infoErr := la.client.Info(ctx); infoErr == nil && info.MACAddress != "" {
					la.mac = info.MACAddress
					if b.registry != nil && b.registry.updateInfo(la.serial, la.mdnsName, info) {
						if err := b.registry.save(); err != nil {
							slog.Warn("save light registry failed", "err", err)
						}
					}
				}
			}
			la.syncIfFresh(st, gen)
		}
	}
}

func (b *Bridge) tryReResolve(ctx context.Context, la *lightAccessory) bool {
	b.resolveMu.Lock()
	if !b.lastResolve.IsZero() && time.Since(b.lastResolve) < resolveCooldown {
		b.resolveMu.Unlock()
		return false
	}
	b.lastResolve = time.Now()
	b.resolveMu.Unlock()

	found, err := b.resolve(ctx)
	if err != nil {
		slog.Debug("re-discovery failed", "light", la.name, "err", err)
		return false
	}

	var matchedHostPort string
	for _, cand := range found {
		if la.mdnsName != "" && cand.Name == la.mdnsName {
			matchedHostPort = cand.HostPort
			break
		}
	}

	if matchedHostPort == "" && la.serial != "" {
		assigned := map[string]bool{}
		for _, other := range b.lights {
			if other != la {
				assigned[other.client.HostPort()] = true
			}
		}
		for _, cand := range found {
			if assigned[cand.HostPort] {
				continue
			}
			info, err := elgato.New(cand.HostPort).Info(ctx)
			if err == nil && info.SerialNumber == la.serial {
				matchedHostPort = cand.HostPort
				break
			}
		}
	}

	if matchedHostPort == "" || matchedHostPort == la.client.HostPort() {
		return false
	}

	oldAddr := la.client.HostPort()
	la.client.SetHostPort(matchedHostPort)
	if b.registry != nil && b.registry.updateHostPort(la.serial, la.mdnsName, matchedHostPort) {
		if err := b.registry.save(); err != nil {
			slog.Warn("save light registry failed", "err", err)
		}
	}
	slog.Info("light address updated", "light", la.name, "oldAddr", oldAddr, "newAddr", matchedHostPort)
	return true
}
