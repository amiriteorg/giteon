#!/bin/bash
# Checks the monitoring's configuration with the programs that will read it, and tests the alert rules.
set -euo pipefail
# shellcheck source=infra/scripts/lib.sh
. "$(dirname -- "$0")/lib.sh"

check() {
  local image=$1 entrypoint=$2
  shift 2
  docker run --rm --network none --read-only --tmpfs /tmp --cap-drop ALL -v "$ROOT:/src:ro" -w /src/infra/config --entrypoint "$entrypoint" "$image" "$@"
}

need docker
check "$PROMETHEUS_IMAGE" promtool check config --lint=all --lint-fatal prometheus/prometheus.yml
check "$PROMETHEUS_IMAGE" promtool test rules /src/tests/alerts/alerts_test.yml
check "$ALERTMANAGER_IMAGE" amtool check-config alertmanager/alertmanager.yml
check "$BLACKBOX_IMAGE" blackbox_exporter --config.file=blackbox/blackbox.yml --config.check
