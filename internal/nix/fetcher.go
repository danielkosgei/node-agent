// Package nix provides functionality for fetching and managing Nix closures.
package nix

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Common errors for Nix operations.
var (
	ErrNotCached         = errors.New("store path not cached locally")
	ErrFetchFailed       = errors.New("failed to fetch closure from Attic")
	ErrSignatureInvalid  = errors.New("closure signature is invalid")
	ErrSignatureMissing  = errors.New("closure signature is missing")
	ErrInvalidStorePath  = errors.New("invalid Nix store path")
	ErrBuildFailed       = errors.New("nix build failed")
	ErrGitCloneFailed    = errors.New("git clone failed")
	ErrInvalidFlakeURI   = errors.New("invalid flake URI")
)

// BuildResult contains the result of a nix build operation.
type BuildResult struct {
	// StorePath is the Nix store path of the built artifact
	StorePath string
	// CommitSHA is the resolved git commit SHA (for git sources)
	CommitSHA string
	// FlakeLockInfo contains the flake lock information (for flake sources)
	FlakeLockInfo string
}

// Fetcher defines the interface for Nix closure operations.
type Fetcher interface {
	// Fetch downloads a closure from Attic if not cached locally.
	Fetch(ctx context.Context, storePath string) error

	// IsCached checks if a store path exists locally.
	IsCached(storePath string) bool

	// ListCachedPaths returns all Narvana-related cached store paths.
	ListCachedPaths() ([]string, error)

	// VerifySignature verifies the cryptographic signature of a store path.
	VerifySignature(storePath string) error

	// BuildFromGit builds a flake from a git repository.
	// It clones the repo at the specified ref, builds the flake output, and returns the result.
	BuildFromGit(ctx context.Context, gitRepo, gitRef, flakeOutput string) (*BuildResult, error)

	// BuildFromFlake builds directly from a flake URI.
	BuildFromFlake(ctx context.Context, flakeURI string) (*BuildResult, error)
}

// AtticConfig holds configuration for the Attic fetcher.
type AtticConfig struct {
	// AtticURL is the base URL of the Attic binary cache.
	AtticURL string

	// AtticToken is the JWT token for authenticating with Attic.
	AtticToken string

	// TrustedPublicKeys is a list of trusted public keys for signature verification.
	// Keys are in the format "name:base64-encoded-key".
	TrustedPublicKeys []string

	// NixStorePath is the path to the Nix store (default: /nix/store).
	NixStorePath string

	// HTTPTimeout is the timeout for HTTP requests to Attic.
	HTTPTimeout time.Duration
}

// AtticFetcher implements the Fetcher interface using Attic binary cache.
type AtticFetcher struct {
	config     AtticConfig
	httpClient *http.Client
	publicKeys map[string]ed25519.PublicKey
}

// NewAtticFetcher creates a new AtticFetcher with the given configuration.
func NewAtticFetcher(config AtticConfig) (*AtticFetcher, error) {
	if config.AtticURL == "" {
		return nil, errors.New("AtticURL is required")
	}

	// Set defaults
	if config.NixStorePath == "" {
		config.NixStorePath = "/nix/store"
	}
	if config.HTTPTimeout == 0 {
		config.HTTPTimeout = 5 * time.Minute
	}

	// Parse trusted public keys
	publicKeys := make(map[string]ed25519.PublicKey)
	for _, keyStr := range config.TrustedPublicKeys {
		name, key, err := parsePublicKey(keyStr)
		if err != nil {
			return nil, fmt.Errorf("invalid public key %q: %w", keyStr, err)
		}
		publicKeys[name] = key
	}

	return &AtticFetcher{
		config: config,
		httpClient: &http.Client{
			Timeout: config.HTTPTimeout,
		},
		publicKeys: publicKeys,
	}, nil
}


// parsePublicKey parses a public key string in the format "name:base64-encoded-key".
func parsePublicKey(keyStr string) (string, ed25519.PublicKey, error) {
	parts := strings.SplitN(keyStr, ":", 2)
	if len(parts) != 2 {
		return "", nil, errors.New("key must be in format 'name:base64-key'")
	}

	name := parts[0]
	keyData, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil {
		return "", nil, fmt.Errorf("invalid base64 encoding: %w", err)
	}

	if len(keyData) != ed25519.PublicKeySize {
		return "", nil, fmt.Errorf("invalid key size: expected %d bytes, got %d", ed25519.PublicKeySize, len(keyData))
	}

	return name, ed25519.PublicKey(keyData), nil
}

