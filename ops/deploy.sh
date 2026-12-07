#!/usr/bin/env bash
# ops/deploy.sh —— 生产发布入口（服务器只拉取镜像 + 换掉 app 容器，流程见 lib/release.sh）。
#
# ⚠️  本脚本的硬边界（不可协商）：
#   - 永不触碰 postgres / redis 容器；
#   - 对 caddy 只做一件事：在 Caddyfile 里切换 reverse_proxy 的目标（app / app-spare）并 reload，
#     不重启、不重建，也不改其它配置；
#   - 永不执行 `docker compose down`（尤其禁止 `down -v`）；
#   - 只允许重建 app，和创建、删除备用实例 app-spare（project 固定 newapi-prod）；
#   - 失败时**不做自动回滚**（生产规则：维护失败只告警），仅打印流量在哪和回滚命令。
#
# 用法：
#   deploy.sh <sha|image-ref> [--image-digest <sha256:...>] [--stop-first] [--drain <秒>] [--check]
#             [--build-local] [--no-backup] [--skip-health]
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib/common.sh
. "$SCRIPT_DIR/lib/common.sh"
# shellcheck source=lib/release.sh
. "$SCRIPT_DIR/lib/release.sh"

# --------------------------- 参数 ---------------------------
ARG_REF=""
ARG_DIGEST=""
BUILD_LOCAL=0

usage() {
  cat <<'USAGE'
用法：deploy.sh <sha|image-ref> [options]

参数：
  <sha|image-ref>            完整40位sha | 7-39位短sha | ghcr.io/<owner>/niu-dali:sha-<sha>
  --image-digest <sha256:..> 期望的镜像 digest；与实际拉取结果不一致则中止（防拉错）
  --check                    只检查前提，不改动任何东西
  --drain <秒>               停旧实例前，最多等它把请求做完多久（默认 900；0 = 不等）
  --stop-first               先停旧版本再起新版本，服务会中断；只在新旧版本不能同时连一个数据库时用
  --build-local              走旧的服务器本机构建路径（exec $LEGACY_BUILD_SCRIPT）
  --no-backup                跳过备份（谨慎使用；生产默认必须备份）
  --skip-health              跳过健康检查等待（只能和 --stop-first 一起用）
  -h, --help                 显示本帮助

流程：解析 → 发布锁 → 环境校验 → 备份 → 拉取 → 备用实例顶班 → 重建 app → 切回 app → 记录
可能要半小时（等进行中的请求做完），请在 tmux 里执行；中途断开后重新执行同一条命令即可接着走完。
USAGE
}

parse_args() {
  while [ "$#" -gt 0 ]; do
    case "$1" in
      -h|--help) usage; exit 0 ;;
      --build-local) BUILD_LOCAL=1; shift ;;
      --no-backup) NO_BACKUP=1; shift ;;
      --skip-health) SKIP_HEALTH=1; shift ;;
      --stop-first) STOP_FIRST=1; shift ;;
      --check) CHECK_ONLY=1; shift ;;
      --drain) [[ "${2:-}" =~ ^[0-9]+$ ]] || die "--drain 需要一个秒数"; DRAIN_SECONDS="$2"; shift 2 ;;
      --image-digest) [ "$#" -ge 2 ] || die "--image-digest 需要一个值"; ARG_DIGEST="$2"; shift 2 ;;
      -*) die "未知参数：${1}（用 --help 查看用法）" ;;
      *) if [ -n "$ARG_REF" ]; then die "只能指定一个 <sha|image-ref>（收到多个）"; fi; ARG_REF="$1"; shift ;;
    esac
  done
  [ -n "$ARG_REF" ] || { usage; die "缺少 <sha|image-ref> 参数"; }
  if [ "$SKIP_HEALTH" -eq 1 ] && [ "$STOP_FIRST" -eq 0 ]; then
    die "--skip-health 只能和 --stop-first 一起用：备用实例没有通过健康检查就不能接流量。"
  fi
}

main() {
  parse_args "$@"
  require_cmd docker
  require_cmd git

  if [ "$BUILD_LOCAL" -eq 1 ]; then
    warn "进入遗留的本机构建路径（--build-local）。注意：本机构建会占用服务器 CPU/内存与磁盘。"
    [ -x "$LEGACY_BUILD_SCRIPT" ] || [ -f "$LEGACY_BUILD_SCRIPT" ] \
      || die "遗留构建脚本不存在：$LEGACY_BUILD_SCRIPT
修复：本机构建路径已迁移出仓库；如在服务器上仍需要，请把 build-image.sh 放回该路径，或改用 GHCR 发布的 deploy.sh <sha>。"
    exec "$LEGACY_BUILD_SCRIPT" "$@"
  fi

  local ref sha
  ref="$(resolve_image_ref "$ARG_REF")"
  # 从 ref 中提取镜像 tag 里的 sha（若有），用于台账；image-ref 直传时可能取不到。
  sha="$(printf '%s' "$ref" | awk -F':sha-' 'NF>1{print $2; exit}')"
  [ -n "$sha" ] || sha="unknown"

  with_publish_lock release_image "$sha" "$ref" "$ARG_DIGEST" releases.log
  [ "$CHECK_ONLY" -eq 1 ] || printf '下一步：运行 ops/prune-images.sh preview 查看可回收镜像。\n'
}

main "$@"
