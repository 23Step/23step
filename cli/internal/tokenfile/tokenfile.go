// Package tokenfile loads the shared bearer token without putting it in argv.
package tokenfile

import (
	"fmt"
	"os"
	"strings"
)

// Load reads path when it is non-empty, otherwise STEP23_TOKEN.
// A token shorter than 16 characters is rejected.
func Load(path string) (string, error) {
	var token string
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read token file: %w", err)
		}
		if fi, err := os.Stat(path); err == nil && fi.Mode().Perm()&0o044 != 0 {
			fmt.Fprintf(os.Stderr, "23step: warning: token file %s is readable by group or others\n", path)
		}
		token = string(b)
	} else {
		token = os.Getenv("STEP23_TOKEN")
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", fmt.Errorf("STEP23_TOKEN is not set. Export it or pass --token-file. Refusing to start")
	}
	if len(token) < 16 {
		return "", fmt.Errorf("STEP23_TOKEN must be at least 16 characters. Refusing to start")
	}
	return token, nil
}
