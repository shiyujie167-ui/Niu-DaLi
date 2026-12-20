#!/usr/bin/env bash
# 离线执行真实入口；所有外部服务、锁和备份均为替身，仅在临时目录内写入。
set -euo pipefail
ops="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
repo=ghcr.io/shiyujie167-ui/niu-dali
sha=1234567890123456789012345678901234567890
digest="sha256:$(printf '%064d' 1)"
other="sha256:$(printf '%064d' 2)"
pinned="$repo@$digest"
echo 'image: ${APP_IMAGE}' > "$tmp/compose.yaml"
mkdir "$tmp/bin"
cat > "$tmp/bin/mock" <<'MOCK'
#!/usr/bin/env bash
set -euo pipefail
cmd="${0##*/}"
echo "$cmd $* APP_IMAGE=${APP_IMAGE:-}" >> "$T/trace"
case "$cmd" in
  flock) [ "$CASE" != locked ]; exit ;;
  git|legacy) exit 98 ;;
  backup) [ "$CASE" != backup-failure ] || { echo backup-failed >&2; exit 1; }; echo backup-id; exit ;;
  curl) [ "$CASE" != unhealthy ] || exit 1; echo '{"success":true}'; exit ;;
esac
case "$*" in
  'compose '*' config --services') echo app ;;
  'compose '*' config -q') ;;
  'compose '*' config --format json')
    spare="$APP_IMAGE"
    [ "$CASE" != spare-drift ] || spare=stock
    [ "$CASE" != app-drift ] || APP_IMAGE=stock
    printf '{"services":{"app":{"image":"%s"},"app-spare":{"image":"%s"}}}\n' "$APP_IMAGE" "$spare" ;;
  'container inspect '*app-spare-1) [ -f "$T/spare" ] ;;
  'container inspect '*app-1) ;;
  'inspect '*com.docker.compose.project*) echo newapi-prod ;;
  'inspect '*State.Health*) echo healthy ;;
  'inspect '*State.Running*) echo false ;;
  'inspect '*Config.Image*) echo unknown ;;
  'ps -a '*) ;;
  'exec '*' cat /etc/caddy/Caddyfile') cat "$T/Caddyfile" ;;
  'exec '*2019/config/) awk '{print "{\"dial\":\"" $2 "\"}"}' "$T/Caddyfile" ;;
  'exec '*api/status) echo '{"success":true}' ;;
  'exec '*' caddy reload '*) ;;
  'pull '*) echo "Digest: $DIGEST" ;;
  'image inspect '*RepoDigests*)
    [ "$CASE" != absent ] || exit 1
    echo "another/repo@$OTHER"
    [ "$CASE" = no-digest ] || echo "$REPO@$DIGEST"
    if [ "$CASE" = multiple ]; then echo "$REPO@$OTHER"; fi ;;
  'image inspect '*io.niudali.usd-wallet-guard*)
    [ "${!#}" = "$REPO@$DIGEST" ] || exit 92
    case "$CASE" in
      stock) echo 'linux/amd64 ""' "$SHA" ;;
      wrong) echo 'linux/amd64 "0"' "$SHA" ;;
      revision) echo 'linux/amd64 "1"' 2222222222222222222222222222222222222222 ;;
      platform) echo 'linux/arm64 "1"' "$SHA" ;;
      unreadable) exit 1 ;;
      *) echo 'linux/amd64 "1"' "$SHA" ;;
    esac ;;
  'compose '*' up '*)
    if [ "${!#}" = app-spare ]; then touch "$T/spare"; fi ;;
  'rm '*app-spare-1) rm "$T/spare" ;;
  *) echo "未模拟的调用：$*" >&2; exit 97 ;;
esac
MOCK
chmod +x "$tmp/bin/mock"
for cmd in docker git legacy backup flock curl; do ln -s mock "$tmp/bin/$cmd"; done

