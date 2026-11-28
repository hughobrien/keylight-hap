package unifi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNewValidation(t *testing.T) {
	valid := Config{
		URL:      "https://127.0.0.1:8443/",
		Username: "admin",
		Password: "secret-value",
	}
	c, err := New(valid)
	if err != nil {
		t.Fatalf("New(valid): %v", err)
	}
	if c.site != "default" || c.baseStr != "https://127.0.0.1:8443" || c.timeout != defaultTimeout {
		t.Fatalf("unexpected defaults: site=%q base=%q timeout=%v", c.site, c.baseStr, c.timeout)
	}

	cases := []struct {
		name string
		mod  func(*Config)
	}{
		{"empty url", func(cfg *Config) { cfg.URL = "" }},
		{"bad scheme", func(cfg *Config) { cfg.URL = "ftp://127.0.0.1:8443" }},
		{"empty host", func(cfg *Config) { cfg.URL = "https:///path" }},
		{"empty user", func(cfg *Config) { cfg.Username = " " }},
		{"empty password", func(cfg *Config) { cfg.Password = "" }},
		{"negative min uptime", func(cfg *Config) { cfg.MinUptime = -time.Second }},
		{"negative timeout", func(cfg *Config) { cfg.Timeout = -time.Second }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			tc.mod(&cfg)
			if _, err := New(cfg); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestKickIfAssociated_HappyPath(t *testing.T) {
	var (
		mu         sync.Mutex
		loginOK    bool
		csrfSaw    string
		kickBody   map[string]string
		logoutSeen bool
	)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/login":
			var body struct {
				Username string `json:"username"`
				Password string `json:"password"`
				Strict   bool   `json:"strict"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if !body.Strict || body.Username != "admin" || body.Password != "supersecret" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			mu.Lock()
			loginOK = true
			mu.Unlock()
			http.SetCookie(w, &http.Cookie{Name: "unifises", Value: "sess123", Path: "/"})
			http.SetCookie(w, &http.Cookie{Name: "csrf_token", Value: "csrf456", Path: "/"})
			_, _ = w.Write([]byte(`{"meta":{"rc":"ok"},"data":[]}`))
		case "/api/s/site1/stat/sta/aa:bb:cc:dd:ee:01":
			ck, err := r.Cookie("unifises")
			if err != nil || ck.Value != "sess123" {
				http.Error(w, "no session", http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"meta":{"rc":"ok"},"data":[{"mac":"aa:bb:cc:dd:ee:01","ip":"192.0.2.31","uptime":360,"ap_mac":"11:22:33:44:55:66"}]}`))
		case "/api/s/site1/cmd/stamgr":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			csrfSaw = r.Header.Get("X-Csrf-Token")
			kickBody = body
			mu.Unlock()
			_, _ = w.Write([]byte(`{"meta":{"rc":"ok"},"data":[]}`))
		case "/api/logout":
			mu.Lock()
			logoutSeen = true
			mu.Unlock()
			_, _ = w.Write([]byte(`{"meta":{"rc":"ok"},"data":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := New(Config{
		URL:        srv.URL,
		Site:       "site1",
		Username:   "admin",
		Password:   "supersecret",
		SkipVerify: true,
		MinUptime:  2 * time.Minute,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	res, err := c.KickIfAssociated(context.Background(), "AA:BB:CC:DD:EE:01", "192.0.2.31")
	if err != nil {
		t.Fatalf("KickIfAssociated: %v", err)
	}
	if !res.Kicked || res.Reason != "kicked" || res.MAC != "aa:bb:cc:dd:ee:01" || res.Uptime != 360*time.Second || res.APMAC != "11:22:33:44:55:66" {
		t.Fatalf("unexpected result: %+v", res)
	}

	mu.Lock()
	defer mu.Unlock()
	if !loginOK || !logoutSeen {
		t.Fatalf("loginOK=%v logoutSeen=%v", loginOK, logoutSeen)
	}
	if csrfSaw != "csrf456" {
		t.Fatalf("X-Csrf-Token = %q, want csrf456", csrfSaw)
	}
	if kickBody["mac"] != "aa:bb:cc:dd:ee:01" || kickBody["cmd"] != "kick-sta" {
		t.Fatalf("kickBody = %+v", kickBody)
	}
}

func TestKickIfAssociated_UnknownStationAndMinUptime(t *testing.T) {
	var (
		mu         sync.Mutex
		kickCalled bool
		uptime     = int64(30)
		unknown    = true
	)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/login":
			http.SetCookie(w, &http.Cookie{Name: "unifises", Value: "s", Path: "/"})
			http.SetCookie(w, &http.Cookie{Name: "csrf_token", Value: "c", Path: "/"})
			_, _ = w.Write([]byte(`{"meta":{"rc":"ok"},"data":[]}`))
		case "/api/s/default/stat/sta/aa:bb:cc:dd:ee:01":
			mu.Lock()
			isUnknown := unknown
			up := uptime
			mu.Unlock()
			if isUnknown {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"meta":{"rc":"error","msg":"api.err.UnknownStation"},"data":[]}`))
				return
			}
			_ = json.NewEncoder(w).Encode(stationResp{
				Meta: apiMeta{RC: "ok"},
				Data: []station{{MAC: "aa:bb:cc:dd:ee:01", IP: "192.0.2.31", Uptime: up}},
			})
		case "/api/s/default/cmd/stamgr":
			mu.Lock()
			kickCalled = true
			mu.Unlock()
			_, _ = w.Write([]byte(`{"meta":{"rc":"ok"}}`))
		case "/api/logout":
			_, _ = w.Write([]byte(`{"meta":{"rc":"ok"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := New(Config{
		URL:        srv.URL,
		Username:   "admin",
		Password:   "pw",
		SkipVerify: true,
		MinUptime:  2 * time.Minute,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	res, err := c.KickIfAssociated(context.Background(), "aa:bb:cc:dd:ee:01", "")
	if err != nil {
		t.Fatalf("UnknownStation err: %v", err)
	}
	if res.Kicked || res.Reason != "not_associated" {
		t.Fatalf("unexpected UnknownStation result: %+v", res)
	}

	mu.Lock()
	unknown = false
	mu.Unlock()

	res, err = c.KickIfAssociated(context.Background(), "aa:bb:cc:dd:ee:01", "")
	if err != nil {
		t.Fatalf("recent assoc err: %v", err)
	}
	if res.Kicked || res.Reason != "recently_associated" || res.Uptime != 30*time.Second {
		t.Fatalf("unexpected recent assoc result: %+v", res)
	}

	mu.Lock()
	defer mu.Unlock()
	if kickCalled {
		t.Fatal("stamgr must not be called for UnknownStation or recently_associated")
	}
}

func TestKickIfAssociated_IPFallbackAndAuthFailure(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/login":
			var body struct {
				Password string `json:"password"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Password != "goodpw" {
				http.Error(w, "bad creds", http.StatusUnauthorized)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "unifises", Value: "s", Path: "/"})
			http.SetCookie(w, &http.Cookie{Name: "csrf_token", Value: "c", Path: "/"})
			_, _ = w.Write([]byte(`{"meta":{"rc":"ok"}}`))
		case "/api/s/default/stat/sta":
			_, _ = w.Write([]byte(`{"meta":{"rc":"ok"},"data":[{"mac":"aa:bb:cc:dd:ee:99","ip":"192.0.2.55","uptime":500}]}`))
		case "/api/s/default/cmd/stamgr":
			_, _ = w.Write([]byte(`{"meta":{"rc":"ok"}}`))
		case "/api/logout":
			_, _ = w.Write([]byte(`{"meta":{"rc":"ok"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c, err := New(Config{
		URL:        srv.URL,
		Username:   "admin",
		Password:   "goodpw",
		SkipVerify: true,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	res, err := c.KickIfAssociated(context.Background(), "", "192.0.2.55")
	if err != nil {
		t.Fatalf("IP fallback err: %v", err)
	}
	if !res.Kicked || res.MAC != "aa:bb:cc:dd:ee:99" {
		t.Fatalf("unexpected IP fallback result: %+v", res)
	}

	badClient, err := New(Config{
		URL:        srv.URL,
		Username:   "admin",
		Password:   "super-secret-password-do-not-leak",
		SkipVerify: true,
	})
	if err != nil {
		t.Fatalf("New badClient: %v", err)
	}
	_, err = badClient.KickIfAssociated(context.Background(), "aa:bb:cc:dd:ee:99", "")
	if err == nil {
		t.Fatal("expected auth error")
	}
	if strings.Contains(err.Error(), "super-secret-password-do-not-leak") {
		t.Fatalf("error leaked password: %v", err)
	}
}
