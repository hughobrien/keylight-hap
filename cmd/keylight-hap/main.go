// Command keylight-hap exposes Elgato Key Lights to HomeKit.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net"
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
	"github.com/hughobrien/keylight-hap/internal/unifi"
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
	unifiKick := flag.Bool("unifi-kick", envBoolOr("KEYLIGHT_HAP_UNIFI_KICK", false), "enable UniFi kick-sta recovery for unreachable lights")
	unifiURL := flag.String("unifi-url", envOr("KEYLIGHT_HAP_UNIFI_URL", ""), "UniFi controller base URL (required with --unifi-kick)")
	unifiSite := flag.String("unifi-site", envOr("KEYLIGHT_HAP_UNIFI_SITE", "default"), "UniFi site name")
	unifiUser := flag.String("unifi-user", envOr("KEYLIGHT_HAP_UNIFI_USER", ""), "UniFi username (required with --unifi-kick)")
	unifiPasswordFile := flag.String("unifi-password-file", envOr("KEYLIGHT_HAP_UNIFI_PASSWORD_FILE", ""), "path to UniFi password file (required with --unifi-kick)")
	unifiSkipVerify := flag.Bool("unifi-insecure-skip-verify", envBoolOr("KEYLIGHT_HAP_UNIFI_INSECURE_SKIP_VERIFY", false), "skip TLS certificate verification for UniFi controller")
	unifiKickAfter := flag.Duration("unifi-kick-after", envDurOr("KEYLIGHT_HAP_UNIFI_KICK_AFTER", 5*time.Minute), "continuous poll failure duration before attempting UniFi kick")
	unifiKickCooldown := flag.Duration("unifi-kick-cooldown", envDurOr("KEYLIGHT_HAP_UNIFI_KICK_COOLDOWN", 30*time.Minute), "minimum interval between UniFi kicks per light")
	unifiMinUptime := flag.Duration("unifi-min-uptime", envDurOr("KEYLIGHT_HAP_UNIFI_MIN_UPTIME", 2*time.Minute), "minimum UniFi client association uptime before kicking")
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

	var recoverFn func(ctx context.Context, target bridge.LightTarget) (bool, error)
	if *unifiKick {
		if strings.TrimSpace(*unifiURL) == "" {
			slog.Error("--unifi-url is required when --unifi-kick is enabled")
			os.Exit(1)
		}
		if strings.TrimSpace(*unifiUser) == "" {
			slog.Error("--unifi-user is required when --unifi-kick is enabled")
			os.Exit(1)
		}
		if strings.TrimSpace(*unifiPasswordFile) == "" {
			slog.Error("--unifi-password-file is required when --unifi-kick is enabled")
			os.Exit(1)
		}
		if *unifiKickAfter <= 0 {
			slog.Error("invalid unifi-kick-after; must be positive", "unifiKickAfter", *unifiKickAfter)
			os.Exit(1)
		}
		if *unifiKickCooldown <= 0 {
			slog.Error("invalid unifi-kick-cooldown; must be positive", "unifiKickCooldown", *unifiKickCooldown)
			os.Exit(1)
		}
		if *unifiMinUptime < 0 {
			slog.Error("invalid unifi-min-uptime; must be non-negative", "unifiMinUptime", *unifiMinUptime)
			os.Exit(1)
		}
		pwBytes, err := os.ReadFile(*unifiPasswordFile)
		if err != nil {
			slog.Error("failed to read unifi password file", "path", *unifiPasswordFile, "err", err)
			os.Exit(1)
		}
		pw := strings.TrimSpace(string(pwBytes))
		if pw == "" {
			slog.Error("unifi password file is empty", "path", *unifiPasswordFile)
			os.Exit(1)
		}
		uc, err := unifi.New(unifi.Config{
			URL:        *unifiURL,
			Site:       *unifiSite,
			Username:   *unifiUser,
			Password:   pw,
			SkipVerify: *unifiSkipVerify,
			MinUptime:  *unifiMinUptime,
		})
		if err != nil {
			slog.Error("invalid UniFi configuration", "err", err)
			os.Exit(1)
		}
		slog.Info("UniFi stuck-light recovery enabled",
			"url", *unifiURL,
			"site", *unifiSite,
			"after", *unifiKickAfter,
			"cooldown", *unifiKickCooldown,
			"minUptime", *unifiMinUptime,
		)
		recoverFn = func(ctx context.Context, target bridge.LightTarget) (bool, error) {
			host, _, err := net.SplitHostPort(target.HostPort)
			if err != nil {
				host = target.HostPort
			}
			res, err := uc.KickIfAssociated(ctx, target.MAC, host)
			if err != nil {
				return false, err
			}
			if res.Kicked {
				slog.Warn("kicked stuck Key Light via UniFi",
					"light", target.Name, "mac", res.MAC, "uptime", res.Uptime, "ap", res.APMAC)
				return true, nil
			}
			slog.Info("skipped UniFi kick",
				"light", target.Name, "mac", res.MAC, "reason", res.Reason, "uptime", res.Uptime)
			return false, nil
		}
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
		Recover:         recoverFn,
		RecoverAfter:    *unifiKickAfter,
		RecoverCooldown: *unifiKickCooldown,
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
