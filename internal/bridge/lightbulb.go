package bridge

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/brutella/hap"
	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/adaptive"
	"github.com/brutella/hap/characteristic"

	"github.com/hughobrien/keylight-hap/internal/elgato"
)

// ctExternalTolerance is the mired gap beyond which a polled temperature that
// AL/HomeKit did not command is treated as an external change and disables AL.
const ctExternalTolerance = 3

// lightAccessory wraps a brutella/hap Lightbulb plus typed handles and the
// device client it controls.
type lightAccessory struct {
	a      *accessory.Lightbulb
	on     *characteristic.On
	bright *characteristic.Brightness
	ct     *characteristic.ColorTemperature

	name             string
	serial           string
	mac              string
	mdnsName         string
	initiallyOffline bool

	ctx    context.Context
	client *elgato.Client

	al      *adaptive.Controller
	alKey   string
	alStore hap.Store

	stateMu        sync.Mutex
	lastCmdTemp    int
	hasLastCmd     bool
	writeGen       uint64
	inFlightWrites int
}

// recordCmd notes the temperature AL or HomeKit last drove the device to, so
// the poll loop can tell apart AL/HomeKit writes from external changes.
func (l *lightAccessory) recordCmd(temp int) {
	l.stateMu.Lock()
	l.lastCmdTemp = temp
	l.hasLastCmd = true
	l.stateMu.Unlock()
}

func (l *lightAccessory) beginWrite() {
	l.stateMu.Lock()
	l.writeGen++
	l.inFlightWrites++
	l.stateMu.Unlock()
}

func (l *lightAccessory) endWrite() {
	l.stateMu.Lock()
	l.writeGen++
	l.inFlightWrites--
	l.stateMu.Unlock()
}

func (l *lightAccessory) currentWriteGen() uint64 {
	l.stateMu.Lock()
	defer l.stateMu.Unlock()
	return l.writeGen
}

// syncIfFresh applies a polled state only if no HomeKit/AL write occurred or
// was in flight since gen was captured before the GET started.
func (l *lightAccessory) syncIfFresh(st elgato.State, gen uint64) bool {
	l.stateMu.Lock()
	stale := l.inFlightWrites > 0 || l.writeGen != gen
	l.stateMu.Unlock()
	if stale {
		return false
	}
	l.sync(st)
	return true
}

func sanitizeStoreKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if isAlphaNum || c == '-' || c == '_' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "unknown"
	}
	return b.String()
}

// newLightAccessory builds the HomeKit accessory for one light, seeds it with
// the current state, and registers write + identify callbacks.
func newLightAccessory(ctx context.Context, aid uint64, name, mdnsName string, info elgato.Info, st elgato.State, client *elgato.Client, store hap.Store) *lightAccessory {
	a := accessory.NewLightbulb(accessory.Info{
		Name:         name,
		Manufacturer: "Elgato",
		Model:        info.ProductName,
		SerialNumber: info.SerialNumber,
		Firmware:     info.FirmwareVersion,
	})
	if aid >= 2 {
		a.A.Id = aid
	}

	bright := characteristic.NewBrightness()
	ct := characteristic.NewColorTemperature()
	ct.SetMinValue(elgato.TempMin)
	ct.SetMaxValue(elgato.TempMax)
	a.Lightbulb.AddC(bright.C)
	a.Lightbulb.AddC(ct.C)

	keySuffix := info.SerialNumber
	if keySuffix == "" {
		keySuffix = mdnsName
	}
	if keySuffix == "" {
		keySuffix = name
	}

	la := &lightAccessory{
		a:        a,
		on:       a.Lightbulb.On,
		bright:   bright,
		ct:       ct,
		name:     name,
		serial:   info.SerialNumber,
		mac:      info.MACAddress,
		mdnsName: mdnsName,
		ctx:      ctx,
		client:   client,
		alKey:    "adaptive-" + sanitizeStoreKey(keySuffix),
		alStore:  store,
	}
	la.sync(st)

	la.al = adaptive.NewController(adaptive.Options{
		Lightbulb:        a.Lightbulb,
		Brightness:       bright,
		ColorTemperature: ct,
		SetColorTemperature: func(mired int) error {
			if !la.on.Value() {
				return nil
			}
			la.beginWrite()
			defer la.endWrite()
			res, err := client.Set(ctx, elgato.Patch{Temperature: &mired})
			if err == nil {
				la.recordCmd(res.Temperature)
			}
			return err
		},
		OnStateChange: func() {
			if blob, ok := la.al.Serialize(); ok {
				if err := store.Set(la.alKey, blob); err != nil {
					slog.Warn("save adaptive lighting state failed", "light", name, "err", err)
				}
			} else {
				if err := store.Delete(la.alKey); err != nil && !errors.Is(err, os.ErrNotExist) {
					slog.Warn("delete adaptive lighting state failed", "light", name, "err", err)
				}
			}
		},
	})

	la.on.OnSetRemoteValue(la.onPowerWrite)
	la.on.OnValueRemoteUpdate(func(v bool) {
		if v && la.al != nil {
			la.al.HandleBrightnessChanged()
		}
	})
	la.bright.OnSetRemoteValue(la.onBrightnessWrite)
	la.bright.OnValueRemoteUpdate(func(int) {
		if la.al != nil {
			la.al.HandleBrightnessChanged()
		}
	})
	la.ct.OnSetRemoteValue(la.onTemperatureWrite)
	a.A.IdentifyFunc = func(*http.Request) {
		if err := client.Identify(ctx); err != nil {
			slog.Warn("identify failed", "light", name, "err", err)
		}
	}
	return la
}

