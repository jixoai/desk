#!/usr/bin/env bash
# 安装 desk 命令行，并生成一个「固定 node」的启动壳。
#
# 为什么不能只靠 npm 的软链：npm 生成的 bin 用 `#!/usr/bin/env node`，
# 谁在 PATH 前面就用谁。GUI 应用（launchd 只给 /usr/bin:/bin:/usr/sbin:/sbin）
# 和非交互 shell 的 PATH 上往往只有系统自带的旧 node（本机 /usr/local/bin/node 是 v16），
# 而 desk 与它拉起的 screen-relay 都要求 Node >= 22。
#
# 所以这里：挑一个 >= 22 的 node -> 把包装进 prefix -> 写一个把该 node 与它的 bin
# 目录固定下来的启动壳。screen-relay 由用户单独安装或通过 SCREEN_RELAY_BIN 指定。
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

# 4. 自检：desk 启动壳可运行，并使用单独安装的 screen-relay CLI。
"$PREFIX/bin/desk" version

if ! PATH="$NODE_BIN:$PATH" command -v screen-relay >/dev/null 2>&1; then
  SR_PREFIX="$(dirname "$NODE_BIN")"
  echo "==> 安装 screen-relay（串流 CLI，装进 $SR_PREFIX/bin）"
  "$NODE_BIN/npm" install -g --prefix "$SR_PREFIX" screen-relay@latest >/dev/null 2>&1 || true
fi

if SR="$(PATH="$NODE_BIN:$PATH" command -v screen-relay 2>/dev/null)"; then
  SR_VERSION="$(PATH="$NODE_BIN:$PATH" screen-relay --version 2>/dev/null || echo 0)"
  echo "==> screen-relay：$SR_VERSION"
  case "$SR_VERSION" in
    0.0.*|0.1.*)
      echo "警告：$SR_VERSION 可能没有 macOS VideoToolbox 硬件编码，请升级 screen-relay。" >&2
      echo "      升级：$NODE_BIN/npm install -g --prefix $(dirname "$NODE_BIN") screen-relay@latest" >&2 ;;
  esac
  SR_DIR="$(cd "$(dirname "$SR")" && pwd)"
  case "$SR_DIR:" in
    "$NODE_BIN":*) ;;
    *) echo "警告：screen-relay 不在 $NODE_BIN；GUI 启动时可能找不到它。" >&2
       echo "      请将 screen-relay 安装到该 Node prefix，或设置 SCREEN_RELAY_BIN。" >&2 ;;
  esac
  echo "首次串流前需准备本机引擎：screen-relay install --backend macos"
else
  echo "警告：未找到 screen-relay；desk 的屏幕串流依赖它。" >&2
  echo "      安装：$NODE_BIN/npm install -g --prefix $(dirname "$NODE_BIN") screen-relay@latest" >&2
  echo "      或设置 SCREEN_RELAY_BIN 指向已有 CLI。" >&2
fi

echo
echo "已安装：$PREFIX/bin/desk"

case ":$PATH:" in
  *":$PREFIX/bin:"*) ;;
  *) echo "注意：$PREFIX/bin 不在当前 PATH 上，请把它加进 shell 配置。" ;;
esac
