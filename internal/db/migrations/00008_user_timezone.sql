-- +goose Up
ALTER TABLE user ADD COLUMN timezone TEXT NOT NULL DEFAULT 'UTC';

-- +goose Down
ALTER TABLE user DROP COLUMN timezone;
