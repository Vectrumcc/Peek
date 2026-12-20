package cliproxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// WriteConfigIfMissing writes <dir>/config.yaml (0600) for the sidecar. It never
// overwrites an existing file (the sidecar rewrites it in place at startup and
// on every management write). dir and dir/auths are created 0700.
func WriteConfigIfMissing(dir, mgmtKey, internalKey string) (written bool, err error) {
	if mgmtKey == "" || internalKey == "" {
		return false, errors.New("cliproxy: management and internal keys are required")
	}
	if err := os.MkdirAll(filepath.Join(dir, "auths"), 0o700); err != nil {
		return false, err
	}
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	body := fmt.Sprintf(`host: ""
port: 8317
auth-dir: "/cliproxy/auths"
remote-management:
  allow-remote: true
  secret-key: %s
  disable-control-panel: true
usage-statistics-enabled: true
redis-usage-queue-retention-seconds: 3600
logging-to-file: false
request-log: false
debug: false
api-keys:
  - %s
routing:
  strategy: "round-robin"
`, q(mgmtKey), q(internalKey))
	f, err := os.OpenFile(filepath.Join(dir, "config.yaml"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := f.WriteString(body); err != nil {
		f.Close()
		os.Remove(f.Name())
		return false, err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return false, err
	}
	return true, nil
}
