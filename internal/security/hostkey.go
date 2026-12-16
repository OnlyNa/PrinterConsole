package security

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// KnownHostRecord represents a user-trusted SSH host key.
type KnownHostRecord struct {
	HostPort          string `json:"host_port"`
	KeyType           string `json:"key_type"`
	FingerprintSHA256 string `json:"fingerprint_sha256"`
	PublicKeyBase64   string `json:"public_key_base64"`
	TrustedAt         string `json:"trusted_at"`
}

// HostKeyStore persists verified SSH host keys.
type HostKeyStore interface {
	GetKnownHost(hostPort string) (*KnownHostRecord, error)
}

// HostKeyUntrustedError is returned when connecting to an unknown SSH host.
type HostKeyUntrustedError struct {
	HostPort          string `json:"host_port"`
	KeyType           string `json:"key_type"`
	FingerprintSHA256 string `json:"fingerprint_sha256"`
	PublicKeyBase64   string `json:"public_key_base64"`
}

func (e *HostKeyUntrustedError) Error() string {
	return fmt.Sprintf("untrusted SSH host key for %s (%s %s)", e.HostPort, e.KeyType, e.FingerprintSHA256)
}

// HostKeyMismatchError is returned when a host presents a key that differs from
// the previously trusted key (possible MITM or machine reinstallation).
type HostKeyMismatchError struct {
	HostPort            string `json:"host_port"`
	KeyType             string `json:"key_type"`
	ExpectedFingerprint string `json:"expected_fingerprint"`
	ActualFingerprint   string `json:"actual_fingerprint"`
	ActualPublicKeyB64  string `json:"actual_public_key_base64"`
}

func (e *HostKeyMismatchError) Error() string {
	return fmt.Sprintf("SSH host key changed for %s: expected %s, got %s", e.HostPort, e.ExpectedFingerprint, e.ActualFingerprint)
}

// NewHostKeyCallback builds a strict ssh.HostKeyCallback backed by SQLite
// known_hosts first and read-only ~/.ssh/known_hosts second. Unknown or changed
// keys are rejected with typed errors so the UI can require explicit approval.
func NewHostKeyCallback(store HostKeyStore) ssh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		hostPort := knownhosts.Normalize(hostname)
		fp := ssh.FingerprintSHA256(key)
		pubB64 := base64.StdEncoding.EncodeToString(key.Marshal())

		if store != nil {
			rec, err := store.GetKnownHost(hostPort)
			if err == nil && rec != nil {
				if rec.PublicKeyBase64 == pubB64 {
					return nil
				}
				return &HostKeyMismatchError{
					HostPort:            hostPort,
					KeyType:             key.Type(),
					ExpectedFingerprint: rec.FingerprintSHA256,
					ActualFingerprint:   fp,
					ActualPublicKeyB64:  pubB64,
				}
			}
		}

		// Optionally honor existing user ~/.ssh/known_hosts if already trusted.
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			khPath := filepath.Join(home, ".ssh", "known_hosts")
			if _, statErr := os.Stat(khPath); statErr == nil {
				if cb, cbErr := knownhosts.New(khPath); cbErr == nil {
					err := cb(hostname, remote, key)
					if err == nil {
						return nil
					}
					var keyErr *knownhosts.KeyError
					if errors.As(err, &keyErr) && len(keyErr.Want) > 0 {
						want := keyErr.Want[0].Key
						return &HostKeyMismatchError{
							HostPort:            hostPort,
							KeyType:             key.Type(),
							ExpectedFingerprint: ssh.FingerprintSHA256(want),
							ActualFingerprint:   fp,
							ActualPublicKeyB64:  pubB64,
						}
					}
				}
			}
		}

		return &HostKeyUntrustedError{
			HostPort:          hostPort,
			KeyType:           key.Type(),
			FingerprintSHA256: fp,
			PublicKeyBase64:   pubB64,
		}
	}
}
