// Package discover finds Elgato Key Lights on the LAN via mDNS.
package discover

import (
	"context"
	"log/slog"
	"net"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/brutella/dnssd"
)

// ServiceType is the DNS-SD service Elgato Wi-Fi lights advertise.
const ServiceType = "_elg._tcp.local."

// Light is a discovered device: its mDNS instance name and address.
type Light struct {
	Name     string
	HostPort string // "host:port"
}

// entryToLight converts a browse entry to a Light, choosing the first usable
// (global) IPv4 address. Returns ok=false if none is found.
func entryToLight(e dnssd.BrowseEntry) (Light, bool) {
	for _, ip := range e.IPs {
		v4 := ip.To4()
		if v4 == nil || v4.IsLinkLocalUnicast() {
			continue
		}
		return Light{
			Name:     e.Name,
			HostPort: net.JoinHostPort(v4.String(), strconv.Itoa(e.Port)),
		}, true
	}
	return Light{}, false
}

// Browse performs a single mDNS browse for up to `window`, returning all
// distinct lights found (deduplicated by mDNS instance name). If ifaces is
// non-empty, browsing is restricted to those network interface names.
func Browse(ctx context.Context, window time.Duration, ifaces ...string) ([]Light, error) {
	ctx, cancel := context.WithTimeout(ctx, window)
	defer cancel()

	var mu sync.Mutex
	found := map[string]Light{}
	add := func(e dnssd.BrowseEntry) {
		if l, ok := entryToLight(e); ok {
			mu.Lock()
			found[l.Name] = l
			mu.Unlock()
		}
	}
	rmv := func(e dnssd.BrowseEntry) {}

	var err error
	if len(ifaces) > 0 {
		err = dnssd.LookupTypeAtInterfaces(ctx, ServiceType, add, rmv, ifaces...)
	} else {
		err = dnssd.LookupType(ctx, ServiceType, add, rmv)
	}
	if err != nil && ctx.Err() == nil {
		// A real error, not just the timeout we imposed.
		return nil, err
	}

	mu.Lock()
	out := make([]Light, 0, len(found))
	for _, l := range found {
		out = append(out, l)
	}
	mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// BrowseUntilFound browses repeatedly (each attempt up to `window`) until at
// least one light is found or ctx is cancelled. Between empty attempts it
// waits with exponential backoff starting at `backoff` up to 60s.
func BrowseUntilFound(ctx context.Context, window, backoff time.Duration, ifaces ...string) ([]Light, error) {
	if backoff <= 0 {
		backoff = 5 * time.Second
	}
	maxBackoff := 60 * time.Second
	if backoff > maxBackoff {
		maxBackoff = backoff
	}
	curBackoff := backoff

	for attempt := 1; ; attempt++ {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		lights, err := Browse(ctx, window, ifaces...)
		if err != nil {
			return nil, err
		}
		if len(lights) > 0 {
			return lights, nil
		}
		if curBackoff < maxBackoff || attempt%10 == 0 {
			slog.Info("no Key Lights found yet; retrying", "attempt", attempt, "backoff", curBackoff, "ifaces", ifaces)
		}
		timer := time.NewTimer(curBackoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		if curBackoff < maxBackoff {
			curBackoff *= 2
			if curBackoff > maxBackoff {
				curBackoff = maxBackoff
			}
		}
	}
}
