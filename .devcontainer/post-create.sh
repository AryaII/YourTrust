#!/usr/bin/env bash
# Runs once when the container is created, BEFORE the firewall starts (postStart).
# Every step is non-fatal on purpose: a failure here must never skip the firewall.
set +e
echo "[post-create] git identity"
gh auth setup-git \
  && git config --global user.name "$AGENT_GIT_NAME" \
  && git config --global user.email "$AGENT_GIT_EMAIL" \
  || echo "WARN: git identity not configured (is agent.env empty?)"
echo "[post-create] ai-service/.venv from the offline wheelhouse (same location as 'make deps')"
python3 -m venv /workspace/ai-service/.venv \
  && /workspace/ai-service/.venv/bin/pip install -q -e "/workspace/ai-service[dev]" \
  || echo "WARN: python dependencies not installed (see /opt/yt-deps/wheels)"
exit 0