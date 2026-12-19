// Package config persists the CLI's connection settings.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Config is the CLI's saved login state.
type Config struct {
	Server     string `json:"server"`
	Token      string `json:"token"`
	DeviceID   string `json:"deviceId"`
	DeviceName string `json:"deviceName"`
	CAFile     string `json:"caFile,omitempty"`
}

// ErrNotLoggedIn is returned by Load when no config file exists.
var ErrNotLoggedIn = errors.New("not logged in (run `aihead login`)")

func home() string {
	if h, err := os.UserHomeDir(); err == nil {
		return h
	}
	return "."
}

// Dir is $XDG_CONFIG_HOME/aihead, else ~/.config/aihead.
func Dir() string {
	if x := os.Getenv("XDG_CONFIG_HOME"); x != "" {
		return filepath.Join(x, "aihead")
	}
	return filepath.Join(home(), ".config", "aihead")
}

// Path is the config file location.
func Path() string { return filepath.Join(Dir(), "config.json") }

// DataDir is $XDG_DATA_HOME/aihead, else ~/.local/share/aihead.
func DataDir() string {
	if x := os.Getenv("XDG_DATA_HOME"); x != "" {
		return filepath.Join(x, "aihead")
	}
	return filepath.Join(home(), ".local", "share", "aihead")
}

// Load reads the config. It returns ErrNotLoggedIn if the file is missing.
func Load() (Config, error) {
	b, err := os.ReadFile(Path())
	if errors.Is(err, os.ErrNotExist) {
		return Config{}, ErrNotLoggedIn
	}
	if err != nil {
		return Config{}, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", Path(), err)
	}
	return c, nil
}

// Save writes the config atomically with mode 0600.
func Save(c Config) error {
	if err := os.MkdirAll(Dir(), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(Dir(), ".config-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), Path())
}

// Remove deletes the config file; a missing file is not an error.
func Remove() error {
	if err := os.Remove(Path()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
