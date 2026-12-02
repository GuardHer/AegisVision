package api

import (
	"fmt"
	"log/slog"
	"math"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"aegisvision/backend/internal/domain"
	"aegisvision/backend/internal/platform/postgres"
	"aegisvision/backend/internal/platform/postgres/sqlcgen"
)

// NodesTasksHandler exposes compute node monitoring, operator deployments, compatibility checks,
// and single-camera DAG pipeline tasks.
type NodesTasksHandler struct {
	store *postgres.Store
	pub   EventPublisher
	log   *slog.Logger
}

// NewNodesTasksHandler constructs a NodesTasksHandler.
func NewNodesTasksHandler(store *postgres.Store, pub EventPublisher, log *slog.Logger) *NodesTasksHandler {
	return &NodesTasksHandler{store: store, pub: pub, log: log}
}

type updateNodeConfigRequest struct {
	Status              *string `json:"status"`
	AutoDeployOperators *bool   `json:"auto_deploy_operators"`
}

type deployNodeOperatorsRequest struct {
	OperatorVersionIDs []string `json:"operator_version_ids" binding:"required"`
}

type unloadNodeOperatorRequest struct {
	OperatorVersionID string `json:"operator_version_id" binding:"required"`
}

// ListNodes returns all registered aegis-agent compute nodes enriched with computed vram_used_mb and loaded_operator_count.
func (h *NodesTasksHandler) ListNodes(c *gin.Context) {
	ctx := c.Request.Context()
	nodes, err := h.store.Queries().ListAgentNodes(ctx)
	if err != nil {
		respondErr(c, err)
		return
	}
	deps, _ := h.store.Queries().ListAllNodeOperatorDeployments(ctx)
	loadedCount := make(map[string]int)
	for _, d := range deps {
		if d.ActualState == domain.DeployStateLoaded {
			loadedCount[d.NodeID]++
		}
	}
	type nodeSummary struct {
		sqlcgen.AgentNode
		VRAMUsedMB          int32 `json:"vram_used_mb"`
		LoadedOperatorCount int   `json:"loaded_operator_count"`
	}
	out := make([]nodeSummary, 0, len(nodes))
	for _, n := range nodes {
		used := n.VramTotalMb - n.VramFreeMb
		if used < 0 {
			used = 0
		}
		out = append(out, nodeSummary{
			AgentNode:           n,
			VRAMUsedMB:          used,
			LoadedOperatorCount: loadedCount[n.NodeID],
		})
	}
	respondOK(c, out)
}

// GetNode returns details for a specific compute node.
func (h *NodesTasksHandler) GetNode(c *gin.Context) {
	nodeID := c.Param("node_id")
	node, err := h.store.Queries().GetAgentNodeByID(c.Request.Context(), nodeID)
	if err != nil {
		respondErr(c, err)
		return
	}
	respondOK(c, node)
}

// DeleteNode removes an offline or draining compute node record.
func (h *NodesTasksHandler) DeleteNode(c *gin.Context) {
	nodeID := strings.TrimSpace(c.Param("node_id"))
	if nodeID == "" {
		respondErr(c, domain.NewInvalidArgumentError("node_id is required", nil))
		return
	}
	ctx := c.Request.Context()
	node, err := h.store.Queries().GetAgentNodeByID(ctx, nodeID)
	if err != nil {
		respondErr(c, err)
		return
	}
	if node.Status == domain.NodeStatusOnline {
		respondErr(c, domain.NewConflictError("cannot delete an online node; stop the agent or drain it first", nil))
		return
	}
	if err := h.store.Queries().DeleteAgentNode(ctx, nodeID); err != nil {
		respondErr(c, err)
		return
	}
	emitConfigEvent(ctx, h.pub, h.log, "node", "deleted", nodeID)
	recordAudit(c, h.store, h.log, "node.delete", "node", nodeID, "Deleted offline compute node "+nodeID, nil)
	respondOK(c, gin.H{"deleted": true, "node_id": nodeID})
}

