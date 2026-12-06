-- +goose Up
CREATE TABLE argocd_package_operations_next (
    deployment_id INTEGER PRIMARY KEY REFERENCES argocd_sync_requests(deployment_id),
    bundle_id TEXT NOT NULL REFERENCES argocd_package_bundles(id),
    write_uid TEXT NOT NULL DEFAULT '',
    phase TEXT NOT NULL DEFAULT 'ready'
        CHECK(phase IN ('ready', 'project_ready', 'project_writing', 'repository_ready', 'repository_writing',
            'application_ready', 'application_writing', 'configured', 'sync_writing',
            'observing', 'cancelled', 'stopped'))
);
INSERT INTO argocd_package_operations_next (deployment_id, bundle_id, write_uid, phase)
SELECT deployment_id, bundle_id, write_uid, phase FROM argocd_package_operations;
DROP TABLE argocd_package_operations;
ALTER TABLE argocd_package_operations_next RENAME TO argocd_package_operations;

-- +goose Down
-- The package planner stores this top-level field as compact JSON.
CREATE TABLE argocd_app_project_rollback_guard (guard INTEGER CHECK (guard = 0));
INSERT INTO argocd_app_project_rollback_guard (guard)
SELECT 1
FROM argocd_package_operations o
JOIN argocd_sync_requests r ON r.deployment_id = o.deployment_id
JOIN argocd_package_bundles b ON b.id = o.bundle_id
JOIN deployments d ON d.id = o.deployment_id
WHERE r.state <> 'finished' AND b.definition_json LIKE '%"app_project":{%'
AND NOT (d.status = 'cancelled' AND o.phase = 'ready' AND r.state = 'ready')
LIMIT 1;
DROP TABLE argocd_app_project_rollback_guard;

DELETE FROM argocd_package_bundles
WHERE published = 0 AND definition_json LIKE '%"app_project":{%'
AND NOT EXISTS (
    SELECT 1 FROM argocd_package_operations o WHERE o.bundle_id = argocd_package_bundles.id
);
UPDATE argocd_package_bundles SET settings_key = ''
WHERE definition_json LIKE '%"app_project":{%';

CREATE TABLE argocd_package_operations_next (
    deployment_id INTEGER PRIMARY KEY REFERENCES argocd_sync_requests(deployment_id),
    bundle_id TEXT NOT NULL REFERENCES argocd_package_bundles(id),
    write_uid TEXT NOT NULL DEFAULT '',
    phase TEXT NOT NULL DEFAULT 'ready'
        CHECK(phase IN ('ready', 'repository_ready', 'repository_writing', 'application_ready',
            'application_writing', 'configured', 'sync_writing', 'observing', 'cancelled', 'stopped'))
);
INSERT INTO argocd_package_operations_next (deployment_id, bundle_id, write_uid, phase)
SELECT o.deployment_id, o.bundle_id, o.write_uid,
       CASE WHEN o.phase IN ('project_ready', 'project_writing') AND r.state = 'finished'
            THEN 'stopped' ELSE o.phase END
FROM argocd_package_operations o JOIN argocd_sync_requests r ON r.deployment_id = o.deployment_id;
DROP TABLE argocd_package_operations;
ALTER TABLE argocd_package_operations_next RENAME TO argocd_package_operations;
