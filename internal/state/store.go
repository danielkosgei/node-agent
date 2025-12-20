// Package state provides local persistence for deployment state.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/narvanalabs/node-agent/internal/models"
)

// Common errors returned by StateStore operations.
var (
	ErrDeploymentNotFound = errors.New("deployment not found")
	ErrInvalidDeploymentID = errors.New("invalid deployment ID")
)

// StateStore defines the interface for persisting deployment state.
type StateStore interface {
	// SaveDeployment persists deployment state to local storage.
	SaveDeployment(deployment *models.DeploymentState) error

	// LoadDeployment retrieves deployment state by ID.
	// Returns ErrDeploymentNotFound if the deployment does not exist.
	LoadDeployment(deploymentID string) (*models.DeploymentState, error)

	// DeleteDeployment removes deployment state from local storage.
	// Returns ErrDeploymentNotFound if the deployment does not exist.
	DeleteDeployment(deploymentID string) error

	// ListDeployments returns all persisted deployments.
	ListDeployments() ([]*models.DeploymentState, error)
}

// FileStore implements StateStore using JSON files on the filesystem.
type FileStore struct {
	stateDir string
	mu       sync.RWMutex
}

// NewFileStore creates a new FileStore that persists state to the given directory.
// The directory will be created if it does not exist.
func NewFileStore(stateDir string) (*FileStore, error) {
	if stateDir == "" {
		return nil, errors.New("state directory cannot be empty")
	}

	// Create the state directory if it doesn't exist
	if err := os.MkdirAll(stateDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create state directory: %w", err)
	}

	return &FileStore{
		stateDir: stateDir,
	}, nil
}

// deploymentFilename returns the filename for a deployment's state file.
func (s *FileStore) deploymentFilename(deploymentID string) string {
	return filepath.Join(s.stateDir, deploymentID+".json")
}

// validateDeploymentID checks if a deployment ID is valid for use as a filename.
func validateDeploymentID(id string) error {
	if id == "" {
		return ErrInvalidDeploymentID
	}
	// Prevent path traversal attacks
	if strings.Contains(id, "/") || strings.Contains(id, "\\") || strings.Contains(id, "..") {
		return ErrInvalidDeploymentID
	}
	return nil
}

// SaveDeployment persists deployment state to a JSON file.
func (s *FileStore) SaveDeployment(deployment *models.DeploymentState) error {
	if deployment == nil {
		return errors.New("deployment cannot be nil")
	}

	if err := validateDeploymentID(deployment.DeploymentID); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := json.MarshalIndent(deployment, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal deployment state: %w", err)
	}

	filename := s.deploymentFilename(deployment.DeploymentID)
	if err := os.WriteFile(filename, data, 0644); err != nil {
		return fmt.Errorf("failed to write deployment state: %w", err)
	}

	return nil
}

// LoadDeployment retrieves deployment state from a JSON file.
func (s *FileStore) LoadDeployment(deploymentID string) (*models.DeploymentState, error) {
	if err := validateDeploymentID(deploymentID); err != nil {
		return nil, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	filename := s.deploymentFilename(deploymentID)
	data, err := os.ReadFile(filename)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrDeploymentNotFound
		}
		return nil, fmt.Errorf("failed to read deployment state: %w", err)
	}

	var deployment models.DeploymentState
	if err := json.Unmarshal(data, &deployment); err != nil {
		return nil, fmt.Errorf("failed to unmarshal deployment state: %w", err)
	}

	return &deployment, nil
}

// DeleteDeployment removes a deployment's state file.
func (s *FileStore) DeleteDeployment(deploymentID string) error {
	if err := validateDeploymentID(deploymentID); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	filename := s.deploymentFilename(deploymentID)
	if err := os.Remove(filename); err != nil {
		if os.IsNotExist(err) {
			return ErrDeploymentNotFound
		}
		return fmt.Errorf("failed to delete deployment state: %w", err)
	}

	return nil
}

// ListDeployments returns all persisted deployments by reading all JSON files
// in the state directory.
func (s *FileStore) ListDeployments() ([]*models.DeploymentState, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	entries, err := os.ReadDir(s.stateDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read state directory: %w", err)
	}

	var deployments []*models.DeploymentState
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}

		name := entry.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}

		filename := filepath.Join(s.stateDir, name)
		data, err := os.ReadFile(filename)
		if err != nil {
			// Skip files that can't be read
			continue
		}

		var deployment models.DeploymentState
		if err := json.Unmarshal(data, &deployment); err != nil {
			// Skip files that can't be parsed
			continue
		}

		deployments = append(deployments, &deployment)
	}

	return deployments, nil
}
