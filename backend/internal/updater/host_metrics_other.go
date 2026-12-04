//go:build !linux

package updater

import (
	"os"
	"runtime"
)

func collectHostMetrics() HostMetrics {
	hostname, _ := os.Hostname()
	return HostMetrics{
		Hostname: hostname,
		CPUCores: runtime.NumCPU(),
	}
}
