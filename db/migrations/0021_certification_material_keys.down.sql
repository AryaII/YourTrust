-- 0021_certification_material_keys.down.sql
COMMENT ON COLUMN certifications.material_ref IS NULL;
ALTER TABLE certifications DROP CONSTRAINT IF EXISTS chk_certifications_material_keys;
ALTER TABLE certifications DROP COLUMN IF EXISTS material_keys;
