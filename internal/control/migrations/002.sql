CREATE TABLE outbox(id INTEGER PRIMARY KEY AUTOINCREMENT, tenant TEXT NOT NULL, project TEXT NOT NULL, endpoint TEXT NOT NULL, generation INTEGER NOT NULL, release TEXT NOT NULL, delivered INTEGER NOT NULL DEFAULT 0, UNIQUE(tenant,project,endpoint,generation));
CREATE TABLE audit(id INTEGER PRIMARY KEY AUTOINCREMENT, tenant TEXT NOT NULL, project TEXT NOT NULL, endpoint TEXT NOT NULL, generation INTEGER NOT NULL, release TEXT NOT NULL, reason TEXT NOT NULL);
CREATE TABLE pins(tenant TEXT NOT NULL, project TEXT NOT NULL, release TEXT NOT NULL, id TEXT NOT NULL, expires INTEGER NOT NULL, PRIMARY KEY(tenant,project,id));
CREATE INDEX artifacts_reconcile ON artifacts(state,lease);
CREATE INDEX outbox_pending ON outbox(delivered,id);
