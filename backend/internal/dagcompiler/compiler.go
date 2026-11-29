package dagcompiler

import (
	"fmt"
	"sort"
	"strings"

	"github.com/google/uuid"

	"aegisvision/backend/internal/domain"
)

// OperatorVersionMeta provides the compiler with resolved metadata for an operator version.
type OperatorVersionMeta struct {
	VersionID       uuid.UUID
	OperatorID      uuid.UUID
	OperatorKey     string
	OperatorName    string
	Version         string
	Role            string
	IOSpec          domain.IOSpec
	DependsOn       []domain.DependencySpec
	ParamsSchema    []domain.ParamSpec
	DefaultParams   map[string]any
	BaseVRAMMB      int
	PerStreamVRAMMB int
}

// BlueprintNode is one logical operator slot inside a behavior_templates.dag_blueprint.
type BlueprintNode struct {
	Alias       string `json:"alias"`
	OperatorKey string `json:"operator_key"`
	EmitOutput  bool   `json:"emit_output,omitempty"`
}

// BlueprintEdge links two aliases in a behavior_templates.dag_blueprint.
type BlueprintEdge struct {
	From         string   `json:"from"`
	FromPort     string   `json:"from_port"`
	To           string   `json:"to"`
	ToPort       string   `json:"to_port"`
	FilterLabels []string `json:"filter_labels,omitempty"`
}

// BlueprintSpec is the JSONB structure stored in behavior_templates.dag_blueprint.
type BlueprintSpec struct {
	Nodes []BlueprintNode `json:"nodes"`
	Edges []BlueprintEdge `json:"edges"`
}

// BehaviorTemplateSpec represents one behavior template for standard-mode compilation.
type BehaviorTemplateSpec struct {
	ID              uuid.UUID
	TemplateKey     string
	Name            string
	Blueprint       BlueprintSpec
	DefaultRuleMode string
	OutputLabels    []string
}

// RuleBindingInput represents one enabled camera rule bound to a behavior template.
type RuleBindingInput struct {
	RuleID             uuid.UUID
	ROIID              uuid.UUID
	BehaviorTemplateID uuid.UUID
	MinConfidence      float64
	NodeParamsOverride map[string]any
}

// DAGNode is one executable node in a compiled single-camera pipeline DAG.
type DAGNode struct {
	NodeID            string         `json:"node_id"`
	OperatorVersionID uuid.UUID      `json:"operator_version_id"`
	OperatorKey       string         `json:"operator_key,omitempty"`
	OperatorName      string         `json:"operator_name,omitempty"`
	Role              string         `json:"role,omitempty"`
	Params            map[string]any `json:"params,omitempty"`
	ROIIDs            []string       `json:"roi_ids,omitempty"`
	MinConfidence     float64        `json:"min_confidence,omitempty"`
	MaxFPS            int            `json:"max_fps,omitempty"`
	EmitOutput        bool           `json:"emit_output"`
	Shared            bool           `json:"shared,omitempty"`
	PositionX         float64        `json:"position_x,omitempty"`
	PositionY         float64        `json:"position_y,omitempty"`
}

// DAGEdge is one typed directed edge in a compiled single-camera pipeline DAG.
type DAGEdge struct {
	FromNodeID   string   `json:"from_node_id"`
	FromPort     string   `json:"from_port"`
	ToNodeID     string   `json:"to_node_id"`
	ToPort       string   `json:"to_port"`
	FilterLabels []string `json:"filter_labels,omitempty"`
}

// DAGSpec is the JSONB payload stored in camera_pipelines.dag_spec.
type DAGSpec struct {
	TargetFPS int       `json:"target_fps"`
	Nodes     []DAGNode `json:"nodes"`
	Edges     []DAGEdge `json:"edges"`
}

// StandardCompileInput bundles all inputs for standard-mode DAG compilation & common-prefix dedup.
type StandardCompileInput struct {
	Rules            []RuleBindingInput
	Templates        map[uuid.UUID]BehaviorTemplateSpec
	ActiveOpsByKey   map[string]OperatorVersionMeta
	DefaultTargetFPS int
}

// StandardCompileResult returns the merged DAG, deduplication stats, and per-rule output node bindings.
type StandardCompileResult struct {
	DAG                        DAGSpec
	RequiredOperatorVersionIDs []uuid.UUID
	RuleOutputNodeID           map[uuid.UUID]string
	RuleOutputOpVersionID      map[uuid.UUID]uuid.UUID
	DedupSavedCount            int
	SharedOperatorKeys         []string
}

