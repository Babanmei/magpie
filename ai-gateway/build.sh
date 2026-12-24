#!/usr/bin/env bash
# 编译 magpie 网关为独立二进制。
# 用法：./build.sh                       # 默认 darwin/arm64
#       GOOS=linux GOARCH=amd64 ./build.sh
#       OUT=/path/to/server ./build.sh
# 运行时不内嵌 .env：二进制会自动读取 当前目录 / 可执行文件同目录 / 上级目录 的 .env。
set -euo pipefail

ROOT="$(cd "$(dirname "$0")" && pwd)"
GO_BIN="${GO_BIN:-$(command -v go || echo /usr/local/go/bin/go)}"
GOOS="${GOOS:-darwin}"
GOARCH="${GOARCH:-arm64}"
OUT="${OUT:-$ROOT/bin/magpie-gateway}"

echo "==> Go: $GO_BIN"
"$GO_BIN" version

# 1. 构建前端（embed 需要 static/index.html；NODE_ENV=production 会跳过 devDependencies，故显式 --include=dev）
if [[ ! -f "$ROOT/web/static/index.html" || ! -x "$ROOT/web/node_modules/.bin/tsc" ]]; then
  echo "==> 安装前端依赖并构建"
  (cd "$ROOT/web" && npm install --include=dev --no-audit --no-fund && npm run build)
else
  echo "==> 前端已构建，跳过（强制重建：rm web/static/index.html 后重跑）"
fi

# 2. 编译 Go（GOTOOLCHAIN=auto 自动匹配 go.mod 要求的版本；下载慢可设 GOPROXY=https://proxy.golang.org,direct）
echo "==> 编译 $GOOS/$GOARCH -> $OUT"
mkdir -p "$(dirname "$OUT")"
(
  cd "$ROOT"
  GOOS="$GOOS" GOARCH="$GOARCH" CGO_ENABLED=0 \
    GOTOOLCHAIN=auto GOPROXY="${GOPROXY:-https://proxy.golang.org,direct}" \
    "$GO_BIN" build -trimpath -ldflags="-s -w" -o "$OUT" ./cmd/server
)

echo "==> 完成：$OUT"
file "$OUT"

if [[ -f "$ROOT/.env" ]]; then
  echo "==> 已检测到 .env（运行时自动读取，不嵌入二进制）"
else
  echo "==> 未找到 .env：请 cp .env.example .env 并填写 service_role key、DATABASE_URL、主密钥"
fi
echo "    运行：$OUT"
