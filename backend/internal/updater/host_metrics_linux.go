//go:build linux

package updater

import (
	"bufio"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func collectHostMetrics() HostMetrics {
	hostname, _ := os.Hostname()
	m := HostMetrics{
		Hostname: hostname,
		CPUCores: runtime.NumCPU(),
	}

	m.CPUUsagePercent = sampleLinuxCPUPercent()
	m.MemTotalMB, m.MemUsedMB, m.MemUsagePercent = readLinuxMemInfo()
	m.DiskTotalGB, m.DiskUsedGB, m.DiskUsagePercent = readLinuxDiskUsage("/")
	m.UptimeSeconds = readLinuxUptime()
	m.LoadAvg1m = readLinuxLoadAvg1m()
	return m
}

func readLinuxCPUStat() (idle, total uint64, ok bool) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return 0, 0, false
	}
	defer func() { _ = f.Close() }()

	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		return 0, 0, false
	}
	fields := strings.Fields(sc.Text())
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0, false
	}
	var vals []uint64
	for _, s := range fields[1:] {
		v, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			continue
		}
		vals = append(vals, v)
		total += v
	}
	if len(vals) < 4 {
		return 0, 0, false
	}
	idle = vals[3]
	if len(vals) > 4 {
		idle += vals[4] // iowait
	}
	return idle, total, true
}

func sampleLinuxCPUPercent() float64 {
	idle1, total1, ok1 := readLinuxCPUStat()
	if !ok1 {
		return 0
	}
	time.Sleep(120 * time.Millisecond)
	idle2, total2, ok2 := readLinuxCPUStat()
	if !ok2 || total2 <= total1 {
		return 0
	}
	totalDelta := float64(total2 - total1)
	idleDelta := float64(idle2 - idle1)
	pct := (1.0 - idleDelta/totalDelta) * 100.0
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return math.Round(pct*10) / 10
}

func readLinuxMemInfo() (totalMB, usedMB int64, pct float64) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0, 0
	}
	defer func() { _ = f.Close() }()

	var memTotalKB, memAvailKB, memFreeKB, buffersKB, cachedKB int64
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		val, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch strings.TrimSuffix(fields[0], ":") {
		case "MemTotal":
			memTotalKB = val
		case "MemAvailable":
			memAvailKB = val
		case "MemFree":
			memFreeKB = val
		case "Buffers":
			buffersKB = val
		case "Cached":
			cachedKB = val
		}
	}
	if memTotalKB <= 0 {
		return 0, 0, 0
	}
	if memAvailKB <= 0 {
		memAvailKB = memFreeKB + buffersKB + cachedKB
	}
	usedKB := memTotalKB - memAvailKB
	if usedKB < 0 {
		usedKB = 0
	}
	totalMB = memTotalKB / 1024
	usedMB = usedKB / 1024
	pct = math.Round((float64(usedKB)/float64(memTotalKB))*1000) / 10
	return totalMB, usedMB, pct
}

func readLinuxDiskUsage(path string) (totalGB, usedGB, pct float64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, 0
	}
	bsize := uint64(st.Bsize)
	totalBytes := st.Blocks * bsize
	freeBytes := st.Bavail * bsize
	if totalBytes == 0 {
		return 0, 0, 0
	}
	usedBytes := uint64(0)
	if totalBytes > freeBytes {
		usedBytes = totalBytes - freeBytes
	}
	const gib = 1024.0 * 1024.0 * 1024.0
	totalGB = math.Round((float64(totalBytes)/gib)*10) / 10
	usedGB = math.Round((float64(usedBytes)/gib)*10) / 10
	pct = math.Round((float64(usedBytes)/float64(totalBytes))*1000) / 10
	return totalGB, usedGB, pct
}

func readLinuxUptime() int64 {
	raw, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0
	}
	secs, err := strconv.ParseFloat(fields[0], 64)
	if err != nil || secs < 0 {
		return 0
	}
	return int64(secs)
}

func readLinuxLoadAvg1m() float64 {
	raw, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return 0
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0
	}
	return math.Round(v*100) / 100
}
