package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"aegisvision/backend/internal/dagcompiler"
	"aegisvision/backend/internal/platform/postgres/sqlcgen"
)

func TestCheckCameraUpgradeCompatibilityAndParamDiff(t *testing.T) {
	oldVerID := uuid.Must(uuid.NewV7())
	newVerID := uuid.Must(uuid.NewV7())

	oldVer := sqlcgen.OperatorVersion{
		ID:      oldVerID,
		Version: "v1.0.0",
		ManifestJson: json.RawMessage(`{
			"io_spec": {
				"inputs": [
					{"name": "frame", "type": "image", "required": true},
					{"name": "persons", "type": "detections", "required": true}
				],
				"outputs": [
					{"name": "detections", "type": "detections", "labels": ["helmet", "no_helmet"]}
				]
			}
		}`),
		ParamsSchema: json.RawMessage(`[{"key":"conf_threshold","type":"number","default":0.55}]`),
	}

	dag := dagcompiler.DAGSpec{
		Nodes: []dagcompiler.DAGNode{
			{NodeID: "n_person", OperatorVersionID: uuid.Must(uuid.NewV7())},
			{NodeID: "n_helmet", OperatorVersionID: oldVerID, EmitOutput: true},
		},
		Edges: []dagcompiler.DAGEdge{
			{FromNodeID: "n_person", FromPort: "detections", ToNodeID: "n_helmet", ToPort: "persons"},
		},
	}

	rules := []sqlcgen.CameraRule{
		{
			ID:                uuid.Must(uuid.NewV7()),
			Name:              "未佩戴安全帽检测",
			PipelineNodeID:    "n_helmet",
			OperatorVersionID: uuid.NullUUID{UUID: oldVerID, Valid: true},
			Params:            json.RawMessage(`{"labels":["no_helmet"]}`),
			Enabled:           true,
		},
	}

	// Case 1: Backward-compatible upgrade with an added optional param.
	compatVer := sqlcgen.OperatorVersion{
		ID:           newVerID,
		Version:      "v1.0.1",
		ManifestJson: oldVer.ManifestJson,
		ParamsSchema: json.RawMessage(`[
			{"key":"conf_threshold","type":"number","default":0.55},
			{"key":"head_crop_ratio","type":"number","default":0.35}
		]`),
	}
	if issues := checkCameraUpgradeCompatibility(oldVer, compatVer, dag, rules); len(issues) != 0 {
		t.Fatalf("expected compatible upgrade, got issues: %v", issues)
	}
	added, removed := computeParamDiff([]sqlcgen.OperatorVersion{oldVer}, compatVer)
	if len(added) != 1 || added[0].Key != "head_crop_ratio" || len(removed) != 0 {
		t.Fatalf("unexpected param diff: added=%+v removed=%+v", added, removed)
	}

	// Case 2: Breaking upgrade adding a new required input port + renaming output label.
	breakingVer := sqlcgen.OperatorVersion{
		ID:      uuid.Must(uuid.NewV7()),
		Version: "v2.0.0",
		ManifestJson: json.RawMessage(`{
			"io_spec": {
				"inputs": [
					{"name": "frame", "type": "image", "required": true},
					{"name": "persons", "type": "detections", "required": true},
					{"name": "vehicles", "type": "detections", "required": true}
				],
				"outputs": [
					{"name": "detections", "type": "detections", "labels": ["hardhat", "without_hardhat"]}
				]
			}
		}`),
	}
	issues := checkCameraUpgradeCompatibility(oldVer, breakingVer, dag, rules)
	if len(issues) < 2 {
		t.Fatalf("expected >= 2 breaking issues (port + label), got %v", issues)
	}
	joined := strings.Join(issues, " | ")
	if !strings.Contains(joined, "vehicles") || !strings.Contains(joined, "no_helmet") {
		t.Fatalf("expected issues to mention vehicles and no_helmet, got %s", joined)
	}
}
