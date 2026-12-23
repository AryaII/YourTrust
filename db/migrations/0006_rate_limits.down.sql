-- 0006_rate_limits.down.sql — 删除 0006 新增的四个参数
-- Removes the four parameters added by the up file.
DELETE FROM config_params WHERE key IN ('ratelimit.vote_per_user_per_minute', 'ratelimit.comment_per_user_per_minute',
                                        'auth.ip_per_minute', 'auth.login_fail_account_limit');
