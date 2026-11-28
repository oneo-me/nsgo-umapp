//go:build !js

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/nsgo-dev/nsgo/core"
)

// prefs keeps the config in config.json under the user's config directory, and on macOS the API keys in the keychain.
type prefs struct {
	dir string

	saving    sync.Mutex
	savedKeys string // the keychain's item, as it holds the keys
}

func openPrefs(*core.Scope) (*prefs, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	return &prefs{dir: filepath.Join(base, "umapp")}, nil
}

func (p *prefs) load() config {
	cfg := loadConfig(p.dir)
	p.savedKeys = encodeKeys(cfg.Accounts)
	return cfg
}

// save writes cfg off the UI thread, leaving the keychain alone when it holds the keys already.
func (p *prefs) save(cfg config) {
	cfg.Accounts = slices.Clone(cfg.Accounts)
	go func() {
		p.saving.Lock()
		defer p.saving.Unlock()
		if runtime.GOOS != "darwin" {
			if err := writeConfig(p.dir, cfg); err != nil {
				log.Print("config: ", err)
			}
			return
		}
		keys := encodeKeys(cfg.Accounts)
		if keys != p.savedKeys {
			if err := keychainStore(keys); err != nil {
				// The file keeps the keys the keychain refused.
				log.Print("keychain: ", err)
				if err := writeConfig(p.dir, cfg); err != nil {
					log.Print("config: ", err)
				}
				return
			}
			p.savedKeys = keys
		}
		if err := writeConfig(p.dir, withoutKeys(cfg)); err != nil {
			log.Print("config: ", err)
		}
	}()
}

// browserZone is the browser's time zone, which only a page has.
func browserZone() string { return "" }

// apiRequest is a request of method to u, an Umami endpoint's URL, made straight to the server.
func apiRequest(ctx context.Context, method, u string, body io.Reader) (*http.Request, error) {
	return http.NewRequestWithContext(ctx, method, u, body)
}

const keychainService = "umapp: Umami API key"

func loadConfig(dir string) config {
	var cfg config
	if b, err := os.ReadFile(filepath.Join(dir, "config.json")); err == nil {
		_ = json.Unmarshal(b, &cfg)
	}
	if runtime.GOOS == "darwin" {
		out, err := exec.Command("security", "find-generic-password", "-s", keychainService, "-w").Output()
		if err == nil {
			applyKeys(&cfg, strings.TrimSpace(string(out)))
		}
	}
	cfg.migrate()
	return cfg
}

// encodeKeys is the keychain's item for the keys of accounts: a JSON object of each account's key by its ID, or "" for none.
func encodeKeys(accounts []account) string {
	keys := map[string]string{}
	for _, ac := range accounts {
		if ac.Key != "" {
			keys[ac.ID] = ac.Key
		}
	}
	if len(keys) == 0 {
		return ""
	}
	b, _ := json.Marshal(keys)
	return string(b)
}

// applyKeys gives the accounts of cfg the keys of the keychain's item, which older versions kept a single key in, the key of cfg's Endpoint.
func applyKeys(cfg *config, item string) {
	var keys map[string]string
	if json.Unmarshal([]byte(item), &keys) != nil {
		if cfg.Key == "" && len(cfg.Accounts) == 0 {
			cfg.Key = item
		}
		return
	}
	for i := range cfg.Accounts {
		if k := keys[cfg.Accounts[i].ID]; k != "" && cfg.Accounts[i].Key == "" {
			cfg.Accounts[i].Key = k
		}
	}
}

// withoutKeys is cfg as its file holds it, the keys in the keychain.
func withoutKeys(cfg config) config {
	cfg.Accounts = slices.Clone(cfg.Accounts)
	for i := range cfg.Accounts {
		cfg.Accounts[i].Key = ""
	}
	cfg.Key = ""
	return cfg
}

// writeConfig writes the file alone.
func writeConfig(dir string, cfg config) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "config.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "config.json"))
}

// keychainStore puts the keychain's item, or deletes it for "".
func keychainStore(item string) error {
	if item == "" {
		err := exec.Command("security", "delete-generic-password", "-s", keychainService).Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil // there was none
		}
		return err
	}
	return exec.Command("security", "add-generic-password", "-U", "-a", os.Getenv("USER"),
		"-s", keychainService, "-w", item).Run()
}
