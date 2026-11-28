// Package elgato is an HTTP client for the Elgato Key Light local API.
package elgato

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Mired bounds supported by the device (143 = 7000K cool, 344 = 2900K warm).
const (
	TempMin = 143
	TempMax = 344
)

// State is the HomeKit-friendly view of a light's current values.
type State struct {
	On          bool
	Brightness  int // 0-100 percent
	Temperature int // 143-344 mireds
}

// Patch is a partial update; nil fields are left unchanged on the device.
type Patch struct {
	On          *bool
	Brightness  *int
	Temperature *int
}

// Info is device metadata from /elgato/accessory-info.
type Info struct {
	ProductName     string `json:"productName"`
	SerialNumber    string `json:"serialNumber"`
	FirmwareVersion string `json:"firmwareVersion"`
	DisplayName     string `json:"displayName"`
	MACAddress      string `json:"macAddress,omitempty"`
}

// wire types mirror the device JSON exactly.
type wireLight struct {
	On          *int `json:"on,omitempty"`
	Brightness  *int `json:"brightness,omitempty"`
	Temperature *int `json:"temperature,omitempty"`
}

type wireLights struct {
	NumberOfLights int         `json:"numberOfLights,omitempty"`
	Lights         []wireLight `json:"lights"`
}

// Client talks to one Key Light at host:port.
type Client struct {
	mu         sync.RWMutex
	hostPort   string
	hc         *http.Client
	retryDelay time.Duration
}

// New returns a client for a light addressed as "host:port" (no scheme).
func New(hostPort string) *Client {
	tr := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   2 * time.Second,
			KeepAlive: 15 * time.Second,
		}).DialContext,
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: 3 * time.Second,
	}
	return &Client{
		hostPort:   hostPort,
		hc:         &http.Client{Transport: tr, Timeout: 4 * time.Second},
		retryDelay: 150 * time.Millisecond,
	}
}

// HostPort returns the current target "host:port".
func (c *Client) HostPort() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.hostPort
}

// SetHostPort updates the target "host:port" for subsequent requests.
func (c *Client) SetHostPort(hostPort string) {
	c.mu.Lock()
	c.hostPort = hostPort
	c.mu.Unlock()
}

func (c *Client) baseURL() string {
	return "http://" + c.HostPort()
}

func clampBrightness(v int) int {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

func clampTemperature(v int) int {
	if v < TempMin {
		return TempMin
	}
	if v > TempMax {
		return TempMax
	}
	return v
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Get returns the first light's current state.
func (c *Client) Get(ctx context.Context) (State, error) {
	var out wireLights
	if err := c.do(ctx, http.MethodGet, "/elgato/lights", nil, true, &out); err != nil {
		return State{}, err
	}
	if len(out.Lights) == 0 {
		return State{}, fmt.Errorf("elgato: no lights in response")
	}
	return fromWire(out.Lights[0]), nil
}

// Set applies a partial update and returns the resulting state (the device
// echoes full state in its PUT response).
func (c *Client) Set(ctx context.Context, p Patch) (State, error) {
	var l wireLight
	if p.On != nil {
		v := b2i(*p.On)
		l.On = &v
	}
	if p.Brightness != nil {
		v := clampBrightness(*p.Brightness)
		l.Brightness = &v
	}
	if p.Temperature != nil {
		v := clampTemperature(*p.Temperature)
		l.Temperature = &v
	}
	payload, err := json.Marshal(wireLights{NumberOfLights: 1, Lights: []wireLight{l}})
	if err != nil {
		return State{}, err
	}
	var out wireLights
	if err := c.do(ctx, http.MethodPut, "/elgato/lights", payload, true, &out); err != nil {
		return State{}, err
	}
	if len(out.Lights) == 0 {
		return State{}, fmt.Errorf("elgato: no lights in PUT response")
	}
	return fromWire(out.Lights[0]), nil
}

// Info returns device metadata.
func (c *Client) Info(ctx context.Context) (Info, error) {
	var out Info
	if err := c.do(ctx, http.MethodGet, "/elgato/accessory-info", nil, true, &out); err != nil {
		return Info{}, err
	}
	return out, nil
}

// Identify flashes the light.
func (c *Client) Identify(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/elgato/identify", nil, false, nil)
}

func (c *Client) do(ctx context.Context, method, path string, body []byte, retryable bool, out interface{}) error {
	err, transient := c.doOnce(ctx, method, path, body, out)
	if err == nil || !retryable || !transient || ctx.Err() != nil {
		return err
	}
	if c.retryDelay > 0 {
		timer := time.NewTimer(c.retryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	err, _ = c.doOnce(ctx, method, path, body, out)
	return err
}

func (c *Client) doOnce(ctx context.Context, method, path string, body []byte, out interface{}) (error, bool) {
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL()+path, bodyReader)
	if err != nil {
		return err, false
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		return err, isTransientNetErr(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		if msg := strings.TrimSpace(string(errBody)); msg != "" {
			return fmt.Errorf("elgato: %s %s -> %s: %s", req.Method, req.URL.Path, resp.Status, msg), false
		}
		return fmt.Errorf("elgato: %s %s -> %s", req.Method, req.URL.Path, resp.Status), false
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, false
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out); err != nil {
		return err, isTransientNetErr(err)
	}
	return nil, false
}

func isTransientNetErr(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ENETUNREACH) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func fromWire(l wireLight) State {
	s := State{}
	if l.On != nil {
		s.On = *l.On != 0
	}
	if l.Brightness != nil {
		s.Brightness = *l.Brightness
	}
	if l.Temperature != nil {
		s.Temperature = *l.Temperature
	}
	return s
}
