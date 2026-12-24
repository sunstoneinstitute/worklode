package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
)

// EventBusSocket is the local event bus socket for serverURL (WL-REQ-1923):
// lode/eventbus-<server>.sock in the OS user's cache directory, where
// <server> is the first 8 hex digits of the SHA-256 of the URL. The bus keeps
// its lock file and event window beside it.
func EventBusSocket(serverURL string) (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(strings.TrimRight(serverURL, "/")))
	return filepath.Join(dir, "lode", "eventbus-"+hex.EncodeToString(sum[:])[:8]+".sock"), nil
}
