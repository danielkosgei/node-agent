package podman

import (
	"encoding/json"
	"testing"

	"github.com/narvanalabs/node-agent/internal/models"
	"pgregory.net/rapid"
)

// **Feature: node-agent, Property 12: Container config JSON round-trip**
// **Validates: Requirements 9.6, 9.7**
func TestContainerSpecJSONRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate a random ContainerSpec
		spec := generateContainerSpec(t)

		// Serialize to JSON
		data, err := json.Marshal(spec)
		if err != nil {
			t.Fatalf("failed to marshal ContainerSpec: %v", err)
		}

		// Deserialize back
		var restored ContainerSpec
		err = json.Unmarshal(data, &restored)
		if err != nil {
			t.Fatalf("failed to unmarshal ContainerSpec: %v", err)
		}

		// Verify all fields are preserved
		if spec.Name != restored.Name {
			t.Fatalf("Name mismatch: %q != %q", spec.Name, restored.Name)
		}
		if spec.Image != restored.Image {
			t.Fatalf("Image mismatch: %q != %q", spec.Image, restored.Image)
		}
		if len(spec.Command) != len(restored.Command) {
			t.Fatalf("Command length mismatch: %d != %d", len(spec.Command), len(restored.Command))
		}
		for i, cmd := range spec.Command {
			if cmd != restored.Command[i] {
				t.Fatalf("Command[%d] mismatch: %q != %q", i, cmd, restored.Command[i])
			}
		}
		if len(spec.Env) != len(restored.Env) {
			t.Fatalf("Env length mismatch: %d != %d", len(spec.Env), len(restored.Env))
		}
		for k, v := range spec.Env {
			if restored.Env[k] != v {
				t.Fatalf("Env[%q] mismatch: %q != %q", k, v, restored.Env[k])
			}
		}
		if len(spec.Mounts) != len(restored.Mounts) {
			t.Fatalf("Mounts length mismatch: %d != %d", len(spec.Mounts), len(restored.Mounts))
		}
		for i, m := range spec.Mounts {
			if m.Source != restored.Mounts[i].Source {
				t.Fatalf("Mounts[%d].Source mismatch: %q != %q", i, m.Source, restored.Mounts[i].Source)
			}
			if m.Destination != restored.Mounts[i].Destination {
				t.Fatalf("Mounts[%d].Destination mismatch: %q != %q", i, m.Destination, restored.Mounts[i].Destination)
			}
			if m.Type != restored.Mounts[i].Type {
				t.Fatalf("Mounts[%d].Type mismatch: %q != %q", i, m.Type, restored.Mounts[i].Type)
			}
			if m.ReadOnly != restored.Mounts[i].ReadOnly {
				t.Fatalf("Mounts[%d].ReadOnly mismatch: %v != %v", i, m.ReadOnly, restored.Mounts[i].ReadOnly)
			}
		}
		if len(spec.PortMappings) != len(restored.PortMappings) {
			t.Fatalf("PortMappings length mismatch: %d != %d", len(spec.PortMappings), len(restored.PortMappings))
		}
		for i, p := range spec.PortMappings {
			if p.ContainerPort != restored.PortMappings[i].ContainerPort {
				t.Fatalf("PortMappings[%d].ContainerPort mismatch: %d != %d", i, p.ContainerPort, restored.PortMappings[i].ContainerPort)
			}
			if p.Protocol != restored.PortMappings[i].Protocol {
				t.Fatalf("PortMappings[%d].Protocol mismatch: %q != %q", i, p.Protocol, restored.PortMappings[i].Protocol)
			}
		}
		if spec.Resources.MemoryLimit != restored.Resources.MemoryLimit {
			t.Fatalf("Resources.MemoryLimit mismatch: %d != %d", spec.Resources.MemoryLimit, restored.Resources.MemoryLimit)
		}
		if spec.Resources.CPUQuota != restored.Resources.CPUQuota {
			t.Fatalf("Resources.CPUQuota mismatch: %d != %d", spec.Resources.CPUQuota, restored.Resources.CPUQuota)
		}
		if spec.Resources.CPUPeriod != restored.Resources.CPUPeriod {
			t.Fatalf("Resources.CPUPeriod mismatch: %d != %d", spec.Resources.CPUPeriod, restored.Resources.CPUPeriod)
		}
		if len(spec.Labels) != len(restored.Labels) {
			t.Fatalf("Labels length mismatch: %d != %d", len(spec.Labels), len(restored.Labels))
		}
		for k, v := range spec.Labels {
			if restored.Labels[k] != v {
				t.Fatalf("Labels[%q] mismatch: %q != %q", k, v, restored.Labels[k])
			}
		}
	})
}

