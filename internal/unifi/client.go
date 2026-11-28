// Package unifi provides a minimal UniFi controller client for kicking
// stuck Wi-Fi stations so they re-associate cleanly.
package unifi

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"
)

const (
	defaultSite    = "default"
	defaultTimeout = 10 * time.Second
)

// Config configures a UniFi controller Client.
type Config struct {
	URL        string
	Site       string
	Username   string
	Password   string
	SkipVerify bool
	MinUptime  time.Duration
	Timeout    time.Duration
}

// Client talks to a UniFi Network controller over its HTTP API.
type Client struct {
	baseURL    *url.URL
	baseStr    string
	site       string
	username   string
	password   string
	skipVerify bool
	minUptime  time.Duration
	timeout    time.Duration
}

// Result describes the outcome of KickIfAssociated.
type Result struct {
	Kicked bool
	Reason string // "kicked", "not_associated", "recently_associated"
	MAC    string
	Uptime time.Duration
	APMAC  string
}

// New validates cfg and returns a Client. Errors never echo cfg.Password.
func New(cfg Config) (*Client, error) {
	rawURL := strings.TrimRight(strings.TrimSpace(cfg.URL), "/")
	if rawURL == "" {
		return nil, fmt.Errorf("unifi: empty url")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("unifi: invalid url: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("unifi: url must be http or https with a host")
	}
	if strings.TrimSpace(cfg.Username) == "" {
		return nil, fmt.Errorf("unifi: empty username")
	}
	if cfg.Password == "" {
		return nil, fmt.Errorf("unifi: empty password")
	}
	if cfg.MinUptime < 0 {
		return nil, fmt.Errorf("unifi: negative min-uptime %v", cfg.MinUptime)
	}
	if cfg.Timeout < 0 {
		return nil, fmt.Errorf("unifi: negative timeout %v", cfg.Timeout)
	}

	site := strings.TrimSpace(cfg.Site)
	if site == "" {
		site = defaultSite
	}
	timeout := cfg.Timeout
	if timeout == 0 {
		timeout = defaultTimeout
	}

	return &Client{
		baseURL:    u,
		baseStr:    rawURL,
		site:       site,
		username:   cfg.Username,
		password:   cfg.Password,
		skipVerify: cfg.SkipVerify,
		minUptime:  cfg.MinUptime,
		timeout:    timeout,
	}, nil
}

type apiMeta struct {
	RC  string `json:"rc"`
	Msg string `json:"msg"`
}

type station struct {
	MAC    string `json:"mac"`
	IP     string `json:"ip"`
	Uptime int64  `json:"uptime"`
	APMAC  string `json:"ap_mac"`
}

type stationResp struct {
	Meta apiMeta   `json:"meta"`
	Data []station `json:"data"`
}

type cmdResp struct {
	Meta apiMeta `json:"meta"`
}

// KickIfAssociated logs into the UniFi controller, checks whether the client
// identified by mac (or ip if mac is empty) is currently associated with
// uptime >= MinUptime, and issues a stamgr kick-sta command if so.
func (c *Client) KickIfAssociated(ctx context.Context, mac, ip string) (Result, error) {
	mac = strings.ToLower(strings.TrimSpace(mac))
	ip = strings.TrimSpace(ip)
	if mac == "" && ip == "" {
		return Result{}, fmt.Errorf("unifi: neither mac nor ip provided")
	}

	jar, err := cookiejar.New(nil)
	if err != nil {
		return Result{}, fmt.Errorf("unifi: cookie jar: %w", err)
	}
	tr := &http.Transport{
		DisableKeepAlives: true,
		TLSClientConfig:   &tls.Config{InsecureSkipVerify: c.skipVerify}, //nolint:gosec // opt-in for self-signed controller cert
	}
	defer tr.CloseIdleConnections()

	hc := &http.Client{
		Transport: tr,
		Jar:       jar,
		Timeout:   c.timeout,
	}

	csrf, err := c.login(ctx, hc, jar)
	if err != nil {
		return Result{}, err
	}
	defer func() {
		logoutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = c.logout(logoutCtx, hc, csrf)
	}()

	sta, found, err := c.lookupStation(ctx, hc, mac, ip)
	if err != nil {
		return Result{}, err
	}
	if !found {
		return Result{Kicked: false, Reason: "not_associated", MAC: mac}, nil
	}
	if mac == "" {
		mac = strings.ToLower(strings.TrimSpace(sta.MAC))
	}

	uptime := time.Duration(sta.Uptime) * time.Second
	if c.minUptime > 0 && uptime < c.minUptime {
		return Result{
			Kicked: false,
			Reason: "recently_associated",
			MAC:    mac,
			Uptime: uptime,
			APMAC:  sta.APMAC,
		}, nil
	}

	if err := c.kickStation(ctx, hc, csrf, mac); err != nil {
		return Result{}, err
	}
	return Result{
		Kicked: true,
		Reason: "kicked",
		MAC:    mac,
		Uptime: uptime,
		APMAC:  sta.APMAC,
	}, nil
}

func (c *Client) login(ctx context.Context, hc *http.Client, jar http.CookieJar) (string, error) {
	payload, err := json.Marshal(struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Strict   bool   `json:"strict"`
	}{
		Username: c.username,
		Password: c.password,
		Strict:   true,
	})
	if err != nil {
		return "", fmt.Errorf("unifi: marshal login: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseStr+"/api/login", bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("unifi: login request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("unifi: login: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unifi: login -> %s", resp.Status)
	}
	_ = body

	csrf := resp.Header.Get("X-Csrf-Token")
	if csrf == "" {
		for _, ck := range jar.Cookies(c.baseURL) {
			if ck.Name == "csrf_token" {
				csrf = ck.Value
				break
			}
		}
	}
	return csrf, nil
}

func (c *Client) logout(ctx context.Context, hc *http.Client, csrf string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseStr+"/api/logout", bytes.NewReader([]byte("{}")))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if csrf != "" {
		req.Header.Set("X-Csrf-Token", csrf)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return nil
}

func (c *Client) lookupStation(ctx context.Context, hc *http.Client, mac, ip string) (station, bool, error) {
	siteEsc := url.PathEscape(c.site)
	if mac != "" {
		u := fmt.Sprintf("%s/api/s/%s/stat/sta/%s", c.baseStr, siteEsc, url.PathEscape(mac))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return station{}, false, err
		}
		resp, err := hc.Do(req)
		if err != nil {
			return station{}, false, fmt.Errorf("unifi: stat/sta: %w", err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			return station{}, false, fmt.Errorf("unifi: read stat/sta: %w", err)
		}
		var out stationResp
		_ = json.Unmarshal(body, &out)
		if resp.StatusCode == http.StatusBadRequest && out.Meta.Msg == "api.err.UnknownStation" {
			return station{}, false, nil
		}
		if resp.StatusCode != http.StatusOK {
			return station{}, false, fmt.Errorf("unifi: stat/sta -> %s", resp.Status)
		}
		if len(out.Data) == 0 {
			return station{}, false, nil
		}
		return out.Data[0], true, nil
	}

	u := fmt.Sprintf("%s/api/s/%s/stat/sta", c.baseStr, siteEsc)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return station{}, false, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return station{}, false, fmt.Errorf("unifi: stat/sta list: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return station{}, false, fmt.Errorf("unifi: read stat/sta list: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return station{}, false, fmt.Errorf("unifi: stat/sta list -> %s", resp.Status)
	}
	var out stationResp
	if err := json.Unmarshal(body, &out); err != nil {
		return station{}, false, fmt.Errorf("unifi: decode stat/sta list: %w", err)
	}
	for _, s := range out.Data {
		if s.IP == ip {
			return s, true, nil
		}
	}
	return station{}, false, nil
}

func (c *Client) kickStation(ctx context.Context, hc *http.Client, csrf, mac string) error {
	payload, err := json.Marshal(struct {
		MAC string `json:"mac"`
		Cmd string `json:"cmd"`
	}{
		MAC: mac,
		Cmd: "kick-sta",
	})
	if err != nil {
		return fmt.Errorf("unifi: marshal kick: %w", err)
	}

	u := fmt.Sprintf("%s/api/s/%s/cmd/stamgr", c.baseStr, url.PathEscape(c.site))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if csrf != "" {
		req.Header.Set("X-Csrf-Token", csrf)
	}

	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("unifi: stamgr: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return fmt.Errorf("unifi: read stamgr: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unifi: stamgr -> %s", resp.Status)
	}
	var out cmdResp
	if err := json.Unmarshal(body, &out); err != nil {
		return fmt.Errorf("unifi: decode stamgr: %w", err)
	}
	if out.Meta.RC != "ok" {
		return fmt.Errorf("unifi: stamgr rc=%q msg=%q", out.Meta.RC, out.Meta.Msg)
	}
	return nil
}
