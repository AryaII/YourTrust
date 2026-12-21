-- 0003_evidence_material_unique.up.sql — 一个上传对象最多用于一条证据（CI-B-006 (5)，负责人 2026-12-22 决定，由 B 在 FR-CL-5 的 MinIO PR 中添加）
-- One uploaded object backs at most one evidence item (CI-B-006 (5)).
-- 开发库里可能已有重复的 object_key（本迁移之前的 FR-CL-5 测试会复用同一个键）。不删除行（否则 evidences.has_material 会与材料行不一致）：
-- 每个键保留最早的一行，其余行的键加上后缀 '#dup-<id>'。合法键是 evidence/<user_id>/<ulid>，不含 '#'，所以回滚可以去掉后缀还原。
-- Development databases may hold duplicate keys from tests written before this migration. No row is deleted (that would leave
-- evidences.has_material without material rows): the oldest row per key keeps it, the others get the suffix '#dup-<id>'. A valid key
-- (evidence/<user_id>/<ulid>) never contains '#', so the down migration can strip the suffix again.
UPDATE evidence_materials m
SET object_key = m.object_key || '#dup-' || m.id
FROM (
  SELECT id, row_number() OVER (PARTITION BY object_key ORDER BY created_at, id) AS rn
  FROM evidence_materials
) d
WHERE d.id = m.id AND d.rn > 1;

ALTER TABLE evidence_materials ADD CONSTRAINT uq_evidence_materials_object_key UNIQUE (object_key);
COMMENT ON CONSTRAINT uq_evidence_materials_object_key ON evidence_materials IS '一个上传对象最多用于一条证据（CI-B-006 (5)）';