// UpdateNodeConfig updates node status (online/offline/draining) and/or auto_deploy_operators switch.
func (h *NodesTasksHandler) UpdateNodeConfig(c *gin.Context) {
	nodeID := c.Param("node_id")
	var req updateNodeConfigRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid node config payload", err))
		return
	}
	var statusArg pgtype.Text
	if req.Status != nil {
		st := strings.TrimSpace(*req.Status)
		if st != domain.NodeStatusOnline && st != domain.NodeStatusOffline && st != domain.NodeStatusDraining {
			respondErr(c, domain.NewInvalidArgumentError("status must be online, offline, or draining", nil))
			return
		}
		statusArg = pgtype.Text{String: st, Valid: true}
	}
	var autoArg pgtype.Bool
	if req.AutoDeployOperators != nil {
		autoArg = pgtype.Bool{Bool: *req.AutoDeployOperators, Valid: true}
	}
	if !statusArg.Valid && !autoArg.Valid {
		respondErr(c, domain.NewInvalidArgumentError("at least one of status or auto_deploy_operators is required", nil))
		return
	}

	node, err := h.store.Queries().UpdateAgentNodeConfig(c.Request.Context(), sqlcgen.UpdateAgentNodeConfigParams{
		NodeID:              nodeID,
		Status:              statusArg,
		AutoDeployOperators: autoArg,
	})
	if err != nil {
		respondErr(c, err)
		return
	}
	emitConfigEvent(c.Request.Context(), h.pub, h.log, "node", "config_updated", nodeID)
	recordAudit(c, h.store, h.log, "node.update_config", "node", nodeID, "Updated node config", map[string]any{
		"status":                node.Status,
		"auto_deploy_operators": node.AutoDeployOperators,
	})
	respondOK(c, node)
}

// ListNodeOperators returns all operators deployed on a node enriched with active referencing cameras.
func (h *NodesTasksHandler) ListNodeOperators(c *gin.Context) {
	nodeID := c.Param("node_id")
	ctx := c.Request.Context()
	rows, err := h.store.Queries().ListNodeOperatorDeploymentsByNode(ctx, nodeID)
	if err != nil {
		respondErr(c, err)
		return
	}
	type nodeOpItem struct {
		sqlcgen.ListNodeOperatorDeploymentsByNodeRow
		UsingCameras []string `json:"using_cameras"`
	}
	out := make([]nodeOpItem, 0, len(rows))
	for _, r := range rows {
		cams, _ := h.store.Queries().ListCamerasUsingOperatorOnNode(ctx, sqlcgen.ListCamerasUsingOperatorOnNodeParams{
			AssignedNodeID:             pgtype.Text{String: nodeID, Valid: true},
			RequiredOperatorVersionIds: []uuid.UUID{r.OperatorVersionID},
		})
		names := make([]string, 0, len(cams))
		for _, cm := range cams {
			names = append(names, cm.CameraName)
		}
		out = append(out, nodeOpItem{
			ListNodeOperatorDeploymentsByNodeRow: r,
			UsingCameras:                         names,
		})
	}
	respondOK(c, out)
}

