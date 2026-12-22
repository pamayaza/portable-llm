#!/usr/bin/env bash
# Checks a Linux release archive with a real model: the programs inside it build
# a pack from the real GitHub and Hugging Face, start the model with the "Files"
# box ticked, and read a file of the pack. Run it on Linux or in WSL.
#
#   bash scripts/smoke-linux.sh <portable-llm-VERSION-linux-amd64.tar.gz> [WORK_DIR]
#
# It downloads about 400 MB (the llama.cpp runtime and Qwen3-0.6B) and needs
# curl, tar and sha256sum. A clean Ubuntu lacks libgomp1: the script fetches it
# without root and puts it next to the runtime when the system does not have it.
# WORK_DIR defaults to a new temporary folder; the script removes only a folder
# it created itself.
#
# Exit code: 0 when every check passed, 1 otherwise.
set -u

RUNTIME_URL="https://github.com/ggml-org/llama.cpp/releases/download/b13171/llama-b13171-bin-ubuntu-x64.tar.gz"
RUNTIME_VERSION="b13171"
MODEL_REPO="unsloth/Qwen3-0.6B-GGUF"
MODEL_FILE="Qwen3-0.6B-Q4_K_M.gguf"
MODEL_ID="qwen3-0.6b-q4_k_m"

ARCHIVE="${1:-}"
[ -n "$ARCHIVE" ] && [ -f "$ARCHIVE" ] || { echo "usage: bash scripts/smoke-linux.sh <linux-amd64 archive> [WORK_DIR]" >&2; exit 2; }
ARCHIVE="$(cd "$(dirname "$ARCHIVE")" && pwd -P)/$(basename "$ARCHIVE")"

OWN_WORK=0
if [ -n "${2:-}" ]; then
  WORK="$2"; mkdir -p "$WORK"
else
  WORK="$(mktemp -d "${TMPDIR:-/tmp}/pllm-smoke.XXXXXX")"; OWN_WORK=1
fi
WORK="$(cd "$WORK" && pwd -P)"
# mktemp makes the folder private (700); apt-get download runs as another user
# and needs to read and write below it.
chmod 755 "$WORK"

fails=0
ok()   { echo "  ok    $*"; }
bad()  { echo "  FAIL  $*"; fails=$((fails + 1)); }
check() { local what="$1"; shift; if "$@"; then ok "$what"; else bad "$what"; fi; }

PID=""
# no_leftovers is true when no process of this test's pack is running. It
# ignores this very shell, which pgrep would otherwise find by its command line.
no_leftovers() {
  local n=0 p
  for p in $(pgrep -f "$WORK/pack/bin"); do [ "$p" != "$$" ] && n=$((n + 1)); done
  [ "$n" -eq 0 ]
}
cleanup() {
  if [ -n "$PID" ] && kill -0 "$PID" 2>/dev/null; then kill -INT "$PID" 2>/dev/null; sleep 3; kill -0 "$PID" 2>/dev/null && kill "$PID" 2>/dev/null; fi
  if [ "$OWN_WORK" -eq 1 ]; then rm -rf "$WORK"; fi
}
trap cleanup EXIT

echo "== archive =="
sumfile="$(dirname "$ARCHIVE")/SHA256SUMS"
if [ -f "$sumfile" ]; then
  check "hash matches SHA256SUMS" bash -c "cd '$(dirname "$ARCHIVE")' && sha256sum -c SHA256SUMS --ignore-missing 2>/dev/null | grep -q \"$(basename "$ARCHIVE"): OK\""
else
  echo "  (no SHA256SUMS next to the archive: hash not checked)"
fi
mkdir -p "$WORK/x"
tar -xzf "$ARCHIVE" -C "$WORK/x" || { echo "cannot extract the archive"; exit 1; }
X="$(find "$WORK/x" -type d -name linux-amd64 | head -1)"
[ -n "$X" ] || { echo "no linux-amd64 folder in the archive"; exit 1; }
for p in llm-pack llm-run llm-wizard; do check "$p is there and executable" test -x "$X/$p"; done
check "llm-run --help works" bash -c "'$X/llm-run' --help >/dev/null 2>&1"

