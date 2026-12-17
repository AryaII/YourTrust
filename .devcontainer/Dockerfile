# UNTESTED template (see CI-025). Base image has the non-root user `vscode`.
FROM mcr.microsoft.com/devcontainers/base:ubuntu-24.04

RUN apt-get update && apt-get install -y --no-install-recommends \
      iptables ipset dnsutils jq curl ca-certificates git gh make unzip ripgrep \
      postgresql-client redis-tools \
    && rm -rf /var/lib/apt/lists/*

# The base image gives `vscode` passwordless sudo for everything. Remove it; keep exactly one allowed command.
RUN rm -f /etc/sudoers.d/vscode \
 && printf 'vscode ALL=(root) NOPASSWD: /usr/local/sbin/yt-init-firewall.sh\n' > /etc/sudoers.d/vscode-firewall \
 && chmod 0440 /etc/sudoers.d/vscode-firewall

# Root-owned files the agent cannot change: firewall script, Claude Code managed policy, guard hook.
# (build context = repository root, see devcontainer.json "context": "..")
COPY .devcontainer/init-firewall.sh /usr/local/sbin/yt-init-firewall.sh
COPY .devcontainer/managed-settings.json /etc/claude-code/managed-settings.json
COPY .claude/hooks/guard.py /etc/claude-code/guard.py
RUN chmod 755 /usr/local/sbin/yt-init-firewall.sh \
 && chmod 644 /etc/claude-code/managed-settings.json /etc/claude-code/guard.py \
 && chown root:root /usr/local/sbin/yt-init-firewall.sh /etc/claude-code/managed-settings.json /etc/claude-code/guard.py
