package security

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

var ErrSecretNotFound = errors.New("secret not found")

// SecretStore persists sensitive SSH credentials/tokens outside the main devices
// table using OS-level encryption (DPAPI on Windows, local 0600 AES-GCM key on Unix).
type SecretStore struct {
	mu       sync.RWMutex
	filePath string
	dataDir  string
	secrets  map[string]string
}

// NewSecretStore initializes or loads the encrypted local secret vault.
func NewSecretStore(dataDir string) (*SecretStore, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create data dir: %w", err)
	}
	s := &SecretStore{
		filePath: filepath.Join(dataDir, "secrets.enc"),
		dataDir:  dataDir,
		secrets:  make(map[string]string),
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *SecretStore) load() error {
	raw, err := os.ReadFile(s.filePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read secret vault: %w", err)
	}
	if len(raw) == 0 {
		return nil
	}
	plain, err := unprotectBytes(s.dataDir, raw)
	if err != nil {
		return fmt.Errorf("decrypt secret vault: %w", err)
	}
	if err := json.Unmarshal(plain, &s.secrets); err != nil {
		return fmt.Errorf("decode secret vault: %w", err)
	}
	return nil
}

func (s *SecretStore) saveLocked() error {
	plain, err := json.Marshal(s.secrets)
	if err != nil {
		return err
	}
	enc, err := protectBytes(s.dataDir, plain)
	if err != nil {
		return err
	}
	tmp := s.filePath + ".tmp"
	if err := os.WriteFile(tmp, enc, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.filePath)
}

func (s *SecretStore) Set(ref, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if value == "" {
		delete(s.secrets, ref)
	} else {
		s.secrets[ref] = value
	}
	return s.saveLocked()
}

func (s *SecretStore) Get(ref string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.secrets[ref]
	if !ok {
		return "", ErrSecretNotFound
	}
	return v, nil
}

func (s *SecretStore) Delete(ref string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.secrets[ref]; !ok {
		return nil
	}
	delete(s.secrets, ref)
	return s.saveLocked()
}

// GenerateRandomToken generates a URL-safe random bearer token.
func GenerateRandomToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
