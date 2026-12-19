-- 015_cleanup_surveillance_mock.sql: Idempotent conditional cleanup of mock surveillance demo data.
-- Runs ONLY for tenants that already have an enabled non-mock provider (e.g. live Hikvision iSC),
-- keeping fresh/offline MVP databases and unit tests intact.

UPDATE surveillance_camera
SET deleted = 1, update_time = datetime('now', '+8 hours')
WHERE deleted = 0
  AND EXISTS (
      SELECT 1 FROM surveillance_provider_config p
      WHERE p.tenant_id = surveillance_camera.tenant_id
        AND p.provider_code != 'mock'
        AND p.status = 0
        AND p.deleted = 0
  )
  AND (
      camera_index_code LIKE 'MOCK-%'
      OR provider_id IN (
          SELECT m.id FROM surveillance_provider_config m
          WHERE m.tenant_id = surveillance_camera.tenant_id
            AND m.provider_code = 'mock'
      )
  );

UPDATE surveillance_region
SET deleted = 1, update_time = datetime('now', '+8 hours')
WHERE deleted = 0
  AND EXISTS (
      SELECT 1 FROM surveillance_provider_config p
      WHERE p.tenant_id = surveillance_region.tenant_id
        AND p.provider_code != 'mock'
        AND p.status = 0
        AND p.deleted = 0
  )
  AND provider_id IN (
      SELECT m.id FROM surveillance_provider_config m
      WHERE m.tenant_id = surveillance_region.tenant_id
        AND m.provider_code = 'mock'
  );

UPDATE surveillance_nvr
SET deleted = 1, update_time = datetime('now', '+8 hours')
WHERE deleted = 0
  AND EXISTS (
      SELECT 1 FROM surveillance_provider_config p
      WHERE p.tenant_id = surveillance_nvr.tenant_id
        AND p.provider_code != 'mock'
        AND p.status = 0
        AND p.deleted = 0
  )
  AND provider_id IN (
      SELECT m.id FROM surveillance_provider_config m
      WHERE m.tenant_id = surveillance_nvr.tenant_id
        AND m.provider_code = 'mock'
  );

UPDATE surveillance_ai_alert
SET deleted = 1, update_time = datetime('now', '+8 hours')
WHERE deleted = 0
  AND EXISTS (
      SELECT 1 FROM surveillance_provider_config p
      WHERE p.tenant_id = surveillance_ai_alert.tenant_id
        AND p.provider_code != 'mock'
        AND p.status = 0
        AND p.deleted = 0
  )
  AND (
      source_type = 'mock'
      OR camera_index_code LIKE 'MOCK-%'
  );

UPDATE surveillance_provider_config
SET deleted = 1, is_default = 0, status = 1, update_time = datetime('now', '+8 hours')
WHERE deleted = 0
  AND provider_code = 'mock'
  AND EXISTS (
      SELECT 1 FROM surveillance_provider_config p
      WHERE p.tenant_id = surveillance_provider_config.tenant_id
        AND p.provider_code != 'mock'
        AND p.status = 0
        AND p.deleted = 0
  );
