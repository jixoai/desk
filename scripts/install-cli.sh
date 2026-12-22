#!/usr/bin/env bash
# 安装 desk 命令行，并生成一个「固定 node」的启动壳。
#
# 为什么不能只靠 npm 的软链：npm 生成的 bin 用 `#!/usr/bin/env node`，
# 谁在 PATH 前面就用谁。GUI 应用（launchd 只给 /usr/bin:/bin:/usr/sbin:/sbin）
# 和非交互 shell 的 PATH 上往往只有系统自带的旧 node（本机 /usr/local/bin/node 是 v16），
# 而 desk 与它拉起的 screen-relay 都要求 Node >= 22。
#
# 所以这里：挑一个 >= 22 的 node -> 把包装进 prefix -> 写一个把该 node 与它的 bin
# 目录固定下来的启动壳。desk 发布包已自带锁定的 screen-relay codec CLI 与源码，
# 这里同时为 desk 和 screen-relay 写入固定 Node 的启动壳。
#
# 用法：
#   scripts/install-cli.sh                 # 装到 ~/.local（默认）
#   DESK_PREFIX=/opt/homebrew scripts/install-cli.sh
set -euo pipefail

PREFIX="${DESK_PREFIX:-$HOME/.local}"
HERE="$(cd "$(dirname "$0")/.." && pwd)"
SOURCE="${DESK_SOURCE:-$HERE/release}"

if [ ! -d "$SOURCE" ]; then
  echo "找不到发布目录：$SOURCE（先跑 npm run release:bundle）" >&2
  exit 1
fi

major_of() {
  "$1" -p 'process.versions.node.split(".")[0]' 2>/dev/null || echo 0
}

# 1. 挑一个 Node >= 22：先 shell 里的，再常见安装位。
NODE=""
for candidate in \
  "$(command -v node 2>/dev/null || true)" \
  /opt/homebrew/bin/node \
  /usr/local/bin/node \
  "$HOME/.vite-plus/bin/node" \
  "$HOME/.local/bin/node"; do
  [ -n "$candidate" ] && [ -x "$candidate" ] || continue
  if [ "$(major_of "$candidate")" -ge 22 ]; then NODE="$candidate"; break; fi
done
if [ -z "$NODE" ]; then
  echo "需要 Node >= 22：请先安装新版 Node（brew install node）" >&2
  exit 1
fi
NODE_BIN="$(cd "$(dirname "$NODE")" && pwd)"
echo "==> 使用 Node：${NODE}（$("$NODE" --version)）"

# 2. 安装包本体。
echo "==> 安装到：$PREFIX"
# 启动壳是我们后来写的普通文件，npm 想在同一路径建 bin 软链会因为 EEXIST 直接失败。
# 先清掉旧壳与旧包，安装才是幂等的；先 pack 成 tarball 再安装，避免 npm
# 对本地目录创建指向 release/ 的符号链接后漏装 runtime 依赖（如 ws）。
rm -f "$PREFIX/bin/desk" "$PREFIX/bin/screen-relay"
PACK_DIR="$(mktemp -d)"
trap 'rm -rf "$PACK_DIR"' EXIT
TARBALL="$("$NODE_BIN/npm" pack --silent --pack-destination "$PACK_DIR" "$SOURCE" | tail -n 1)"
"$NODE_BIN/npm" install -g --prefix "$PREFIX" --no-audit --no-fund "$PACK_DIR/$TARBALL" >/dev/null
CLI_JS="$PREFIX/lib/node_modules/@fde2e/desk/dist/desk.js"
if [ ! -f "$CLI_JS" ]; then
  echo "安装后找不到 $CLI_JS" >&2
  exit 1
fi

# 3. 用启动壳覆盖 npm 的软链。
mkdir -p "$PREFIX/bin"
# npm 刚建的 bin 是指向包源文件的软链；直接 cat > 会把壳写进 dist/desk.js，
# 发布产物被覆盖后下次启动直接 SyntaxError。先删链接，写临时文件再 mv。
rm -f "$PREFIX/bin/desk"
TMP="$PREFIX/bin/.desk.tmp"
cat > "$TMP" <<LAUNCHER
#!/bin/sh
# fde2e desk 启动壳（由脚本生成，重装会覆盖）。
# 固定安装时选定的 node，并把它的 bin 目录补进 PATH，
# 让 desk 与它拉起的 screen-relay 用同一个运行时、且不依赖登录 shell 的 PATH。
NODE_BIN="$NODE_BIN"
CLI_JS="$CLI_JS"

PATH="\$NODE_BIN:\$PATH"
export PATH
exec "\$NODE_BIN/node" "\$CLI_JS" "\$@"
LAUNCHER
chmod 755 "$TMP"
mv -f "$TMP" "$PREFIX/bin/desk"

# 4. 自检打包的 screen-relay codec CLI。bundle-release 已将精确 source SHA
#    对应的 CLI 与引擎源码一并打入 desk npm 包，不依赖 PATH 中其他副本。
"$PREFIX/bin/desk" version

SCREEN_RELAY_REVISION="ac44b348deae5809c47c7fb75c1d5c4711f8486f"
SCREEN_RELAY_ROOT="$PREFIX/lib/node_modules/@fde2e/desk/node_modules/screen-relay"
SCREEN_RELAY_JS="$SCREEN_RELAY_ROOT/dist/cli/relay.mjs"
INSTALLED_SCREEN_RELAY_REVISION="$(cat "$PREFIX/lib/node_modules/@fde2e/desk/engine-source-revision.txt" 2>/dev/null || true)"
if [ "$INSTALLED_SCREEN_RELAY_REVISION" != "$SCREEN_RELAY_REVISION" ] || [ ! -f "$SCREEN_RELAY_JS" ]; then
  echo "desk npm 包缺少锁定的 screen-relay source ${SCREEN_RELAY_REVISION:0:7}" >&2
  exit 1
fi
if ! "$NODE_BIN/node" "$SCREEN_RELAY_JS" up --help 2>&1 | grep -q -- '--codec'; then
  echo "screen-relay CLI 没有 codec lane 支持" >&2
  exit 1
fi

# npm 生成的 bin 会用 PATH 上第一个 node。写稳定壳，保证手动运行 screen-relay
# 也使用 desk 安装时选定的 Node，与 GUI / launchd 进程保持一致。
SCREEN_RELAY_TMP="$PREFIX/bin/.screen-relay.tmp"
cat > "$SCREEN_RELAY_TMP" <<LAUNCHER
#!/bin/sh
NODE_BIN="$NODE_BIN"
SCREEN_RELAY_JS="$SCREEN_RELAY_JS"
PATH="\$NODE_BIN:\$PATH"
export PATH
exec "\$NODE_BIN/node" "\$SCREEN_RELAY_JS" "\$@"
LAUNCHER
chmod 755 "$SCREEN_RELAY_TMP"
mv -f "$SCREEN_RELAY_TMP" "$PREFIX/bin/screen-relay"
echo "==> screen-relay：$("$NODE_BIN/node" "$SCREEN_RELAY_JS" --version 2>/dev/null || echo version unavailable) (source ${SCREEN_RELAY_REVISION:0:7})"
echo "首次串流前需编译本机引擎（约 1~2 分钟）：screen-relay install --backend macos"

echo
echo "已安装：$PREFIX/bin/desk"

case ":$PATH:" in
  *":$PREFIX/bin:"*) ;;
  *) echo "注意：$PREFIX/bin 不在当前 PATH 上，请把它加进 shell 配置。" ;;
esac
