package bridge

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/hughobrien/keylight-hap/internal/elgato"
)

const lightsFile = "lights.json"

// SavedLight is the persisted metadata for a discovered Key Light so the bridge
// can keep stable HomeKit accessory IDs (AIDs) and start even while a light is
// temporarily offline.
type SavedLight struct {
	AID      uint64      `json:"aid"`
	Serial   string      `json:"serial"`
	MDNSName string      `json:"mdnsName"`
	HostPort string      `json:"hostPort"`
	Info     elgato.Info `json:"info"`
}

func (s SavedLight) key() string {
	if s.Serial != "" {
		return "serial:" + s.Serial
	}
	return "mdns:" + s.MDNSName
}

// LoadSavedLights reads persisted light metadata from stateDir/lights.json.
// Returns nil, nil if the file does not exist.
func LoadSavedLights(stateDir string) ([]SavedLight, error) {
	reg, err := loadRegistry(stateDir)
	if err != nil {
		return nil, err
	}
	out := make([]SavedLight, len(reg.lights))
	copy(out, reg.lights)
	return out, nil
}

type registry struct {
	mu     sync.Mutex
	path   string
	lights []SavedLight
}

func loadRegistry(stateDir string) (*registry, error) {
	path := filepath.Join(stateDir, lightsFile)
	r := &registry{path: path}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return r, nil
		}
		return r, err
	}
	if len(data) == 0 {
		return r, nil
	}
	if err := json.Unmarshal(data, &r.lights); err != nil {
		return &registry{path: path}, err
	}
	return r, nil
}

func (r *registry) findByMDNS(mdnsName string) (SavedLight, bool) {
	if mdnsName == "" {
		return SavedLight{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.lights {
		if l.MDNSName == mdnsName {
			return l, true
		}
	}
	return SavedLight{}, false
}

func (r *registry) snapshot() []SavedLight {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]SavedLight, len(r.lights))
	copy(out, r.lights)
	return out
}

func (r *registry) upsert(serial, mdnsName, hostPort string, info elgato.Info) (SavedLight, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for i := range r.lights {
		if (serial != "" && r.lights[i].Serial == serial) ||
			(serial == "" && mdnsName != "" && r.lights[i].MDNSName == mdnsName) {
			updated := r.lights[i]
			updated.Serial = serial
			updated.MDNSName = mdnsName
			updated.HostPort = hostPort
			updated.Info = info
			changed := updated != r.lights[i]
			r.lights[i] = updated
			return updated, changed
		}
	}

	nextAID := uint64(2)
	for _, l := range r.lights {
		if l.AID >= nextAID {
			nextAID = l.AID + 1
		}
	}
	entry := SavedLight{
		AID:      nextAID,
		Serial:   serial,
		MDNSName: mdnsName,
		HostPort: hostPort,
		Info:     info,
	}
	r.lights = append(r.lights, entry)
	return entry, true
}

func (r *registry) updateHostPort(serial, mdnsName, hostPort string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.lights {
		if (serial != "" && r.lights[i].Serial == serial) ||
			(mdnsName != "" && r.lights[i].MDNSName == mdnsName) {
			if r.lights[i].HostPort == hostPort {
				return false
			}
			r.lights[i].HostPort = hostPort
			return true
		}
	}
	return false
}

func (r *registry) updateInfo(serial, mdnsName string, info elgato.Info) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.lights {
		if (serial != "" && r.lights[i].Serial == serial) ||
			(mdnsName != "" && r.lights[i].MDNSName == mdnsName) {
			if r.lights[i].Info == info {
				return false
			}
			r.lights[i].Info = info
			return true
		}
	}
	return false
}

func (r *registry) save() error {
	r.mu.Lock()
	data, err := json.MarshalIndent(r.lights, "", "  ")
	r.mu.Unlock()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(r.path), 0o700); err != nil {
		return err
	}
	return writeFileAtomic(r.path, append(data, '\n'), 0o600)
}
