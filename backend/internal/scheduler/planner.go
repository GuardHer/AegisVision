package scheduler

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"aegisvision/backend/internal/domain"
)

const vramSafetyFactor = 1.15

// CameraInfo is the scheduler's read model of a camera.
type CameraInfo struct {
	ID           uuid.UUID
	Name         string
	StreamPath   string
	SourceURL    string
	SubStreamURL string
	Status       string
	Enabled      bool
}

// ROIInfo is the scheduler's read model of a camera ROI.
type ROIInfo struct {
	ID       uuid.UUID
	CameraID uuid.UUID
	Name     string
	ROIType  string
	Points   []byte
	Enabled  bool
}

// OperatorVersionInfo is the scheduler's read model of an operator_versions row.
type OperatorVersionInfo struct {
	ID                uuid.UUID
	OperatorID        uuid.UUID
	OperatorKey       string
	OperatorName      string
	Version           string
	Arch              string
	Accelerator       string
	RuntimeAPIVersion string
	ArtifactObjectKey string
	ArtifactSHA256    string
	BaseVRAMMB        int
	PerStreamVRAMMB   int
	Status            string
}

// NodeInfo is the scheduler's read model of a compute node running 1 aegis-agent + 1 Unified Runtime.
type NodeInfo struct {
	NodeID              string
	Status              string
	Arch                string
	Accelerator         string
	RuntimeAPIVersion   string
	RuntimeStatus       string
	VRAMTotalMB         int
	VRAMFreeMB          int
	VRAMReservedMB      int
	MaxVideoStreams     int
	RunningStreams      int
	AutoDeployOperators bool
	LastHeartbeatAt     time.Time
}

// NodeDeploymentInfo represents one row of node_operator_deployments.
type NodeDeploymentInfo struct {
	ID                uuid.UUID
	NodeID            string
	OperatorVersionID uuid.UUID
	DesiredState      string
	ActualState       string
	DeploySource      string
	RefCount          int
	ActualVRAMMB      int
	ErrorMessage      string
}

// CameraPipelineInfo represents one enabled camera_pipelines row.
type CameraPipelineInfo struct {
	CameraID                   uuid.UUID
	Mode                       string
	DAGSpec                    []byte
	RequiredOperatorVersionIDs []uuid.UUID
	ScheduleMode               string
	PinnedNodeID               string
	ConfigVersion              int64
	Enabled                    bool
}

// ExistingPipelineTaskInfo represents an existing camera_pipeline_tasks row.
type ExistingPipelineTaskInfo struct {
	ID               uuid.UUID
	CameraID         uuid.UUID
	AssignedNodeID   string
	IngestInstanceID string
	DesiredState     string
	ActualState      string
	LeaseID          uuid.NullUUID
	LeaseExpiresAt   *time.Time
	ConfigVersion    int64
	ErrorMessage     string
}

// TwoStagePlanInput bundles all state for Stage 1 (operator deployments) + Stage 2 (camera pipelines).
type TwoStagePlanInput struct {
	Now              time.Time
	NodeTimeout      time.Duration
	Cameras          map[uuid.UUID]CameraInfo
	OperatorVersions map[uuid.UUID]OperatorVersionInfo
	Nodes            []NodeInfo
	Deployments      []NodeDeploymentInfo
	Pipelines        []CameraPipelineInfo
	ExistingTasks    []ExistingPipelineTaskInfo
}

// DeployAction instructs the reconciler to send DeployOperatorCommand to a node.
type DeployAction struct {
	NodeID            string
	OperatorVersionID uuid.UUID
	EstimatedVRAMMB   int
}

// UnloadAction instructs the reconciler to send UnloadOperatorCommand to a node.
type UnloadAction struct {
	NodeID            string
	OperatorVersionID uuid.UUID
}

// AutoDeployRequest records an auto-created node_operator_deployments row (for auto_deploy_operators=true nodes).
type AutoDeployRequest struct {
	NodeID            string
	OperatorVersionID uuid.UUID
}

// PlannedPipeline represents the placement decision for one camera's single DAG pipeline.
type PlannedPipeline struct {
	CameraID         uuid.UUID
	StreamPath       string
	DAGSpec          []byte
	ConfigVersion    int64
	AssignedNodeID   string
	TargetState      string // running | waiting_operators | pending
	UnassignedReason string
}

