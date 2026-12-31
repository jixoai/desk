#!/usr/bin/env bash
# 安装 desk 命令行，并生成一个「固定 node」的启动壳。
#
# 为什么不能只靠 npm 的软链：npm 生成的 bin 用 `#!/usr/bin/env node`，
# 谁在 PATH 前面就用谁。GUI 应用（launchd 只给 /usr/bin:/bin:/usr/sbin:/sbin）
# 和非交互 shell 的 PATH 上往往只有系统自带的旧 node（本机 /usr/local/bin/node 是 v16），
# 而 desk 要求 Node >= 22。
#
# 引擎内核随发布包内置（release/bin/<platform>-<arch>/relay-engine 与 viewer/），
# 不再依赖全局 screen-relay CLI；macOS 权限归 desk-engine.app（dev.fde2e.engine）。
#
# 用法：
#   scripts/install-cli.sh                 # 装到 ~/.local（默认）
#   DESK_PREFIX=/opt/homebrew scripts/install-cli.sh
set -euo pipefail

PREFIX="${DESK_PREFIX:-$HOME/.local}"
HERE="$(cd "$(dirname "$0")/.." && pwd)"
SOURCE="${DESK_SOURCE:-$HERE/release}"

if [ ! -d "$SOURCE" ]; then
  echo "找不到发布目录：$SOURCE（先跑 pnpm bundle）" >&2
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
rm -f "$PREFIX/bin/desk"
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
rm -f "$PREFIX/bin/desk"
TMP="$PREFIX/bin/.desk.tmp"
cat > "$TMP" <<LAUNCHER
#!/bin/sh
# fde2e desk 启动壳（由脚本生成，重装会覆盖）。
# 固定安装时选定的 node，并把它自己的 bin 目录补进 PATH。
NODE_BIN="$NODE_BIN"
CLI_JS="$CLI_JS"

PATH="\$NODE_BIN:\$PATH"
export PATH
exec "\$NODE_BIN/node" "\$CLI_JS" "\$@"
LAUNCHER
chmod 755 "$TMP"
mv -f "$TMP" "$PREFIX/bin/desk"

# 4. 自检：壳能跑；macOS 检查 desk-engine.app 是否就位。
"$PREFIX/bin/desk" version

if [ "$(uname -s)" = "Darwin" ]; then
  ENGINE_APP="${DESK_ENGINE_INSTALL_DIR:-/Applications}/desk-engine.app"
  if [ -d "$ENGINE_APP" ]; then
    echo "==> desk-engine.app：$ENGINE_APP（权限归 dev.fde2e.engine）"
  else
    echo "警告：未找到 $ENGINE_APP；macOS 上引擎与系统权限由 desk-engine.app 提供。" >&2
    echo "      安装 desk-engine.app：使用 macOS 发布包，或在源码树跑 apps/desk-engine/scripts/build.sh && apps/desk-engine/scripts/install-engine-app.sh" >&2
  fi
fi

echo
echo "已安装：$PREFIX/bin/desk"
case ":$PATH:" in
  *":$PREFIX/bin:"*) ;;
  *) echo "注意：$PREFIX/bin 不在当前 PATH 上，请把它加进 shell 配置。" ;;
esac
