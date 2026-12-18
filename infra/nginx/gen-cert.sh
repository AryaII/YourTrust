#!/usr/bin/env bash
# Self-signed certificate for https://localhost (dev only). Writes <dir>/localhost.crt and <dir>/localhost.key.
#   infra/nginx/gen-cert.sh [dir]     default dir: .data/nginx-certs (git-ignored). Does nothing if both files exist.
set -euo pipefail
DIR="${1:-.data/nginx-certs}"
mkdir -p "$DIR"
if [ -s "$DIR/localhost.crt" ] && [ -s "$DIR/localhost.key" ]; then
  echo "gen-cert: $DIR/localhost.crt exists"
  exit 0
fi
umask 077
openssl req -x509 -newkey rsa:2048 -nodes -days 825 -sha256 \
  -subj "/CN=localhost" -addext "subjectAltName=DNS:localhost,IP:127.0.0.1" \
  -keyout "$DIR/localhost.key" -out "$DIR/localhost.crt" 2>/dev/null
chmod 644 "$DIR/localhost.crt"
chmod 644 "$DIR/localhost.key" # read by the nginx worker inside the container; dev-only key
echo "gen-cert: wrote $DIR/localhost.crt"
