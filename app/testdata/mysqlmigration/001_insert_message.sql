-- +migrate up
INSERT INTO messages(body) VALUES ('it\'s fine');

-- +migrate down
DELETE FROM messages;
