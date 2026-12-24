#!/bin/sh
# Installs or updates Revive:
#   curl -fsSL https://revivebackups.site/install.sh | sh
set -eu

main() {
    fail() { echo "revive: $*" >&2; exit 1; }
    case $(uname -sm) in
        'Linux x86_64') arch=amd64 ;;
        'Linux aarch64' | 'Linux arm64') arch=arm64 ;;
        *) fail "there is no build for $(uname -sm), only Linux on x86-64 and ARM64" ;;
    esac
    bin=/usr/local/bin/revive
    # A popular Go linter has the same name.
    if [ -e "$bin" ] && ! "$bin" version 2>/dev/null | grep -q '^Revive backups'; then
        fail "$bin is another program. Move it first."
    fi
    if [ "$(id -u)" = 0 ]; then sudo=''; else
        command -v sudo >/dev/null || fail "run this as root"
        sudo=sudo
    fi

    url=https://github.com/husseymarcos/revive/releases/latest/download
    dir=$(mktemp -d)
    trap 'rm -rf "$dir"' EXIT
    cd "$dir"
    curl -fsSLO "$url/revive_linux_$arch"
    curl -fsSLO "$url/checksums.txt"
    grep " revive_linux_$arch\$" checksums.txt | sha256sum -c - >/dev/null || fail "the download is damaged, try again"
    $sudo install -m 755 "revive_linux_$arch" "$bin"

    echo "Installed $("$bin" version)."

    # An update replaces the binary only; refresh the installed job's
    # units too, or a timer fix would never reach this machine. The
    # binary rewrites them for the very config setup wrote.
    if [ -f /etc/revive/revive.yml ] && [ -d /etc/systemd/system ]; then
        $sudo "$bin" -config /etc/revive/revive.yml install-units ||
            echo "revive: could not refresh the systemd units; run: sudo revive -config /etc/revive/revive.yml install-units" >&2
    fi
    [ -d /etc/revive ] || echo "Next: sudo revive setup"
}

main # last, so a download cut halfway runs nothing