// CompileStandardPipeline compiles multiple camera behavior rules into a single deduplicated DAG:
// common upstream base_ai operators are merged into one shared node with relaxed parameter merging
// (min/max/or per params_schema.merge_strategy), while downstream branches retain independent params,
// ROIs, confidence thresholds, and FPS throttling.
func CompileStandardPipeline(in StandardCompileInput) (*StandardCompileResult, error) {
	defaultFPS := in.DefaultTargetFPS
	if defaultFPS <= 0 {
		defaultFPS = 5
	}

	type sharedAcc struct {
		node         DAGNode
		meta         OperatorVersionMeta
		useCount     int
		paramSamples map[string][]any
	}

	sharedByKey := make(map[string]*sharedAcc)
	nodes := make([]DAGNode, 0)
	edges := make([]DAGEdge, 0)
	edgeDedup := make(map[string]struct{})
	ruleOutNode := make(map[uuid.UUID]string, len(in.Rules))
	ruleOutOpVer := make(map[uuid.UUID]uuid.UUID, len(in.Rules))
	requiredSet := make(map[uuid.UUID]struct{})

	maxTargetFPS := 0
	ruleFPS := make([]int, len(in.Rules))
	for i, r := range in.Rules {
		fps := extractIntParam(r.NodeParamsOverride, "target_fps", defaultFPS)
		if fps <= 0 {
			fps = defaultFPS
		}
		ruleFPS[i] = fps
		if fps > maxTargetFPS {
			maxTargetFPS = fps
		}
	}
	if maxTargetFPS <= 0 {
		maxTargetFPS = defaultFPS
	}

	for idx, rule := range in.Rules {
		tpl, ok := in.Templates[rule.BehaviorTemplateID]
		if !ok {
			return nil, fmt.Errorf("behavior template %s not found", rule.BehaviorTemplateID)
		}
		if len(tpl.Blueprint.Nodes) == 0 {
			return nil, fmt.Errorf("behavior template %q has empty dag_blueprint", tpl.TemplateKey)
		}

		aliasToNodeID := make(map[string]string, len(tpl.Blueprint.Nodes))

		for _, bn := range tpl.Blueprint.Nodes {
			opMeta, ok := in.ActiveOpsByKey[bn.OperatorKey]
			if !ok {
				return nil, fmt.Errorf("active operator version for %q not found", bn.OperatorKey)
			}
			requiredSet[opMeta.VersionID] = struct{}{}

			// Share all base_ai nodes by OperatorKey across all behaviors on this camera
			// (whether standalone single-node base_ai or multi-node upstream), zero duplicate compute.
			isSharedUpstream := opMeta.Role == domain.OperatorRoleBaseAI
			if isSharedUpstream {
				acc, exists := sharedByKey[opMeta.OperatorKey]
				if !exists {
					nid := "n_base_" + opMeta.OperatorKey
					acc = &sharedAcc{
						node: DAGNode{
							NodeID:            nid,
							OperatorVersionID: opMeta.VersionID,
							OperatorKey:       opMeta.OperatorKey,
							OperatorName:      opMeta.OperatorName,
							Role:              opMeta.Role,
							Params:            copyDefaultParams(opMeta),
							EmitOutput:        bn.EmitOutput,
						},
						meta:         opMeta,
						paramSamples: make(map[string][]any),
					}
					sharedByKey[opMeta.OperatorKey] = acc
				}
				acc.useCount++
				if bn.EmitOutput {
					acc.node.EmitOutput = true
				}
				for _, ps := range opMeta.ParamsSchema {
					if v, has := rule.NodeParamsOverride[ps.Key]; has {
						acc.paramSamples[ps.Key] = append(acc.paramSamples[ps.Key], v)
					} else if ps.Key == "conf_threshold" && rule.MinConfidence > 0 {
						acc.paramSamples[ps.Key] = append(acc.paramSamples[ps.Key], rule.MinConfidence)
					} else {
						acc.paramSamples[ps.Key] = append(acc.paramSamples[ps.Key], ps.Default)
					}
				}
				aliasToNodeID[bn.Alias] = acc.node.NodeID
				if bn.EmitOutput {
					ruleOutNode[rule.RuleID] = acc.node.NodeID
					ruleOutOpVer[rule.RuleID] = opMeta.VersionID
				}
				continue
			}

			// Dedicated per-rule branch node (task_ai / logic / standalone base_ai).
			nid := fmt.Sprintf("n_%s_%d", opMeta.OperatorKey, idx+1)
			params := copyDefaultParams(opMeta)
			for _, ps := range opMeta.ParamsSchema {
				if v, has := rule.NodeParamsOverride[ps.Key]; has {
					params[ps.Key] = v
				}
			}
			var roiIDs []string
			if rule.ROIID != uuid.Nil {
				roiIDs = []string{rule.ROIID.String()}
			}
			branchMaxFPS := 0
			if ruleFPS[idx] > 0 && ruleFPS[idx] < maxTargetFPS {
				branchMaxFPS = ruleFPS[idx]
			}
			node := DAGNode{
				NodeID:            nid,
				OperatorVersionID: opMeta.VersionID,
				OperatorKey:       opMeta.OperatorKey,
				OperatorName:      opMeta.OperatorName,
				Role:              opMeta.Role,
				Params:            params,
				ROIIDs:            roiIDs,
				MinConfidence:     rule.MinConfidence,
				MaxFPS:            branchMaxFPS,
				EmitOutput:        bn.EmitOutput,
			}
			nodes = append(nodes, node)
			aliasToNodeID[bn.Alias] = nid
			if bn.EmitOutput {
				ruleOutNode[rule.RuleID] = nid
				ruleOutOpVer[rule.RuleID] = opMeta.VersionID
			}
		}

		for _, be := range tpl.Blueprint.Edges {
			fromID, ok1 := aliasToNodeID[be.From]
			toID, ok2 := aliasToNodeID[be.To]
			if !ok1 || !ok2 {
				return nil, fmt.Errorf("template %q has edge referencing unknown alias %q -> %q", tpl.TemplateKey, be.From, be.To)
			}
			key := fromID + ":" + be.FromPort + "->" + toID + ":" + be.ToPort
			if _, dup := edgeDedup[key]; dup {
				continue
			}
			edgeDedup[key] = struct{}{}
			edges = append(edges, DAGEdge{
				FromNodeID:   fromID,
				FromPort:     be.FromPort,
				ToNodeID:     toID,
				ToPort:       be.ToPort,
				FilterLabels: append([]string(nil), be.FilterLabels...),
			})
		}
	}

	// Finalize merged parameters for shared upstream nodes and prepend them deterministically.
	sharedKeys := make([]string, 0, len(sharedByKey))
	for k := range sharedByKey {
		sharedKeys = append(sharedKeys, k)
	}
	sort.Strings(sharedKeys)

	dedupSaved := 0
	actuallyShared := make([]string, 0)
	finalNodes := make([]DAGNode, 0, len(sharedByKey)+len(nodes))

	for i, k := range sharedKeys {
		acc := sharedByKey[k]
		if acc.useCount > 1 {
			dedupSaved += acc.useCount - 1
			acc.node.Shared = true
			actuallyShared = append(actuallyShared, k)
		}
		for _, ps := range acc.meta.ParamsSchema {
			if samples := acc.paramSamples[ps.Key]; len(samples) > 0 {
				acc.node.Params[ps.Key] = mergeParamSamples(ps, samples)
			}
		}
		acc.node.PositionX = 280
		acc.node.PositionY = float64(80 + i*140)
		finalNodes = append(finalNodes, acc.node)
	}

	for i := range nodes {
		nodes[i].PositionX = 600
		nodes[i].PositionY = float64(80 + i*140)
		finalNodes = append(finalNodes, nodes[i])
	}

	reqIDs := make([]uuid.UUID, 0, len(requiredSet))
	for id := range requiredSet {
		reqIDs = append(reqIDs, id)
	}
	sort.Slice(reqIDs, func(i, j int) bool { return reqIDs[i].String() < reqIDs[j].String() })

	return &StandardCompileResult{
		DAG: DAGSpec{
			TargetFPS: maxTargetFPS,
			Nodes:     finalNodes,
			Edges:     edges,
		},
		RequiredOperatorVersionIDs: reqIDs,
		RuleOutputNodeID:           ruleOutNode,
		RuleOutputOpVersionID:      ruleOutOpVer,
		DedupSavedCount:            dedupSaved,
		SharedOperatorKeys:         actuallyShared,
	}, nil
}

