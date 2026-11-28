package discover

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/brutella/dnssd"
)

func TestEntryToLight_PicksIPv4(t *testing.T) {
	e := dnssd.BrowseEntry{
		Name: "Elgato Key Light AE8A",
		Port: 9123,
		IPs:  []net.IP{net.ParseIP("fe80::1"), net.ParseIP("192.168.1.31")},
	}
	l, ok := entryToLight(e)
	if !ok {
		t.Fatal("expected ok")
	}
	if l.Name != "Elgato Key Light AE8A" {
		t.Fatalf("name: %q", l.Name)
	}
	if l.HostPort != "192.168.1.31:9123" {
		t.Fatalf("hostport: %q", l.HostPort)
	}
}

func TestEntryToLight_NoUsableIP(t *testing.T) {
	e := dnssd.BrowseEntry{Name: "x", Port: 9123, IPs: []net.IP{net.ParseIP("fe80::1")}}
	if _, ok := entryToLight(e); ok {
		t.Fatal("expected not ok when only link-local IPv6 present")
	}
}

func TestEntryToLight_SkipsLinkLocalIPv4(t *testing.T) {
	e := dnssd.BrowseEntry{
		Name: "Elgato Key Light",
		Port: 9123,
		IPs:  []net.IP{net.ParseIP("169.254.1.10"), net.ParseIP("192.168.1.31")},
	}
	l, ok := entryToLight(e)
	if !ok {
		t.Fatal("expected ok")
	}
	if l.HostPort != "192.168.1.31:9123" {
		t.Fatalf("hostport = %q, want 192.168.1.31:9123", l.HostPort)
	}
}

func TestEntryToLight_EmptyIPs(t *testing.T) {
	e := dnssd.BrowseEntry{Name: "x", Port: 9123}
	if _, ok := entryToLight(e); ok {
		t.Fatal("expected not ok when IPs is empty")
	}
}

func TestBrowseUntilFound_CancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := BrowseUntilFound(ctx, time.Second, time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