// DeployNodeOperators validates hardware & VRAM compatibility and schedules operator deployment onto a node.
func (h *NodesTasksHandler) DeployNodeOperators(c *gin.Context) {
	nodeID := c.Param("node_id")
	var req deployNodeOperatorsRequest
	if err := c.ShouldBindJSON(&req); err != nil || len(req.OperatorVersionIDs) == 0 {
		respondErr(c, domain.NewInvalidArgumentError("operator_version_ids is required", err))
		return
	}
	ctx := c.Request.Context()
	node, err := h.store.Queries().GetAgentNodeByID(ctx, nodeID)
	if err != nil {
		respondErr(c, err)
		return
	}

	verIDs := make([]uuid.UUID, 0, len(req.OperatorVersionIDs))
	totalNeedVRAM := 0
	for _, raw := range req.OperatorVersionIDs {
		id, pErr := uuid.Parse(strings.TrimSpace(raw))
		if pErr != nil {
			respondErr(c, domain.NewInvalidArgumentError("invalid operator_version_id "+raw, pErr))
			return
		}
		ver, vErr := h.store.Queries().GetOperatorVersionByID(ctx, id)
		if vErr != nil {
			respondErr(c, vErr)
			return
		}
		if ver.Arch != "any" && node.Arch != "" && ver.Arch != node.Arch {
			respondErr(c, domain.NewInvalidArgumentError(fmt.Sprintf("architecture mismatch: operator requires %s, node is %s", ver.Arch, node.Arch), nil))
			return
		}
		if ver.Accelerator != "any" && node.Accelerator != "" && ver.Accelerator != node.Accelerator {
			respondErr(c, domain.NewInvalidArgumentError(fmt.Sprintf("accelerator mismatch: operator requires %s, node is %s", ver.Accelerator, node.Accelerator), nil))
			return
		}
		if ver.BaseVramMb > 0 {
			totalNeedVRAM += int(math.Ceil(float64(ver.BaseVramMb) * 1.15))
		}
		verIDs = append(verIDs, id)
	}

	if node.VramTotalMb > 0 && totalNeedVRAM > 0 {
		avail := int(node.VramFreeMb - node.VramReservedMb)
		if avail < totalNeedVRAM {
			respondErr(c, domain.NewInvalidArgumentError(
				fmt.Sprintf("insufficient GPU VRAM on node %s: need %dMB (incl. 15%% headroom), available %dMB", nodeID, totalNeedVRAM, avail),
				nil,
			))
			return
		}
	}

	created := make([]sqlcgen.NodeOperatorDeployment, 0, len(verIDs))
	for _, vid := range verIDs {
		dep, depErr := h.store.Queries().UpsertNodeOperatorDeployment(ctx, sqlcgen.UpsertNodeOperatorDeploymentParams{
			ID:                uuid.Must(uuid.NewV7()),
			NodeID:            nodeID,
			OperatorVersionID: vid,
			DesiredState:      "loaded",
			ActualState:       domain.DeployStatePending,
			DeploySource:      "manual",
			ErrorMessage:      "",
		})
		if depErr != nil {
			respondErr(c, depErr)
			return
		}
		created = append(created, dep)
	}

	emitConfigEvent(ctx, h.pub, h.log, "node_deployment", "deploy", nodeID)
	recordAudit(c, h.store, h.log, "node.deploy_operators", "node", nodeID, fmt.Sprintf("Deployed %d operator(s) to %s", len(created), nodeID), map[string]any{"operator_version_ids": req.OperatorVersionIDs})
	respondOK(c, created)
}

