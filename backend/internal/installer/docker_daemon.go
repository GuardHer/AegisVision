package installer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// MergeInsecureRegistry safely adds registryAddr to Docker's daemon.json
// insecure-registries list while preserving all existing keys and deduplicating entries.
func MergeInsecureRegistry(existingJSON []byte, registryAddr string) ([]byte, error) {
	addr := strings.TrimSpace(strings.TrimSuffix(registryAddr, "/"))
	if addr == "" {
		return nil, fmt.Errorf("registryAddr must not be empty")
	}

	doc := make(map[string]any)
	trimmed := bytes.TrimSpace(existingJSON)
	if len(trimmed) > 0 {
		if err := json.Unmarshal(trimmed, &doc); err != nil {
			return nil, fmt.Errorf("parse existing daemon.json: %w", err)
		}
	}

	var regs []string
	seen := make(map[string]bool)
	if raw, ok := doc["insecure-registries"]; ok && raw != nil {
		list, ok := raw.([]any)
		if !ok {
			return nil, fmt.Errorf("existing insecure-registries in daemon.json is not an array")
		}
		for _, item := range list {
			s, ok := item.(string)
			if !ok {
				continue
			}
			s = strings.TrimSpace(s)
			if s != "" && !seen[s] {
				seen[s] = true
				regs = append(regs, s)
			}
		}
	}

	if !seen[addr] {
		regs = append(regs, addr)
	}
	doc["insecure-registries"] = regs

	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal daemon.json: %w", err)
	}
	return append(out, '\n'), nil
}
