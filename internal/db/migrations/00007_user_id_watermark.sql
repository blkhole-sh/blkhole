-- +goose Up
-- Keep the greatest issued user ID even when the user table becomes empty.
CREATE TABLE user_id_watermark (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    last_id INTEGER NOT NULL
);
-- Only an empty database can bootstrap ID 1, even if imported IDs are nonpositive.
INSERT INTO user_id_watermark (singleton, last_id)
SELECT 1, CASE WHEN COUNT(*) = 0 THEN 0 ELSE MAX(1, MAX(id)) END FROM user;

-- +goose StatementBegin
CREATE TRIGGER record_user_id AFTER INSERT ON user
BEGIN
    UPDATE user_id_watermark SET last_id = NEW.id WHERE last_id < NEW.id;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER record_user_id;
DROP TABLE user_id_watermark;
