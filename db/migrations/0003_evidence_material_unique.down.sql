-- 0003_evidence_material_unique.down.sql — 去掉唯一约束，并还原 up 时加了 '#dup-<id>' 后缀的键
-- Drop the unique constraint and restore the keys that the up migration suffixed with '#dup-<id>'.
ALTER TABLE evidence_materials DROP CONSTRAINT IF EXISTS uq_evidence_materials_object_key;
UPDATE evidence_materials SET object_key = split_part(object_key, '#dup-', 1) WHERE object_key LIKE '%#dup-%';
