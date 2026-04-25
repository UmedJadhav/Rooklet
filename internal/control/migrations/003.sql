-- Legacy intents expire immediately; authoritative refresh reconstructs routes.
ALTER TABLE outbox ADD COLUMN valid_until INTEGER NOT NULL DEFAULT 0;