// TwoStagePlanOutput holds all actions produced by a pure scheduling pass.
type TwoStagePlanOutput struct {
	DeployActions      []DeployAction
	UnloadActions      []UnloadAction
	AutoDeployRequests []AutoDeployRequest
	ReservedVRAMByNode map[string]int
	Pipelines          []PlannedPipeline
}

// IsNodeHealthy returns true if the node is online and its heartbeat is fresh.
func IsNodeHealthy(n NodeInfo, now time.Time, timeout time.Duration) bool {
	if n.Status != domain.NodeStatusOnline {
		return false
	}
	if n.LastHeartbeatAt.IsZero() {
		return false
	}
	if timeout > 0 && now.Sub(n.LastHeartbeatAt) > timeout {
		return false
	}
	return true
}

// IsOperatorHardwareCompatible verifies arch, accelerator, and runtime_api_version compatibility.
func IsOperatorHardwareCompatible(n NodeInfo, op OperatorVersionInfo) bool {
	if op.Arch != "" && op.Arch != "any" && n.Arch != "" && op.Arch != n.Arch {
		return false
	}
	if op.Accelerator != "" && op.Accelerator != "any" && n.Accelerator != "" && op.Accelerator != n.Accelerator {
		return false
	}
	if op.RuntimeAPIVersion != "" && n.RuntimeAPIVersion != "" && op.RuntimeAPIVersion != n.RuntimeAPIVersion {
		return false
	}
	return true
}

func requiredReserveVRAM(baseMB int) int {
	if baseMB <= 0 {
		return 0
	}
	return int(math.Ceil(float64(baseMB) * vramSafetyFactor))
}

