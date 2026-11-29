package dagcompiler

import (
	"testing"

	"github.com/google/uuid"

	"aegisvision/backend/internal/domain"
)

func floatPtr(v float64) *float64 { return &v }

func TestCompileStandardPipeline_MergesSharedBasePersonDet(t *testing.T) {
	personVerID := uuid.Must(uuid.NewV7())
	helmetVerID := uuid.Must(uuid.NewV7())
	smokingVerID := uuid.Must(uuid.NewV7())
	tplHelmetID := uuid.Must(uuid.NewV7())
	tplSmokingID := uuid.Must(uuid.NewV7())
	roiA := uuid.Must(uuid.NewV7())
	roiB := uuid.Must(uuid.NewV7())

	catalog := map[string]OperatorVersionMeta{
		"person_det": {
			VersionID:   personVerID,
			OperatorKey: "person_det",
			Role:        domain.OperatorRoleBaseAI,
			IOSpec: domain.IOSpec{
				Inputs:  []domain.PortSpec{{Name: "frame", Type: "image", Required: true}},
				Outputs: []domain.PortSpec{{Name: "detections", Type: "detections", Labels: []string{"person"}}},
			},
			ParamsSchema: []domain.ParamSpec{
				{Key: "conf_threshold", Label: "Conf", Type: "number", Default: 0.45, Min: floatPtr(0.1), Max: floatPtr(0.95), MergeStrategy: "min"},
				{Key: "target_fps", Label: "FPS", Type: "integer", Default: 5, Min: floatPtr(1), Max: floatPtr(25), MergeStrategy: "max"},
				{Key: "enable_tracker", Label: "Track", Type: "boolean", Default: false, MergeStrategy: "or"},
			},
		},
		"helmet_cls": {
			VersionID:   helmetVerID,
			OperatorKey: "helmet_cls",
			Role:        domain.OperatorRoleTaskAI,
			DependsOn:   []domain.DependencySpec{{OperatorKey: "person_det", FromPort: "detections", ToPort: "persons", FilterLabels: []string{"person"}}},
			IOSpec: domain.IOSpec{
				Inputs:  []domain.PortSpec{{Name: "frame", Type: "image", Required: true}, {Name: "persons", Type: "detections", Required: true}},
				Outputs: []domain.PortSpec{{Name: "detections", Type: "detections", Labels: []string{"helmet", "no_helmet"}}},
			},
			ParamsSchema: []domain.ParamSpec{
				{Key: "conf_threshold", Label: "Conf", Type: "number", Default: 0.55},
				{Key: "head_crop_ratio", Label: "Head", Type: "number", Default: 0.35},
			},
		},
		"smoking_cls": {
			VersionID:   smokingVerID,
			OperatorKey: "smoking_cls",
			Role:        domain.OperatorRoleTaskAI,
			DependsOn:   []domain.DependencySpec{{OperatorKey: "person_det", FromPort: "detections", ToPort: "persons", FilterLabels: []string{"person"}}},
			IOSpec: domain.IOSpec{
				Inputs:  []domain.PortSpec{{Name: "frame", Type: "image", Required: true}, {Name: "persons", Type: "detections", Required: true}},
				Outputs: []domain.PortSpec{{Name: "detections", Type: "detections", Labels: []string{"smoking"}}},
			},
			ParamsSchema: []domain.ParamSpec{
				{Key: "conf_threshold", Label: "Conf", Type: "number", Default: 0.60},
				{Key: "upper_body_ratio", Label: "Upper", Type: "number", Default: 0.55},
			},
		},
	}

	templates := map[uuid.UUID]BehaviorTemplateSpec{
		tplHelmetID: {
			ID:          tplHelmetID,
			TemplateKey: "no_helmet_check",
			Blueprint: BlueprintSpec{
				Nodes: []BlueprintNode{
					{Alias: "person", OperatorKey: "person_det"},
					{Alias: "helmet", OperatorKey: "helmet_cls", EmitOutput: true},
				},
				Edges: []BlueprintEdge{
					{From: "person", FromPort: "detections", To: "helmet", ToPort: "persons", FilterLabels: []string{"person"}},
				},
			},
		},
		tplSmokingID: {
			ID:          tplSmokingID,
			TemplateKey: "smoking_check",
			Blueprint: BlueprintSpec{
				Nodes: []BlueprintNode{
					{Alias: "person", OperatorKey: "person_det"},
					{Alias: "smoking", OperatorKey: "smoking_cls", EmitOutput: true},
				},
				Edges: []BlueprintEdge{
					{From: "person", FromPort: "detections", To: "smoking", ToPort: "persons", FilterLabels: []string{"person"}},
				},
			},
		},
	}

	rule1 := uuid.Must(uuid.NewV7())
	rule2 := uuid.Must(uuid.NewV7())

	res, err := CompileStandardPipeline(StandardCompileInput{
		Rules: []RuleBindingInput{
			{
				RuleID:             rule1,
				ROIID:              roiA,
				BehaviorTemplateID: tplHelmetID,
				MinConfidence:      0.5,
				NodeParamsOverride: map[string]any{"conf_threshold": 0.5, "target_fps": 5, "head_crop_ratio": 0.40, "enable_tracker": true},
			},
			{
				RuleID:             rule2,
				ROIID:              roiB,
				BehaviorTemplateID: tplSmokingID,
				MinConfidence:      0.3,
				NodeParamsOverride: map[string]any{"conf_threshold": 0.3, "target_fps": 2, "upper_body_ratio": 0.60},
			},
		},
		Templates:         templates,
		ActiveOpsByKey:    catalog,
		DefaultTargetFPS:  5,
	})
	if err != nil {
		t.Fatalf("CompileStandardPipeline failed: %v", err)
	}

	// Shared person_det must be deduplicated into 1 node (total 3 nodes, not 4!).
	if len(res.DAG.Nodes) != 3 {
		t.Fatalf("expected 3 deduplicated nodes (1 shared person_det + helmet + smoking), got %d: %+v", len(res.DAG.Nodes), res.DAG.Nodes)
	}
	if res.DedupSavedCount != 1 {
		t.Fatalf("expected DedupSavedCount=1, got %d", res.DedupSavedCount)
	}
	if res.DAG.TargetFPS != 5 {
		t.Fatalf("expected merged TargetFPS=5, got %d", res.DAG.TargetFPS)
	}

	var personNode, helmetNode, smokingNode *DAGNode
	for i := range res.DAG.Nodes {
		n := &res.DAG.Nodes[i]
		switch n.OperatorVersionID {
		case personVerID:
			personNode = n
		case helmetVerID:
			helmetNode = n
		case smokingVerID:
			smokingNode = n
		}
	}
	if personNode == nil || helmetNode == nil || smokingNode == nil {
		t.Fatalf("missing expected nodes in compiled DAG: %+v", res.DAG.Nodes)
	}
	if got := personNode.Params["conf_threshold"]; got != 0.3 {
		t.Fatalf("expected shared person_det conf_threshold=min(0.5,0.3)=0.3, got %v", got)
	}
	if got := personNode.Params["enable_tracker"]; got != true {
		t.Fatalf("expected shared person_det enable_tracker=true (or), got %v", got)
	}
	if helmetNode.MinConfidence != 0.5 || smokingNode.MinConfidence != 0.3 {
		t.Fatalf("unexpected branch confidences: helmet=%v smoking=%v", helmetNode.MinConfidence, smokingNode.MinConfidence)
	}
	if smokingNode.MaxFPS != 2 {
		t.Fatalf("expected slow branch smoking max_fps=2, got %d", smokingNode.MaxFPS)
	}
	if res.RuleOutputNodeID[rule1] != helmetNode.NodeID || res.RuleOutputNodeID[rule2] != smokingNode.NodeID {
		t.Fatalf("rule output node bindings mismatch: %+v", res.RuleOutputNodeID)
	}
}

