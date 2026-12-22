#!/usr/bin/env bash
# Builds the release archives from the programs that scripts/build.ps1 wrote
# into dist/:
#
#   portable-llm-<version>-windows-amd64.zip
#   portable-llm-<version>-linux-amd64.tar.gz
#   portable-llm-<version>-other-systems.tar.gz
#   SHA256SUMS
#
#   bash scripts/package-release.sh <version> [DIST_DIR] [OUT_DIR]
#
# <version> is a number such as 0.1.0 or 0.1.0-rc3 (no leading "v").
# DIST_DIR defaults to dist/ and OUT_DIR to dist/release/ (it must be inside the
# repository's dist/ folder, as for export-public.sh).
#
# Both archives extract into a folder called portable-llm-<version> that holds
# one subfolder per system (windows-amd64, linux-amd64), the same layout as dist/.
# The "other-systems" archive holds the programs for Windows on ARM, Linux on ARM and for macOS
# (windows-arm64, linux-arm64, darwin-amd64, darwin-arm64) in the same layout. Those
# systems are built but not tested on real hardware. The wizard needs the llm-run
# program of each system it makes a pack for, so extract that archive into the same
# place to put them on a stick. (A pack with Windows x64 and ARM needs only the x64 llm-run.exe.)
# The wizard looks for the launchers of the other systems in those sibling
# folders, so extracting both archives into the same place lets it put the
# launcher for both systems on a stick. The Linux archive is a .tar.gz because a
# .zip does not keep the execute permission of a file.
#
# Needs GNU tar (Linux or Git Bash), sha256sum, and zip or Python.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
cd "$ROOT"

fail() { echo "package-release: ERROR: $*" >&2; exit 1; }
info() { echo "package-release: $*"; }

VERSION="${1:-}"
[ -n "$VERSION" ] || fail "usage: bash scripts/package-release.sh <version> [DIST_DIR] [OUT_DIR]"
[[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+([.-][0-9A-Za-z.]+)?$ ]] \
  || fail "the version must look like 0.1.0 or 0.1.0-rc3 (got: $VERSION)"

DIST="${2:-$ROOT/dist}"
OUT="${3:-$ROOT/dist/release}"
[ -d "$DIST" ] || fail "$DIST does not exist: run scripts/build.ps1 first"
DIST="$(cd "$DIST" && pwd -P)"
mkdir -p "$OUT"
OUT="$(cd "$OUT" && pwd -P)"
case "$OUT" in
  "$ROOT"/dist/*) ;;
  *) fail "the output folder must be inside $ROOT/dist" ;;
esac

tar --version 2>/dev/null | grep -q "GNU tar" || fail "GNU tar is needed (Linux or Git Bash)"
command -v sha256sum >/dev/null || fail "sha256sum is needed"

NAME="portable-llm-$VERSION"
STAGE="$OUT/.stage"
rm -rf "$STAGE" "$OUT/$NAME-windows-amd64.zip" "$OUT/$NAME-linux-amd64.tar.gz" "$OUT/$NAME-other-systems.tar.gz" "$OUT/SHA256SUMS"

# stage <target> <program>...: the folder an archive extracts to.
stage() {
  local target="$1"; shift
  local dir="$STAGE/$target/$NAME"
  mkdir -p "$dir/$target"
  cp "$ROOT/LICENSE" "$ROOT/NOTICE.md" "$dir/"
  cp "$ROOT/src/internal/webfont/OFL.txt" "$dir/OFL-Manrope.txt"
  cp "$ROOT/docs/third-party-licenses.txt" "$dir/THIRD-PARTY-LICENSES.txt"
  local p
  for p in "$@"; do
    [ -f "$DIST/$target/$p" ] || fail "missing $DIST/$target/$p: run scripts/build.ps1 first"
    cp "$DIST/$target/$p" "$dir/$target/$p"
  done
}

info "windows-amd64 -> $NAME-windows-amd64.zip"
stage windows-amd64 llm-pack.exe llm-run.exe llm-wizard.exe
if command -v zip >/dev/null; then
  (cd "$STAGE/windows-amd64" && zip -qr "$OUT/$NAME-windows-amd64.zip" "$NAME")
else
  PY="$(command -v python3 || command -v python || true)"
  [ -n "$PY" ] || fail "zip or Python is needed to make the .zip"
  (cd "$STAGE/windows-amd64" && "$PY" -m zipfile -c "$OUT/$NAME-windows-amd64.zip" "$NAME")
fi

info "linux-amd64 -> $NAME-linux-amd64.tar.gz"
stage linux-amd64 llm-pack llm-run llm-wizard
chmod 755 "$STAGE/linux-amd64/$NAME/linux-amd64/"*
chmod 644 "$STAGE/linux-amd64/$NAME/LICENSE" "$STAGE/linux-amd64/$NAME/NOTICE.md" "$STAGE/linux-amd64/$NAME/OFL-Manrope.txt" "$STAGE/linux-amd64/$NAME/THIRD-PARTY-LICENSES.txt"
tar -C "$STAGE/linux-amd64" --sort=name --owner=0 --group=0 --numeric-owner -czf "$OUT/$NAME-linux-amd64.tar.gz" "$NAME"

info "windows-arm64, linux-arm64, darwin-amd64, darwin-arm64 -> $NAME-other-systems.tar.gz"
other="$STAGE/other/$NAME"
mkdir -p "$other"
cp "$ROOT/LICENSE" "$ROOT/NOTICE.md" "$other/"
cp "$ROOT/src/internal/webfont/OFL.txt" "$other/OFL-Manrope.txt"
cp "$ROOT/docs/third-party-licenses.txt" "$other/THIRD-PARTY-LICENSES.txt"
for target in windows-arm64 linux-arm64 darwin-amd64 darwin-arm64; do
  mkdir -p "$other/$target"
  for p in llm-pack llm-run llm-wizard; do
    f="$p"; case "$target" in windows-*) f="$p.exe" ;; esac
    [ -f "$DIST/$target/$f" ] || fail "missing $DIST/$target/$f: run scripts/build.ps1 first"
    cp "$DIST/$target/$f" "$other/$target/$f"
  done
  chmod 755 "$other/$target/"*
done
chmod 644 "$other/LICENSE" "$other/NOTICE.md" "$other/OFL-Manrope.txt" "$other/THIRD-PARTY-LICENSES.txt"
tar -C "$STAGE/other" --sort=name --owner=0 --group=0 --numeric-owner -czf "$OUT/$NAME-other-systems.tar.gz" "$NAME"

rm -rf "$STAGE"
(cd "$OUT" && sha256sum "$NAME-windows-amd64.zip" "$NAME-linux-amd64.tar.gz" "$NAME-other-systems.tar.gz" > SHA256SUMS)
info "done: $OUT"
cat "$OUT/SHA256SUMS"
