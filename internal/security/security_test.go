package security

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestValidationRejectsInjection(t *testing.T) {
	badHosts := []string{"", "192.168.1.1;rm -rf", "$(whoami)", "-oProxyCommand=x", "a b"}
	for _, h := range badHosts {
		if err := ValidateHost(h); err == nil {
			t.Fatalf("expected error for host %q", h)
		}
	}
	for _, h := range []string{"192.168.110.235", "sk3-01.local", "::1"} {
		if err := ValidateHost(h); err != nil {
			t.Fatalf("unexpected error for host %q: %v", h, err)
		}
	}

	if err := ValidateSSHUser("root;id"); err == nil {
		t.Fatal("expected error for unsafe ssh user")
	}
	if err := ValidateX11Display(":0;id"); err == nil {
		t.Fatal("expected error for unsafe x11 display")
	}
	if err := ValidateXauthorityPath("relative/.Xauthority"); err == nil {
		t.Fatal("expected error for relative xauthority path")
	}
	if err := ValidateXauthorityPath("/home/user/$(id)"); err == nil {
		t.Fatal("expected error for shell metachar in xauthority path")
	}
}

func TestSecretStoreEncryptsAtRest(t *testing.T) {
	dir := t.TempDir()
	ss, err := NewSecretStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	secret := "super-secret-ssh-password-123"
	if err := ss.Set("cred:dev1", secret); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "secrets.enc"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatal("secret must not appear in plaintext on disk")
	}

	ss2, err := NewSecretStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ss2.Get("cred:dev1")
	if err != nil || got != secret {
		t.Fatalf("got %q, err=%v", got, err)
	}
}

type memHostStore struct {
	recs map[string]*KnownHostRecord
}

func (m *memHostStore) GetKnownHost(hp string) (*KnownHostRecord, error) {
	return m.recs[hp], nil
}

func genTestSSHPubKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

func TestHostKeyVerification(t *testing.T) {
	k1 := genTestSSHPubKey(t)
	k2 := genTestSSHPubKey(t)
	store := &memHostStore{recs: map[string]*KnownHostRecord{}}
	cb := NewHostKeyCallback(store)
	addr := &net.TCPAddr{IP: net.ParseIP("192.0.2.10"), Port: 22}

	// Unknown host must fail with HostKeyUntrustedError.
	err := cb("192.0.2.10:22", addr, k1)
	var untrusted *HostKeyUntrustedError
	if !errors.As(err, &untrusted) {
		t.Fatalf("expected HostKeyUntrustedError, got %v", err)
	}

	// Trust k1 (knownhosts.Normalize strips default :22).
	store.recs["192.0.2.10"] = &KnownHostRecord{
		HostPort:          "192.0.2.10",
		KeyType:           k1.Type(),
		FingerprintSHA256: ssh.FingerprintSHA256(k1),
		PublicKeyBase64:   base64.StdEncoding.EncodeToString(k1.Marshal()),
	}
	if err := cb("192.0.2.10:22", addr, k1); err != nil {
		t.Fatalf("expected trusted key to pass, got %v", err)
	}

	// Changed host key k2 must fail with HostKeyMismatchError.
	err = cb("192.0.2.10:22", addr, k2)
	var mismatch *HostKeyMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("expected HostKeyMismatchError, got %v", err)
	}
}

func TestLocalHTTPGuardBlocksDNSRebindingAndCrossOrigin(t *testing.T) {
	h := LocalHTTPGuard(false, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Valid localhost request
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/v1/devices", nil)
	req.Host = "127.0.0.1:8080"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	// DNS rebinding host rejected
	req2 := httptest.NewRequest(http.MethodGet, "http://evil.attacker.com:8080/api/v1/devices", nil)
	req2.Host = "evil.attacker.com:8080"
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback host, got %d", rec2.Code)
	}

	// Cross-origin Origin rejected
	req3 := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/devices", nil)
	req3.Host = "127.0.0.1:8080"
	req3.Header.Set("Origin", "https://evil.com")
	rec3 := httptest.NewRecorder()
	h.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for foreign origin, got %d", rec3.Code)
	}
}