func TestValidateDAGSpec_RejectsCycleAndPortTypeMismatch(t *testing.T) {
	v1 := uuid.Must(uuid.NewV7())
	v2 := uuid.Must(uuid.NewV7())
	byID := map[uuid.UUID]OperatorVersionMeta{
		v1: {
			VersionID: v1,
			IOSpec: domain.IOSpec{
				Inputs:  []domain.PortSpec{{Name: "in_det", Type: "detections"}},
				Outputs: []domain.PortSpec{{Name: "detections", Type: "detections"}},
			},
		},
		v2: {
			VersionID: v2,
			IOSpec: domain.IOSpec{
				Inputs:  []domain.PortSpec{{Name: "in_img", Type: "image"}, {Name: "in_det", Type: "detections"}},
				Outputs: []domain.PortSpec{{Name: "detections", Type: "detections"}},
			},
		},
	}

	// Cycle: n1 -> n2 -> n1
	err := ValidateDAGSpec(DAGSpec{
		TargetFPS: 5,
		Nodes: []DAGNode{
			{NodeID: "n1", OperatorVersionID: v1},
			{NodeID: "n2", OperatorVersionID: v2},
		},
		Edges: []DAGEdge{
			{FromNodeID: "n1", FromPort: "detections", ToNodeID: "n2", ToPort: "in_det"},
			{FromNodeID: "n2", FromPort: "detections", ToNodeID: "n1", ToPort: "in_det"},
		},
	}, byID)
	if err == nil {
		t.Fatal("expected cycle error, got nil")
	}

	// Port type mismatch: detections -> image
	err = ValidateDAGSpec(DAGSpec{
		TargetFPS: 5,
		Nodes: []DAGNode{
			{NodeID: "n1", OperatorVersionID: v1},
			{NodeID: "n2", OperatorVersionID: v2},
		},
		Edges: []DAGEdge{
			{FromNodeID: "n1", FromPort: "detections", ToNodeID: "n2", ToPort: "in_img"},
		},
	}, byID)
	if err == nil {
		t.Fatal("expected port type mismatch error, got nil")
	}
}


