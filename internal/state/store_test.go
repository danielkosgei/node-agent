package state

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/narvanalabs/node-agent/internal/models"
)

func TestNewFileStore(t *testing.T) {
	t.Run("creates directory if not exists", func(t *testing.T) {
		tmpDir := t.TempDir()
		stateDir := filepath.Join(tmpDir, "state")

		store, err := NewFileStore(stateDir)
		if err != nil {
			t.Fatalf("NewFileStore() error = %v", err)
		}
		if store == nil {
			t.Fatal("NewFileStore() returned nil store")
		}

		// Verify directory was created
		info, err := os.Stat(stateDir)
		if err != nil {
			t.Fatalf("state directory not created: %v", err)
		}
		if !info.IsDir() {
			t.Fatal("state path is not a directory")
		}
	})

	t.Run("returns error for empty directory", func(t *testing.T) {
		_, err := NewFileStore("")
		if err == nil {
			t.Fatal("NewFileStore() expected error for empty directory")
		}
	})
}

func TestFileStore_SaveAndLoadDeployment(t *testing.T) {
	store := createTestStore(t)

	deployment := &models.DeploymentState{
		DeploymentID: "test-deployment-1",
		ContainerID:  "container-abc123",
		Artifact:     "myapp:latest",
		BuildType:    models.BuildTypeOCI,
		Config: models.RuntimeConfig{
			ResourceTier: models.TierSmall,
			EnvVars:      map[string]string{"ENV": "test"},
			Ports:        []models.PortMapping{{ContainerPort: 8080, Protocol: "tcp"}},
		},
		Status:       models.StatusRunning,
		RestartCount: 1,
		CreatedAt:    time.Now().UTC().Truncate(time.Second),
		UpdatedAt:    time.Now().UTC().Truncate(time.Second),
	}

	// Save deployment
	if err := store.SaveDeployment(deployment); err != nil {
		t.Fatalf("SaveDeployment() error = %v", err)
	}

	// Load deployment
	loaded, err := store.LoadDeployment(deployment.DeploymentID)
	if err != nil {
		t.Fatalf("LoadDeployment() error = %v", err)
	}

	// Verify fields
	if loaded.DeploymentID != deployment.DeploymentID {
		t.Errorf("DeploymentID = %v, want %v", loaded.DeploymentID, deployment.DeploymentID)
	}
	if loaded.ContainerID != deployment.ContainerID {
		t.Errorf("ContainerID = %v, want %v", loaded.ContainerID, deployment.ContainerID)
	}
	if loaded.Artifact != deployment.Artifact {
		t.Errorf("Artifact = %v, want %v", loaded.Artifact, deployment.Artifact)
	}
	if loaded.BuildType != deployment.BuildType {
		t.Errorf("BuildType = %v, want %v", loaded.BuildType, deployment.BuildType)
	}
	if loaded.Status != deployment.Status {
		t.Errorf("Status = %v, want %v", loaded.Status, deployment.Status)
	}
	if loaded.RestartCount != deployment.RestartCount {
		t.Errorf("RestartCount = %v, want %v", loaded.RestartCount, deployment.RestartCount)
	}
}

func TestFileStore_SaveDeployment_Errors(t *testing.T) {
	store := createTestStore(t)

	t.Run("nil deployment", func(t *testing.T) {
		err := store.SaveDeployment(nil)
		if err == nil {
			t.Fatal("SaveDeployment(nil) expected error")
		}
	})

	t.Run("empty deployment ID", func(t *testing.T) {
		err := store.SaveDeployment(&models.DeploymentState{DeploymentID: ""})
		if err != ErrInvalidDeploymentID {
			t.Errorf("SaveDeployment() error = %v, want %v", err, ErrInvalidDeploymentID)
		}
	})

	t.Run("deployment ID with path traversal", func(t *testing.T) {
		err := store.SaveDeployment(&models.DeploymentState{DeploymentID: "../evil"})
		if err != ErrInvalidDeploymentID {
			t.Errorf("SaveDeployment() error = %v, want %v", err, ErrInvalidDeploymentID)
		}
	})
}