func (l *lightAccessory) restoreAdaptive() {
	if l.al == nil || l.alStore == nil {
		return
	}
	blob, err := l.alStore.Get(l.alKey)
	if err != nil || len(blob) == 0 {
		return
	}
	if err := l.al.Restore(blob); err != nil {
		slog.Warn("restore adaptive lighting failed", "light", l.name, "err", err)
		_ = l.alStore.Delete(l.alKey)
	}
}

func (l *lightAccessory) onPowerWrite(v bool) error {
	l.beginWrite()
	defer l.endWrite()
	if _, err := l.client.Set(l.ctx, elgato.Patch{On: &v}); err != nil {
		slog.Warn("set power failed", "light", l.name, "err", err)
		return err
	}
	return nil
}

func (l *lightAccessory) onBrightnessWrite(v int) error {
	l.beginWrite()
	defer l.endWrite()
	if _, err := l.client.Set(l.ctx, elgato.Patch{Brightness: &v}); err != nil {
		slog.Warn("set brightness failed", "light", l.name, "err", err)
		return err
	}
	return nil
}

func (l *lightAccessory) onTemperatureWrite(v int) error {
	l.beginWrite()
	defer l.endWrite()
	res, err := l.client.Set(l.ctx, elgato.Patch{Temperature: &v})
	if err != nil {
		slog.Warn("set temperature failed", "light", l.name, "err", err)
		return err
	}
	l.recordCmd(res.Temperature)
	if l.al != nil {
		l.al.Disable()
	}
	return nil
}

// sync pushes device state onto the HomeKit characteristics. SetValue with a
// nil request does not re-trigger OnValueRemoteUpdate, so this never feeds
// back into a PUT.
func (l *lightAccessory) sync(st elgato.State) {
	prevOn := l.on.Value()
	l.on.SetValue(st.On)
	_ = l.bright.SetValue(st.Brightness)
	// Re-clamp: guards against the device reporting a temperature outside its
	// advertised 143-344 mired range. Not redundant with the characteristic's
	// min/max, which constrains HomeKit writes but not values we push via
	// SetValue here.
	t := st.Temperature
	if t < elgato.TempMin {
		t = elgato.TempMin
	} else if t > elgato.TempMax {
		t = elgato.TempMax
	}
	if l.al != nil && l.al.IsActive() {
		if !st.On {
			return
		}
		if !prevOn && st.On {
			go l.al.HandleBrightnessChanged()
			return
		}
		l.stateMu.Lock()
		last, has := l.lastCmdTemp, l.hasLastCmd
		l.stateMu.Unlock()
		if has {
			if diff := t - last; diff > ctExternalTolerance || diff < -ctExternalTolerance {
				slog.Info("external colour-temperature change; disabling adaptive lighting",
					"light", l.name, "polled", t, "lastCommanded", last)
				l.al.Disable()
			}
		}
	}
	_ = l.ct.SetValue(t)
}