fail() { cat "$tmp/out" "$tmp/trace" >&2; echo "FAIL: $*" >&2; exit 1; }
run() {
  local mode="$1" scenario="$2" entry="$3" status=0
  local previous="old" ledger="releases.log"
  [ "$entry" = deploy ] || ledger=rollbacks.log
  [ "$scenario" != previous ] || previous="$repo@$other"
  shift 3
  echo "APP_IMAGE=$previous" > "$tmp/.env"
  echo 'reverse_proxy app:3000' > "$tmp/Caddyfile"
  : > "$tmp/trace"
  env -i PATH="$tmp/bin:/usr/bin:/bin" CASE="$scenario" T="$tmp" REPO="$repo" SHA="$sha" DIGEST="$digest" OTHER="$other" \
    OPS_ENV_FILE="$tmp/unused" COMPOSE_DIR="$tmp" LOCK_DIR="$tmp" RELEASES_DIR="$tmp" \
    BACKUP_SCRIPT="$tmp/bin/backup" LEGACY_BUILD_SCRIPT="$tmp/bin/legacy" SPARE_FRONTEND_IP=unused \
    SWITCH_SETTLE_SECONDS=0 HEALTH_TIMEOUT_SECONDS=2 \
    bash "$ops/$entry.sh" "$@" > "$tmp/out" 2>&1 || status=$?
  if [[ " $* " == *" --check "* ]]; then
    ! grep -Eq '^(docker pull|backup) ' "$tmp/trace" || fail "--check 拉取镜像或执行备份"
  fi
  if [ "$mode" = ok ]; then
    [ "$status" = 0 ] || fail "$scenario $entry $*"
    grep -q '^backup ' "$tmp/trace" && grep -q '^curl ' "$tmp/trace" || fail "缺备份或健康检查"
    grep -Fxq "APP_IMAGE=$pinned" "$tmp/.env" || fail "未固定 .env"
    grep ' up ' "$tmp/trace" | grep -vF "APP_IMAGE=$pinned" && fail "使用可变 tag 启动"
    grep -q ' up .* app APP_IMAGE=' "$tmp/trace" || fail "未重建主实例"
    tail -1 "$tmp/$ledger" | grep -Fq "sha=$sha ref=" || fail "未记录完整 SHA"
    tail -1 "$tmp/$ledger" | grep -Fq "digest=$digest backup=backup-id prev=$previous" || fail "台账缺失"
  elif [ "$scenario" = unhealthy ]; then
    [ "$status" != 0 ] && grep -Fq "没有通过健康检查" "$tmp/out" || fail "健康异常仍完成发布"
    grep -Fxq "APP_IMAGE=$previous" "$tmp/.env" || fail "未通过健康检查就写入 .env"
  else
    if [ "$mode" = check ]; then
      [ "$status" = 0 ] && grep -q 'io.niudali.usd-wallet-guard' "$tmp/trace" || fail "check 未校验镜像"
    else
      [ "$status" != 0 ] && grep -Fq "$mode" "$tmp/out" || fail "应拒绝：$scenario $entry $*"
    fi
    grep -Fxq "APP_IMAGE=$previous" "$tmp/.env" || fail ".env 被修改"
    grep -Fxq 'reverse_proxy app:3000' "$tmp/Caddyfile" || fail "Caddyfile 被修改"
    ! grep -Eq '^(docker (stop|rm)|legacy)| up | caddy reload ' "$tmp/trace" || fail "提前变更运行态"
  fi
  echo "PASS: $mode $scenario $entry $*"
}

for entry in deploy rollback; do
  run 'USD' stock "$entry" "$sha"
  run 'USD' stock "$entry" "$sha" --stop-first --no-backup
  run 'USD' stock "$entry" "$sha" --check
  run 'USD' wrong "$entry" "$sha" --stop-first
  run 'USD' unreadable "$entry" "$sha" --check
  run 'digest' absent "$entry" "$sha" --check
  run 'digest' no-digest "$entry" "$sha"
  run 'digest' good "$entry" "$sha" --image-digest "$other"
  run 'digest' multiple "$entry" "$sha"
  run 'revision' revision "$entry" "$sha"
  run 'USD' platform "$entry" "$sha"
  run 'app-spare 未使用' spare-drift "$entry" "$sha"
  run 'app 未使用' app-drift "$entry" "$sha" --stop-first
  run '发布锁超时' locked "$entry" "$sha"
  run 'backup-failed' backup-failure "$entry" "$sha"
  run '团队仓库' good "$entry" "ghcr.io/other/niu-dali:sha-$sha"
  run check good "$entry" "$sha" --check
  run check good "$entry" "${sha:0:12}" --check
  run ok multiple "$entry" "$sha" --image-digest "$digest"
  grep -q ' up .* app-spare APP_IMAGE=' "$tmp/trace" || fail '未启动备用实例'
  run ok previous "$entry" "$pinned" --stop-first
  run fail unhealthy "$entry" "$sha" --stop-first
done
run 'USD' stock deploy "$sha" --build-local
run 'USD' stock deploy "$sha" --stop-first --skip-health --no-backup
