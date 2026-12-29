-- 0019_rating_window.up.sql — 互评窗口的天数（FR-BT-8，CI-O-008）
-- No new table, no new column. The window starts when the bounty became `completed`; that time is already in
-- bounty_events (the row with to_status = 'completed'), so bounties gets no completed_at column.
INSERT INTO config_params (id, key, value, description) VALUES
  ('01CFG000000000000000000094', 'bounty.rating_window_days', '7'::jsonb, '悬赏完成后可以互评的天数；窗口关闭后不能再评，已有的评价对被评人可见');