// Fetch downloads a closure from Attic if not cached locally.
// It uses the `attic` CLI to pull the closure from the Attic cache.
func (f *AtticFetcher) Fetch(ctx context.Context, storePath string) error {
	if !isValidStorePath(storePath) {
		return ErrInvalidStorePath
	}

	// Check if already cached
	if f.IsCached(storePath) {
		return nil
	}

	// Extract cache name from URL (e.g., http://localhost:5000/narvana -> narvana)
	cacheName := extractCacheName(f.config.AtticURL)
	serverURL := extractServerURL(f.config.AtticURL)

	// First, configure attic with the server and token
	if f.config.AtticToken != "" {
		loginCmd := exec.CommandContext(ctx, "attic", "login", cacheName, serverURL, f.config.AtticToken)
		loginCmd.Env = append(os.Environ(), "NIX_CONFIG=experimental-features = nix-command flakes")
		if output, err := loginCmd.CombinedOutput(); err != nil {
			return fmt.Errorf("failed to login to attic: %w: %s", err, string(output))
		}
	}

	// Use attic to pull/use the store path
	// attic use <cache> adds the cache as a substituter with proper auth
	useCmd := exec.CommandContext(ctx, "attic", "use", cacheName)
	useCmd.Env = append(os.Environ(), "NIX_CONFIG=experimental-features = nix-command flakes")
	if output, err := useCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to configure attic substituter: %w: %s", err, string(output))
	}

	// Now use nix-store to realise the path - attic use has configured the substituter
	realiseCmd := exec.CommandContext(ctx, "nix-store", "--realise", storePath)
	realiseCmd.Env = append(os.Environ(), "NIX_CONFIG=experimental-features = nix-command flakes")
	output, err := realiseCmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s: %s", ErrFetchFailed, err, string(output))
	}

	// Verify the path was actually fetched
	if !f.IsCached(storePath) {
		return fmt.Errorf("%w: path not found after fetch", ErrFetchFailed)
	}

	return nil
}

// extractCacheName extracts the cache name from an Attic URL.
// e.g., http://localhost:5000/narvana -> narvana
func extractCacheName(urlStr string) string {
	// Remove trailing slash
	urlStr = strings.TrimSuffix(urlStr, "/")
	// Get the last path component
	if idx := strings.LastIndex(urlStr, "/"); idx != -1 {
		return urlStr[idx+1:]
	}
	return urlStr
}

// extractServerURL extracts the server URL (without cache name) from an Attic URL.
// e.g., http://localhost:5000/narvana -> http://localhost:5000
func extractServerURL(urlStr string) string {
	// Remove trailing slash
	urlStr = strings.TrimSuffix(urlStr, "/")
	// Remove the last path component (cache name)
	if idx := strings.LastIndex(urlStr, "/"); idx != -1 {
		return urlStr[:idx]
	}
	return urlStr
}


// IsCached checks if a store path exists locally in the Nix store.
func (f *AtticFetcher) IsCached(storePath string) bool {
	if !isValidStorePath(storePath) {
		return false
	}

	// Check if the path exists in the Nix store
	fullPath := storePath
	if !strings.HasPrefix(storePath, "/") {
		fullPath = filepath.Join(f.config.NixStorePath, filepath.Base(storePath))
	}

	info, err := os.Stat(fullPath)
	if err != nil {
		return false
	}

	return info.IsDir() || info.Mode().IsRegular()
}

// ListCachedPaths returns all Narvana-related cached store paths.
// It looks for paths that contain "narvana" in their name.
func (f *AtticFetcher) ListCachedPaths() ([]string, error) {
	// Use nix path-info to list all paths, then filter for narvana-related ones
	cmd := exec.Command("nix", "path-info", "--all")
	cmd.Env = append(os.Environ(), "NIX_CONFIG=experimental-features = nix-command flakes")

	output, err := cmd.Output()
	if err != nil {
		// If nix command fails, try reading the store directory directly
		return f.listCachedPathsFromStore()
	}

	var paths []string
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Filter for narvana-related paths
		if strings.Contains(strings.ToLower(line), "narvana") {
			paths = append(paths, line)
		}
	}

	return paths, nil
}

