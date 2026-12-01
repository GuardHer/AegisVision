-- +goose Up
-- +goose StatementBegin

ALTER TABLE alarms
    ALTER COLUMN camera_id DROP NOT NULL;

ALTER TABLE alarms
    DROP CONSTRAINT IF EXISTS alarms_camera_id_fkey,
    ADD CONSTRAINT alarms_camera_id_fkey
        FOREIGN KEY (camera_id) REFERENCES cameras(id) ON DELETE SET NULL;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin

ALTER TABLE alarms
    DROP CONSTRAINT IF EXISTS alarms_camera_id_fkey,
    ADD CONSTRAINT alarms_camera_id_fkey
        FOREIGN KEY (camera_id) REFERENCES cameras(id);

-- +goose StatementEnd
