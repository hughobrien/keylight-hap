package bridge

import (
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strings"

	"github.com/brutella/hap"
)

const pinFile = "pin.txt"

// loadOrGeneratePin returns the persisted 8-digit HomeKit PIN from
// stateDir/pin.txt, generating and saving a strong one if absent or invalid.
func loadOrGeneratePin(stateDir string) (string, error) {
	path := filepath.Join(stateDir, pinFile)
	data, err := os.ReadFile(path)
	if err == nil {
		pin := strings.TrimSpace(string(data))
		if validPin(pin) {
			return pin, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	pin, err := generatePin()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return "", err
	}
	if err := writeFileAtomic(path, []byte(pin+"\n"), 0o600); err != nil {
		return "", err
	}
	return pin, nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if err := tmp.Chmod(mode); err != nil {
		cleanup()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func validPin(pin string) bool {
	if len(pin) != 8 {
		return false
	}
	for _, r := range pin {
		if r < '0' || r > '9' {
			return false
		}
	}
	_, weak := hap.InvalidPins[pin]
	return !weak
}

func generatePin() (string, error) {
	for {
		var sb strings.Builder
		for i := 0; i < 8; i++ {
			n, err := rand.Int(rand.Reader, big.NewInt(10))
			if err != nil {
				return "", err
			}
			sb.WriteByte(byte('0' + n.Int64()))
		}
		pin := sb.String()
		if _, weak := hap.InvalidPins[pin]; !weak {
			return pin, nil
		}
	}
}

// FormatPin renders an 8-digit pin as "XXXX-XXXX" for logging.
func FormatPin(pin string) string {
	if len(pin) != 8 {
		return pin
	}
	return fmt.Sprintf("%s-%s", pin[:4], pin[4:])
}
