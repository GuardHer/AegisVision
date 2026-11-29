package postgres_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"aegisvision/backend/internal/platform/postgres"
	"aegisvision/backend/internal/platform/postgres/sqlcgen"
)

func testPostgresDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("AEGIS_TEST_POSTGRES_DSN")
	if dsn == "" {
		dsn = os.Getenv("AEGIS_POSTGRES_DSN")
	}
	if dsn == "" {
		t.Skip("AEGIS_TEST_POSTGRES_DSN / AEGIS_POSTGRES_DSN not set; skipping postgres test")
	}
	return dsn
}

func TestActiveCameraPipelineTaskUniqueness(t *testing.T) {
	dsn := testPostgresDSN(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := postgres.RunMigrations(ctx, dsn); err != nil {
		t.Fatalf("RunMigrations() failed: %v", err)
	}

	store, err := postgres.New(ctx, dsn)
	if err != nil {
		t.Fatalf("postgres.New() failed: %v", err)
	}
	defer store.Close()

	camID := uuid.Must(uuid.NewV7())
	task1ID := uuid.Must(uuid.NewV7())
	task2ID := uuid.Must(uuid.NewV7())
	task3ID := uuid.Must(uuid.NewV7())

	t.Cleanup(func() {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanCancel()
		_, _ = store.Pool().Exec(cleanCtx, "DELETE FROM camera_pipeline_tasks WHERE id IN ($1, $2, $3)", task1ID, task2ID, task3ID)
		_, _ = store.Pool().Exec(cleanCtx, "DELETE FROM cameras WHERE id = $1", camID)
	})

	q := store.Queries()

	if _, err := q.CreateCamera(ctx, sqlcgen.CreateCameraParams{
		ID:           camID,
		Name:         "Test Camera",
		Location:     "Workshop A",
		RtspUrl:      "rtsp://127.0.0.1:8554/test",
		SubStreamUrl: "",
		StreamPath:   "cam_" + camID.String()[24:],
		CodecHint:    "h264",
		Status:       "offline",
		Enabled:      true,
	}); err != nil {
		t.Fatalf("CreateCamera() failed: %v", err)
	}

	// 1. Insert first running pipeline task: MUST succeed.
	if _, err := q.CreateCameraPipelineTask(ctx, sqlcgen.CreateCameraPipelineTaskParams{
		ID:            task1ID,
		CameraID:      camID,
		DesiredState:  "running",
		ActualState:   "pending",
		ConfigVersion: 1,
	}); err != nil {
		t.Fatalf("CreateCameraPipelineTask(running #1) failed: %v", err)
	}

	// 2. Insert duplicate running pipeline task for same camera_id: MUST fail with unique violation (23505).
	_, err = q.CreateCameraPipelineTask(ctx, sqlcgen.CreateCameraPipelineTaskParams{
		ID:            task2ID,
		CameraID:      camID,
		DesiredState:  "running",
		ActualState:   "pending",
		ConfigVersion: 1,
	})
	if err == nil {
		t.Fatal("expected unique violation for duplicate running camera_pipeline_task, got nil")
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("expected PostgreSQL unique violation (23505), got: %v", err)
	}

	// 3. Insert stopped task for same camera_id: MUST succeed.
	if _, err := q.CreateCameraPipelineTask(ctx, sqlcgen.CreateCameraPipelineTaskParams{
		ID:            task3ID,
		CameraID:      camID,
		DesiredState:  "stopped",
		ActualState:   "stopped",
		ConfigVersion: 1,
	}); err != nil {
		t.Fatalf("CreateCameraPipelineTask(stopped) should succeed alongside running task, got: %v", err)
	}
}

func TestStoreWithTxRollbackAndCommit(t *testing.T) {
	dsn := testPostgresDSN(t)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if err := postgres.RunMigrations(ctx, dsn); err != nil {
		t.Fatalf("RunMigrations() failed: %v", err)
	}

	store, err := postgres.New(ctx, dsn)
	if err != nil {
		t.Fatalf("postgres.New() failed: %v", err)
	}
	defer store.Close()

	rolledBackID := uuid.Must(uuid.NewV7())
	sentinelErr := errors.New("force rollback")
	err = store.WithTx(ctx, func(q *sqlcgen.Queries) error {
		if _, err := q.CreateOperator(ctx, sqlcgen.CreateOperatorParams{
			ID:              rolledBackID,
			OperatorKey:     "tx_rb_" + rolledBackID.String()[24:],
			Name:            "Rollback Operator",
			Role:            "base_ai",
			Category:        "safety",
			Description:     "",
			SupportedLabels: []byte(`[]`),
			IoSpec:          []byte(`{"inputs":[],"outputs":[]}`),
			DependsOn:       []byte(`[]`),
		}); err != nil {
			return err
		}
		return sentinelErr
	})
	if !errors.Is(err, sentinelErr) {
		t.Fatalf("WithTx() err = %v, want sentinelErr", err)
	}

	if _, err := store.Queries().GetOperatorByID(ctx, rolledBackID); err == nil {
		t.Fatal("expected rolled-back operator not to exist, but GetOperatorByID succeeded")
	}
}
