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
#             [--no-backup] [--skip-health]
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib/common.sh
. "$SCRIPT_DIR/lib/common.sh"
# shellcheck source=lib/release.sh
. "$SCRIPT_DIR/lib/release.sh"

# --------------------------- 参数 ---------------------------
ARG_REF=""
ARG_DIGEST=""

usage() {
  cat <<'USAGE'
用法：deploy.sh <sha|image-ref> [options]

参数：
  <sha|image-ref>            完整40位sha | 7-39位短sha | 团队镜像 :sha-<sha> 或 @sha256:<digest>
  --image-digest <sha256:..> 期望的镜像 digest；与实际拉取结果不一致则中止（防拉错）
  --check                    取锁并检查环境及本地镜像；不拉取、不发布
  --drain <秒>               停旧实例前，最多等它把请求做完多久（默认 900；0 = 不等）
  --stop-first               先停旧版本再起新版本，服务会中断；只在新旧版本不能同时连一个数据库时用
  --build-local              已停用；旧路径无法校验 USD 钱包兼容性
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
      --build-local) die "旧构建路径无法验证 USD 钱包兼容性，请改用团队 CI 镜像。" ;;
      --no-backup) NO_BACKUP=1; shift ;;
      --skip-health) SKIP_HEALTH=1; shift ;;
      --stop-first) STOP_FIRST=1; shift ;;
      --check) CHECK_ONLY=1; shift ;;
      --drain) [[ "${2:-}" =~ ^[0-9]+$ ]] || die "--drain 需要一个秒数"; DRAIN_SECONDS="$2"; shift 2 ;;
      --image-digest)
        [ -n "${2:-}" ] && [ -z "$ARG_DIGEST" ] || die "--image-digest 需要且仅接受一个值"
        ARG_DIGEST="$2"; shift 2 ;;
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

  local ref
  ref="$(resolve_image_ref "$ARG_REF")"
  with_publish_lock release_image "$ref" "$ARG_DIGEST" releases.log
  [ "$CHECK_ONLY" -eq 1 ] || printf '下一步：运行 ops/prune-images.sh preview 查看可回收镜像。\n'
}

main "$@"