// ExtractRequiredOperatorVersionIDs collects sorted unique operator_version_ids referenced by a DAG.
func ExtractRequiredOperatorVersionIDs(spec DAGSpec) []uuid.UUID {
	seen := make(map[uuid.UUID]struct{}, len(spec.Nodes))
	out := make([]uuid.UUID, 0, len(spec.Nodes))
	for _, n := range spec.Nodes {
		if n.OperatorVersionID == uuid.Nil {
			continue
		}
		if _, ok := seen[n.OperatorVersionID]; !ok {
			seen[n.OperatorVersionID] = struct{}{}
			out = append(out, n.OperatorVersionID)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

// ValidateDAGSpec verifies node uniqueness, operator existence, port type matching, and acyclicity.
func ValidateDAGSpec(spec DAGSpec, opsByVersionID map[uuid.UUID]OperatorVersionMeta) error {
	if len(spec.Nodes) == 0 {
		return fmt.Errorf("pipeline DAG must contain at least one node")
	}
	nodeMap := make(map[string]DAGNode, len(spec.Nodes))
	inDeg := make(map[string]int, len(spec.Nodes))
	adj := make(map[string][]string, len(spec.Nodes))

	for _, n := range spec.Nodes {
		if strings.TrimSpace(n.NodeID) == "" {
			return fmt.Errorf("DAG node_id is required")
		}
		if _, dup := nodeMap[n.NodeID]; dup {
			return fmt.Errorf("duplicate DAG node_id %q", n.NodeID)
		}
		if _, ok := opsByVersionID[n.OperatorVersionID]; !ok {
			return fmt.Errorf("operator version %s not found for node %q", n.OperatorVersionID, n.NodeID)
		}
		nodeMap[n.NodeID] = n
		inDeg[n.NodeID] = 0
	}

	for _, e := range spec.Edges {
		dstNode, ok := nodeMap[e.ToNodeID]
		if !ok {
			return fmt.Errorf("edge targets unknown node %q", e.ToNodeID)
		}
		if e.FromNodeID == "__source__" {
			continue
		}
		srcNode, ok := nodeMap[e.FromNodeID]
		if !ok {
			return fmt.Errorf("edge originates from unknown node %q", e.FromNodeID)
		}
		if e.FromNodeID == e.ToNodeID {
			return fmt.Errorf("self-loop detected on node %q", e.FromNodeID)
		}

		srcMeta := opsByVersionID[srcNode.OperatorVersionID]
		dstMeta := opsByVersionID[dstNode.OperatorVersionID]
		srcPortType, ok1 := findPortType(srcMeta.IOSpec.Outputs, e.FromPort)
		if !ok1 {
			return fmt.Errorf("node %q has no output port %q", e.FromNodeID, e.FromPort)
		}
		dstPortType, ok2 := findPortType(dstMeta.IOSpec.Inputs, e.ToPort)
		if !ok2 {
			return fmt.Errorf("node %q has no input port %q", e.ToNodeID, e.ToPort)
		}
		if srcPortType != dstPortType {
			return fmt.Errorf("port type mismatch: %s.%s (%s) -> %s.%s (%s)",
				e.FromNodeID, e.FromPort, srcPortType, e.ToNodeID, e.ToPort, dstPortType)
		}

		adj[e.FromNodeID] = append(adj[e.FromNodeID], e.ToNodeID)
		inDeg[e.ToNodeID]++
	}

	queue := make([]string, 0, len(inDeg))
	for nid, d := range inDeg {
		if d == 0 {
			queue = append(queue, nid)
		}
	}
	visited := 0
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		visited++
		for _, nxt := range adj[cur] {
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				queue = append(queue, nxt)
			}
		}
	}
	if visited != len(nodeMap) {
		return fmt.Errorf("pipeline DAG contains a cycle")
	}
	return nil
}

func findPortType(ports []domain.PortSpec, name string) (string, bool) {
	for _, p := range ports {
		if p.Name == name {
			return p.Type, true
		}
	}
	return "", false
}

func copyDefaultParams(meta OperatorVersionMeta) map[string]any {
	out := make(map[string]any, len(meta.ParamsSchema)+len(meta.DefaultParams))
	for k, v := range meta.DefaultParams {
		out[k] = v
	}
	for _, ps := range meta.ParamsSchema {
		if _, exists := out[ps.Key]; !exists {
			out[ps.Key] = ps.Default
		}
	}
	return out
}

func mergeParamSamples(ps domain.ParamSpec, samples []any) any {
	if len(samples) == 0 {
		return ps.Default
	}
	switch ps.MergeStrategy {
	case "min":
		best, ok := asFloat(samples[0])
		if !ok {
			return samples[0]
		}
		for _, s := range samples[1:] {
			if f, ok2 := asFloat(s); ok2 && f < best {
				best = f
			}
		}
		if ps.Type == "integer" {
			return int(best)
		}
		return best
	case "max":
		best, ok := asFloat(samples[0])
		if !ok {
			return samples[0]
		}
		for _, s := range samples[1:] {
			if f, ok2 := asFloat(s); ok2 && f > best {
				best = f
			}
		}
		if ps.Type == "integer" {
			return int(best)
		}
		return best
	case "or":
		for _, s := range samples {
			if b, ok := s.(bool); ok && b {
				return true
			}
		}
		return false
	default:
		return samples[0]
	}
}

func extractIntParam(m map[string]any, key string, fallback int) int {
	if m == nil {
		return fallback
	}
	v, ok := m[key]
	if !ok {
		return fallback
	}
	if f, ok := asFloat(v); ok {
		return int(f)
	}
	return fallback
}

func asFloat(v any) (float64, bool) {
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