// **Feature: node-agent, Property 10: Container naming uniqueness**
// **Validates: Requirements 9.3**
func TestContainerNamingUniqueness(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Generate two different deployment IDs
		deploymentID1 := rapid.StringMatching(`[a-z0-9-]{8,36}`).Draw(t, "deploymentID1")
		deploymentID2 := rapid.StringMatching(`[a-z0-9-]{8,36}`).Draw(t, "deploymentID2")

		// Get container names
		name1 := ContainerNameFromDeploymentID(deploymentID1)
		name2 := ContainerNameFromDeploymentID(deploymentID2)

		// Property 1: Container name should be derived from deployment ID
		// (i.e., we can extract the deployment ID back from the container name)
		extractedID1 := DeploymentIDFromContainerName(name1)
		if extractedID1 != deploymentID1 {
			t.Fatalf("Failed to extract deployment ID from container name: expected %q, got %q", deploymentID1, extractedID1)
		}

		extractedID2 := DeploymentIDFromContainerName(name2)
		if extractedID2 != deploymentID2 {
			t.Fatalf("Failed to extract deployment ID from container name: expected %q, got %q", deploymentID2, extractedID2)
		}

		// Property 2: Different deployment IDs should produce different container names
		if deploymentID1 != deploymentID2 && name1 == name2 {
			t.Fatalf("Different deployment IDs produced same container name: %q and %q both got %q", deploymentID1, deploymentID2, name1)
		}

		// Property 3: Same deployment ID should always produce the same container name
		name1Again := ContainerNameFromDeploymentID(deploymentID1)
		if name1 != name1Again {
			t.Fatalf("Same deployment ID produced different container names: %q and %q", name1, name1Again)
		}

		// Property 4: Container name should have the expected prefix
		expectedPrefix := "narvana-"
		if len(name1) < len(expectedPrefix) || name1[:len(expectedPrefix)] != expectedPrefix {
			t.Fatalf("Container name %q does not have expected prefix %q", name1, expectedPrefix)
		}
	})
}

// generateContainerSpec creates a random ContainerSpec for testing.
func generateContainerSpec(t *rapid.T) ContainerSpec {
	// Generate env vars
	envVars := make(map[string]string)
	numEnvVars := rapid.IntRange(0, 5).Draw(t, "numEnvVars")
	for i := 0; i < numEnvVars; i++ {
		key := rapid.StringMatching(`[A-Z][A-Z0-9_]{0,19}`).Draw(t, "envKey")
		value := rapid.String().Draw(t, "envValue")
		envVars[key] = value
	}

	// Generate mounts
	numMounts := rapid.IntRange(0, 3).Draw(t, "numMounts")
	mounts := make([]Mount, numMounts)
	for i := 0; i < numMounts; i++ {
		mounts[i] = Mount{
			Source:      "/" + rapid.StringMatching(`[a-z0-9/]{1,30}`).Draw(t, "mountSource"),
			Destination: "/" + rapid.StringMatching(`[a-z0-9/]{1,30}`).Draw(t, "mountDest"),
			Type:        rapid.SampledFrom([]string{"bind", "volume", "tmpfs"}).Draw(t, "mountType"),
			ReadOnly:    rapid.Bool().Draw(t, "mountReadOnly"),
		}
	}

	// Generate port mappings
	numPorts := rapid.IntRange(0, 3).Draw(t, "numPorts")
	ports := make([]models.PortMapping, numPorts)
	for i := 0; i < numPorts; i++ {
		ports[i] = models.PortMapping{
			ContainerPort: rapid.IntRange(1, 65535).Draw(t, "containerPort"),
			Protocol:      rapid.SampledFrom([]string{"tcp", "udp", ""}).Draw(t, "protocol"),
		}
	}

	// Generate labels
	labels := make(map[string]string)
	numLabels := rapid.IntRange(0, 5).Draw(t, "numLabels")
	for i := 0; i < numLabels; i++ {
		key := rapid.StringMatching(`[a-z][a-z0-9.-]{0,19}`).Draw(t, "labelKey")
		value := rapid.String().Draw(t, "labelValue")
		labels[key] = value
	}

	// Generate command
	numCmdArgs := rapid.IntRange(0, 5).Draw(t, "numCmdArgs")
	command := make([]string, numCmdArgs)
	for i := 0; i < numCmdArgs; i++ {
		command[i] = rapid.StringMatching(`[a-z0-9/-]{1,20}`).Draw(t, "cmdArg")
	}

	// Get resource limits from a random tier
	tiers := models.ValidTiers()
	tierIdx := rapid.IntRange(0, len(tiers)-1).Draw(t, "tierIndex")
	resources := tiers[tierIdx].ToLimits()

	return ContainerSpec{
		Name:         "narvana-" + rapid.StringMatching(`[a-z0-9-]{8,36}`).Draw(t, "name"),
		Image:        rapid.StringMatching(`[a-z0-9./-]{5,50}`).Draw(t, "image"),
		Command:      command,
		Env:          envVars,
		Mounts:       mounts,
		PortMappings: ports,
		Resources:    resources,
		Labels:       labels,
	}
}
