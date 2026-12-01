# shellcheck shell=bash
# Start a self-contained `streamplace e2e` harness for a test runner, and
# always tear it down. Sourced by hack/e2e-web-local.sh and hack/e2e-local.sh.
#
#   . hack/lib/e2e-harness.sh
#   e2e_harness_start
#
# The caller's cwd must be the repo root. On return the harness is up and its
# variables are exported: SERVER_URL, SERVER2_URL (a second node that pulls
# the stream from the first over MoQ), SERVER2_INTERNAL_URL (that node's
# internal admin API), SERVER3_URL (a third node the first
# pushes the stream to over MoQ), ACCOUNT_HANDLE, ACCOUNT_DID,
# ACCOUNT_PASSWORD, VIDEO_URI (the account's test VOD), E2E_FIXTURE_MP4 (the
# local file the harness streams into the node), STREAM_KEY (the account's
# stream key), PDS_HTTP_URL (the PDS's plain-HTTP listener, for checking
# stored records from the host), PDS_KIND (reference, spaces or vlpds),
# PRELIVE_ACCOUNT_DID / _HANDLE / _PASSWORD (a
# second account that streams without a livestream record; unset with
# SP_E2E_INGEST=none, single-station mode or the upstream topology), and in
# HTTPS mode also SERVER_HTTPS_URL, PDS_HTTPS_URL,
# E2E_PROXY_URL, E2E_TLS_SPKI and E2E_TLS_CA. An EXIT trap stops it; a caller
# with its own EXIT work calls e2e_harness_stop from its trap instead.
# SERVER_INTERNAL_URL is the selected node's private HTTP listener for fMP4 ingest.
# Upstream mode (SP_E2E_UPSTREAM_STATION=true) additionally exports the local
# node SERVER_URL, UPSTREAM_STATION_URL, ATMOQ_RELAY_URL and private fixture
# paths used by the scoped-indexing/lifecycle tests. SP_E2E_ATMOQ_BIN selects
# the real released bridge executable. E2E_CONTROL_FIFO feeds harness stdin;
# writing restart-local restarts only this run's local node.
# Station cluster mode (SP_E2E_STATION_CLUSTER=true) needs HTTPS and the local
# SP_TEST_S3_* fixture. SERVER_URL is the HTTPS station's HTTP listener and
# SERVER2_URL is the independent edge's HTTP listener; SERVER2_HTTPS_URL is
# its public origin. Writing restart-station-edge to E2E_CONTROL_FIFO restarts
# that edge and atomically updates E2E_STATION_EDGE_RESTART.
# SP_E2E_INGEST (whip, fmp4, none) and SP_E2E_VIDEO (h264, av1) pick how and
# what the harness streams; see `streamplace e2e --help`.
# SP_E2E_SINGLE_STATION omits the pull/push peers and the pre-live stream.
#
# HTTPS mode (for the OAuth flows) is on by default and needs permission to
# bind 127.0.0.1:443 (root, as in the build container). The harness serves the
# PDS and node over HTTPS at $E2E_HTTPS_PDS_HOSTNAME and
# $E2E_HTTPS_STATION_HOSTNAME, public DNS names for 127.0.0.1 on different
# registrable domains (the PDS name needs a wildcard too, for handles; see
# pkg/cmd/e2e_https.go). Set E2E_HTTPS_PDS_HOSTNAME empty to skip HTTPS; the
# OAuth flows then skip themselves. A machine that redirects loopback 443
# elsewhere (an iptables REDIRECT rule) sets E2E_HTTPS_PORT to the target port.
# On macOS, hack/e2e-https-macos.sh installs a persistent loopback relay;
# when that launchd service is loaded, the default target becomes 38443.
#
# E2E_HARNESS_LOG, if set, is where the harness log goes; it is kept after the
# run (CI uploads it). Otherwise the log is a temp file, shown on a failed
# start and deleted afterwards.
#
# E2E_SPEED tunes optional pacing, never readiness or assertion deadlines.
e2e_pacing() {
  local pace
  if ! pace="$(LC_ALL=C awk -v speed="${E2E_SPEED-0}" 'BEGIN {
    if (speed !~ /^([0-9]+([.][0-9]*)?|[.][0-9]+)$/ || speed > 1) exit 1
    printf "%.0f %.0f\n", 25 + 75 * (1 - speed), 15000 * (1 - speed)
  }')"; then
    echo "E2E_SPEED must be a decimal between 0 (conservative) and 1 (fastest)" >&2
    return 1
  fi
  read -r E2E_POLL_START_MS E2E_ANIMATION_WAIT_MS <<< "$pace"
  export E2E_POLL_START_MS E2E_ANIMATION_WAIT_MS
}

case "$(uname)-$(uname -m)" in
  Linux-x86_64)  BUILDDIR=build-linux-amd64 ;;
  Linux-aarch64) BUILDDIR=build-linux-arm64 ;;
  Darwin-arm64)  BUILDDIR=build-darwin-arm64 ;;
  Darwin-x86_64) BUILDDIR=build-darwin-amd64 ;;
  *) echo "unsupported host $(uname)-$(uname -m)"; exit 1 ;;