echo "== pack =="
PK="$WORK/pack"
"$X/llm-pack" init "$PK" >/dev/null 2>&1 || { bad "llm-pack init"; exit 1; }
"$X/llm-pack" add-runtime "$PK" --url "$RUNTIME_URL" --os linux --arch amd64 --backend cpu --version "$RUNTIME_VERSION" >/dev/null 2>&1; check "runtime added from the real GitHub" test $? -eq 0
"$X/llm-pack" add-hf "$PK" --repo "$MODEL_REPO" --file "$MODEL_FILE" >/dev/null 2>&1; check "model added from the real Hugging Face" test $? -eq 0
cp "$X/llm-run" "$PK/" && chmod +x "$PK/llm-run"
printf 'The keyword of the pack is MANZANA-PACK.\n' > "$PK/skills/hola.md"
RT="$(dirname "$(find "$PK/bin/linux/cpu" -name llama-server 2>/dev/null | head -1)")"
# fetch_libgomp downloads libgomp1 without root. The package index of a machine
# that has not been updated for a while may name a file the archive no longer
# has (404); then a private, freshly updated index (in WORK) is used.
fetch_libgomp() {
  mkdir -p "$WORK/deb" "$WORK/apt/lists/partial" "$WORK/apt/cache/archives/partial"
  (cd "$WORK/deb" && apt-get download libgomp1 >/dev/null 2>&1 && dpkg-deb -x libgomp1_*.deb x 2>/dev/null) && return 0
  local apt=(-o "Dir::State::lists=$WORK/apt/lists" -o "Dir::Cache=$WORK/apt/cache" -o "Dir::State::status=/var/lib/dpkg/status" -o Debug::NoLocking=1)
  apt-get "${apt[@]}" update >/dev/null 2>&1
  (cd "$WORK/deb" && rm -f libgomp1_*.deb && apt-get "${apt[@]}" download libgomp1 >/dev/null 2>&1 && dpkg-deb -x libgomp1_*.deb x 2>/dev/null)
}
if ! ldconfig -p 2>/dev/null | grep -q 'libgomp.so.1'; then
  fetch_libgomp
  SO="$(find "$WORK/deb" -name 'libgomp.so.1*' 2>/dev/null | head -1)"
  if [ -n "$SO" ] && [ -d "$RT" ]; then cp -L "$SO" "$RT/libgomp.so.1"; echo "  (libgomp1 was missing: copied next to the runtime)"; else echo "  (libgomp1 is missing and could not be fetched: install it with 'sudo apt-get install libgomp1' and run again)"; fi
fi
check "llm-pack verify" bash -c "'$X/llm-pack' verify '$PK' >/dev/null 2>&1"

echo "== launcher =="
cd "$PK" || exit 1
./llm-run --no-browser > "$WORK/run.log" 2>&1 &
PID=$!
URL=""
for _ in $(seq 1 20); do URL="$(grep -o 'http://127.0.0.1:[0-9]*/' "$WORK/run.log" | head -1)"; [ -n "$URL" ] && break; sleep 1; done
B="${URL%/}"
check "selector page is up" test -n "$B"
check "page offers the Files box" bash -c "curl -s '$B/api/options' | grep -q '\"file_tools\":true'"
check "page has the CPU threads field" bash -c "curl -s '$B/' | grep -q 'id=\"threads\"'"
resp="$(curl -s -m 300 -X POST "$B/api/start" -H 'Content-Type: application/json' -d "{\"model\":\"$MODEL_ID\",\"backend\":\"cpu\",\"port\":0,\"threads\":4,\"file_tools\":true}")"
CHAT="$(echo "$resp" | grep -o '"url":"[^"]*"' | head -1 | sed 's/"url":"//; s/"$//')"
check "model started with the box ticked" test -n "$CHAT"
CHAT="${CHAT%/}"
check "behavior rules published as the chat system message" bash -c "curl -s '$CHAT/props' | grep -q 'The tool execution was denied'"
check "only the three read tools are served" bash -c "t=\$(curl -s '$CHAT/tools' | grep -o '\"tool\":\"[a-z_]*\"' | sort -u | tr -d '\n'); [ \"\$t\" = '\"tool\":\"file_glob_search\"\"tool\":\"grep_search\"\"tool\":\"read_file\"' ]"
check "read_file reads a file of the pack" bash -c "curl -s -X POST '$CHAT/tools' -H 'Content-Type: application/json' -d '{\"tool\":\"read_file\",\"params\":{\"path\":\"skills/hola.md\"}}' | grep -q MANZANA-PACK"

echo "== stop =="
curl -s -X POST "$B/api/stop" >/dev/null 2>&1
for _ in $(seq 1 15); do kill -0 "$PID" 2>/dev/null || break; sleep 1; done
check "llm-run exited after Stop" bash -c "! kill -0 $PID 2>/dev/null"
PID=""
check "no llama-server left from this test" no_leftovers

echo
if [ "$fails" -eq 0 ]; then echo "SMOKE PASSED"; exit 0; else echo "SMOKE FAILED: $fails check(s)"; exit 1; fi