func TestFileStore_LoadDeployment_NotFound(t *testing.T) {
	store := createTestStore(t)

	_, err := store.LoadDeployment("nonexistent")
	if err != ErrDeploymentNotFound {
		t.Errorf("LoadDeployment() error = %v, want %v", err, ErrDeploymentNotFound)
	}
}

func TestFileStore_DeleteDeployment(t *testing.T) {
	store := createTestStore(t)

	deployment := &models.DeploymentState{
		DeploymentID: "to-delete",
		Artifact:     "myapp:latest",
		BuildType:    models.BuildTypeOCI,
		Status:       models.StatusRunning,
	}

	// Save deployment
	if err := store.SaveDeployment(deployment); err != nil {
		t.Fatalf("SaveDeployment() error = %v", err)
	}

	// Delete deployment
	if err := store.DeleteDeployment(deployment.DeploymentID); err != nil {
		t.Fatalf("DeleteDeployment() error = %v", err)
	}

	// Verify it's gone
	_, err := store.LoadDeployment(deployment.DeploymentID)
	if err != ErrDeploymentNotFound {
		t.Errorf("LoadDeployment() after delete error = %v, want %v", err, ErrDeploymentNotFound)
	}
}

func TestFileStore_DeleteDeployment_NotFound(t *testing.T) {
	store := createTestStore(t)

	err := store.DeleteDeployment("nonexistent")
	if err != ErrDeploymentNotFound {
		t.Errorf("DeleteDeployment() error = %v, want %v", err, ErrDeploymentNotFound)
	}
}

func TestFileStore_ListDeployments(t *testing.T) {
	store := createTestStore(t)

	// Initially empty
	deployments, err := store.ListDeployments()
	if err != nil {
		t.Fatalf("ListDeployments() error = %v", err)
	}
	if len(deployments) != 0 {
		t.Errorf("ListDeployments() returned %d deployments, want 0", len(deployments))
	}

	// Add some deployments
	for i := 0; i < 3; i++ {
		deployment := &models.DeploymentState{
			DeploymentID: "deployment-" + string(rune('a'+i)),
			Artifact:     "myapp:latest",
			BuildType:    models.BuildTypeOCI,
			Status:       models.StatusRunning,
		}
		if err := store.SaveDeployment(deployment); err != nil {
			t.Fatalf("SaveDeployment() error = %v", err)
		}
	}

	// List deployments
	deployments, err = store.ListDeployments()
	if err != nil {
		t.Fatalf("ListDeployments() error = %v", err)
	}
	if len(deployments) != 3 {
		t.Errorf("ListDeployments() returned %d deployments, want 3", len(deployments))
	}
}

func TestFileStore_UpdateDeployment(t *testing.T) {
	store := createTestStore(t)

	deployment := &models.DeploymentState{
		DeploymentID: "update-test",
		Artifact:     "myapp:v1",
		BuildType:    models.BuildTypeOCI,
		Status:       models.StatusPending,
		RestartCount: 0,
	}

	// Save initial state
	if err := store.SaveDeployment(deployment); err != nil {
		t.Fatalf("SaveDeployment() error = %v", err)
	}

	// Update state
	deployment.Status = models.StatusRunning
	deployment.RestartCount = 2
	if err := store.SaveDeployment(deployment); err != nil {
		t.Fatalf("SaveDeployment() update error = %v", err)
	}

	// Load and verify
	loaded, err := store.LoadDeployment(deployment.DeploymentID)
	if err != nil {
		t.Fatalf("LoadDeployment() error = %v", err)
	}
	if loaded.Status != models.StatusRunning {
		t.Errorf("Status = %v, want %v", loaded.Status, models.StatusRunning)
	}
	if loaded.RestartCount != 2 {
		t.Errorf("RestartCount = %v, want 2", loaded.RestartCount)
	}
}

// createTestStore creates a FileStore in a temporary directory for testing.
func createTestStore(t *testing.T) *FileStore {
	t.Helper()
	tmpDir := t.TempDir()
	store, err := NewFileStore(tmpDir)
	if err != nil {
		t.Fatalf("NewFileStore() error = %v", err)
	}
	return store
}
