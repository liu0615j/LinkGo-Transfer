#!/usr/bin/env bash
# 链行互传 Windows 单文件版打包：go test + Windows 交叉 vet + GUI 子系统 exe。
# 用法：packaging/build-windows.sh（成品进 ~/workspace/your_files/）
set -euo pipefail

VERSION="0.1.23"
EXE_NAME="LinkGo-Transfer-Windows-${VERSION}.exe"
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

GO="${GO:-}"
if [ -z "$GO" ]; then
  if [ -x "$HOME/workspace/homeguardian-rewrite/tools/go/bin/go" ]; then
    GO="$HOME/workspace/homeguardian-rewrite/tools/go/bin/go"
  else
    GO="$(command -v go || true)"
  fi
fi
[ -n "$GO" ] && [ -x "$GO" ] || { echo "找不到 Go 工具链" >&2; exit 1; }

OUTPUT_DIR="${OUTPUT_DIR:-$HOME/workspace/your_files}"
mkdir -p "$ROOT/.cache/go-build" "$ROOT/.cache/gopath" "$ROOT/.cache/tmp" "$OUTPUT_DIR"
export GOCACHE="$ROOT/.cache/go-build" GOPATH="$ROOT/.cache/gopath" \
  TMPDIR="$ROOT/.cache/tmp" GOTMPDIR="$ROOT/.cache/tmp" CGO_ENABLED=0
# 有 vendor/ 就离线用 vendored 依赖；没有（如刚克隆仓库）就按 go.mod/go.sum 下载依赖。
if [ -d "$ROOT/vendor" ]; then export GOPROXY=off; fi

APP_VERSION="$(grep -o 'AppVersion = "[^"]*"' main.go | head -1 | cut -d'"' -f2)"
[ "$APP_VERSION" = "$VERSION" ] || { echo "错误：AppVersion=$APP_VERSION 与打包 VERSION=$VERSION 不符" >&2; exit 1; }
[ ! -e "$OUTPUT_DIR/$EXE_NAME" ] || { echo "错误：成品已存在，不覆盖：$OUTPUT_DIR/$EXE_NAME" >&2; exit 1; }

# 图标/版本资源（resource_windows_amd64.syso）已在仓库里，改图标时用
# goversioninfo -icon=icon.ico -o=resource_windows_amd64.syso versioninfo.json 重新生成。

"$GO" vet ./...
"$GO" test ./... -count=1
GOOS=windows GOARCH=amd64 "$GO" vet ./...

GOOS=windows GOARCH=amd64 "$GO" build -trimpath \
  -ldflags "-s -w -H windowsgui" -o "$OUTPUT_DIR/$EXE_NAME.part" .
mv "$OUTPUT_DIR/$EXE_NAME.part" "$OUTPUT_DIR/$EXE_NAME"
ls -l "$OUTPUT_DIR/$EXE_NAME"
sha256sum "$OUTPUT_DIR/$EXE_NAME"
echo "提醒：未签名，SmartScreen 会弹「更多信息→仍要运行」；第一次打开防火墙要点「允许访问」。"
