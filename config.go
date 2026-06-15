package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type Entry struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

type Config struct {
	RsyncPath  string  `json:"rsync_path"`
	SourceRoot string  `json:"source_root"`
	Target     string  `json:"target"`
	DestRoot   string  `json:"dest_root"`
	Entries    []Entry `json:"entries"`
}

const configName = "rsynctool.json"

// configPath is resolved by loadConfig; saveConfig writes back to it.
var configPath = configName

func defaultConfig() *Config {
	return &Config{
		RsyncPath:  "rsync",
		SourceRoot: "/home/fonsie",
		Target:     "fonsie@192.168.0.23",
		DestRoot:   "/home/fonsie",
		Entries: []Entry{
			{Source: "/doc/opencode/mediaplayer/mediaplayer", Target: "/tool/"},
		},
	}
}

// loadConfig reads rsynctool.json from the working directory, falling back
// to ~/.config/rsynctool.json. If neither exists it writes the default
// config to the working directory, so the user has a template to edit.
// Subsequent saves go to whichever file was loaded.
func loadConfig() (*Config, error) {
	candidates := []string{configName}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".config", configName))
	}

	var data []byte
	found := false
	for _, p := range candidates {
		d, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		data, configPath, found = d, p, true
		break
	}

	if !found {
		cfg := defaultConfig()
		if werr := saveConfig(cfg); werr != nil {
			return nil, fmt.Errorf("writing default %s: %w", configPath, werr)
		}
		return cfg, nil
	}

	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", configPath, err)
	}
	if cfg.RsyncPath == "" {
		cfg.RsyncPath = "rsync"
	}
	if cfg.SourceRoot == "" || cfg.Target == "" || cfg.DestRoot == "" {
		return nil, fmt.Errorf("%s: source_root, target and dest_root are required", configPath)
	}
	if len(cfg.Entries) == 0 {
		return nil, fmt.Errorf("%s contains no entries", configPath)
	}
	return &cfg, nil
}

func saveConfig(cfg *Config) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(cfg); err != nil {
		return err
	}
	return os.WriteFile(configPath, buf.Bytes(), 0o644)
}
