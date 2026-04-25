-- Durable cardinality bounds include retained history; restart cannot release it.
CREATE TRIGGER quota_projects BEFORE INSERT ON projects WHEN (SELECT count(*) FROM projects WHERE tenant=NEW.tenant)>=20 BEGIN SELECT RAISE(ABORT,'tenant_quota'); END;
CREATE TRIGGER quota_endpoints BEFORE INSERT ON endpoints WHEN (SELECT count(*) FROM endpoints WHERE tenant=NEW.tenant)>=100 BEGIN SELECT RAISE(ABORT,'tenant_quota'); END;
CREATE TRIGGER quota_versions BEFORE INSERT ON versions WHEN (SELECT count(*) FROM versions WHERE tenant=NEW.tenant)>=1000 BEGIN SELECT RAISE(ABORT,'tenant_quota'); END;
CREATE TRIGGER quota_releases BEFORE INSERT ON releases WHEN (SELECT count(*) FROM releases WHERE tenant=NEW.tenant)>=1000 BEGIN SELECT RAISE(ABORT,'tenant_quota'); END;
CREATE TRIGGER quota_deployments BEFORE INSERT ON deployments WHEN (SELECT count(*) FROM deployments WHERE tenant=NEW.tenant)>=1000 BEGIN SELECT RAISE(ABORT,'tenant_quota'); END;
