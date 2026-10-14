#!/bin/sh
# Installs the exact checksummed GitHub release for the detected platform.
set -eu
GITHUB_REPO='KubeOrch/cli'
TEMP_DIR=''
STAGE_DIR=''
SUDO=''
cleanup() {
    if [ -n "$TEMP_DIR" ]; then
        rm -f "$TEMP_DIR/binary" "$TEMP_DIR/checksums.txt" "$TEMP_DIR/release.json"
        rmdir "$TEMP_DIR" 2>/dev/null || true
    fi
    if [ -n "$STAGE_DIR" ]; then
        $SUDO rm -f "$STAGE_DIR/binary"
        $SUDO rmdir "$STAGE_DIR" 2>/dev/null || true
    fi
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
fail() { printf '%s\n' "$1" >&2; exit 1; }
info() { printf '%s\n' "$1"; }
sha256_file() {
    if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print $1}'
    elif command -v shasum >/dev/null 2>&1; then shasum -a 256 "$1" | awk '{print $1}'
    elif command -v openssl >/dev/null 2>&1; then openssl dgst -sha256 "$1" | awk '{print $NF}'
    else fail 'Install a SHA256 tool (sha256sum, shasum, or openssl).'; fi
}
download() {
    curl -fsSL --proto '=https' --proto-redir '=https' --max-redirs 5 \
        --connect-timeout 10 --max-time 60 \
        --max-filesize "$3" --output "$2" "$1" || fail 'Release download failed.'
}
main() {
    os=$(uname -s | tr '[:upper:]' '[:lower:]')
    arch=$(uname -m)
    case "$os" in linux|darwin) platform="$os";; mingw*|msys*|cygwin*) platform='windows';; *) fail 'Unsupported operating system.';; esac
    case "$arch" in x86_64|amd64) arch='amd64';; arm64|aarch64) arch='arm64';; *) fail 'Unsupported architecture.';; esac
    binary_name='orchcli'
    extension=''
    if [ "$platform" = 'windows' ]; then binary_name='orchcli.exe'; extension='.exe'; fi
    install_dir="${ORCHCLI_INSTALL_DIR:-/usr/local/bin}"
    destination="$install_dir/$binary_name"
    if [ "${1:-}" = '--uninstall' ] || [ "${1:-}" = '-u' ]; then
        [ ! -d "$destination" ] || fail 'Refusing to remove a directory.'
        if [ -w "$install_dir" ] || [ "${ORCHCLI_NO_SUDO:-0}" = 1 ]; then rm -f "$destination"
        else sudo rm -f "$destination"; fi
        info 'OrchCLI removed.'; return
    fi
    command -v curl >/dev/null 2>&1 || fail 'Install curl: the installer requires HTTPS, deadline, and response-size enforcement.'
    curl_version=$(curl --version | head -n 1 | awk '{print $2}')
    printf '%s\n' "$curl_version" | awk -F. '{ if ($1 < 8 || ($1 == 8 && $2 < 4)) exit 1 }' || \
        fail 'curl 8.4.0 or newer is required to bound downloads without Content-Length.'
    TEMP_DIR=$(mktemp -d "${TMPDIR:-/tmp}/orchcli-install.XXXXXX")
    version="${ORCHCLI_VERSION:-}"
    if [ -z "$version" ]; then
        download "https://api.github.com/repos/$GITHUB_REPO/releases/latest" "$TEMP_DIR/release.json" 1048576
        version=$(sed -n 's/.*"tag_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$TEMP_DIR/release.json")
    fi
    case "$version" in v*) ;; *) version="v$version";; esac
    printf '%s\n' "$version" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$' || fail 'Invalid release version.'
    asset="orchcli_${platform}_${arch}${extension}"
    release="https://github.com/$GITHUB_REPO/releases/download/$version"
    download "$release/checksums.txt" "$TEMP_DIR/checksums.txt" 1048576
    expected=$(awk -v selected="$asset" '
      NF == 0 { next }
      { hash=tolower($1); name=$2; sub(/^\*/, "", name)
        if (NF != 2 || length(hash) != 64 || hash !~ /^[0-9a-f]+$/ ||
            name !~ /^orchcli_(linux|darwin)_(amd64|arm64)$/ && name !~ /^orchcli_windows_(amd64|arm64)\.exe$/ || seen[name]++) { invalid=1; next }
        if (name == selected) { chosen=hash; count++ }
      }
      END { if (invalid || count != 1) exit 1; print chosen }
    ' "$TEMP_DIR/checksums.txt") || fail 'Malformed, duplicate, or missing release checksum.'
    download "$release/$asset" "$TEMP_DIR/binary" 134217728
    size=$(wc -c < "$TEMP_DIR/binary" | tr -d '[:space:]')
    [ "$size" -ge 1000 ] && [ "$size" -le 134217728 ] || fail 'Release binary size is invalid.'
    actual=$(sha256_file "$TEMP_DIR/binary" | tr '[:upper:]' '[:lower:]')
    [ "$actual" = "$expected" ] || fail 'Release binary checksum mismatch.'
    chmod 755 "$TEMP_DIR/binary"
    # Verify this candidate before replacing a previous executable.
    "$TEMP_DIR/binary" --version >/dev/null || fail 'Downloaded executable failed version verification.'
    if [ ! -w "$install_dir" ] && [ "${ORCHCLI_NO_SUDO:-0}" != 1 ]; then
        command -v sudo >/dev/null 2>&1 || fail 'Choose a writable ORCHCLI_INSTALL_DIR or install sudo.'
        SUDO='sudo'
    fi
    [ ! -L "$install_dir" ] && [ ! -L "$destination" ] && [ ! -d "$destination" ] || fail 'Installer destination must be a real directory and regular file.'
    if [ -e "$destination" ] && [ ! -f "$destination" ]; then fail 'Installer destination must be a regular file.'; fi
    $SUDO mkdir -p "$install_dir"
    # Stage on the destination filesystem, then replace atomically.
    STAGE_DIR=$($SUDO mktemp -d "$install_dir/.orchcli-install.XXXXXX")
    $SUDO cp "$TEMP_DIR/binary" "$STAGE_DIR/binary"
    $SUDO chmod 755 "$STAGE_DIR/binary"
    $SUDO mv -f "$STAGE_DIR/binary" "$destination"
    info "Verified SHA256 checksum: $actual"
    "$destination" --version
    info "Installed $version for $platform/$arch in $install_dir."
}
main "$@"
