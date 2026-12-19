#!/usr/bin/env bash
# Unit test for the Docker-free parts of the namespace scripts (name check, YT_* line update). `make test` runs it.
source "$(dirname "$0")/lib.sh"
fails=0
ok()  { echo "ok   $*"; }
bad() { echo "FAIL $*"; fails=$((fails + 1)); }

for n in a1 agent0123456789x ab; do
  if (check_ns "$n") 2>/dev/null; then ok "accepts $n"; else bad "rejects valid $n"; fi
done
for n in "" a 1a A1 a-1 a_1 agent0123456789xy "a1;rm"; do
  if (check_ns "$n") 2>/dev/null; then bad "accepts invalid '$n'"; else ok "rejects '$n'"; fi
done

tmpd="$(mktemp -d /tmp/yt-ns-test.XXXXXX)"
f="$tmpd/agent.env"
set_env_lines "$f" "YT_NS=a1" "YT_PG_DSN=one"
[ "$(stat -c %a "$f")" = 600 ] && ok "new file is mode 600" || bad "mode $(stat -c %a "$f")"
printf 'GH_TOKEN=keep-me\n# comment\nYT_OTHER=keep-too\n' >> "$f"
set_env_lines "$f" "YT_NS=a1" "YT_PG_DSN=two"
grep -qx 'GH_TOKEN=keep-me' "$f" && ok "keeps non-YT lines" || bad "lost GH_TOKEN"
grep -qx '# comment' "$f" && ok "keeps comments" || bad "lost comment"
grep -qx 'YT_OTHER=keep-too' "$f" && ok "keeps YT_ lines it does not manage" || bad "lost YT_OTHER"
[ "$(grep -c '^YT_PG_DSN=' "$f")" = 1 ] && grep -qx 'YT_PG_DSN=two' "$f" && ok "replaces managed keys once" || bad "YT_PG_DSN not replaced"
[ "$(grep -c '^YT_NS=' "$f")" = 1 ] && ok "no duplicates after rerun" || bad "duplicate YT_NS"
chmod 644 "$f"; set_env_lines "$f" "YT_NS=a1"
[ "$(stat -c %a "$f")" = 600 ] && ok "existing file forced to 600" || bad "mode not fixed"
rm -f "$f" && rmdir "$tmpd"

# MinIO access key: 3-20 characters for every valid NS (2-16 characters)
for n in a1 ab agent0123456789x; do
  k="$(minio_key "$n")"
  [ "$k" = "yt-$n" ] && [ ${#k} -ge 3 ] && [ ${#k} -le 20 ] && ok "minio key $k (${#k} chars)" || bad "minio key '$k' for $n"
done

# policy_attached: parses `mc admin user info --json` (and the text form), exact name match
pa() { printf '%s\n' "$2" | policy_attached "$1"; }
pa yt-a1 '{"status":"success","accessKey":"yt-a1","policyName":"yt-a1","userStatus":"enabled"}' && ok "json: attached" || bad "json: attached not seen"
pa yt-a1 '{"accessKey":"yt-a1","policyName": "readwrite,yt-a1"}' && ok "json: one of several" || bad "json: several not split"
pa yt-a1 '{"accessKey":"yt-a1","userStatus":"enabled"}' && bad "json: no policyName accepted" || ok "json: no policy -> not attached"
pa yt-a1 '{"accessKey":"yt-a1","policyName":""}' && bad "json: empty accepted" || ok "json: empty -> not attached"
pa yt-a1 '{"accessKey":"yt-a10","policyName":"yt-a10"}' && bad "json: prefix yt-a10 accepted" || ok "json: yt-a10 is not yt-a1"
pa yt-a1 '' && bad "empty output accepted" || ok "empty output -> not attached"
pa yt-a1 "$(printf 'AccessKey: yt-a1\nStatus: enabled\nPolicyName: yt-a1\nMemberOf: []')" && ok "text: attached" || bad "text: attached not seen"
pa yt-a1 "$(printf 'AccessKey: yt-a1\nPolicyName: \n')" && bad "text: empty accepted" || ok "text: empty -> not attached"

[ "$fails" = 0 ] && echo "test_ns: all passed" || { echo "test_ns: $fails failed"; exit 1; }
