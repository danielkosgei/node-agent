// Package resources provides system resource collection functionality.
package resources

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// ResourceMetrics contains system resource metrics.
type ResourceMetrics struct {
	CPUTotal        float64 `json:"cpu_total"`        // Total CPU cores
	CPUAvailable    float64 `json:"cpu_available"`    // Available CPU (based on load)
	MemoryTotal     int64   `json:"memory_total"`     // Total memory in bytes
	MemoryAvailable int64   `json:"memory_available"` // Available memory in bytes
	DiskTotal       int64   `json:"disk_total"`       // Total disk space in bytes
	DiskAvailable   int64   `json:"disk_available"`   // Available disk space in bytes
}

// Collector defines the interface for collecting system resource metrics.
type Collector interface {
	// Collect gathers current system resource metrics.
	Collect() (*ResourceMetrics, error)
}

// SystemCollector implements Collector using system calls and /proc filesystem.
type SystemCollector struct {
	// diskPath is the path to check for disk metrics (default: "/")
	diskPath string
}

// NewSystemCollector creates a new SystemCollector.
// diskPath specifies which filesystem path to check for disk metrics.
// If empty, defaults to "/".
func NewSystemCollector(diskPath string) *SystemCollector {
	if diskPath == "" {
		diskPath = "/"
	}
	return &SystemCollector{
		diskPath: diskPath,
	}
}

// Collect gathers current system resource metrics.
func (c *SystemCollector) Collect() (*ResourceMetrics, error) {
	metrics := &ResourceMetrics{}

	// Collect CPU metrics
	cpuTotal, cpuAvailable, err := c.collectCPU()
	if err != nil {
		return nil, fmt.Errorf("failed to collect CPU metrics: %w", err)
	}
	metrics.CPUTotal = cpuTotal
	metrics.CPUAvailable = cpuAvailable

	// Collect memory metrics
	memTotal, memAvailable, err := c.collectMemory()
	if err != nil {
		return nil, fmt.Errorf("failed to collect memory metrics: %w", err)
	}
	metrics.MemoryTotal = memTotal
	metrics.MemoryAvailable = memAvailable

	// Collect disk metrics
	diskTotal, diskAvailable, err := c.collectDisk()
	if err != nil {
		return nil, fmt.Errorf("failed to collect disk metrics: %w", err)
	}
	metrics.DiskTotal = diskTotal
	metrics.DiskAvailable = diskAvailable

	return metrics, nil
}


// collectCPU returns total CPU cores and available CPU based on load average.
func (c *SystemCollector) collectCPU() (total float64, available float64, err error) {
	// Get number of CPUs
	numCPU, err := getNumCPU()
	if err != nil {
		return 0, 0, err
	}
	total = float64(numCPU)

	// Get load average to estimate available CPU
	loadAvg, err := getLoadAverage()
	if err != nil {
		// If we can't get load average, assume all CPUs are available
		return total, total, nil
	}

	// Available CPU = total - load (clamped to 0)
	available = total - loadAvg
	if available < 0 {
		available = 0
	}

	return total, available, nil
}

// collectMemory returns total and available memory in bytes.
func (c *SystemCollector) collectMemory() (total int64, available int64, err error) {
	file, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0, fmt.Errorf("failed to open /proc/meminfo: %w", err)
	}
	defer file.Close()

	var memTotal, memAvailable int64
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}

		value, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}

		// Values in /proc/meminfo are in kB
		switch fields[0] {
		case "MemTotal:":
			memTotal = value * 1024
		case "MemAvailable:":
			memAvailable = value * 1024
		}
	}

	if err := scanner.Err(); err != nil {
		return 0, 0, fmt.Errorf("failed to read /proc/meminfo: %w", err)
	}

	return memTotal, memAvailable, nil
}

// collectDisk returns total and available disk space in bytes.
func (c *SystemCollector) collectDisk() (total int64, available int64, err error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(c.diskPath, &stat); err != nil {
		return 0, 0, fmt.Errorf("failed to statfs %s: %w", c.diskPath, err)
	}

	// Total space = total blocks * block size
	total = int64(stat.Blocks) * stat.Bsize
	// Available space = available blocks * block size (for unprivileged users)
	available = int64(stat.Bavail) * stat.Bsize

	return total, available, nil
}

// getNumCPU returns the number of CPUs by reading /proc/cpuinfo.
func getNumCPU() (int, error) {
	file, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return 0, fmt.Errorf("failed to open /proc/cpuinfo: %w", err)
	}
	defer file.Close()

	count := 0
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "processor") {
			count++
		}
	}

	if err := scanner.Err(); err != nil {
		return 0, fmt.Errorf("failed to read /proc/cpuinfo: %w", err)
	}

	if count == 0 {
		return 0, fmt.Errorf("no processors found in /proc/cpuinfo")
	}

	return count, nil
}

// getLoadAverage returns the 1-minute load average.
func getLoadAverage() (float64, error) {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0, fmt.Errorf("failed to read /proc/loadavg: %w", err)
	}

	fields := strings.Fields(string(data))
	if len(fields) < 1 {
		return 0, fmt.Errorf("invalid /proc/loadavg format")
	}

	loadAvg, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0, fmt.Errorf("failed to parse load average: %w", err)
	}

	return loadAvg, nil
}
