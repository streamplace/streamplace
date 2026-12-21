#!/usr/bin/env bash
set -euo pipefail

# pkg-config 0.29 repeats transitive -I/-D flags from every static GStreamer
# plugin, which can push GCC's COLLECT_GCC_OPTIONS past Linux's 128 KiB limit.
out="$(pkg-config "$@")"
for arg in "$@"; do
  if [[ "$arg" == "--cflags" ]]; then
    printf '%s\n' "$out" | awk '
      {
        out = ""
        for (i = 1; i <= NF; i++) {
          if (!seen[$i]++) {
            out = (out == "" ? $i : out " " $i)
          }
        }
        print out
      }
    '
    exit 0
  fi
done
printf '%s\n' "$out"
