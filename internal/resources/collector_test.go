package resources

import (
	"testing"
)

func TestSystemCollector_Collect(t *testing.T) {
	collector := NewSystemCollector("/")

	metrics, err := collector.Collect()
	if err != nil {
		t.Fatalf("Collect() returned error: %v", err)
	}

	// Verify CPU metrics are valid
	if metrics.CPUTotal <= 0 {
		t.Errorf("CPUTotal should be positive, got %v", metrics.CPUTotal)
	}
	if metrics.CPUAvailable < 0 {
		t.Errorf("CPUAvailable should be non-negative, got %v", metrics.CPUAvailable)
	}
	if metrics.CPUAvailable > metrics.CPUTotal {
		t.Errorf("CPUAvailable (%v) should not exceed CPUTotal (%v)", metrics.CPUAvailable, metrics.CPUTotal)
	}

	// Verify memory metrics are valid
	if metrics.MemoryTotal <= 0 {
		t.Errorf("MemoryTotal should be positive, got %v", metrics.MemoryTotal)
	}
	if metrics.MemoryAvailable < 0 {
		t.Errorf("MemoryAvailable should be non-negative, got %v", metrics.MemoryAvailable)
	}
	if metrics.MemoryAvailable > metrics.MemoryTotal {
		t.Errorf("MemoryAvailable (%v) should not exceed MemoryTotal (%v)", metrics.MemoryAvailable, metrics.MemoryTotal)
	}

	// Verify disk metrics are valid
	if metrics.DiskTotal <= 0 {
		t.Errorf("DiskTotal should be positive, got %v", metrics.DiskTotal)
	}
	if metrics.DiskAvailable < 0 {
		t.Errorf("DiskAvailable should be non-negative, got %v", metrics.DiskAvailable)
	}
	if metrics.DiskAvailable > metrics.DiskTotal {
		t.Errorf("DiskAvailable (%v) should not exceed DiskTotal (%v)", metrics.DiskAvailable, metrics.DiskTotal)
	}
}

func TestSystemCollector_CollectCPU(t *testing.T) {
	collector := NewSystemCollector("/")

	total, available, err := collector.collectCPU()
	if err != nil {
		t.Fatalf("collectCPU() returned error: %v", err)
	}

	if total <= 0 {
		t.Errorf("CPU total should be positive, got %v", total)
	}
	if available < 0 {
		t.Errorf("CPU available should be non-negative, got %v", available)
	}
}

func TestSystemCollector_CollectMemory(t *testing.T) {
	collector := NewSystemCollector("/")

	total, available, err := collector.collectMemory()
	if err != nil {
		t.Fatalf("collectMemory() returned error: %v", err)
	}

	if total <= 0 {
		t.Errorf("Memory total should be positive, got %v", total)
	}
	if available < 0 {
		t.Errorf("Memory available should be non-negative, got %v", available)
	}
}

func TestSystemCollector_CollectDisk(t *testing.T) {
	collector := NewSystemCollector("/")

	total, available, err := collector.collectDisk()
	if err != nil {
		t.Fatalf("collectDisk() returned error: %v", err)
	}

	if total <= 0 {
		t.Errorf("Disk total should be positive, got %v", total)
	}
	if available < 0 {
		t.Errorf("Disk available should be non-negative, got %v", available)
	}
}

func TestNewSystemCollector_DefaultPath(t *testing.T) {
	collector := NewSystemCollector("")
	if collector.diskPath != "/" {
		t.Errorf("Expected default diskPath to be '/', got '%s'", collector.diskPath)
	}
}

func TestNewSystemCollector_CustomPath(t *testing.T) {
	collector := NewSystemCollector("/tmp")
	if collector.diskPath != "/tmp" {
		t.Errorf("Expected diskPath to be '/tmp', got '%s'", collector.diskPath)
	}
}