esac

e2e_harness_start() {
  e2e_pacing
  local station_cluster=false
  case "${SP_E2E_STATION_CLUSTER:-}" in
    1|t|T|true|TRUE|True) station_cluster=true; export SP_E2E_STATION_CLUSTER=true ;;
  esac
  if [ "$station_cluster" = true ] && [ "${SP_E2E_UPSTREAM_STATION:-false}" = true ]; then
    echo "--station-cluster and --upstream-station are mutually exclusive" >&2
    return 1
  fi
  unset SERVER2_HTTPS_URL E2E_STATION_CLUSTER E2E_STATION_DID E2E_STATION_HANDLE E2E_STATION_PASSWORD E2E_STATION_EDGE_RESTART
  if [ ! -x "$BUILDDIR/streamplace" ]; then
    echo "harness binary $BUILDDIR/streamplace missing — run 'make dev' first"
    exit 1
  fi

  E2E_ENVFILE="$(mktemp)"
  if [ -n "${E2E_HARNESS_LOG:-}" ]; then
    E2E_LOGFILE="$E2E_HARNESS_LOG"
    E2E_KEEP_LOG=1
    mkdir -p "$(dirname "$E2E_LOGFILE")"
  else
    E2E_LOGFILE="$(mktemp)"
    E2E_KEEP_LOG=
  fi
  echo "starting e2e harness…"
  # `streamplace e2e` forks a dev-env node, the server node and an ingest
  # worker; run it in its own process group (setsid) so cleanup can take the
  # whole tree down instead of orphaning the grandchildren.
  #
  # PIDs matching this checkout's binary before we start — never kill a
  # scratch node someone else is running from the same build dir.
  if [ "$station_cluster" != true ]; then
    E2E_HARNESS_BIN="$(pwd -P)/$BUILDDIR/libstreamplace"
    E2E_PREEXISTING=" $( { pgrep -f "^$E2E_HARNESS_BIN( |$)" 2>/dev/null || true; } | tr '\n' ' ') "
  fi
  E2E_HTTPS_PDS_HOSTNAME="${E2E_HTTPS_PDS_HOSTNAME-localhost-pds.streamplace.network}"
  E2E_HTTPS_STATION_HOSTNAME="${E2E_HTTPS_STATION_HOSTNAME-localhost-station.streamplace.team}"
  local ready_timeout=180
  if [ "$(uname)" = Darwin ]; then
    # Go 1.27+ supports per-process SSL_CERT_DIR on macOS; the module's
    # older Go compatibility default otherwise keeps using the Mac keychain.
    export GODEBUG="${GODEBUG:+$GODEBUG,}x509sslcertoverrideplatform=1"
    # The fixture starts three nodes in sequence, each with a longer macOS budget.
    ready_timeout=600
    if [ -z "${E2E_HTTPS_PORT:-}" ] &&
      launchctl print system/network.streamplace.e2e-https >/dev/null 2>&1; then
      E2E_HTTPS_PORT=38443
    fi
  fi
  local args=(e2e)
  if [ -n "$E2E_HTTPS_PDS_HOSTNAME" ]; then
    args+=(--https-pds-hostname "$E2E_HTTPS_PDS_HOSTNAME"
      --https-station-hostname "$E2E_HTTPS_STATION_HOSTNAME"
      --https-port "${E2E_HTTPS_PORT:-443}")
  fi
  local input=/dev/null
  if [ "${SP_E2E_UPSTREAM_STATION:-false}" = true ] || [ "$station_cluster" = true ]; then
    E2E_CONTROL_DIR="$(mktemp -d)"
    E2E_CONTROL_DIR="$(cd "$E2E_CONTROL_DIR" && pwd -P)"
    E2E_CONTROL_FIFO="$E2E_CONTROL_DIR/control"
    mkfifo "$E2E_CONTROL_FIFO"
    # Hold both ends open so the harness scanner survives between commands.
    exec 9<>"$E2E_CONTROL_FIFO"
    input="$E2E_CONTROL_FIFO"
    export E2E_CONTROL_FIFO
  fi
  if [ -n "${E2E_HTTPS_PLC_HOSTNAME:-}" ]; then
    args+=(--https-plc-hostname "$E2E_HTTPS_PLC_HOSTNAME")
  fi
  if command -v setsid >/dev/null 2>&1; then
    setsid "$BUILDDIR/streamplace" "${args[@]}" < "$input" > "$E2E_ENVFILE" 2> "$E2E_LOGFILE" &
  else
    "$BUILDDIR/streamplace" "${args[@]}" < "$input" > "$E2E_ENVFILE" 2> "$E2E_LOGFILE" &
  fi
  E2E_HARNESS_PID=$!
  trap e2e_harness_stop EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM

  if [ "$station_cluster" = true ] && [ "$ready_timeout" -lt 240 ]; then
    ready_timeout=240
  fi
  local delay=$E2E_POLL_START_MS deadline=$((SECONDS + ready_timeout))
  until grep -q '^SERVER_URL=' "$E2E_ENVFILE"; do
    [ "$SECONDS" -lt "$deadline" ] && kill -0 "$E2E_HARNESS_PID" 2>/dev/null || break
    sleep "$(printf '%d.%03d' "$((delay / 1000))" "$((delay % 1000))")"
    delay=$((delay < 1000 ? delay * 2 : 2000))
  done
  if ! grep -q '^SERVER_URL=' "$E2E_ENVFILE"; then
    echo "harness failed to start; log:"; tail -20 "$E2E_LOGFILE"; exit 1
  fi
  local -a station_required=()
  if [ "$station_cluster" = true ]; then
    station_required=(SERVER_URL SERVER_HTTPS_URL SERVER_INTERNAL_URL SERVER2_URL SERVER2_HTTPS_URL SERVER2_INTERNAL_URL
      ACCOUNT_HANDLE ACCOUNT_PASSWORD ACCOUNT_DID E2E_FIXTURE_MP4 PDS_HTTP_URL PDS_HTTPS_URL
      E2E_PROXY_URL E2E_TLS_SPKI E2E_TLS_CA E2E_STATION_CLUSTER E2E_STATION_DID
      E2E_STATION_HANDLE E2E_STATION_PASSWORD E2E_STATION_EDGE_RESTART)
    unset E2E_UPSTREAM_STATION "${station_required[@]}"
  fi
  # shellcheck disable=SC1090
  . "$E2E_ENVFILE"
  if [ "$station_cluster" = true ]; then
    local name
    for name in "${station_required[@]}"; do
      if [ -z "${!name:-}" ]; then
        echo "station cluster harness did not report $name" >&2
        exit 1
      fi
    done
    if [ "$E2E_STATION_CLUSTER" != true ] || [[ "$E2E_STATION_EDGE_RESTART" != /* ]]; then
      echo "station cluster harness reported an invalid mode or restart path" >&2
      exit 1
    fi
    export SERVER2_HTTPS_URL E2E_STATION_CLUSTER E2E_STATION_DID E2E_STATION_HANDLE E2E_STATION_PASSWORD E2E_STATION_EDGE_RESTART
  fi
  export SERVER_URL SERVER2_URL SERVER2_INTERNAL_URL SERVER3_URL ACCOUNT_HANDLE ACCOUNT_DID ACCOUNT_PASSWORD VIDEO_URI
  export SERVER_INTERNAL_URL
  export E2E_FIXTURE_MP4 STREAM_KEY PDS_HTTP_URL PDS_KIND
  export PRELIVE_ACCOUNT_DID PRELIVE_ACCOUNT_HANDLE PRELIVE_ACCOUNT_PASSWORD
  # Every node's log, for specs that check how something happened.
  export E2E_LOGFILE
  # only set in HTTPS mode
  export SERVER_HTTPS_URL PDS_HTTPS_URL E2E_PROXY_URL E2E_TLS_SPKI E2E_TLS_CA
  export E2E_LEGACY_DRAFT_URI E2E_DRAFT_STATE_DB
  export E2E_UPSTREAM_STATION UPSTREAM_STATION_URL ATMOQ_RELAY_URL E2E_ATMOQ_LOG
  export E2E_LOCAL_DATA_DIR E2E_LOCAL_PDS_AUDIT E2E_STATION_DATA_DIR
  export UNRELATED_ACCOUNT_DID UNRELATED_ACCOUNT_HANDLE UNRELATED_ACCESS_JWT E2E_PDS_INTERNAL_URL E2E_PLC_URL
  if [ "${E2E_UPSTREAM_STATION:-}" = true ]; then
    echo "upstream topology: local=$SERVER_URL station=$UPSTREAM_STATION_URL relay=$ATMOQ_RELAY_URL"
  fi
  echo "harness up: SERVER_URL=$SERVER_URL ACCOUNT_HANDLE=$ACCOUNT_HANDLE${SERVER_HTTPS_URL:+ SERVER_HTTPS_URL=$SERVER_HTTPS_URL}"
}

e2e_harness_stop() {
  [ -n "${E2E_HARNESS_PID:-}" ] || return 0
  kill -- -"$E2E_HARNESS_PID" 2>/dev/null || kill "$E2E_HARNESS_PID" 2>/dev/null || true
  wait "$E2E_HARNESS_PID" 2>/dev/null || true
  # The ingest worker re-setsid's itself, escaping the group kill; sweep the
  # binaries that appeared since we started.
  if [ "${SP_E2E_STATION_CLUSTER:-}" != true ]; then
    local pid
    for pid in $(pgrep -f "^$E2E_HARNESS_BIN( |$)" 2>/dev/null || true); do
      case "$E2E_PREEXISTING" in *" $pid "*) ;; *) kill "$pid" 2>/dev/null || true ;; esac
    done
  fi
  rm -f "$E2E_ENVFILE"
  [ -n "$E2E_KEEP_LOG" ] || rm -f "$E2E_LOGFILE"
  if [ -n "${E2E_CONTROL_DIR:-}" ]; then
    exec 9>&-
    rm -rf "$E2E_CONTROL_DIR"
    E2E_CONTROL_DIR=
  fi
  E2E_HARNESS_PID=
}
