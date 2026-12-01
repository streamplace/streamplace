#!/usr/bin/env bash
# Run inside the builder with a current Streamplace binary, ffmpeg and ffprobe.
set -euo pipefail
cd "$(dirname "$0")/.."
. hack/lib/e2e-harness.sh

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export SP_E2E_BSKY_VIDEO_CONFIG="$work/config.json"
export SP_E2E_SINGLE_STATION=true SP_E2E_INGEST=none SP_E2E_VIDEO=av1
node --input-type=module - "$work" <<'JS'
import { writeFileSync } from 'node:fs';
import { join } from 'node:path';
const denylistFile = join(process.argv[2], 'denylist');
writeFileSync(denylistFile, '');
writeFileSync(process.env.SP_E2E_BSKY_VIDEO_CONFIG, JSON.stringify({
  did: 'did:web:video.example.com', prefix: '/test-watch', dailyVideos: 6,
  dailyBytes: 10000000, denylistFile,
}));
JS

# The harness owns the subshell's EXIT trap; the outer trap cleans its fixtures.
(
  e2e_harness_start
  node --test js/dev-env/bsky-video.test.mjs
)
