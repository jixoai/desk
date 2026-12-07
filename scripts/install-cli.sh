#!/usr/bin/env bash
# 安装 desk 命令行，并生成一个「固定 node」的启动壳。
#
# 为什么不能只靠 npm 的软链：npm 生成的 bin 用 `#!/usr/bin/env node`，
# 谁在 PATH 前面就用谁。GUI 应用（launchd 只给 /usr/bin:/bin:/usr/sbin:/sbin）
# 和非交互 shell 的 PATH 上往往只有系统自带的旧 node（本机 /usr/local/bin/node 是 v16），
# 而 desk 与它拉起的 screen-relay 都要求 Node >= 20。
#
# 所以这里：挑一个 >= 20 的 node -> 把包装进 prefix -> 写一个把该 node 与它的 bin
# 目录固定下来的启动壳。screen-relay 不随 desk 打包，需要能在 PATH 上找到，
# 因此壳里把 node 的 bin 目录放在最前。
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

# 1. 挑一个 Node >= 20：先 shell 里的，再常见安装位。
NODE=""
for candidate in \
  "$(command -v node 2>/dev/null || true)" \
  /opt/homebrew/bin/node \
  /usr/local/bin/node \
  "$HOME/.vite-plus/bin/node" \
  "$HOME/.local/bin/node"; do
  [ -n "$candidate" ] && [ -x "$candidate" ] || continue
  if [ "$(major_of "$candidate")" -ge 20 ]; then NODE="$candidate"; break; fi
done
if [ -z "$NODE" ]; then
  echo "需要 Node >= 20：请先安装新版 Node（brew install node）" >&2
  exit 1
fi
NODE_BIN="$(cd "$(dirname "$NODE")" && pwd)"
echo "==> 使用 Node：$NODE（$("$NODE" --version)）"

# 2. 安装包本体。
echo "==> 安装到：$PREFIX"
npm install -g --prefix "$PREFIX" "$SOURCE" >/dev/null
CLI_JS="$PREFIX/lib/node_modules/@fde2e/desk/dist/desk.js"
if [ ! -f "$CLI_JS" ]; then
  echo "安装后找不到 $CLI_JS" >&2
  exit 1
fi

# 3. 用启动壳覆盖 npm 的软链。
mkdir -p "$PREFIX/bin"
cat > "$PREFIX/bin/desk" <<LAUNCHER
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
chmod 755 "$PREFIX/bin/desk"

# 4. 自检：壳能跑，且 screen-relay 找得到。
"$PREFIX/bin/desk" version
if ! PATH="$NODE_BIN:$PATH" command -v screen-relay >/dev/null 2>&1; then
  echo "提示：没在 PATH 找到 screen-relay；desk 需要它做屏幕串流。" >&2
  echo "      可先安装：npm i -g screen-relay（用同一个 node）" >&2
fi

echo
echo "已安装：$PREFIX/bin/desk"
case ":$PATH:" in
  *":$PREFIX/bin:"*) ;;
  *) echo "注意：$PREFIX/bin 不在当前 PATH 上，请把它加进 shell 配置。" ;;
esac