// PlanDeploymentsAndPipelines runs the pure two-stage scheduling algorithm:
// Stage 1: Reconcile node_operator_deployments with 1.15x VRAM reservation and ref_count unload guard.
// Stage 2: Place each camera pipeline onto the best eligible node (pinned > 100% operator hit >
// auto_deploy_operators=true least-missing-ops > stickiness > least-load).
func PlanDeploymentsAndPipelines(in TwoStagePlanInput) TwoStagePlanOutput {
	now := in.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nodeTimeout := in.NodeTimeout
	if nodeTimeout <= 0 {
		nodeTimeout = 15 * time.Second
	}

	out := TwoStagePlanOutput{
		ReservedVRAMByNode: make(map[string]int),
	}

	healthyNodes := make(map[string]NodeInfo)
	sortedNodeIDs := make([]string, 0, len(in.Nodes))
	for _, n := range in.Nodes {
		if IsNodeHealthy(n, now, nodeTimeout) {
			healthyNodes[n.NodeID] = n
			sortedNodeIDs = append(sortedNodeIDs, n.NodeID)
		}
	}
	sort.Strings(sortedNodeIDs)

	// Track per-node deployment states and VRAM reservation ledger.
	nodeLoadedOps := make(map[string]map[uuid.UUID]bool)
	nodeDeployingOps := make(map[string]map[uuid.UUID]bool)
	nodeReserved := make(map[string]int)
	nodeStreams := make(map[string]int)
	for _, nid := range sortedNodeIDs {
		nodeLoadedOps[nid] = make(map[uuid.UUID]bool)
		nodeDeployingOps[nid] = make(map[uuid.UUID]bool)
		nodeStreams[nid] = 0
	}

	// Sort deployments deterministically before admission.
	deps := append([]NodeDeploymentInfo(nil), in.Deployments...)
	sort.Slice(deps, func(i, j int) bool {
		if deps[i].NodeID != deps[j].NodeID {
			return deps[i].NodeID < deps[j].NodeID
		}
		return deps[i].OperatorVersionID.String() < deps[j].OperatorVersionID.String()
	})

	// Stage 1: Operator Deployment Reconciler
	for _, d := range deps {
		node, ok := healthyNodes[d.NodeID]
		if !ok {
			continue
		}
		op, opOK := in.OperatorVersions[d.OperatorVersionID]
		if !opOK {
			continue
		}

		if d.DesiredState == "loaded" {
			if d.ActualState == domain.DeployStateLoaded {
				nodeLoadedOps[d.NodeID][d.OperatorVersionID] = true
				continue
			}
			if !IsOperatorHardwareCompatible(node, op) {
				continue
			}
			need := requiredReserveVRAM(op.BaseVRAMMB)
			// Only check VRAM budget when node reports GPU VRAM (> 0) and operator needs VRAM (> 0).
			if node.VRAMTotalMB > 0 && need > 0 {
				avail := node.VRAMFreeMB - nodeReserved[d.NodeID]
				if avail < need {
					continue
				}
			}
			nodeReserved[d.NodeID] += need
			nodeDeployingOps[d.NodeID][d.OperatorVersionID] = true
			if d.ActualState == domain.DeployStatePending || d.ActualState == domain.DeployStateFailed || d.ActualState == domain.DeployStateUnloaded {
				out.DeployActions = append(out.DeployActions, DeployAction{
					NodeID:            d.NodeID,
					OperatorVersionID: d.OperatorVersionID,
					EstimatedVRAMMB:   op.BaseVRAMMB,
				})
			}
			continue
		}

		if d.DesiredState == "unloaded" && d.ActualState != domain.DeployStateUnloaded {
			// Strictly refuse unloading while any active pipeline references this operator.
			if d.RefCount > 0 {
				nodeLoadedOps[d.NodeID][d.OperatorVersionID] = true
				continue
			}
			out.UnloadActions = append(out.UnloadActions, UnloadAction{
				NodeID:            d.NodeID,
				OperatorVersionID: d.OperatorVersionID,
			})
		}
	}

	// Build existing running task map for stickiness.
	existingByCam := make(map[uuid.UUID]ExistingPipelineTaskInfo, len(in.ExistingTasks))
	for _, t := range in.ExistingTasks {
		if t.DesiredState == domain.PipelineStateRunning {
			existingByCam[t.CameraID] = t
		}
	}

	// Stage 2: Single-Camera DAG Pipeline Reconciler
	pipelines := append([]CameraPipelineInfo(nil), in.Pipelines...)
	sort.Slice(pipelines, func(i, j int) bool { return pipelines[i].CameraID.String() < pipelines[j].CameraID.String() })

	autoDeployDedup := make(map[string]struct{})

	for _, pipe := range pipelines {
		if !pipe.Enabled || len(pipe.RequiredOperatorVersionIDs) == 0 {
			continue
		}
		cam, ok := in.Cameras[pipe.CameraID]
		if !ok || !cam.Enabled {
			continue
		}

		planned := PlannedPipeline{
			CameraID:      pipe.CameraID,
			StreamPath:    cam.StreamPath,
			DAGSpec:       pipe.DAGSpec,
			ConfigVersion: pipe.ConfigVersion,
			TargetState:   domain.PipelineStatePending,
		}

		existingNode := existingByCam[pipe.CameraID].AssignedNodeID

		type candidate struct {
			nodeID      string
			missingOps  []uuid.UUID
			waitingOps  int
			missingVRAM int
			streamVRAM  int
			sticky      bool
			loadRatio   float64
		}

		var candidates []candidate
		for _, nid := range sortedNodeIDs {
			node := healthyNodes[nid]
			if pipe.ScheduleMode == "pinned" && pipe.PinnedNodeID != "" && nid != pipe.PinnedNodeID {
				continue
			}
			maxStreams := node.MaxVideoStreams
			if maxStreams <= 0 {
				maxStreams = 8
			}
			if nodeStreams[nid] >= maxStreams {
				continue
			}

			hwOK := true
			streamVRAM := 0
			missingVRAM := 0
			var missingOps []uuid.UUID
			waitingOps := 0

			for _, opID := range pipe.RequiredOperatorVersionIDs {
				op, opOK := in.OperatorVersions[opID]
				if !opOK || !IsOperatorHardwareCompatible(node, op) {
					hwOK = false
					break
				}
				streamVRAM += op.PerStreamVRAMMB
				if nodeLoadedOps[nid][opID] {
					continue
				}
				if nodeDeployingOps[nid][opID] {
					waitingOps++
					continue
				}
				missingOps = append(missingOps, opID)
				missingVRAM += requiredReserveVRAM(op.BaseVRAMMB)
			}
			if !hwOK {
				continue
			}
			// If operators are missing, node MUST have auto_deploy_operators enabled.
			if len(missingOps) > 0 && !node.AutoDeployOperators {
				continue
			}
			if node.VRAMTotalMB > 0 && (missingVRAM+streamVRAM) > 0 {
				avail := node.VRAMFreeMB - nodeReserved[nid]
				if avail < missingVRAM+streamVRAM {
					continue
				}
			}

			candidates = append(candidates, candidate{
				nodeID:      nid,
				missingOps:  missingOps,
				waitingOps:  waitingOps,
				missingVRAM: missingVRAM,
				streamVRAM:  streamVRAM,
				sticky:      existingNode != "" && existingNode == nid,
				loadRatio:   float64(nodeStreams[nid]) / float64(maxStreams),
			})
		}

		if len(candidates) == 0 {
			planned.UnassignedReason = describeMissingReason(pipe, in.OperatorVersions, sortedNodeIDs, healthyNodes, nodeLoadedOps)
			out.Pipelines = append(out.Pipelines, planned)
			continue
		}

		// Sort candidates: fewest missing+waiting ops (100% hit first) > sticky > lowest loadRatio > nodeID.
		sort.Slice(candidates, func(i, j int) bool {
			a, b := candidates[i], candidates[j]
			missA := len(a.missingOps) + a.waitingOps
			missB := len(b.missingOps) + b.waitingOps
			if missA != missB {
				return missA < missB
			}
			if a.sticky != b.sticky {
				return a.sticky
			}
			if a.loadRatio != b.loadRatio {
				return a.loadRatio < b.loadRatio
			}
			return a.nodeID < b.nodeID
		})

		best := candidates[0]
		planned.AssignedNodeID = best.nodeID
		nodeStreams[best.nodeID]++
		if best.streamVRAM > 0 {
			nodeReserved[best.nodeID] += best.streamVRAM
		}

		if len(best.missingOps) == 0 && best.waitingOps == 0 {
			planned.TargetState = domain.PipelineStateRunning
		} else {
			planned.TargetState = domain.PipelineStateWaitingOperators
			for _, opID := range best.missingOps {
				op := in.OperatorVersions[opID]
				key := best.nodeID + ":" + opID.String()
				if _, dup := autoDeployDedup[key]; !dup {
					autoDeployDedup[key] = struct{}{}
					need := requiredReserveVRAM(op.BaseVRAMMB)
					nodeReserved[best.nodeID] += need
					nodeDeployingOps[best.nodeID][opID] = true
					out.AutoDeployRequests = append(out.AutoDeployRequests, AutoDeployRequest{
						NodeID:            best.nodeID,
						OperatorVersionID: opID,
					})
					out.DeployActions = append(out.DeployActions, DeployAction{
						NodeID:            best.nodeID,
						OperatorVersionID: opID,
						EstimatedVRAMMB:   op.BaseVRAMMB,
					})
				}
			}
		}

		out.Pipelines = append(out.Pipelines, planned)
	}

	out.ReservedVRAMByNode = nodeReserved
	return out
}

