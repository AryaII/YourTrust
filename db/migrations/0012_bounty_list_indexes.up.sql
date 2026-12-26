-- 0012_bounty_list_indexes.up.sql — 悬赏列表的两个索引（CI-A-021）
-- Two indexes for listBounties, measured by a1 on about 45 000 bounties. No new table, no new config row.
-- sort=reward_desc with a status: without it every row of that status is read and sorted (cost about 1 780 against about 29 for newest).
CREATE INDEX idx_bounties_list_reward ON bounties (status, reward DESC, created_at DESC);
-- mine=taken without a status, or with an ended one: idx_bounties_taker_active covers only the five active states, so the profile page scanned the table.
CREATE INDEX idx_bounties_taker ON bounties (taker_id, created_at DESC) WHERE taker_id IS NOT NULL;
