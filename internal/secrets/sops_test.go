package secrets

import (
	"context"
	"log/slog"
	"testing"

	"filippo.io/age"
)

func TestSOPSServiceDecrypt(t *testing.T) {
	// Generate a key pair for testing
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate key pair: %v", err)
	}

	// Create service with private key
	svc, err := NewSOPSService(&Config{
		AgePrivateKey: identity.String(),
	}, slog.Default())
	if err != nil {
		t.Fatalf("failed to create SOPS service: %v", err)
	}

	// Encrypt some test data using the public key
	plaintext := []byte("test secret value")
	
	// Encrypt using age directly (simulating what control-plane does)
	var buf []byte
	{
		var b = new(bytesBuffer)
		w, err := age.Encrypt(b, identity.Recipient())
		if err != nil {
			t.Fatalf("failed to create encryptor: %v", err)
		}
		if _, err := w.Write(plaintext); err != nil {
			t.Fatalf("failed to write plaintext: %v", err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("failed to close encryptor: %v", err)
		}
		buf = b.Bytes()
	}

	// Decrypt using the service
	decrypted, err := svc.Decrypt(context.Background(), buf)
	if err != nil {
		t.Fatalf("failed to decrypt: %v", err)
	}

	if string(decrypted) != string(plaintext) {
		t.Errorf("decrypted value mismatch: got %q, want %q", decrypted, plaintext)
	}
}

func TestSOPSServiceDecryptSecrets(t *testing.T) {
	// Generate a key pair for testing
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate key pair: %v", err)
	}

	// Create service with private key
	svc, err := NewSOPSService(&Config{
		AgePrivateKey: identity.String(),
	}, slog.Default())
	if err != nil {
		t.Fatalf("failed to create SOPS service: %v", err)
	}

	// Create encrypted secrets
	secrets := map[string][]byte{}
	expected := map[string]string{
		"DB_PASSWORD": "secret123",
		"API_KEY":     "key456",
	}

	for key, value := range expected {
		var b = new(bytesBuffer)
		w, err := age.Encrypt(b, identity.Recipient())
		if err != nil {
			t.Fatalf("failed to create encryptor for %s: %v", key, err)
		}
		if _, err := w.Write([]byte(value)); err != nil {
			t.Fatalf("failed to write plaintext for %s: %v", key, err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("failed to close encryptor for %s: %v", key, err)
		}
		secrets[key] = b.Bytes()
	}

	// Decrypt all secrets
	decrypted, err := svc.DecryptSecrets(context.Background(), secrets)
	if err != nil {
		t.Fatalf("failed to decrypt secrets: %v", err)
	}

	// Verify all secrets
	for key, expectedValue := range expected {
		if decrypted[key] != expectedValue {
			t.Errorf("secret %s mismatch: got %q, want %q", key, decrypted[key], expectedValue)
		}
	}
}

func TestSOPSServiceNoPrivateKey(t *testing.T) {
	// Create service without private key
	svc, err := NewSOPSService(&Config{}, slog.Default())
	if err != nil {
		t.Fatalf("failed to create SOPS service: %v", err)
	}

	if svc.CanDecrypt() {
		t.Error("expected CanDecrypt to return false without private key")
	}

	_, err = svc.Decrypt(context.Background(), []byte("test"))
	if err != ErrNoPrivateKey {
		t.Errorf("expected ErrNoPrivateKey, got %v", err)
	}
}

func TestSOPSServiceGetPublicKey(t *testing.T) {
	// Generate a key pair for testing
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate key pair: %v", err)
	}

	// Create service with private key
	svc, err := NewSOPSService(&Config{
		AgePrivateKey: identity.String(),
	}, slog.Default())
	if err != nil {
		t.Fatalf("failed to create SOPS service: %v", err)
	}

	publicKey := svc.GetPublicKey()
	if publicKey != identity.Recipient().String() {
		t.Errorf("public key mismatch: got %q, want %q", publicKey, identity.Recipient().String())
	}
}

// bytesBuffer is a simple bytes.Buffer wrapper for testing
type bytesBuffer struct {
	data []byte
}

func (b *bytesBuffer) Write(p []byte) (n int, err error) {
	b.data = append(b.data, p...)
	return len(p), nil
}

func (b *bytesBuffer) Bytes() []byte {
	return b.data
}
