package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

const libraryFile = "library.json"

// LibraryConfig remembers the host application's startup choices, never credentials.
type LibraryConfig struct {
	CatalogVersion int    `json:"catalogVersion,omitempty"`
	Workspace      string `json:"workspace"`
	Library        string `json:"library"`
	Prefix         string `json:"prefix"`
	Region         string `json:"region"`
	Bucket         string `json:"bucket"`
	Table          string `json:"table"`
	Port           int    `json:"port"`
	Profile        string `json:"profile,omitempty"`
	SetupMode      string `json:"setupMode,omitempty"`
	NewBucket      bool   `json:"-"`
}

// DefaultLibraryConfig provides defaults without silently choosing a workspace.
func DefaultLibraryConfig() LibraryConfig {
	return LibraryConfig{Library: "personal", Prefix: "photo-copy", Port: 8787}
}

// LoadLibraryConfig loads the last confirmed host application startup choices.
func LoadLibraryConfig(dir string) (*LibraryConfig, error) {
	cfg := DefaultLibraryConfig()
	if err := loadJSON(dir, libraryFile, &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// SaveLibraryConfig atomically replaces the remembered startup configuration.
func SaveLibraryConfig(dir string, cfg *LibraryConfig) (err error) {
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".library-*.json")
	if err != nil {
		return err
	}
	defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(dir, libraryFile)); err != nil {
		return fmt.Errorf("saving library configuration: %w", err)
	}
	return nil
}
