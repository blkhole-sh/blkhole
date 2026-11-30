-- +goose Up
CREATE INDEX idx_device_hash ON device(hash);
DELETE FROM query_log WHERE NOT EXISTS (SELECT 1 FROM device WHERE hash = query_log.device_hash);

-- User deletions cascade to device; remove its history in the same transaction.
-- +goose StatementBegin
CREATE TRIGGER delete_device_query_logs AFTER DELETE ON device
WHEN NOT EXISTS (SELECT 1 FROM device WHERE hash = OLD.hash)
BEGIN
    DELETE FROM query_log WHERE device_hash = OLD.hash;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER delete_device_query_logs;
DROP INDEX idx_device_hash;
