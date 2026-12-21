package system

import (
	"bufio"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Metrics is collected only when the dashboard requests it. No background
// sampler is kept alive, which keeps KotaUI suitable for small VPS instances.
type Metrics struct {
	CPUCount          int     `json:"cpuCount"`
	CPUPercent        float64 `json:"cpuPercent"`
	MemoryTotal       uint64  `json:"memoryTotal"`
	MemoryAvailable   uint64  `json:"memoryAvailable"`
	NetworkRXBytes    uint64  `json:"networkRxBytes"`
	NetworkTXBytes    uint64  `json:"networkTxBytes"`
	ActiveConnections int     `json:"activeConnections"`
}

func Collect(inboundPorts []int) Metrics {
	m := Metrics{CPUCount: runtime.NumCPU()}
	m.CPUPercent = cpuPercent()
	values := readMemInfo()
	m.MemoryTotal = values["MemTotal"]
	m.MemoryAvailable = values["MemAvailable"]
	m.NetworkRXBytes, m.NetworkTXBytes = networkCounters()
	m.ActiveConnections = establishedConnectionStats(inboundPorts)
	return m
}
func readMemInfo() map[string]uint64 {
	values := map[string]uint64{}
	file, err := os.Open("/proc/meminfo")
	if err != nil {
		return values
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		if value, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
			values[strings.TrimSuffix(fields[0], ":")] = value * 1024
		}
	}
	return values
}

func networkCounters() (uint64, uint64) {
	body, err := os.ReadFile("/proc/net/dev")
	if err != nil {
		return 0, 0
	}
	var rx, tx uint64
	for _, line := range strings.Split(string(body), "\n") {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		device := strings.TrimSpace(parts[0])
		if device == "lo" || strings.HasPrefix(device, "docker") || strings.HasPrefix(device, "veth") || strings.HasPrefix(device, "br-") {
			continue
		}
		fields := strings.Fields(parts[1])
		if len(fields) < 9 {
			continue
		}
		received, receiveErr := strconv.ParseUint(fields[0], 10, 64)
		sent, sendErr := strconv.ParseUint(fields[8], 10, 64)
		if receiveErr == nil {
			rx += received
		}
		if sendErr == nil {
			tx += sent
		}
	}
	return rx, tx
}

func establishedConnectionStats(ports []int) int {
	if len(ports) == 0 {
		return 0
	}
	wanted := make(map[uint64]struct{}, len(ports))
	for _, port := range ports {
		if port > 0 && port <= 65535 {
			wanted[uint64(port)] = struct{}{}
		}
	}
	connections := 0
	for _, name := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		body, err := os.ReadFile(name)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(body), "\n")[1:] {
			fields := strings.Fields(line)
			if len(fields) < 4 || fields[3] != "01" {
				continue
			}
			local := strings.Split(fields[1], ":")
			remote := strings.Split(fields[2], ":")
			if len(local) != 2 || len(remote) != 2 {
				continue
			}
			port, err := strconv.ParseUint(local[1], 16, 16)
			if err != nil {
				continue
			}
			if _, ok := wanted[port]; !ok {
				continue
			}
			connections++
		}
	}
	return connections
}

func cpuPercent() float64 {
	total1, idle1, ok := readCPUStat()
	if !ok {
		return 0
	}
	time.Sleep(100 * time.Millisecond)
	total2, idle2, ok := readCPUStat()
	if !ok {
		return 0
	}
	return cpuPercentFrom(total1, idle1, total2, idle2)
}

// cpuPercentFrom 计算 CPU 使用率并钳制到 0–100：计数器回绕/重置时
// idle 增量可能大于 total 增量，无符号下溢会算出天文数字。
func cpuPercentFrom(total1, idle1, total2, idle2 uint64) float64 {
	if total2 <= total1 {
		return 0
	}
	totalDelta := total2 - total1
	var idleDelta uint64
	if idle2 > idle1 {
		idleDelta = idle2 - idle1
	}
	if idleDelta >= totalDelta {
		return 0
	}
	percent := float64(totalDelta-idleDelta) * 100 / float64(totalDelta)
	if percent > 100 {
		return 100
	}
	return percent
}

func readCPUStat() (uint64, uint64, bool) {
	body, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0, false
	}
	line := strings.SplitN(string(body), "\n", 2)[0]
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0, false
	}
	var total uint64
	for _, field := range fields[1:] {
		value, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return 0, 0, false
		}
		total += value
	}
	idle, err := strconv.ParseUint(fields[4], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	if len(fields) > 5 {
		if wait, err := strconv.ParseUint(fields[5], 10, 64); err == nil {
			idle += wait
		}
	}
	return total, idle, true
}
