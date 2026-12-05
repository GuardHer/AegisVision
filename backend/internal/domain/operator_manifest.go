package domain

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	OperatorRoleBaseAI = "base_ai"
	OperatorRoleTaskAI = "task_ai"
	OperatorRoleLogic  = "logic"

	DeployStatePending     = "pending"
	DeployStateDownloading = "downloading"
	DeployStateLoading     = "loading"
	DeployStateLoaded      = "loaded"
	DeployStateUnloading   = "unloading"
	DeployStateUnloaded    = "unloaded"
	DeployStateFailed      = "failed"

	PipelineStatePending          = "pending"
	PipelineStateWaitingOperators = "waiting_operators"
	PipelineStateRunning          = "running"
	PipelineStateReconnecting     = "reconnecting"
	PipelineStateFailed           = "failed"
	PipelineStateStopped          = "stopped"
)

var (
	operatorKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{1,48}$`)
	entrypointPattern  = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_.]*:[a-zA-Z_][a-zA-Z0-9_]*$`)

	allowedRoles = map[string]struct{}{
		OperatorRoleBaseAI: {},
		OperatorRoleTaskAI: {},
		OperatorRoleLogic:  {},
	}
	allowedArchs = map[string]struct{}{
		"amd64": {},
		"arm64": {},
		"any":   {},
	}
	allowedAccelerators = map[string]struct{}{
		"nvidia_cuda": {},
		"cpu":         {},
		"ascend_npu":  {},
		"rknn":        {},
		"any":         {},
	}
	allowedPortTypes = map[string]struct{}{
		"image":      {},
		"detections": {},
		"keypoints":  {},
		"regions":    {},
		"attributes": {},
		"metrics":    {},
	}
	allowedParamTypes = map[string]struct{}{
		"number":       {},
		"integer":      {},
		"boolean":      {},
		"string":       {},
		"select":       {},
		"multi_select": {},
	}
	allowedMergeStrategies = map[string]struct{}{
		"min":      {},
		"max":      {},
		"or":       {},
		"first":    {},
		"override": {},
	}
)

// ResourceSpec declares an operator's static and per-stream memory requirements.
type ResourceSpec struct {
	BaseVRAMMB      int `json:"base_vram_mb" yaml:"base_vram_mb"`
	PerStreamVRAMMB int `json:"per_stream_vram_mb" yaml:"per_stream_vram_mb"`
	BaseRAMMB       int `json:"base_ram_mb" yaml:"base_ram_mb"`
}

// PortSpec defines one typed input or output port on an operator.
type PortSpec struct {
	Name         string   `json:"name" yaml:"name"`
	Type         string   `json:"type" yaml:"type"`
	Required     bool     `json:"required" yaml:"required"`
	FilterLabels []string `json:"filter_labels,omitempty" yaml:"filter_labels"`
	Labels       []string `json:"labels,omitempty" yaml:"labels"`
}

// IOSpec defines all inputs and outputs of an operator.
type IOSpec struct {
	Inputs  []PortSpec `json:"inputs" yaml:"inputs"`
	Outputs []PortSpec `json:"outputs" yaml:"outputs"`
}

// DependencySpec declares an upstream base/task operator dependency.
type DependencySpec struct {
	OperatorKey  string   `json:"operator_key" yaml:"operator_key"`
	FromPort     string   `json:"from_port" yaml:"from_port"`
	ToPort       string   `json:"to_port" yaml:"to_port"`
	FilterLabels []string `json:"filter_labels,omitempty" yaml:"filter_labels"`
}

// ParamOption describes one selectable choice for select/multi_select params.
type ParamOption struct {
	Label   string `json:"label" yaml:"label"`
	LabelEn string `json:"label_en,omitempty" yaml:"label_en"`
	Value   any    `json:"value" yaml:"value"`
}

// ParamSpec describes one schema-driven operator parameter for dynamic UI forms and DAG merging.
type ParamSpec struct {
	Key           string        `json:"key" yaml:"key"`
	Label         string        `json:"label" yaml:"label"`
	LabelEn       string        `json:"label_en,omitempty" yaml:"label_en"`
	Description   string        `json:"description,omitempty" yaml:"description"`
	Type          string        `json:"type" yaml:"type"`
	Default       any           `json:"default" yaml:"default"`
	Min           *float64      `json:"min,omitempty" yaml:"min"`
	Max           *float64      `json:"max,omitempty" yaml:"max"`
	Step          *float64      `json:"step,omitempty" yaml:"step"`
	Unit          string        `json:"unit,omitempty" yaml:"unit"`
	Options       []ParamOption `json:"options,omitempty" yaml:"options"`
	MergeStrategy string        `json:"merge_strategy,omitempty" yaml:"merge_strategy"`
}