// listCachedPathsFromStore lists cached paths by reading the store directory directly.
func (f *AtticFetcher) listCachedPathsFromStore() ([]string, error) {
	entries, err := os.ReadDir(f.config.NixStorePath)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, fmt.Errorf("failed to read nix store: %w", err)
	}

	var paths []string
	for _, entry := range entries {
		name := entry.Name()
		// Filter for narvana-related paths
		if strings.Contains(strings.ToLower(name), "narvana") {
			paths = append(paths, filepath.Join(f.config.NixStorePath, name))
		}
	}

	return paths, nil
}


// VerifySignature verifies the cryptographic signature of a store path.
// It fetches the narinfo from Attic and verifies the signature against trusted keys.
// If no trusted public keys are configured, verification is skipped.
func (f *AtticFetcher) VerifySignature(storePath string) error {
	if !isValidStorePath(storePath) {
		return ErrInvalidStorePath
	}

	// Skip verification if no trusted keys are configured
	if len(f.publicKeys) == 0 {
		return nil
	}

	// Get the hash part of the store path for narinfo lookup
	hash := extractStorePathHash(storePath)
	if hash == "" {
		return ErrInvalidStorePath
	}

	// Fetch narinfo from Attic
	narinfo, err := f.fetchNarinfo(hash)
	if err != nil {
		return fmt.Errorf("failed to fetch narinfo: %w", err)
	}

	// Parse and verify signatures
	signatures := parseNarinfoSignatures(narinfo)
	if len(signatures) == 0 {
		return ErrSignatureMissing
	}

	// Get the fingerprint (the data that was signed)
	fingerprint := extractNarinfoFingerprint(narinfo)
	if fingerprint == "" {
		return fmt.Errorf("failed to extract fingerprint from narinfo")
	}

	// Verify at least one signature matches a trusted key
	for _, sig := range signatures {
		keyName, sigData, err := parseSignature(sig)
		if err != nil {
			continue
		}

		pubKey, ok := f.publicKeys[keyName]
		if !ok {
			continue
		}

		if ed25519.Verify(pubKey, []byte(fingerprint), sigData) {
			return nil // Valid signature found
		}
	}

	return ErrSignatureInvalid
}

// fetchNarinfo fetches the narinfo file for a store path hash from Attic.
func (f *AtticFetcher) fetchNarinfo(hash string) (string, error) {
	url := fmt.Sprintf("%s/%s.narinfo", strings.TrimSuffix(f.config.AtticURL, "/"), hash)

	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return "", err
	}

	// Add authorization header if token is configured
	if f.config.AtticToken != "" {
		req.Header.Set("Authorization", "Bearer "+f.config.AtticToken)
	}

	resp, err := f.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("narinfo request failed with status %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}

	return string(body), nil
}

// parseNarinfoSignatures extracts signature lines from a narinfo file.
func parseNarinfoSignatures(narinfo string) []string {
	var signatures []string
	for _, line := range strings.Split(narinfo, "\n") {
		if strings.HasPrefix(line, "Sig:") {
			sig := strings.TrimSpace(strings.TrimPrefix(line, "Sig:"))
			if sig != "" {
				signatures = append(signatures, sig)
			}
		}
	}
	return signatures
}

// extractNarinfoFingerprint extracts the fingerprint (data to be signed) from narinfo.
// The fingerprint format is: "1;StorePath;NarHash;NarSize;References"
func extractNarinfoFingerprint(narinfo string) string {
	var storePath, narHash, narSize, references string

	for _, line := range strings.Split(narinfo, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "StorePath:") {
			storePath = strings.TrimSpace(strings.TrimPrefix(line, "StorePath:"))
		} else if strings.HasPrefix(line, "NarHash:") {
			narHash = strings.TrimSpace(strings.TrimPrefix(line, "NarHash:"))
		} else if strings.HasPrefix(line, "NarSize:") {
			narSize = strings.TrimSpace(strings.TrimPrefix(line, "NarSize:"))
		} else if strings.HasPrefix(line, "References:") {
			references = strings.TrimSpace(strings.TrimPrefix(line, "References:"))
		}
	}

	if storePath == "" || narHash == "" || narSize == "" {
		return ""
	}

	return fmt.Sprintf("1;%s;%s;%s;%s", storePath, narHash, narSize, references)
}

