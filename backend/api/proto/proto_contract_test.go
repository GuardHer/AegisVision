package proto_test

import (
	"bytes"
	"testing"

	"google.golang.org/protobuf/proto"

	agentv1 "aegisvision/backend/gen/go/agent/v1"
	runtimev1 "aegisvision/backend/gen/go/runtime/v1"
)

func TestAgentAndRuntimeProtoRoundTrip(t *testing.T) {
	// 1. Verify PlatformDownstream UpsertPipelineCommand round-trip.
	down := &agentv1.PlatformDownstream{
		Payload: &agentv1.PlatformDownstream_UpsertPipeline{
			UpsertPipeline: &agentv1.UpsertPipelineCommand{
				CommandId:       "cmd-001",
				TaskId:          "task-001",
				CameraId:        "cam-001",
				StreamUrl:       "rtsp://mediamtx:8554/cam_001?token=short-lived",
				StreamProtocol:  "rtsp",
				ConfigVersion:   2,
				LeaseId:         "lease-001",
				LeaseTtlSeconds: 30,
				Dag: &agentv1.PipelineDAGSpec{
					TargetFps: 5,
					Nodes: []*agentv1.DAGNodeSpec{
						{
							NodeId:            "n_person",
							OperatorVersionId: "ver-person-1",
							ParamsJson:        `{"conf_threshold":0.45}`,
						},
					},
				},
			},
		},
	}

	rawDown, err := proto.Marshal(down)
	if err != nil {
		t.Fatalf("marshal PlatformDownstream: %v", err)
	}
	var gotDown agentv1.PlatformDownstream
	if err := proto.Unmarshal(rawDown, &gotDown); err != nil {
		t.Fatalf("unmarshal PlatformDownstream: %v", err)
	}
	upsert := gotDown.GetUpsertPipeline()
	if upsert == nil {
		t.Fatal("expected UpsertPipeline payload, got nil")
	}
	if upsert.GetStreamUrl() != "rtsp://mediamtx:8554/cam_001?token=short-lived" ||
		upsert.GetStreamProtocol() != "rtsp" ||
		upsert.GetLeaseId() != "lease-001" ||
		upsert.GetLeaseTtlSeconds() != 30 ||
		len(upsert.GetDag().GetNodes()) != 1 {
		t.Fatalf("unexpected UpsertPipelineCommand after round-trip: %+v", upsert)
	}

	// 2. Verify BufferedEvent preserves event_id, pipeline_node_id, operator_version_id, and snapshot_jpeg bytes losslessly.
	jpegBytes := []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0xFF, 0xD9}
	evt := &agentv1.BufferedEvent{
		EventId:    "evt-uuid-1234",
		CachedAtMs: 1795700000123,
		Frame: &agentv1.DetectionFrame{
			TaskId:      "task-001",
			CameraId:    "cam-001",
			TimestampMs: 1795700000100,
			FrameWidth:  1920,
			FrameHeight: 1080,
			IsHeartbeat: false,
			Detections: []*agentv1.Detection{
				{
					Bbox:              []float32{0.1, 0.2, 0.3, 0.8},
					Label:             "no_helmet",
					Confidence:        0.93,
					TrackId:           "trk-7",
					IsAbnormal:        true,
					Attributes:        map[string]string{"color": "red"},
					PipelineNodeId:    "n_helmet",
					OperatorVersionId: "ver-helmet-1",
				},
			},
			SnapshotJpeg: jpegBytes,
		},
	}

	rawEvt, err := proto.Marshal(evt)
	if err != nil {
		t.Fatalf("marshal BufferedEvent: %v", err)
	}
	var gotEvt agentv1.BufferedEvent
	if err := proto.Unmarshal(rawEvt, &gotEvt); err != nil {
		t.Fatalf("unmarshal BufferedEvent: %v", err)
	}
	if gotEvt.GetEventId() != "evt-uuid-1234" {
		t.Errorf("EventId = %q, want evt-uuid-1234", gotEvt.GetEventId())
	}
	if !bytes.Equal(gotEvt.GetFrame().GetSnapshotJpeg(), jpegBytes) {
		t.Errorf("SnapshotJpeg corrupted during round-trip")
	}
	if gotEvt.GetFrame().GetDetections()[0].GetPipelineNodeId() != "n_helmet" {
		t.Errorf("PipelineNodeId mismatch")
	}

	// 3. Verify Runtime UpsertPipelineRequest & PipelineFrameResult round-trip.
	rtReq := &runtimev1.UpsertPipelineRequest{
		TaskId:          "task-001",
		CameraId:        "cam-001",
		StreamUrl:       "rtsp://mediamtx:8554/cam_001?token=short-lived",
		StreamProtocol:  "rtsp",
		LeaseId:         "lease-001",
		LeaseTtlSeconds: 30,
		ConfigVersion:   1,
		Dag: &runtimev1.RuntimePipelineDAG{
			TargetFps: 5,
			Nodes: []*runtimev1.RuntimeDAGNode{
				{NodeId: "n_person", OperatorVersionId: "ver-person-1"},
			},
		},
	}
	rawRT, err := proto.Marshal(rtReq)
	if err != nil {
		t.Fatalf("marshal UpsertPipelineRequest: %v", err)
	}
	var gotRT runtimev1.UpsertPipelineRequest
	if err := proto.Unmarshal(rawRT, &gotRT); err != nil {
		t.Fatalf("unmarshal UpsertPipelineRequest: %v", err)
	}
	if gotRT.GetLeaseId() != "lease-001" || gotRT.GetLeaseTtlSeconds() != 30 {
		t.Fatalf("unexpected UpsertPipelineRequest after round-trip: %+v", &gotRT)
	}

	rtRes := &runtimev1.PipelineFrameResult{
		TaskId:      "task-001",
		CameraId:    "cam-001",
		TimestampMs: 1795700000500,
		IsHeartbeat: true,
	}
	rawRes, err := proto.Marshal(rtRes)
	if err != nil {
		t.Fatalf("marshal PipelineFrameResult: %v", err)
	}
	var gotRes runtimev1.PipelineFrameResult
	if err := proto.Unmarshal(rawRes, &gotRes); err != nil {
		t.Fatalf("unmarshal PipelineFrameResult: %v", err)
	}
	if !gotRes.GetIsHeartbeat() || gotRes.GetTaskId() != "task-001" {
		t.Fatalf("unexpected PipelineFrameResult after round-trip: %+v", &gotRes)
	}
}
