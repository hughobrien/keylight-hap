package elgato

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestGet(t *testing.T) {
	d := NewFakeDevice()
	defer d.Close()
	c := New(d.HostPort())

	st, err := c.Get(context.Background())
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !st.On || st.Brightness != 20 || st.Temperature != 213 {
		t.Fatalf("unexpected state: %+v", st)
	}
}

func TestSetPartialAndClamp(t *testing.T) {
	d := NewFakeDevice()
	defer d.Close()
	c := New(d.HostPort())

	// Set only brightness; temperature/on must be unchanged (partial PUT).
	b := 55
	st, err := c.Set(context.Background(), Patch{Brightness: &b})
	if err != nil {
		t.Fatalf("Set: %v", err)
	}
	if st.Brightness != 55 || st.Temperature != 213 {
		t.Fatalf("partial PUT failed: %+v", st)
	}

	// Out-of-range temperature must be clamped to 344.
	tt := 9000
	st, err = c.Set(context.Background(), Patch{Temperature: &tt})
	if err != nil {
		t.Fatalf("Set: %v", err)
	}
	if st.Temperature != 344 {
		t.Fatalf("temperature not clamped: %+v", st)
	}
}

func TestInfoAndIdentify(t *testing.T) {
	d := NewFakeDevice()
	defer d.Close()
	c := New(d.HostPort())

	info, err := c.Info(context.Background())
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.SerialNumber != "FAKE0000" || info.DisplayName != "Fake Light" || info.MACAddress != "AA:BB:CC:DD:EE:01" {
		t.Fatalf("unexpected info: %+v", info)
	}

	if err := c.Identify(context.Background()); err != nil {
		t.Fatalf("Identify: %v", err)
	}
	if d.IdentifyCount() != 1 {
		t.Fatalf("identify not called")
	}
}

func TestSetHostPort(t *testing.T) {
	d1 := NewFakeDevice()
	defer d1.Close()
	d2 := NewFakeDevice()
	defer d2.Close()

	c := New(d1.HostPort())
	b := 88
	if _, err := New(d2.HostPort()).Set(context.Background(), Patch{Brightness: &b}); err != nil {
		t.Fatalf("seed d2: %v", err)
	}

	c.SetHostPort(d2.HostPort())
	if got := c.HostPort(); got != d2.HostPort() {
		t.Fatalf("HostPort() = %q, want %q", got, d2.HostPort())
	}
	st, err := c.Get(context.Background())
	if err != nil {
		t.Fatalf("Get after SetHostPort: %v", err)
	}
	if st.Brightness != 88 {
		t.Fatalf("brightness = %d, want 88", st.Brightness)
	}
}

func TestHTTPErrorsAndEmptyLights(t *testing.T) {
	t.Run("non-200 with body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "busy", http.StatusServiceUnavailable)
		}))
		defer srv.Close()

		c := New(srv.URL[len("http://"):])
		_, err := c.Get(context.Background())
		if err == nil || !strings.Contains(err.Error(), "503") || !strings.Contains(err.Error(), "busy") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("non-200 empty body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		c := New(srv.URL[len("http://"):])
		_, err := c.Get(context.Background())
		if err == nil || !strings.Contains(err.Error(), "500") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("empty lights array on Get and Set", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"numberOfLights":0,"lights":[]}`))
		}))
		defer srv.Close()

		c := New(srv.URL[len("http://"):])
		if _, err := c.Get(context.Background()); err == nil {
			t.Fatal("expected error from Get on empty lights")
		}
		on := true
		if _, err := c.Set(context.Background(), Patch{On: &on}); err == nil {
			t.Fatal("expected error from Set on empty lights")
		}
	})
}

func TestRetryOnTransientEOF(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
		}
		_, _ = w.Write([]byte(`{"numberOfLights":1,"lights":[{"on":1,"brightness":42,"temperature":250}]}`))
	}))
	defer srv.Close()

	c := New(srv.URL[len("http://"):])
	c.retryDelay = time.Millisecond

	st, err := c.Get(context.Background())
	if err != nil {
		t.Fatalf("Get failed despite retry: %v", err)
	}
	if st.Brightness != 42 || hits.Load() != 2 {
		t.Fatalf("st=%+v hits=%d, want brightness=42 hits=2", st, hits.Load())
	}

	hits.Store(0)
	on := true
	st, err = c.Set(context.Background(), Patch{On: &on})
	if err != nil {
		t.Fatalf("Set failed despite retry: %v", err)
	}
	if st.Brightness != 42 || hits.Load() != 2 {
		t.Fatalf("Set st=%+v hits=%d, want brightness=42 hits=2", st, hits.Load())
	}
}

func TestNoRetryOnHTTP500OrIdentifyOrConnRefused(t *testing.T) {
	t.Run("http 500", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		c := New(srv.URL[len("http://"):])
		c.retryDelay = time.Millisecond
		if _, err := c.Get(context.Background()); err == nil {
			t.Fatal("expected error on 500")
		}
		if hits.Load() != 1 {
			t.Fatalf("hits = %d, want 1", hits.Load())
		}
	})

	t.Run("identify", func(t *testing.T) {
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
		}))
		defer srv.Close()

		c := New(srv.URL[len("http://"):])
		c.retryDelay = time.Millisecond
		if err := c.Identify(context.Background()); err == nil {
			t.Fatal("expected error from Identify")
		}
		if hits.Load() != 1 {
			t.Fatalf("Identify hits = %d, want 1", hits.Load())
		}
	})

	t.Run("conn refused", func(t *testing.T) {
		if isTransientNetErr(syscall.ECONNREFUSED) {
			t.Fatal("ECONNREFUSED must not be treated as transient")
		}
		srv := httptest.NewServer(http.NewServeMux())
		addr := srv.URL[len("http://"):]
		srv.Close()

		c := New(addr)
		c.retryDelay = time.Millisecond
		if _, err := c.Get(context.Background()); err == nil {
			t.Fatal("expected error on closed server")
		}
	})
}

func TestRetryRespectsContextCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
	}))
	defer srv.Close()

	c := New(srv.URL[len("http://"):])
	c.retryDelay = 5 * time.Second

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.Get(ctx)
	if !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context cancellation", err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("retry did not abort on context cancellation")
	}
}
