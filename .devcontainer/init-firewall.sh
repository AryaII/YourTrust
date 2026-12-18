#!/usr/bin/env bash
# init-firewall.sh — outbound allow-list for the agent container. UNTESTED template (CI-025).
# Default policy DROP. Allowed: DNS, loopback, the listed domains on 443, and the listed ports on the Docker host (shared dev middleware).
# It ends with two self-tests and exits non-zero if the wall does not behave.
set -euo pipefail
IFS=$'\n\t'

ALLOWED_DOMAINS=(
  api.anthropic.com claude.ai platform.claude.com downloads.claude.ai       # Claude Code (docs: network access requirements)
  github.com api.github.com codeload.github.com objects.githubusercontent.com raw.githubusercontent.com
  registry.npmjs.org pypi.org files.pythonhosted.org proxy.golang.org sum.golang.org
  marketplace.visualstudio.com update.code.visualstudio.com vscode.blob.core.windows.net
)
# Shared dev middleware on the host: PostgreSQL, Redis, Kafka, Elasticsearch, MinIO, Prism mock, Nginx (https)
HOST_PORTS=(5432 6379 9092 9200 9000 4010 8443)

iptables -F; iptables -X; ip6tables -F; ip6tables -X
# start open: on a re-run the policy is still DROP from the last run, and the GitHub ranges below need the network
iptables -P INPUT ACCEPT; iptables -P OUTPUT ACCEPT; iptables -P FORWARD ACCEPT
ip6tables -P INPUT ACCEPT; ip6tables -P OUTPUT ACCEPT; ip6tables -P FORWARD ACCEPT
ipset destroy allowed 2>/dev/null || true
ipset create allowed hash:net

# loopback, established traffic, DNS to the configured resolvers only
iptables -A INPUT  -i lo -j ACCEPT
iptables -A OUTPUT -o lo -j ACCEPT
iptables -A INPUT  -m state --state ESTABLISHED,RELATED -j ACCEPT
iptables -A OUTPUT -m state --state ESTABLISHED,RELATED -j ACCEPT
for ns in $(awk '/^nameserver/ {print $2}' /etc/resolv.conf | grep -E '^[0-9.]+$' || true); do
  iptables -A OUTPUT -p udp -d "$ns" --dport 53 -j ACCEPT
  iptables -A OUTPUT -p tcp -d "$ns" --dport 53 -j ACCEPT
done

# GitHub rotates the addresses behind github.com between DNS answers, so a one-time lookup misses most of them.
# GitHub publishes the ranges it serves from; allow the IPv4 ones for web, api and git.
if meta=$(curl --connect-timeout 10 --max-time 30 -fsS https://api.github.com/meta); then
  while read -r cidr; do ipset add allowed "$cidr" -exist; done \
    < <(jq -r '(.web + .api + .git)[]' <<< "$meta" | grep -E '^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+(/[0-9]+)?$' || true)
else
  echo "WARN: could not fetch https://api.github.com/meta; github.com falls back to a one-time DNS lookup and may be flaky" >&2
fi

# resolve the allowed domains once, at start
for d in "${ALLOWED_DOMAINS[@]}"; do
  ips=$(dig +short A "$d" | grep -E '^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$' || true)
  [ -n "$ips" ] || { echo "WARN: no A record for $d" >&2; continue; }
  while read -r ip; do ipset add allowed "$ip" -exist; done <<< "$ips"
done
iptables -A OUTPUT -p tcp --dport 443 -m set --match-set allowed dst -j ACCEPT

# the Docker host (shared middleware): only the listed TCP ports
HOST_IP=$(getent ahostsv4 host.docker.internal | awk '{print $1}' | head -1 || true)
if [ -n "$HOST_IP" ]; then
  for port in "${HOST_PORTS[@]}"; do iptables -A OUTPUT -p tcp -d "$HOST_IP" --dport "$port" -j ACCEPT; done
else
  echo "WARN: host.docker.internal not found; the agent cannot reach the shared middleware" >&2
fi

# fail fast (instead of hanging until the connection times out) for anything not allowed above
iptables -A OUTPUT -j REJECT --reject-with icmp-admin-prohibited

# everything else is dropped, IPv6 included
iptables  -P INPUT DROP; iptables  -P OUTPUT DROP; iptables  -P FORWARD DROP
ip6tables -P INPUT DROP; ip6tables -P OUTPUT DROP; ip6tables -P FORWARD DROP

# self-tests
if curl --connect-timeout 5 -sS https://example.com >/dev/null 2>&1; then echo "FIREWALL TEST FAILED: example.com is reachable" >&2; exit 1; fi
if ! curl --connect-timeout 8 -sS https://api.github.com/zen >/dev/null 2>&1; then echo "FIREWALL TEST FAILED: api.github.com is not reachable" >&2; exit 1; fi
echo "firewall ok: default deny, ${#ALLOWED_DOMAINS[@]} domains, ${#HOST_PORTS[@]} host ports"
