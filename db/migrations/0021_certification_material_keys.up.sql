-- 0021_certification_material_keys.up.sql — 认证申请可以带 1 到 5 个材料（CI-B-030 (1)）
-- CertificationRequest.material_keys takes 1 to 5 object keys; the table had one `material_ref text`.
-- Step 1 of two (expand, then contract): add the array and copy what exists. `material_ref` stays, unused, and a
-- later migration drops it (docs/deferred.md row 56), so that code and tests which still name it keep working.
-- The API requires 1 to 5 keys for a new request; rows from before, and certifications the back office grants
-- directly later, may have none, so the table only limits the upper bound. No new table, no new config row.
ALTER TABLE certifications ADD COLUMN material_keys text[] NOT NULL DEFAULT '{}';
UPDATE certifications SET material_keys = ARRAY[material_ref] WHERE material_ref IS NOT NULL;
ALTER TABLE certifications ADD CONSTRAINT chk_certifications_material_keys CHECK (cardinality(material_keys) <= 5);
COMMENT ON COLUMN certifications.material_ref IS 'deprecated by material_keys (0021, CI-B-030 (1)); dropped by a later migration';
