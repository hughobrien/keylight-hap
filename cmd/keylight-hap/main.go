// Command keylight-hap exposes Elgato Key Lights to HomeKit.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	haplog "github.com/brutella/hap/log"

	"github.com/hughobrien/keylight-hap/internal/bridge"
	"github.com/hughobrien/keylight-hap/internal/discover"
	"github.com/hughobrien/keylight-hap/internal/elgato"
)

func main() {
	bridgeName := flag.String("bridge-name", envOr("KEYLIGHT_HAP_BRIDGE_NAME", "keylight-hap"), "HomeKit bridge name shown during pairing")
	bindAddr := flag.String("bind", envOr("KEYLIGHT_HAP_BIND", ""), "optional IP/host to bind HAP TCP listener to")
	port := flag.Int("port", envIntOr("KEYLIGHT_HAP_PORT", 0), "HAP TCP port (0 = OS-assigned)")
	ifaceList := flag.String("iface", envOr("KEYLIGHT_HAP_IFACES", ""), "comma-separated network interfaces for mDNS discovery and HAP advertisement")
	pollInterval := flag.Duration("poll-interval", envDurOr("KEYLIGHT_HAP_POLL_INTERVAL", 20*time.Second), "state-sync poll interval")
	discoveryTimeout := flag.Duration("discovery-timeout", envDurOr("KEYLIGHT_HAP_DISCOVERY_TIMEOUT", 5*time.Second), "mDNS browse window per attempt")
	stateDir := flag.String("state-dir", envOr("KEYLIGHT_HAP_STATE_DIR", "/var/lib/keylight-hap"), "PIN + pairing storage directory")
	debug := flag.Bool("debug", envBoolOr("KEYLIGHT_HAP_DEBUG", false), "enable verbose HAP debug logging (logs raw protocol payloads)")
	flag.Parse()

	if *pollInterval <= 0 {
		slog.Error("invalid poll-interval; must be positive", "pollInterval", *pollInterval)
		os.Exit(1)
	}
	if *discoveryTimeout <= 0 {
		slog.Error("invalid discovery-timeout; must be positive", "discoveryTimeout", *discoveryTimeout)
		os.Exit(1)
	}
	if *port < 0 || *port > 65535 {
		slog.Error("invalid port; must be 0..65535", "port", *port)
		os.Exit(1)
	}

	if *debug {
		haplog.Debug.Enable()
	}

	ifaces := parseCSV(*ifaceList)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	saved, err := bridge.LoadSavedLights(*stateDir)
	if err != nil {
		slog.Warn("failed to load cached lights; ignoring", "err", err)
	}

	slog.Info("discovering Key Lights", "service", discover.ServiceType, "ifaces", ifaces)
	lights, err := discover.Browse(ctx, *discoveryTimeout, ifaces...)
	if err != nil {
		slog.Error("discovery aborted", "err", err)
		os.Exit(1)
	}
	if len(lights) == 0 && len(saved) == 0 {
		lights, err = discover.BrowseUntilFound(ctx, *discoveryTimeout, 5*time.Second, ifaces...)
		if err != nil {
			slog.Error("discovery aborted", "err", err)
			os.Exit(1)
		}
	} else if len(lights) == 0 {
		slog.Warn("no Key Lights discovered at startup; starting from cached lights", "cached", len(saved))
	}
	slog.Info("discovered lights", "count", len(lights))

	targets := make([]bridge.Target, 0, len(lights))
	for _, l := range lights {
		slog.Info("light", "name", l.Name, "addr", l.HostPort)
		targets = append(targets, bridge.Target{Name: l.Name, Client: elgato.New(l.HostPort)})
	}

	b, err := bridge.New(ctx, bridge.Options{
		StateDir:     *stateDir,
		BridgeName:   *bridgeName,
		BindAddr:     *bindAddr,
		Port:         *port,
		Ifaces:       ifaces,
		PollInterval: *pollInterval,
		Lights:       targets,
		Resolve: func(ctx context.Context) ([]discover.Light, error) {
			return discover.Browse(ctx, *discoveryTimeout, ifaces...)
		},
	})
	if err != nil {
		slog.Error("bridge setup failed", "err", err)
		os.Exit(1)
	}

	if !b.Server.IsPaired() {
		slog.Info("HomeKit PIN", "pin", bridge.FormatPin(b.Pin))
	} else {
		slog.Info("HomeKit bridge already paired")
	}

	if err := b.Run(ctx); err != nil && ctx.Err() == nil {
		slog.Error("server stopped", "err", err)
		os.Exit(1)
	}
}

func parseCSV(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envIntOr(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		n, err := strconv.Atoi(v)
		if err == nil {
			return n
		}
		slog.Warn("ignoring invalid integer env var", "key", key, "value", v, "err", err)
	}
	return def
}

func envDurOr(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		d, err := time.ParseDuration(v)
		if err == nil {
			return d
		}
		slog.Warn("ignoring invalid duration env var", "key", key, "value", v, "err", err)
	}
	return def
}

func envBoolOr(key string, def bool) bool {
	if v := os.Getenv(key); v != "" {
		b, err := strconv.ParseBool(v)
		if err == nil {
			return b
		}
		slog.Warn("ignoring invalid boolean env var", "key", key, "value", v, "err", err)
	}
	return def
}