// parseSignature parses a signature string in the format "keyname:base64-signature".
func parseSignature(sig string) (string, []byte, error) {
	parts := strings.SplitN(sig, ":", 2)
	if len(parts) != 2 {
		return "", nil, errors.New("invalid signature format")
	}

	sigData, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil {
		return "", nil, fmt.Errorf("invalid signature encoding: %w", err)
	}

	return parts[0], sigData, nil
}

// isValidStorePath checks if a string looks like a valid Nix store path.
func isValidStorePath(path string) bool {
	if path == "" {
		return false
	}

	// Store paths should start with /nix/store/ or be just the hash-name part
	if strings.HasPrefix(path, "/nix/store/") {
		// Full path: /nix/store/hash-name
		remainder := strings.TrimPrefix(path, "/nix/store/")
		return isValidStorePathName(remainder)
	}

	// Could be just the hash-name part
	return isValidStorePathName(path)
}

// isValidStorePathName checks if a string is a valid store path name (hash-name format).
func isValidStorePathName(name string) bool {
	if len(name) < 33 { // 32 char hash + hyphen + at least 1 char name
		return false
	}

	// First 32 characters should be the hash (base32 encoded)
	hash := name[:32]
	for _, c := range hash {
		if !isBase32Char(c) {
			return false
		}
	}

	// 33rd character should be a hyphen
	if name[32] != '-' {
		return false
	}

	return true
}

// isBase32Char checks if a character is valid in Nix's base32 encoding.
func isBase32Char(c rune) bool {
	// Nix uses a custom base32 alphabet: 0123456789abcdfghijklmnpqrsvwxyz
	return (c >= '0' && c <= '9') ||
		(c >= 'a' && c <= 'z' && c != 'e' && c != 'o' && c != 't' && c != 'u')
}

// extractStorePathHash extracts the hash part from a store path.
func extractStorePathHash(path string) string {
	// Remove /nix/store/ prefix if present
	name := path
	if strings.HasPrefix(path, "/nix/store/") {
		name = strings.TrimPrefix(path, "/nix/store/")
	}

	if len(name) < 32 {
		return ""
	}

	return name[:32]
}


// BuildFromGit builds a flake from a git repository.
// It constructs a flake URI from the git repo components and builds it.
func (f *AtticFetcher) BuildFromGit(ctx context.Context, gitRepo, gitRef, flakeOutput string) (*BuildResult, error) {
	if gitRepo == "" {
		return nil, fmt.Errorf("%w: git_repo is required", ErrBuildFailed)
	}

	// Apply defaults
	if gitRef == "" {
		gitRef = "main"
	}
	if flakeOutput == "" {
		flakeOutput = "packages.x86_64-linux.default"
	}

	// Construct the flake URI
	flakeURI := buildFlakeURIFromGit(gitRepo, gitRef, flakeOutput)

	// Build the flake
	result, err := f.BuildFromFlake(ctx, flakeURI)
	if err != nil {
		return nil, err
	}

	// Get the commit SHA by resolving the git ref
	commitSHA, err := f.resolveGitCommit(ctx, gitRepo, gitRef)
	if err != nil {
		// Log warning but don't fail - the build succeeded
		fmt.Printf("warning: failed to resolve git commit for %s@%s: %v\n", gitRepo, gitRef, err)
	} else {
		result.CommitSHA = commitSHA
	}

	return result, nil
}