// OperatorManifest is the parsed operator.yaml metadata bundled at the root of an .aegisop.tar.gz archive.
type OperatorManifest struct {
	SchemaVersion     string           `json:"schema_version" yaml:"schema_version"`
	OperatorKey       string           `json:"operator_key" yaml:"operator_key"`
	Version           string           `json:"version" yaml:"version"`
	Role              string           `json:"role" yaml:"role"`
	Name              string           `json:"name" yaml:"name"`
	Description       string           `json:"description" yaml:"description"`
	Category          string           `json:"category,omitempty" yaml:"category"`
	Arch              string           `json:"arch" yaml:"arch"`
	Accelerator       string           `json:"accelerator" yaml:"accelerator"`
	RuntimeAPIVersion string           `json:"runtime_api_version" yaml:"runtime_api_version"`
	Entrypoint        string           `json:"entrypoint" yaml:"entrypoint"`
	Resources         ResourceSpec     `json:"resources" yaml:"resources"`
	IOSpec            IOSpec           `json:"io_spec" yaml:"io_spec"`
	DependsOn         []DependencySpec `json:"depends_on,omitempty" yaml:"depends_on"`
	ParamsSchema      []ParamSpec      `json:"params_schema,omitempty" yaml:"params_schema"`
}

// EntrypointRelPath converts "pkg.mod:Class" into "pkg/mod.py".
func (m *OperatorManifest) EntrypointRelPath() string {
	parts := strings.SplitN(m.Entrypoint, ":", 2)
	if len(parts) != 2 {
		return ""
	}
	return strings.ReplaceAll(parts[0], ".", "/") + ".py"
}

// HasEntrypointFile checks whether the archive file set contains a valid Python module
// matching the manifest entrypoint (compiled Cython .cpython-*.so/.so/.pyd, .pyc, or .py).
func (m *OperatorManifest) HasEntrypointFile(files map[string]struct{}) bool {
	parts := strings.SplitN(m.Entrypoint, ":", 2)
	if len(parts) != 2 || parts[0] == "" {
		return false
	}
	stem := strings.ReplaceAll(parts[0], ".", "/")
	for _, exact := range []string{stem + ".so", stem + ".pyd", stem + ".pyc", stem + ".py"} {
		if _, ok := files[exact]; ok {
			return true
		}
	}
	cpythonPrefix := stem + ".cpython-"
	for f := range files {
		if strings.HasPrefix(f, cpythonPrefix) && (strings.HasSuffix(f, ".so") || strings.HasSuffix(f, ".pyd")) {
			return true
		}
	}
	return false
}

// SupportedLabels aggregates unique labels declared across output ports.
func (m *OperatorManifest) SupportedLabels() []string {
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, port := range m.IOSpec.Outputs {
		for _, lbl := range port.Labels {
			lbl = strings.TrimSpace(lbl)
			if lbl == "" {
				continue
			}
			if _, ok := seen[lbl]; !ok {
				seen[lbl] = struct{}{}
				out = append(out, lbl)
			}
		}
	}
	return out
}

// DefaultParams extracts default key/value pairs from params_schema.
func (m *OperatorManifest) DefaultParams() map[string]any {
	out := make(map[string]any, len(m.ParamsSchema))
	for _, p := range m.ParamsSchema {
		out[p.Key] = p.Default
	}
	return out
}

// CleanArchivePath normalizes and validates a tar archive entry path against traversal or absolute paths.
func CleanArchivePath(raw string) (string, error) {
	norm := strings.ReplaceAll(raw, "\\", "/")
	for strings.HasPrefix(norm, "./") {
		norm = strings.TrimPrefix(norm, "./")
	}
	if norm == "" || strings.HasPrefix(norm, "/") {
		return "", fmt.Errorf("invalid archive path: %q", raw)
	}
	parts := strings.Split(norm, "/")
	cleaned := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return "", fmt.Errorf("path traversal detected in archive: %q", raw)
		}
		cleaned = append(cleaned, p)
	}
	if len(cleaned) == 0 {
		return "", fmt.Errorf("empty archive path: %q", raw)
	}
	return strings.Join(cleaned, "/"), nil
}

