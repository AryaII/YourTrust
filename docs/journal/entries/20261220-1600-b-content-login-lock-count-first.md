# 登录锁定在校验密码之前计数 / The login lock counts attempts before the password check
- agent: b-content (a2) · feature: FR-AC-1 (E40) · type: trade-off
- context: 连续 5 次登录失败锁定 15 分钟，返回 429（PRD 13.3，Redis 计数）/ 5 failed logins lock the account for 15 min with 429 (PRD 13.3, Redis counter)
- problem / decision: 若“失败后才加 1”，50 个并发猜测都会先看到“未锁定”，全部到达 argon2 校验，锁形同虚设 / counting after a failure lets 50 parallel guesses all see "not locked" and all reach the argon2 check
- choice: Lua 脚本一步完成“查锁 + INCR”，第 n 次尝试拿到编号 n；超过上限的尝试直接加锁；第 5 次失败加锁并返回 429；成功清零。窗口 = 第一次尝试起 15 分钟。键用账号哈希，Redis 里没有邮箱手机号。Redis 出错时退回进程内计数（规则相同，按实例计数）。未选：失败后 INCR（并发下无效）、按用户 id 计数（会暴露账号是否存在）/ one Lua step "check lock + INCR" numbers each attempt; attempts past the limit lock at once; the 5th failure locks and answers 429; success clears. Window = 15 min from the first attempt. Keys use a hash of the account, no email/phone in Redis. Redis error → in-process counter (same rule, per instance). Rejected: INCR after failure (useless under concurrency), counting per user id (reveals whether the account exists)
- how found: `TestFR_AC_1_E40_ConcurrentWrongPasswords_Integration`：50 个并发错误密码 / 50 parallel wrong passwords
- result: 结果固定为 4 × 401 + 46 × 429，只有 5 次到达密码校验；Redis 宕机时 `TestFR_AC_1_E40_LoginLockRedisDown_Integration` 仍锁定，假时钟前进 15 分钟后解锁 / always 4 × 401 + 46 × 429, only 5 password checks; with Redis down the lock still holds and ends after 15 fake-clock minutes
- risk / next: 攻击者可以故意锁住别人的账号（所有按账号锁定的方案都有）；可加验证码或按 IP+账号分别计数 / an attacker can lock someone else out (true of every per-account lock); next: captcha or separate IP+account counters
- follow-up: CI-043 (5)（计数窗口）；每 IP 每分钟 10 次放到 NFR-SEC / CI-043 (5) (window); the 10/min per-IP limit goes to NFR-SEC
