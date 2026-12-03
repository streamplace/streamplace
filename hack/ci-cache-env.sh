#!/usr/bin/env bash
# Set up ccache, sccache, and Go build caches for CI builds (Linux container or macOS).
# Safe to source: any download or checksum error degrades to uncached compilation.
#
# Inputs (optional):
#   CI_CACHE_ROOT   root directory holding tool binaries and compiler caches (default: $HOME/.cache/sp-ci)
#   CI_WRAP_CROSS   if "true", also create ccache symlinks for Linux/MinGW cross-compilers

sp_ci_setup_caches() {
  local root="${CI_CACHE_ROOT:-$HOME/.cache/sp-ci}"
  local bin_dir="$root/bin"
  local wrap_dir="$root/ccache-wrap"
  mkdir -p "$bin_dir" "$wrap_dir" "$root/ccache" "$root/sccache" "$root/go-build" "$root/go-mod"

  local os arch ccache_url ccache_sha sccache_url sccache_sha
  os="$(uname -s)"
  arch="$(uname -m)"
  case "$os-$arch" in
    Linux-x86_64)
      ccache_url="https://github.com/ccache/ccache/releases/download/v4.14.4/ccache-4.14.4-linux-x86_64-musl-static.tar.xz"
      ccache_sha="fd8e69ccb112308b60e4d2af96dab4f862f92118d115a10510bd6bfd8f52285b"
      sccache_url="https://github.com/mozilla/sccache/releases/download/v0.20.1/sccache-v0.20.1-x86_64-unknown-linux-musl.tar.gz"
      sccache_sha="c9f6c5a3ae84d9da0956b28c357a365827bda33f3383647fc0b67484c74a5ea9"
      ;;
    Darwin-arm64)
      ccache_url="https://github.com/ccache/ccache/releases/download/v4.14.4/ccache-4.14.4-darwin.tar.gz"
      ccache_sha="de1429cbcd37d761c5b01153aa99f6f7df7b9a6796d0bd6661bea72782954c72"
      sccache_url="https://github.com/mozilla/sccache/releases/download/v0.20.1/sccache-v0.20.1-aarch64-apple-darwin.tar.gz"
      sccache_sha="d2658c9a24bab25a24fdc1917cb5b614b7c20a4ce8f363e5303d37b7e699d5ec"
      ;;
    Darwin-x86_64)
      ccache_url="https://github.com/ccache/ccache/releases/download/v4.14.4/ccache-4.14.4-darwin.tar.gz"
      ccache_sha="de1429cbcd37d761c5b01153aa99f6f7df7b9a6796d0bd6661bea72782954c72"
      sccache_url="https://github.com/mozilla/sccache/releases/download/v0.20.1/sccache-v0.20.1-x86_64-apple-darwin.tar.gz"
      sccache_sha="9e828824e52e12bd9c164859e893f0fb344cb3811faf7ea708f3c718d108c100"
      ;;
    *)
      echo "ci-cache-env: unsupported platform $os-$arch; continuing without compiler caches" >&2
      return 0
      ;;
  esac

  _sp_verify_sha256() {
    local file="$1" expected="$2" actual
    if command -v sha256sum >/dev/null 2>&1; then
      actual="$(sha256sum "$file" | awk '{print $1}')"
    else
      actual="$(shasum -a 256 "$file" | awk '{print $1}')"
    fi
    [ "$actual" = "$expected" ]
  }

  if [ ! -x "$bin_dir/ccache" ]; then
    local tmp_cc
    tmp_cc="$(mktemp -d)"
    if curl -fsSL --retry 3 -o "$tmp_cc/archive" "$ccache_url" && _sp_verify_sha256 "$tmp_cc/archive" "$ccache_sha"; then
      tar -xf "$tmp_cc/archive" -C "$tmp_cc"
      cp "$tmp_cc"/ccache-*/ccache "$bin_dir/ccache"
      chmod +x "$bin_dir/ccache"
    else
      echo "ci-cache-env: warning: failed to fetch ccache; continuing without ccache" >&2
    fi
    rm -rf "$tmp_cc"
  fi

  if [ ! -x "$bin_dir/sccache" ]; then
    local tmp_sc
    tmp_sc="$(mktemp -d)"
    if curl -fsSL --retry 3 -o "$tmp_sc/archive" "$sccache_url" && _sp_verify_sha256 "$tmp_sc/archive" "$sccache_sha"; then
      tar -xf "$tmp_sc/archive" -C "$tmp_sc"
      cp "$tmp_sc"/sccache-*/sccache "$bin_dir/sccache"
      chmod +x "$bin_dir/sccache"
    else
      echo "ci-cache-env: warning: failed to fetch sccache; continuing without sccache" >&2
    fi
    rm -rf "$tmp_sc"
  fi

  export PATH="$bin_dir:$PATH"

  if [ -x "$bin_dir/ccache" ]; then
    export CCACHE_DIR="$root/ccache"
    export CCACHE_MAXSIZE="${CCACHE_MAXSIZE:-2G}"
    export CCACHE_COMPRESS=true
    export CCACHE_BASEDIR="${PWD}"
    export CCACHE_NOHASHDIR=true
    export CCACHE_SLOPPINESS=time_macros
    # Symlink GNU/Clang compilers so Meson cross-files, cgo, and cc-rs all hit ccache.
    # Never wrap osxcross's *-apple-darwin* wrappers: they inspect argv[0] relative to /osxcross/target/bin.
    local compilers=(cc c++ gcc g++ clang clang++ clang-23 clang++-23)
    if [ "${CI_WRAP_CROSS:-true}" = "true" ]; then
      compilers+=(aarch64-linux-gnu-gcc aarch64-linux-gnu-g++ x86_64-w64-mingw32-gcc x86_64-w64-mingw32-g++)
    fi
    local tool
    for tool in "${compilers[@]}"; do
      if command -v "$tool" >/dev/null 2>&1; then
        ln -sf "$bin_dir/ccache" "$wrap_dir/$tool"
      fi
    done
    export PATH="$wrap_dir:$PATH"
    ccache -z >/dev/null 2>&1 || true
  fi

  if [ -x "$bin_dir/sccache" ]; then
    export SCCACHE_DIR="$root/sccache"
    export SCCACHE_CACHE_SIZE="${SCCACHE_CACHE_SIZE:-2G}"
    # Name the wrapper without "sccache" and dispatch only rustc invocations to
    # sccache: cc-rs otherwise prepends sccache onto Meson's native-cc shell
    # script (which already delegates C/C++ through ccache) and fails compiler detection.
    cat > "$bin_dir/rustc-cache-wrapper" <<EOF
#!/usr/bin/env bash
case "\${1:-}" in
  rustc|*/rustc) exec "$bin_dir/sccache" "\$@" ;;
  *) exec "\$@" ;;
esac
EOF
    chmod +x "$bin_dir/rustc-cache-wrapper"
    export RUSTC_WRAPPER="$bin_dir/rustc-cache-wrapper"
    # sccache only caches Rust rlibs when incremental compilation is disabled.
    export CARGO_INCREMENTAL=0
    sccache --start-server >/dev/null 2>&1 || true
  fi

  export GOCACHE="${GOCACHE:-$root/go-build}"
  export GOMODCACHE="${GOMODCACHE:-$root/go-mod}"
}

sp_ci_print_cache_stats() {
  if command -v ccache >/dev/null 2>&1; then
    echo "=== ccache stats ==="
    ccache -s || true
  fi
  if command -v sccache >/dev/null 2>&1; then
    echo "=== sccache stats ==="
    sccache --show-stats || true
    sccache --stop-server >/dev/null 2>&1 || true
  fi
}

if [[ "${BASH_SOURCE[0]}" != "$0" ]]; then
  sp_ci_setup_caches
fi