func describeMissingReason(
	pipe CameraPipelineInfo,
	ops map[uuid.UUID]OperatorVersionInfo,
	sortedNodeIDs []string,
	healthyNodes map[string]NodeInfo,
	nodeLoadedOps map[string]map[uuid.UUID]bool,
) string {
	if len(sortedNodeIDs) == 0 {
		return "no online compute nodes available"
	}
	if pipe.ScheduleMode == "pinned" && pipe.PinnedNodeID != "" {
		if _, ok := healthyNodes[pipe.PinnedNodeID]; !ok {
			return fmt.Sprintf("pinned node %s is offline or draining", pipe.PinnedNodeID)
		}
	}
	missingNames := make([]string, 0)
	for _, opID := range pipe.RequiredOperatorVersionIDs {
		loadedAnywhere := false
		for _, nid := range sortedNodeIDs {
			if nodeLoadedOps[nid][opID] {
				loadedAnywhere = true
				break
			}
		}
		if !loadedAnywhere {
			if op, ok := ops[opID]; ok {
				label := op.OperatorName
				if label == "" {
					label = op.OperatorKey
				}
				missingNames = append(missingNames, fmt.Sprintf("%s %s", label, op.Version))
			} else {
				missingNames = append(missingNames, opID.String())
			}
		}
	}
	if len(missingNames) > 0 {
		return fmt.Sprintf("missing operators [%s]: deploy to a compatible node or enable node auto_deploy_operators", strings.Join(missingNames, ", "))
	}
	return "no node meets hardware, stream capacity, or VRAM requirements"
}
