package config

import (
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

type AppConfig struct {
	CORSOrigins      []string `yaml:"cors_origins"`
	HandleHMACSecret string   `yaml:"handle_hmac_secret"`
	ResumeTTLDays    int      `yaml:"resume_ttl_days"`
}

type DatabaseConfig struct {
	GoCoreDSN string `yaml:"go_core_dsn"`
}

type EmbeddingsConfig struct {
	Dimension int    `yaml:"dimension"`
	Version   string `yaml:"version"`
}

type CoreGoConfig struct {
	Host                string `yaml:"host"`
	Port                int    `yaml:"port"`
	JWTSecret           string `yaml:"jwt_secret"`
	JWTTTLHours         int    `yaml:"jwt_ttl_hours"`
	VaultAESKeyHex      string `yaml:"vault_aes_key_hex"`
	EmailHMACSecret     string `yaml:"email_hmac_secret"`
	AIPythonInternalURL string `yaml:"ai_python_internal_url"`
}

type Settings struct {
	App        AppConfig        `yaml:"app"`
	Database   DatabaseConfig   `yaml:"database"`
	Embeddings EmbeddingsConfig `yaml:"embeddings"`
	CoreGo     CoreGoConfig     `yaml:"core_go"`
}

func (s *Settings) VaultAESKey() ([]byte, error) {
	key, err := hex.DecodeString(s.CoreGo.VaultAESKeyHex)
	if err != nil {
		return nil, fmt.Errorf("invalid vault_aes_key_hex: %w", err)
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("vault_aes_key_hex must decode to 32 bytes (AES-256), got %d", len(key))
	}
	return key, nil
}

func FindSettingsPath() (string, error) {
	starts := []string{}
	if wd, err := os.Getwd(); err == nil {
		starts = append(starts, wd)
	}
	if exe, err := os.Executable(); err == nil {
		starts = append(starts, filepath.Dir(exe))
	}
	for _, start := range starts {
		dir := start
		for {
			candidate := filepath.Join(dir, "config", "settings.yaml")
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				return candidate, nil
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return "", fmt.Errorf("could not locate config/settings.yaml in any parent directory")
}

func Load() (*Settings, error) {
	path, err := FindSettingsPath()
	if err != nil {
		return nil, err
	}
	return LoadFromPath(path)
}

func LoadFromPath(path string) (*Settings, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var s Settings
	if err := yaml.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if s.CoreGo.Port == 0 {
		s.CoreGo.Port = 8080
	}
	if s.CoreGo.Host == "" {
		s.CoreGo.Host = "0.0.0.0"
	}
	if s.CoreGo.JWTTTLHours <= 0 {
		s.CoreGo.JWTTTLHours = 24
	}
	if s.App.ResumeTTLDays <= 0 {
		s.App.ResumeTTLDays = 90
	}
	if s.CoreGo.AIPythonInternalURL == "" {
		s.CoreGo.AIPythonInternalURL = "http://127.0.0.1:8000"
	}
	if _, err := s.VaultAESKey(); err != nil {
		return nil, err
	}
	return &s, nil
}