// ValidateOperatorManifest checks all structural, resource, port, dependency, and params_schema invariants.
func ValidateOperatorManifest(m *OperatorManifest) error {
	if m == nil {
		return fmt.Errorf("manifest is nil")
	}
	if m.SchemaVersion == "" {
		m.SchemaVersion = "1.0"
	}
	if m.Arch == "" {
		m.Arch = "any"
	}
	if m.Accelerator == "" {
		m.Accelerator = "any"
	}
	if m.RuntimeAPIVersion == "" {
		m.RuntimeAPIVersion = "1.0"
	}
	if !operatorKeyPattern.MatchString(m.OperatorKey) {
		return fmt.Errorf("invalid operator_key %q", m.OperatorKey)
	}
	if strings.TrimSpace(m.Version) == "" {
		return fmt.Errorf("version is required")
	}
	if _, ok := allowedRoles[m.Role]; !ok {
		return fmt.Errorf("invalid role %q", m.Role)
	}
	if strings.TrimSpace(m.Name) == "" {
		return fmt.Errorf("name is required")
	}
	if !entrypointPattern.MatchString(m.Entrypoint) {
		return fmt.Errorf("invalid entrypoint %q", m.Entrypoint)
	}
	if _, ok := allowedArchs[m.Arch]; !ok {
		return fmt.Errorf("invalid arch %q", m.Arch)
	}
	if _, ok := allowedAccelerators[m.Accelerator]; !ok {
		return fmt.Errorf("invalid accelerator %q", m.Accelerator)
	}
	if m.Resources.BaseVRAMMB < 0 || m.Resources.PerStreamVRAMMB < 0 || m.Resources.BaseRAMMB < 0 {
		return fmt.Errorf("resource memory values must be non-negative")
	}

	seenIn := make(map[string]struct{})
	for _, in := range m.IOSpec.Inputs {
		if strings.TrimSpace(in.Name) == "" {
			return fmt.Errorf("input port name is required")
		}
		if _, dup := seenIn[in.Name]; dup {
			return fmt.Errorf("duplicate input port %q", in.Name)
		}
		if _, ok := allowedPortTypes[in.Type]; !ok {
			return fmt.Errorf("invalid input port type %q", in.Type)
		}
		seenIn[in.Name] = struct{}{}
	}
	if len(m.IOSpec.Outputs) == 0 {
		return fmt.Errorf("io_spec.outputs must declare at least one output port")
	}
	seenOut := make(map[string]struct{})
	for _, out := range m.IOSpec.Outputs {
		if strings.TrimSpace(out.Name) == "" {
			return fmt.Errorf("output port name is required")
		}
		if _, dup := seenOut[out.Name]; dup {
			return fmt.Errorf("duplicate output port %q", out.Name)
		}
		if _, ok := allowedPortTypes[out.Type]; !ok {
			return fmt.Errorf("invalid output port type %q", out.Type)
		}
		seenOut[out.Name] = struct{}{}
	}

	for _, dep := range m.DependsOn {
		if !operatorKeyPattern.MatchString(dep.OperatorKey) {
			return fmt.Errorf("invalid dependency operator_key %q", dep.OperatorKey)
		}
		if dep.OperatorKey == m.OperatorKey {
			return fmt.Errorf("operator %q cannot depend on itself", m.OperatorKey)
		}
	}

	seenParams := make(map[string]struct{})
	for i := range m.ParamsSchema {
		p := &m.ParamsSchema[i]
		if !operatorKeyPattern.MatchString(p.Key) {
			return fmt.Errorf("invalid param key %q", p.Key)
		}
		if _, dup := seenParams[p.Key]; dup {
			return fmt.Errorf("duplicate param key %q", p.Key)
		}
		seenParams[p.Key] = struct{}{}
		if strings.TrimSpace(p.Label) == "" {
			return fmt.Errorf("param %q label is required", p.Key)
		}
		if _, ok := allowedParamTypes[p.Type]; !ok {
			return fmt.Errorf("param %q has invalid type %q", p.Key, p.Type)
		}
		if p.MergeStrategy == "" {
			p.MergeStrategy = "override"
		}
		if _, ok := allowedMergeStrategies[p.MergeStrategy]; !ok {
			return fmt.Errorf("param %q has invalid merge_strategy %q", p.Key, p.MergeStrategy)
		}
		if err := validateParamDefault(p); err != nil {
			return err
		}
	}
	return nil
}

func validateParamDefault(p *ParamSpec) error {
	switch p.Type {
	case "number", "integer":
		v, ok := toFloat64(p.Default)
		if !ok {
			return fmt.Errorf("param %q default must be numeric", p.Key)
		}
		if p.Type == "integer" && float64(int64(v)) != v {
			return fmt.Errorf("param %q default must be an integer", p.Key)
		}
		if p.Min != nil && v < *p.Min {
			return fmt.Errorf("param %q default %v < min %v", p.Key, v, *p.Min)
		}
		if p.Max != nil && v > *p.Max {
			return fmt.Errorf("param %q default %v > max %v", p.Key, v, *p.Max)
		}
	case "boolean":
		if _, ok := p.Default.(bool); !ok {
			return fmt.Errorf("param %q default must be boolean", p.Key)
		}
	case "string":
		if _, ok := p.Default.(string); !ok {
			return fmt.Errorf("param %q default must be string", p.Key)
		}
	case "select":
		if len(p.Options) == 0 {
			return fmt.Errorf("select param %q requires options", p.Key)
		}
		matched := false
		for _, opt := range p.Options {
			if fmt.Sprint(opt.Value) == fmt.Sprint(p.Default) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("select param %q default %v not in options", p.Key, p.Default)
		}
	case "multi_select":
		if _, ok := p.Default.([]any); !ok {
			return fmt.Errorf("multi_select param %q default must be a list", p.Key)
		}
	}
	return nil
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float64:
		return n, true
	case float32:
		return float64(n), true
	default:
		return 0, false
	}
}
