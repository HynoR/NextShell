#!/bin/bash
# End-to-end sync tests against a real nextshell-panel: builds the panel from PANEL_SRC (default: the
# nextshell-panel checkout next to this repository), runs it on 127.0.0.1 with throwaway test accounts
# (alice and bob admins, carol member, passwords "<name>-password"), and runs the Panel tests of
# internal/syncengine against it.
#
#   scripts/panel-e2e.sh             plain HTTP on loopback
#   TLS=1 scripts/panel-e2e.sh       self-signed HTTPS, the client pinned to the fingerprint the panel logs
#   RUN=TestPanelWebEdit… scripts/panel-e2e.sh -v      one test; extra arguments go to go test
#
# For TestPanelWebGeneratedKeyLogsIn to log in to a real server too, set NEXTSHELL_E2E_SSH,
# NEXTSHELL_E2E_KNOWN_HOSTS and NEXTSHELL_E2E_AUTHORIZE (see the test).
set -euo pipefail
V2=$(cd "$(dirname "$0")/.." && pwd)
PANEL_SRC=${PANEL_SRC:-$V2/../../nextshell-panel}
PORT=${PORT:-18443}
D=$(mktemp -d)
PID=
cleanup() { [ -n "$PID" ] && kill "$PID" 2>/dev/null; wait 2>/dev/null; rm -rf "$D"; }
trap cleanup EXIT
(cd "$PANEL_SRC" && go build -o "$D/panel" ./cmd/nextshell-panel)
"$D/panel" keygen "$D/master.key" >/dev/null 2>&1
for u in alice:admin bob:admin carol:member; do
  printf '%s-password\n' "${u%%:*}" | "$D/panel" user add "${u%%:*}" --role "${u##*:}" --data "$D/data" --master-key "$D/master.key" >/dev/null
done
SCHEME=http
TLSARGS=()
if [ -n "${TLS:-}" ]; then
  SCHEME=https
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj /CN=e2e \
    -addext subjectAltName=IP:127.0.0.1 -keyout "$D/key.pem" -out "$D/cert.pem" 2>/dev/null
  TLSARGS=(--cert "$D/cert.pem" --key "$D/key.pem")
fi
# ${a[@]+…}: bash 3.2 (macOS) calls an empty array unbound under set -u.
"$D/panel" serve --data "$D/data" --master-key "$D/master.key" --listen 127.0.0.1:$PORT ${TLSARGS[@]+"${TLSARGS[@]}"} >"$D/panel.log" 2>&1 &
PID=$!
for _ in $(seq 100); do curl -skf $SCHEME://127.0.0.1:$PORT/api/sync/v1/info >/dev/null && break; sleep 0.2; done
curl -skf $SCHEME://127.0.0.1:$PORT/api/sync/v1/info >/dev/null || { echo "the panel did not start:"; cat "$D/panel.log"; exit 1; }
PIN=
if [ -n "${TLS:-}" ]; then
  PIN=$(sed -n 's/.*证书指纹.*：\([0-9A-F:]*\)$/\1/p' "$D/panel.log")
  WANT=$(openssl x509 -in "$D/cert.pem" -outform der | shasum -a 256 | cut -c1-64 | tr a-f A-F | sed 's/../&:/g; s/:$//')
  [ "$PIN" = "$WANT" ] || { echo "the panel logs fingerprint $PIN, its certificate's is $WANT"; exit 1; }
fi
cd "$V2"
status=0
NEXTSHELL_E2E_PIN=$PIN NEXTSHELL_E2E_PANEL=$SCHEME://127.0.0.1:$PORT go test ./internal/syncengine -run "${RUN:-Panel}" -count=1 "$@" || status=$?
if [ $status -ne 0 ]; then echo "--- panel log"; cat "$D/panel.log"; fi
exit $status
