package nix

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// **Feature: node-agent, Property 5: Nix closure signature verification**
// **Validates: Requirements 4.2**
func TestNixClosureSignatureVerification(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate a key pair for testing
		pubKey, privKey, err := ed25519.GenerateKey(nil)
		if err != nil {
			t.Fatalf("failed to generate key pair: %v", err)
		}

		keyName := rapid.StringMatching(`[a-z][a-z0-9-]{2,20}`).Draw(t, "keyName")
		encodedPubKey := base64.StdEncoding.EncodeToString(pubKey)
		trustedKey := fmt.Sprintf("%s:%s", keyName, encodedPubKey)

		// Generate a valid store path
		storePath := generateValidStorePath(t)

		// Generate narinfo content
		narHash := "sha256:" + rapid.StringMatching(`[a-z0-9]{52}`).Draw(t, "narHash")
		narSize := rapid.IntRange(1000, 1000000).Draw(t, "narSize")
		references := ""

		// Create the fingerprint that will be signed
		fingerprint := fmt.Sprintf("1;%s;%s;%d;%s", storePath, narHash, narSize, references)

		// Decide whether to create a valid or invalid signature scenario
		scenario := rapid.SampledFrom([]string{
			"valid_signature",
			"invalid_signature",
			"missing_signature",
			"wrong_key",
		}).Draw(t, "scenario")

		var narinfo string
		var expectedError error

		switch scenario {
		case "valid_signature":
			// Sign with the correct private key
			signature := ed25519.Sign(privKey, []byte(fingerprint))
			encodedSig := base64.StdEncoding.EncodeToString(signature)
			narinfo = buildNarinfo(storePath, narHash, narSize, references, fmt.Sprintf("%s:%s", keyName, encodedSig))
			expectedError = nil

		case "invalid_signature":
			// Create a corrupted signature
			signature := ed25519.Sign(privKey, []byte(fingerprint))
			// Corrupt the signature by flipping some bits
			signature[0] ^= 0xFF
			signature[len(signature)-1] ^= 0xFF
			encodedSig := base64.StdEncoding.EncodeToString(signature)
			narinfo = buildNarinfo(storePath, narHash, narSize, references, fmt.Sprintf("%s:%s", keyName, encodedSig))
			expectedError = ErrSignatureInvalid

		case "missing_signature":
			// No signature in narinfo
			narinfo = buildNarinfo(storePath, narHash, narSize, references, "")
			expectedError = ErrSignatureMissing

		case "wrong_key":
			// Sign with a different key that's not trusted
			_, wrongPrivKey, _ := ed25519.GenerateKey(nil)
			signature := ed25519.Sign(wrongPrivKey, []byte(fingerprint))
			encodedSig := base64.StdEncoding.EncodeToString(signature)
			wrongKeyName := "untrusted-key"
			narinfo = buildNarinfo(storePath, narHash, narSize, references, fmt.Sprintf("%s:%s", wrongKeyName, encodedSig))
			expectedError = ErrSignatureInvalid
		}

		// Create a mock HTTP server that serves the narinfo
		hash := extractStorePathHash(storePath)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			expectedPath := fmt.Sprintf("/%s.narinfo", hash)
			if r.URL.Path == expectedPath {
				w.WriteHeader(http.StatusOK)
				w.Write([]byte(narinfo))
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer server.Close()

		// Create fetcher with the test server URL and trusted key
		fetcher, err := NewAtticFetcher(AtticConfig{
			AtticURL:          server.URL,
			TrustedPublicKeys: []string{trustedKey},
		})
		if err != nil {
			t.Fatalf("failed to create fetcher: %v", err)
		}

		// Verify signature
		err = fetcher.VerifySignature(storePath)

		// Check the result matches expectations
		if expectedError == nil {
			if err != nil {
				t.Fatalf("expected valid signature to pass, got error: %v", err)
			}
		} else {
			if err == nil {
				t.Fatalf("expected error %v, got nil", expectedError)
			}
			if err != expectedError && !strings.Contains(err.Error(), expectedError.Error()) {
				t.Fatalf("expected error %v, got %v", expectedError, err)
			}
		}
	})
}

// generateValidStorePath generates a valid Nix store path for testing.
func generateValidStorePath(t *rapid.T) string {
	// Generate a 32-character hash using Nix's base32 alphabet
	// Nix base32: 0123456789abcdfghijklmnpqrsvwxyz (no e, o, t, u)
	nixBase32Chars := "0123456789abcdfghijklmnpqrsvwxyz"
	hashChars := make([]byte, 32)
	for i := 0; i < 32; i++ {
		idx := rapid.IntRange(0, len(nixBase32Chars)-1).Draw(t, fmt.Sprintf("hashChar%d", i))
		hashChars[i] = nixBase32Chars[idx]
	}

	// Generate a package name
	name := rapid.StringMatching(`[a-z][a-z0-9-]{2,30}`).Draw(t, "packageName")

	return fmt.Sprintf("/nix/store/%s-%s", string(hashChars), name)
}

// buildNarinfo constructs a narinfo file content.
func buildNarinfo(storePath, narHash string, narSize int, references, signature string) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("StorePath: %s\n", storePath))
	sb.WriteString("URL: nar/placeholder.nar.xz\n")
	sb.WriteString("Compression: xz\n")
	sb.WriteString(fmt.Sprintf("NarHash: %s\n", narHash))
	sb.WriteString(fmt.Sprintf("NarSize: %d\n", narSize))
	sb.WriteString(fmt.Sprintf("References: %s\n", references))
	if signature != "" {
		sb.WriteString(fmt.Sprintf("Sig: %s\n", signature))
	}
	return sb.String()
}

// TestStorePathValidation tests that invalid store paths are rejected.
func TestStorePathValidation(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		scenario := rapid.SampledFrom([]string{
			"empty",
			"too_short",
			"invalid_chars_in_hash",
			"missing_hyphen",
		}).Draw(t, "scenario")

		var invalidPath string

		switch scenario {
		case "empty":
			invalidPath = ""
		case "too_short":
			invalidPath = "/nix/store/abc-short"
		case "invalid_chars_in_hash":
			// Use characters not in Nix base32 (e, o, t, u)
			invalidPath = "/nix/store/eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee-invalid"
		case "missing_hyphen":
			invalidPath = "/nix/store/0123456789abcdfghijklmnpqrsvwxyznoname"
		}

		if isValidStorePath(invalidPath) {
			t.Fatalf("expected invalid store path %q to be rejected", invalidPath)
		}
	})
}

// TestValidStorePathAccepted tests that valid store paths are accepted.
func TestValidStorePathAccepted(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		storePath := generateValidStorePath(t)

		if !isValidStorePath(storePath) {
			t.Fatalf("expected valid store path %q to be accepted", storePath)
		}
	})
}

// TestSignatureVerificationRequiresTrustedKeys tests that verification fails without trusted keys.
func TestSignatureVerificationRequiresTrustedKeys(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		storePath := generateValidStorePath(t)

		// Create fetcher without any trusted keys
		fetcher, err := NewAtticFetcher(AtticConfig{
			AtticURL:          "http://localhost:8080",
			TrustedPublicKeys: []string{}, // No trusted keys
		})
		if err != nil {
			t.Fatalf("failed to create fetcher: %v", err)
		}

		err = fetcher.VerifySignature(storePath)
		if err != ErrSignatureMissing {
			t.Fatalf("expected ErrSignatureMissing when no trusted keys configured, got: %v", err)
		}
	})
}