// BuildFromFlake builds directly from a flake URI.
func (f *AtticFetcher) BuildFromFlake(ctx context.Context, flakeURI string) (*BuildResult, error) {
	if flakeURI == "" {
		return nil, fmt.Errorf("%w: flake_uri is required", ErrInvalidFlakeURI)
	}

	// Run nix build
	cmd := exec.CommandContext(ctx, "nix", "build", "--no-link", "--print-out-paths", flakeURI)
	cmd.Env = append(os.Environ(), "NIX_CONFIG=experimental-features = nix-command flakes")

	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %s", ErrBuildFailed, err, string(output))
	}

	// Parse the store path from output
	storePath := strings.TrimSpace(string(output))
	if storePath == "" {
		return nil, fmt.Errorf("%w: no store path in output", ErrBuildFailed)
	}

	// If multiple paths, take the first one
	if lines := strings.Split(storePath, "\n"); len(lines) > 0 {
		storePath = strings.TrimSpace(lines[0])
	}

	// Get flake lock info
	flakeLockInfo, err := f.getFlakeLockInfo(ctx, flakeURI)
	if err != nil {
		// Log warning but don't fail
		fmt.Printf("warning: failed to get flake lock info for %s: %v\n", flakeURI, err)
	}

	return &BuildResult{
		StorePath:     storePath,
		FlakeLockInfo: flakeLockInfo,
	}, nil
}

// buildFlakeURIFromGit constructs a Nix flake URI from git repo components.
func buildFlakeURIFromGit(gitRepo, gitRef, flakeOutput string) string {
	// Handle different git host formats
	repo := gitRepo

	// Remove protocol prefix if present
	repo = strings.TrimPrefix(repo, "https://")
	repo = strings.TrimPrefix(repo, "http://")

	// Convert to flake URI format based on host
	var flakeRef string
	switch {
	case strings.HasPrefix(repo, "github.com/"):
		// github.com/owner/repo -> github:owner/repo
		path := strings.TrimPrefix(repo, "github.com/")
		path = strings.TrimSuffix(path, ".git")
		flakeRef = fmt.Sprintf("github:%s", path)
	case strings.HasPrefix(repo, "gitlab.com/"):
		// gitlab.com/owner/repo -> gitlab:owner/repo
		path := strings.TrimPrefix(repo, "gitlab.com/")
		path = strings.TrimSuffix(path, ".git")
		flakeRef = fmt.Sprintf("gitlab:%s", path)
	default:
		// Generic git URL -> git+https://...
		flakeRef = fmt.Sprintf("git+https://%s", repo)
	}

	// Append git ref if not "main" or "master"
	if gitRef != "" && gitRef != "main" && gitRef != "master" {
		flakeRef = fmt.Sprintf("%s/%s", flakeRef, gitRef)
	}

	// Append flake output
	if flakeOutput != "" {
		flakeRef = fmt.Sprintf("%s#%s", flakeRef, flakeOutput)
	}

	return flakeRef
}

// resolveGitCommit resolves a git ref to a commit SHA.
func (f *AtticFetcher) resolveGitCommit(ctx context.Context, gitRepo, gitRef string) (string, error) {
	// Construct the git URL
	gitURL := gitRepo
	if !strings.HasPrefix(gitURL, "https://") && !strings.HasPrefix(gitURL, "git@") {
		gitURL = "https://" + gitURL
	}

	// Use git ls-remote to resolve the ref
	cmd := exec.CommandContext(ctx, "git", "ls-remote", gitURL, gitRef)
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git ls-remote failed: %w", err)
	}

	// Parse the output - format is "SHA\tref"
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(lines) == 0 || lines[0] == "" {
		// If no match, the ref might be a commit SHA already
		if len(gitRef) == 40 {
			return gitRef, nil
		}
		return "", fmt.Errorf("could not resolve ref %s", gitRef)
	}

	parts := strings.Fields(lines[0])
	if len(parts) < 1 {
		return "", fmt.Errorf("unexpected git ls-remote output")
	}

	return parts[0], nil
}

// getFlakeLockInfo retrieves the flake lock information for a flake URI.
func (f *AtticFetcher) getFlakeLockInfo(ctx context.Context, flakeURI string) (string, error) {
	// Extract the flake reference (without the output selector)
	flakeRef := flakeURI
	if idx := strings.Index(flakeURI, "#"); idx != -1 {
		flakeRef = flakeURI[:idx]
	}

	// Run nix flake metadata to get lock info
	cmd := exec.CommandContext(ctx, "nix", "flake", "metadata", "--json", flakeRef)
	cmd.Env = append(os.Environ(), "NIX_CONFIG=experimental-features = nix-command flakes")

	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("nix flake metadata failed: %w", err)
	}

	// Return the raw JSON as the lock info
	return strings.TrimSpace(string(output)), nil
}