func TestCompileStandardPipelineSharesStandaloneBaseAIWithMultiNodeBranch(t *testing.T) {
	vPerson := uuid.New()
	vHelmet := uuid.New()
	tplCount := uuid.New()
	tplHelmet := uuid.New()
	r1 := uuid.New()
	r2 := uuid.New()

	res, err := CompileStandardPipeline(StandardCompileInput{
		Rules: []RuleBindingInput{
			{RuleID: r1, BehaviorTemplateID: tplCount, MinConfidence: 0.4},
			{RuleID: r2, BehaviorTemplateID: tplHelmet, MinConfidence: 0.55},
		},
		Templates: map[uuid.UUID]BehaviorTemplateSpec{
			tplCount: {
				ID: tplCount,
				Blueprint: BlueprintSpec{
					Nodes: []BlueprintNode{{Alias: "p", OperatorKey: "person_det", EmitOutput: true}},
				},
			},
			tplHelmet: {
				ID: tplHelmet,
				Blueprint: BlueprintSpec{
					Nodes: []BlueprintNode{
						{Alias: "p", OperatorKey: "person_det", EmitOutput: false},
						{Alias: "h", OperatorKey: "helmet_cls", EmitOutput: true},
					},
					Edges: []BlueprintEdge{{From: "p", FromPort: "persons", To: "h", ToPort: "persons"}},
				},
			},
		},
		ActiveOpsByKey: map[string]OperatorVersionMeta{
			"person_det": {VersionID: vPerson, OperatorKey: "person_det", Role: domain.OperatorRoleBaseAI},
			"helmet_cls": {VersionID: vHelmet, OperatorKey: "helmet_cls", Role: domain.OperatorRoleTaskAI},
		},
	})
	if err != nil {
		t.Fatalf("CompileStandardPipeline: %v", err)
	}
	if len(res.DAG.Nodes) != 2 {
		t.Fatalf("expected 2 deduplicated nodes (shared person_det + helmet_cls), got %d", len(res.DAG.Nodes))
	}
	var sharedPerson *DAGNode
	for i := range res.DAG.Nodes {
		if res.DAG.Nodes[i].OperatorKey == "person_det" {
			sharedPerson = &res.DAG.Nodes[i]
		}
	}
	if sharedPerson == nil || !sharedPerson.EmitOutput || !sharedPerson.Shared {
		t.Fatalf("expected shared person_det node with EmitOutput=true, got %+v", sharedPerson)
	}
}
