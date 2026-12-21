#!/usr/bin/env bash
#
# Run the headless-web e2e suite (Playwright) against a self-contained
# `streamplace e2e` harness — the web counterpart to hack/e2e-local.sh.
#
#   hack/e2e-web-local.sh [--upstream-station] [-- <extra playwright args>]
#
# Prerequisites:
#   * A streamplace binary with the embedded web bundle (`make dev`).
#     EXPO_PUBLIC_WEB_TRY_LOCAL is *not* required: the Playwright global
#     setup drives Settings -> Advanced and points the app at the harness
#     node itself (the web counterpart of .maestro/setup/server-setup.yaml), so
#     a plain `make dev` build works. Building with
#     EXPO_PUBLIC_WEB_TRY_LOCAL=true only changes the app's compile-time
#     default (window origin instead of https://stream.place).
#   * Playwright + its chromium browser installed in js/e2e-web
#     (pnpm --filter @streamplace/e2e-web install-browser; needs root for
#     --with-deps, so run it inside the container).
#   * For the OAuth flow, the harness's HTTPS mode: see hack/lib/e2e-harness.sh.
#
# On a dev host without the cgo runtime, run this inside the build container.
set -euo pipefail

cd "$(dirname "$0")/.."
REPO="$PWD"

if [ "${1:-}" = "--upstream-station" ]; then
  export SP_E2E_UPSTREAM_STATION=true
  shift
fi
[ "${1:-}" != "--" ] || shift
# When explicit spec files are selected, omit MoQ peer/push nodes and/or the
# pre-live encoder unless one of the selected specs actually uses them.
if [ $# -gt 0 ] && [ "${SP_E2E_UPSTREAM_STATION:-false}" != true ] &&
  [ -z "${SP_E2E_SINGLE_STATION:-}" ] && [ -z "${SP_E2E_NO_PEERS:-}" ]; then
  spec_files=()
  all_specs=true
  for arg in "$@"; do
    case "$arg" in
      -*) all_specs=false; break ;;
      js/e2e-web/*) [ -f "$arg" ] && spec_files+=("$arg") || all_specs=false ;;
      *) [ -f "js/e2e-web/$arg" ] && spec_files+=("js/e2e-web/$arg") || { [ -f "js/e2e-web/flows/$arg" ] && spec_files+=("js/e2e-web/flows/$arg") || all_specs=false; } ;;
    esac
  done
  if [ "$all_specs" = true ] && [ "${#spec_files[@]}" -gt 0 ]; then
    if ! grep -Eq 'SERVER[23]_(INTERNAL_)?URL' "${spec_files[@]}"; then
      if ! grep -Eq 'PRELIVE_ACCOUNT' "${spec_files[@]}"; then
        export SP_E2E_SINGLE_STATION=true
      else
        export SP_E2E_NO_PEERS=true
      fi
    fi
  fi
fi
# shellcheck source=hack/lib/e2e-harness.sh
. hack/lib/e2e-harness.sh
e2e_harness_start
if [ "${E2E_UPSTREAM_STATION:-}" = true ] && [ $# -eq 0 ]; then
  set -- upstream-station.spec.ts
fi

# --- run the flows ---------------------------------------------------------
# No `exec` here: that would replace this shell and discard the EXIT trap,
# leaving the harness and its children running after a successful run.
cd "$REPO/js/e2e-web"
pnpm exec playwright test "$@"