// UnloadNodeOperator requests operator unloading on a node, returning 409 Conflict if still referenced by cameras.
func (h *NodesTasksHandler) UnloadNodeOperator(c *gin.Context) {
	nodeID := c.Param("node_id")
	var req unloadNodeOperatorRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondErr(c, domain.NewInvalidArgumentError("operator_version_id is required", err))
		return
	}
	verID, err := uuid.Parse(strings.TrimSpace(req.OperatorVersionID))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid operator_version_id", err))
		return
	}

	ctx := c.Request.Context()
	dep, err := h.store.Queries().GetNodeOperatorDeployment(ctx, sqlcgen.GetNodeOperatorDeploymentParams{
		NodeID:            nodeID,
		OperatorVersionID: verID,
	})
	if err != nil {
		respondErr(c, err)
		return
	}
	cams, _ := h.store.Queries().ListCamerasUsingOperatorOnNode(ctx, sqlcgen.ListCamerasUsingOperatorOnNodeParams{
		AssignedNodeID:             pgtype.Text{String: nodeID, Valid: true},
		RequiredOperatorVersionIds: []uuid.UUID{verID},
	})
	if dep.RefCount > 0 || len(cams) > 0 {
		names := make([]string, 0, len(cams))
		for _, cm := range cams {
			names = append(names, cm.CameraName)
		}
		respondErr(c, domain.NewConflictError(
			fmt.Sprintf("operator is still referenced by active camera pipelines: [%s]", strings.Join(names, ", ")),
			nil,
		))
		return
	}

	node, nodeErr := h.store.Queries().GetAgentNodeByID(ctx, nodeID)
	nodeReady := nodeErr == nil && node.Status == domain.NodeStatusOnline && node.RuntimeStatus == "ready"
	notActivelyLoaded := dep.ActualState == domain.DeployStatePending ||
		dep.ActualState == domain.DeployStateDownloading ||
		dep.ActualState == domain.DeployStateFailed ||
		dep.ActualState == domain.DeployStateUnloaded

	if !nodeReady || notActivelyLoaded {
		if delErr := h.store.Queries().DeleteNodeOperatorDeployment(ctx, sqlcgen.DeleteNodeOperatorDeploymentParams{
			NodeID:            nodeID,
			OperatorVersionID: verID,
		}); delErr != nil {
			respondErr(c, delErr)
			return
		}
		emitConfigEvent(ctx, h.pub, h.log, "node_deployment", "unload", nodeID)
		recordAudit(c, h.store, h.log, "node.unload_operator", "node", nodeID, "Removed non-active operator deployment "+verID.String(), nil)
		respondOK(c, gin.H{"unloaded": true, "removed": true, "node_id": nodeID, "operator_version_id": verID})
		return
	}

	updated, err := h.store.Queries().RequestNodeOperatorUnload(ctx, sqlcgen.RequestNodeOperatorUnloadParams{
		NodeID:            nodeID,
		OperatorVersionID: verID,
	})
	if err != nil {
		respondErr(c, err)
		return
	}
	emitConfigEvent(ctx, h.pub, h.log, "node_deployment", "unload", nodeID)
	recordAudit(c, h.store, h.log, "node.unload_operator", "node", nodeID, "Requested unload of operator "+verID.String(), nil)
	respondOK(c, updated)
}

