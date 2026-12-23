-- 0006_rate_limits.up.sql — 限流和登录锁定的参数（CI-B-003 (3)、CI-B-004 (4)、CI-B-011 (2)(3)）
-- Parameters for the vote and comment limits, the per-address limit of register and login, and the account-wide lock.
INSERT INTO config_params (id, key, value, description) VALUES
  ('01CFG000000000000000000087', 'ratelimit.vote_per_user_per_minute',    '30'::jsonb, '每人每分钟投票次数（castVote）'),
  ('01CFG000000000000000000088', 'ratelimit.comment_per_user_per_minute', '10'::jsonb, '每人每分钟评论条数（createComment）'),
  ('01CFG000000000000000000089', 'auth.ip_per_minute',                    '10'::jsonb, '同一地址每分钟注册次数、登录次数（两者各自计数）'),
  ('01CFG000000000000000000090', 'auth.login_fail_account_limit',         '20'::jsonb, '同一账号在锁定时长内从所有地址累计失败多少次后锁整个账号；同一账号加同一地址仍用 auth.login_fail_limit');
