// Package secrets provides SOPS-Nix compatible secrets decryption using age.
// This implements the secrets decryption as per https://github.com/Mic92/sops-nix
// The node agent receives encrypted secrets from the control plane and decrypts
// them using the node's age private key before passing them to containers.
package secrets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"

	"filippo.io/age"
)

var (
	// ErrNoPrivateKey is returned when no private key is configured for decryption.
	ErrNoPrivateKey = errors.New("no private key configured for decryption")
	// ErrDecryptionFailed is returned when decryption fails.
	ErrDecryptionFailed = errors.New("decryption failed")
	// ErrInvalidKey is returned when a key is invalid.
	ErrInvalidKey = errors.New("invalid key format")
)

// SOPSService provides SOPS-compatible decryption using age.
// It follows the sops-nix pattern where secrets encrypted with age public keys
// can only be decrypted by nodes with the corresponding private keys.
type SOPSService struct {
	privateKey *age.X25519Identity // For decryption
	logger     *slog.Logger
}

// Config holds the configuration for the SOPS service.
type Config struct {
	// AgePrivateKey is the age private key for decryption.
	// Format: AGE-SECRET-KEY-1... (Bech32 encoded)
	AgePrivateKey string
}

// NewSOPSService creates a new SOPS service with the given configuration.
// The private key is required for decryption on node agents.
func NewSOPSService(cfg *Config, logger *slog.Logger) (*SOPSService, error) {
	if logger == nil {
		logger = slog.Default()
	}

	svc := &SOPSService{
		logger: logger,
	}

	// Parse private key if provided
	if cfg.AgePrivateKey != "" {
		identity, err := age.ParseX25519Identity(cfg.AgePrivateKey)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid private key: %v", ErrInvalidKey, err)
		}
		svc.privateKey = identity
		logger.Info("SOPS service initialized with decryption capability")
	} else {
		logger.Warn("SOPS service initialized without private key - decryption disabled")
	}

	return svc, nil
}

// Decrypt decrypts age-encrypted ciphertext using the configured private key.
// This is the primary function used by the node agent to decrypt secrets
// received from the control plane.
func (s *SOPSService) Decrypt(ctx context.Context, ciphertext []byte) ([]byte, error) {
	if s.privateKey == nil {
		return nil, ErrNoPrivateKey
	}

	r, err := age.Decrypt(bytes.NewReader(ciphertext), s.privateKey)
	if err != nil {
		s.logger.Error("failed to create age decryptor", "error", err)
		return nil, fmt.Errorf("%w: %v", ErrDecryptionFailed, err)
	}

	plaintext, err := io.ReadAll(r)
	if err != nil {
		s.logger.Error("failed to read decrypted data", "error", err)
		return nil, fmt.Errorf("%w: %v", ErrDecryptionFailed, err)
	}

	return plaintext, nil
}

// DecryptSecrets decrypts a map of encrypted secrets.
// Returns a map of key -> decrypted value strings.
// If decryption fails for any secret, an error is returned.
func (s *SOPSService) DecryptSecrets(ctx context.Context, encryptedSecrets map[string][]byte) (map[string]string, error) {
	if s.privateKey == nil {
		return nil, ErrNoPrivateKey
	}

	decrypted := make(map[string]string, len(encryptedSecrets))
	for key, ciphertext := range encryptedSecrets {
		plaintext, err := s.Decrypt(ctx, ciphertext)
		if err != nil {
			return nil, fmt.Errorf("failed to decrypt secret %q: %w", key, err)
		}
		decrypted[key] = string(plaintext)
	}

	return decrypted, nil
}

// CanDecrypt returns true if the service is configured for decryption.
func (s *SOPSService) CanDecrypt() bool {
	return s.privateKey != nil
}

// GetPublicKey returns the public key corresponding to the configured private key.
// This can be used to verify the node's identity or for key exchange.
func (s *SOPSService) GetPublicKey() string {
	if s.privateKey == nil {
		return ""
	}
	return s.privateKey.Recipient().String()
}