// CheckNodesCompatibility evaluates every node's hardware, VRAM, and missing-operator status for a set of operator_version_ids.
func (h *NodesTasksHandler) CheckNodesCompatibility(c *gin.Context) {
	rawIDs := strings.TrimSpace(c.Query("operator_version_ids"))
	verIDs := make([]uuid.UUID, 0)
	if rawIDs != "" {
		for _, part := range strings.Split(rawIDs, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			id, err := uuid.Parse(part)
			if err != nil {
				respondErr(c, domain.NewInvalidArgumentError("invalid operator_version_id "+part, err))
				return
			}
			verIDs = append(verIDs, id)
		}
	}

	ctx := c.Request.Context()
	nodes, err := h.store.Queries().ListAgentNodes(ctx)
	if err != nil {
		respondErr(c, err)
		return
	}
	vers := make([]sqlcgen.OperatorVersion, 0, len(verIDs))
	for _, id := range verIDs {
		v, vErr := h.store.Queries().GetOperatorVersionByID(ctx, id)
		if vErr != nil {
			respondErr(c, vErr)
			return
		}
		vers = append(vers, v)
	}
	deps, _ := h.store.Queries().ListAllNodeOperatorDeployments(ctx)
	loadedMap := make(map[string]map[uuid.UUID]bool)
	for _, d := range deps {
		if d.ActualState == domain.DeployStateLoaded {
			if loadedMap[d.NodeID] == nil {
				loadedMap[d.NodeID] = make(map[uuid.UUID]bool)
			}
			loadedMap[d.NodeID][d.OperatorVersionID] = true
		}
	}

	type nodeCompat struct {
		NodeID              string      `json:"node_id"`
		Hostname            string      `json:"hostname"`
		Status              string      `json:"status"`
		Arch                string      `json:"arch"`
		Accelerator         string      `json:"accelerator"`
		GPUModel            string      `json:"gpu_model"`
		VRAMTotalMB         int32       `json:"vram_total_mb"`
		VRAMUsedMB          int32       `json:"vram_used_mb"`
		VRAMFreeMB          int32       `json:"vram_free_mb"`
		VRAMReservedMB      int32       `json:"vram_reserved_mb"`
		AutoDeployOperators bool        `json:"auto_deploy_operators"`
		Compatible          bool        `json:"compatible"`
		EstimatedAddVRAMMB  int         `json:"estimated_add_vram_mb"`
		LoadedVersionIDs    []uuid.UUID `json:"loaded_version_ids"`
		MissingOperatorIDs  []uuid.UUID `json:"missing_operator_ids"`
		Reason              string      `json:"reason"`
	}

	out := make([]nodeCompat, 0, len(nodes))
	for _, n := range nodes {
		usedVRAM := n.VramTotalMb - n.VramFreeMb
		if usedVRAM < 0 {
			usedVRAM = 0
		}
		item := nodeCompat{
			NodeID:              n.NodeID,
			Hostname:            n.Hostname,
			Status:              n.Status,
			Arch:                n.Arch,
			Accelerator:         n.Accelerator,
			GPUModel:            n.GpuModel,
			VRAMTotalMB:         n.VramTotalMb,
			VRAMUsedMB:          usedVRAM,
			VRAMFreeMB:          n.VramFreeMb,
			VRAMReservedMB:      n.VramReservedMb,
			AutoDeployOperators: n.AutoDeployOperators,
			Compatible:          true,
			LoadedVersionIDs:    []uuid.UUID{},
			MissingOperatorIDs:  []uuid.UUID{},
		}
		if n.Status != domain.NodeStatusOnline {
			item.Compatible = false
			item.Reason = "node is " + n.Status
		}
		needVRAM := 0
		for _, v := range vers {
			if v.Arch != "any" && n.Arch != "" && v.Arch != n.Arch {
				item.Compatible = false
				item.Reason = fmt.Sprintf("arch mismatch (%s vs %s)", v.Arch, n.Arch)
				break
			}
			if v.Accelerator != "any" && n.Accelerator != "" && v.Accelerator != n.Accelerator {
				item.Compatible = false
				item.Reason = fmt.Sprintf("accelerator mismatch (%s vs %s)", v.Accelerator, n.Accelerator)
				break
			}
			if loadedMap[n.NodeID][v.ID] {
				item.LoadedVersionIDs = append(item.LoadedVersionIDs, v.ID)
			} else {
				item.MissingOperatorIDs = append(item.MissingOperatorIDs, v.ID)
				if v.BaseVramMb > 0 {
					needVRAM += int(math.Ceil(float64(v.BaseVramMb) * 1.15))
				}
			}
		}
		item.EstimatedAddVRAMMB = needVRAM
		if item.Compatible && n.VramTotalMb > 0 && needVRAM > 0 {
			avail := int(n.VramFreeMb - n.VramReservedMb)
			if avail < needVRAM {
				item.Compatible = false
				item.Reason = fmt.Sprintf("insufficient VRAM: need %dMB, available %dMB", needVRAM, avail)
			}
		}
		out = append(out, item)
	}
	respondOK(c, out)
}

// ListTasks returns all single-camera DAG pipeline tasks.
func (h *NodesTasksHandler) ListTasks(c *gin.Context) {
	tasks, err := h.store.Queries().ListCameraPipelineTasks(c.Request.Context())
	if err != nil {
		respondErr(c, err)
		return
	}
	respondOK(c, tasks)
}

// RescheduleTask clears the current assignment and signals aegis-scheduler to re-evaluate placement.
func (h *NodesTasksHandler) RescheduleTask(c *gin.Context) {
	taskID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		respondErr(c, domain.NewInvalidArgumentError("invalid task id", err))
		return
	}
	if _, err := h.store.Queries().ResetCameraPipelineTaskForReschedule(c.Request.Context(), taskID); err != nil {
		respondErr(c, err)
		return
	}
	emitConfigEvent(c.Request.Context(), h.pub, h.log, "task", "reschedule", taskID.String())
	recordAudit(c, h.store, h.log, "task.reschedule", "node", taskID.String(), "Requested camera pipeline reschedule", nil)
	respondOK(c, gin.H{"reschedule_requested": true, "task_id": taskID})
}
