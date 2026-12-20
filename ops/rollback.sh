#!/usr/bin/env bash
# ops/rollback.sh —— 回滚到指定的旧镜像（流程与 deploy.sh 相同，见 lib/release.sh）。
#
# ⚠️  第一步：本脚本**不回滚数据库**。在执行前必须人工核对旧应用与当前数据库 schema 的兼容性，
#         否则可能出现数据损坏。schema 兼容性判断由发布操作人负责。
#
# 硬边界与 deploy.sh 相同。
#
# 用法：
#   rollback.sh <prev-sha|image-ref> [--image-digest <sha256:...>] [--stop-first] [--drain <秒>] [--check] [--no-backup]
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=lib/common.sh
. "$SCRIPT_DIR/lib/common.sh"
# shellcheck source=lib/release.sh
. "$SCRIPT_DIR/lib/release.sh"

ARG_REF=""
ARG_DIGEST=""

usage() {
  cat <<'USAGE'
用法：rollback.sh <prev-sha|image-ref> [options]

参数：
  <prev-sha|image-ref>   要回滚到的旧版本：完整40位sha | 7-39位短sha | 团队镜像 :sha-<sha> 或 @sha256:<digest>
  --image-digest <sha256:..> 期望的镜像 digest；不一致则中止
  --check                取锁并检查环境及本地镜像；不拉取、不回滚
  --drain <秒>           停旧实例前，最多等它把请求做完多久（默认 900；0 = 不等，最快）
  --stop-first           先停当前版本再起旧版本，服务会中断；只在两个版本不能同时连一个数据库时用
  --no-backup            跳过备份（谨慎使用；回滚默认也先备份）
  -h, --help             显示本帮助

注意：
  - 本脚本不回滚数据库；执行前必须核对旧应用与当前数据库 schema 的兼容性。
  - 发布中断、流量停在备用实例上时，也用本脚本回到旧版本。
USAGE
}

parse_args() {
  while [ "$#" -gt 0 ]; do
    case "$1" in
      -h|--help) usage; exit 0 ;;
      --image-digest)
        [ -n "${2:-}" ] && [ -z "$ARG_DIGEST" ] || die "--image-digest 需要且仅接受一个值"
        ARG_DIGEST="$2"; shift 2 ;;
      --no-backup) NO_BACKUP=1; shift ;;
      --stop-first) STOP_FIRST=1; shift ;;
      --check) CHECK_ONLY=1; shift ;;
      --drain) [[ "${2:-}" =~ ^[0-9]+$ ]] || die "--drain 需要一个秒数"; DRAIN_SECONDS="$2"; shift 2 ;;
      -*) die "未知参数：${1}（用 --help 查看用法）" ;;
      *) if [ -n "$ARG_REF" ]; then die "只能指定一个 <prev-sha|image-ref>（收到多个）"; fi; ARG_REF="$1"; shift ;;
    esac
  done
  [ -n "$ARG_REF" ] || { usage; die "缺少 <prev-sha|image-ref> 参数"; }
}

main() {
  parse_args "$@"
  require_cmd docker
  require_cmd git

  warn "回滚前请务必核对：旧应用（${ARG_REF}）与当前数据库 schema 的兼容性。本脚本**不回滚数据库**。"

  local ref
  ref="$(resolve_image_ref "$ARG_REF")"
  with_publish_lock release_image "$ref" "$ARG_DIGEST" rollbacks.log
}

main "$@"
