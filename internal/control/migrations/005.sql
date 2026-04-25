CREATE TABLE secret_audit(id INTEGER PRIMARY KEY,tenant TEXT NOT NULL,project TEXT NOT NULL,version TEXT NOT NULL,action TEXT NOT NULL,at INTEGER NOT NULL,subject TEXT NOT NULL,correlation TEXT NOT NULL);
CREATE INDEX secret_audit_scope ON secret_audit(tenant,project,id);
CREATE TRIGGER secret_audit_retention AFTER INSERT ON secret_audit BEGIN
 DELETE FROM secret_audit WHERE tenant=NEW.tenant AND (at<NEW.at-2592000000 OR id NOT IN (SELECT id FROM secret_audit WHERE tenant=NEW.tenant ORDER BY id DESC LIMIT 10000));
END;
CREATE TABLE execution_records(sequence INTEGER PRIMARY KEY,tenant TEXT NOT NULL,project TEXT NOT NULL,id TEXT NOT NULL,code TEXT NOT NULL,micros INTEGER NOT NULL,logs BLOB,at INTEGER NOT NULL);
CREATE INDEX execution_scope ON execution_records(tenant,project,sequence);
CREATE TRIGGER execution_retention AFTER INSERT ON execution_records BEGIN
 DELETE FROM execution_records WHERE tenant=NEW.tenant AND (at<NEW.at-86400000 OR sequence NOT IN (SELECT sequence FROM execution_records WHERE tenant=NEW.tenant ORDER BY sequence DESC LIMIT 100));
END;
CREATE TABLE key_binding(id INTEGER PRIMARY KEY CHECK(id=1), reference TEXT NOT NULL);
CREATE TABLE tenant_removals(tenant TEXT PRIMARY KEY,started INTEGER NOT NULL,status TEXT NOT NULL);
