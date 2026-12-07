#!/usr/bin/env bash
# ops/lib/release.sh —— deploy.sh 与 rollback.sh 共用的换版本流程（在 common.sh 之后 source）。
#
# 默认流程（备用实例顶班，不中断服务）：
#   1. 用新镜像启动备用实例 app-spare，等它健康；
#   2. 让 Caddy 把流量交给 app-spare（caddy reload，进行中的请求不受影响）；
#   3. 等 app 上的请求做完再停，用新镜像重建 app，等它健康；
#   4. 让 Caddy 把流量交回 app，等 app-spare 上的请求做完，删除 app-spare。
#
# 任何一步失败或被打断，流量都停在一个健康的实例上；重新执行 deploy.sh 或
# rollback.sh 会接着走完。失败时不自动回滚（生产规则：只告警）。
#
# --stop-first 流程（有中断）：先停旧版本，再起新版本。只在两个版本不能同时连
# 一个数据库时使用。

CADDY_CONTAINER="${CADDY_CONTAINER:-newapi-prod-caddy-1}"
CADDYFILE="${CADDYFILE:-$COMPOSE_DIR/Caddyfile}"

# 服务名由 compose.spare.yaml 决定，不可覆盖。
SPARE_SERVICE="app-spare"
SPARE_CONTAINER="${COMPOSE_PROJECT_NAME}-${SPARE_SERVICE}-1"
SPARE_COMPOSE_FILE="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/compose.spare.yaml"
SPARE_FRONTEND_IP="${SPARE_FRONTEND_IP:-}"

# 停掉一个实例前，最多等它把进行中的请求做完多久。
DRAIN_SECONDS="${DRAIN_SECONDS:-900}"
# 切换流量后，Caddy 的旧连接还会在一两秒内送来少量新请求；等过这段再停旧实例。
SWITCH_SETTLE_SECONDS="${SWITCH_SETTLE_SECONDS:-5}"

# 由 deploy.sh / rollback.sh 的参数改写。
STOP_FIRST=0
SKIP_HEALTH=0
NO_BACKUP=0
CHECK_ONLY=0

# 供 explain_failure 使用。
PREV_REF=""
BACKUP_ID="none"

# --------------------------- .env ---------------------------
# 只改写 APP_IMAGE= 这一行，其余行一字不动。
rewrite_app_image() {
  local new_ref="$1"
  local env_file="$COMPOSE_DIR/.env"
  local backup
  local tmp

  # 先声明再赋值：避免 local 的返回码掩蔽命令替换的返回码（SC2155），使 set -e 能在失败时生效。
  backup="${env_file}.bak.$(date -u +%Y%m%dT%H%M%SZ)" \
    || die "生成 .env 备份文件名失败（date 命令异常）。修复：确认系统 date 可用后重试。"

  cp -a "$env_file" "$backup"
  log "已备份 .env → $backup"

  tmp="$(mktemp "${env_file}.tmp.XXXXXX")"
  awk -v ref="$new_ref" '
    BEGIN { done = 0 }
    /^APP_IMAGE=/ { print "APP_IMAGE=" ref; done = 1; next }
    { print }
    END { if (!done) print "APP_IMAGE=" ref }
  ' "$env_file" > "$tmp"

  # 尽力保留原文件权限；失败不致命。
  chmod --reference="$env_file" "$tmp" 2>/dev/null || true
  mv -f "$tmp" "$env_file"
  ok "已原子更新 $env_file 的 APP_IMAGE → $new_ref"
}

read_current_app_image() {
  local env_file="$COMPOSE_DIR/.env"
  awk -F= '/^APP_IMAGE=/{ sub(/^APP_IMAGE=/, ""); print; exit }' "$env_file"
}

# --------------------------- 备份 ---------------------------
# run_backup —— 执行备份脚本，把它输出的最后一行记入 BACKUP_ID。
run_backup() {
  if [ "$NO_BACKUP" -eq 1 ]; then
    warn "已跳过备份（--no-backup）。生产发布强烈建议保留备份。"
    return
  fi
  [ -f "$BACKUP_SCRIPT" ] || die "备份脚本不存在：$BACKUP_SCRIPT
修复：生产发布必须能备份。请确认 ops/backup.sh 存在并可执行，或用 --no-backup（不推荐）。"
  log "执行备份：$BACKUP_SCRIPT"
  local backup_out
  backup_out="$("$BACKUP_SCRIPT")"
  printf '%s\n' "$backup_out"
  BACKUP_ID="$(printf '%s\n' "$backup_out" | awk 'NF{last=$0} END{print last}')"
  [ -n "$BACKUP_ID" ] || BACKUP_ID="unknown"
  ok "备份完成，标识：$BACKUP_ID"
}

# --------------------------- 健康等待 ---------------------------
wait_healthy() {
  local container="$1" deadline status=""
  deadline=$(( $(date +%s) + HEALTH_TIMEOUT_SECONDS ))
  log "等待容器 $container 变为 healthy（上限 ${HEALTH_TIMEOUT_SECONDS}s）..."

  while [ "$(date +%s)" -lt "$deadline" ]; do
    status="$(docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$container" 2>/dev/null || printf 'missing')"
    case "$status" in
      healthy) break ;;
      *) sleep 1 ;;
    esac
  done
  [ "$status" = "healthy" ] || { warn "容器 $container 健康状态：${status}（未达 healthy）"; return 1; }
  ok "容器 $container 状态：healthy"
}

wait_app_ready() {
  require_cmd curl
  wait_healthy "$APP_CONTAINER" || return 1
  local body
  body="$(curl -fsS "$HEALTH_URL_LOCAL" 2>/dev/null || true)"
  if [[ "$body" =~ \"success\"[[:space:]]*:[[:space:]]*true ]]; then
    ok "健康接口 $HEALTH_URL_LOCAL 返回 \"success\": true"
  else
    warn "健康接口 $HEALTH_URL_LOCAL 未断言到 \"success\": true。响应：${body:0:200}"
    return 1
  fi
}

# --------------------------- 流量 ---------------------------
# traffic_target —— Caddy 正在把网关流量交给谁：输出 app 或 app-spare；看不出来则返回 1。
# 读 Caddy 正在运行的配置，不读文件：文件可能改了还没有 reload。
traffic_target() {
  local found
  found="$(docker exec "$CADDY_CONTAINER" wget -qO- -T 5 http://127.0.0.1:2019/config/ 2>/dev/null \
    | grep -oE "\"dial\":\"(${APP_SERVICE}|${SPARE_SERVICE}):3000\"" | sort -u | cut -d'"' -f4)" || true
  case "$found" in
    "${APP_SERVICE}:3000"|"${SPARE_SERVICE}:3000") printf '%s\n' "${found%:3000}" ;;
    *) return 1 ;;
  esac
}

reload_caddy() {
  local output
  output="$(docker exec "$CADDY_CONTAINER" caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile 2>&1)" \
    || { warn "caddy reload 失败：${output}"; return 1; }
}

# switch_traffic <from> <to> —— 让 Caddy 把流量从一个实例交给另一个。
# 失败时恢复原来的 Caddyfile 并返回 1，流量不变。
switch_traffic() {
  local from="$1" to="$2" body
  body="$(docker exec "$CADDY_CONTAINER" wget -qO- -T 5 "http://${to}:3000/api/status" 2>/dev/null || true)"
  [[ "$body" =~ \"success\"[[:space:]]*:[[:space:]]*true ]] \
    || { warn "Caddy 访问 ${to}:3000 失败，没有切换流量。"; return 1; }

  # 先写到旁边检查，再覆盖内容。Caddyfile 是单文件挂载，只能原地写：
  # 用 mv 换文件，容器里看到的仍是旧文件。
  sed -E "s/^([[:space:]]*reverse_proxy[[:space:]]+)${from}:3000([[:space:]]|\$)/\1${to}:3000\2/" "$CADDYFILE" > "$CADDYFILE.next" \
    && grep -qE "^[[:space:]]*reverse_proxy[[:space:]]+${to}:3000([[:space:]]|\$)" "$CADDYFILE.next" \
    && cp -p "$CADDYFILE" "$CADDYFILE.before-switch" \
    || { warn "改写 $CADDYFILE 失败，没有切换流量。"; return 1; }
  cat "$CADDYFILE.next" > "$CADDYFILE"
  rm -f "$CADDYFILE.next"

  if ! reload_caddy || [ "$(traffic_target)" != "$to" ]; then
    cat "$CADDYFILE.before-switch" > "$CADDYFILE"
    reload_caddy || warn "恢复原来的 Caddyfile 后 reload 仍失败，请人工检查 $CADDY_CONTAINER。"
    warn "切换失败，流量仍在 $(traffic_target || printf '未知')。"
    return 1
  fi
  ok "流量已从 $from 切到 $to"
  sleep "$SWITCH_SETTLE_SECONDS"
}

# --------------------------- 停实例 ---------------------------
# drain_and_stop <container> <seconds> —— 等容器里进行中的请求做完再停，最多等 <seconds> 秒。
drain_and_stop() {
  local container="$1" seconds="$2"
  [ "$(docker inspect --format '{{.State.Running}}' "$container" 2>/dev/null)" = "true" ] || return 0

  # 程序自己也有等待上限（SHUTDOWN_TIMEOUT_SECONDS，不设为 120），比 <seconds> 短时以它为准。
  local own_limit
  own_limit="$(docker inspect --format '{{range .Config.Env}}{{println .}}{{end}}' "$container" | sed -n 's/^SHUTDOWN_TIMEOUT_SECONDS=//p')"
  [ "${own_limit:-120}" -ge "$seconds" ] \
    || warn "$container 的 SHUTDOWN_TIMEOUT_SECONDS 是 ${own_limit:-120}，实际最多只等这么久。"

  log "等待 $container 上的请求做完（上限 ${seconds}s）..."
  local started=$SECONDS waited=0 stopper
  # 关掉继承的发布锁：脚本被打断时，留下的 docker stop 不能挡住下一次发布。
  docker stop -t "$seconds" "$container" >/dev/null 9>&- &
  stopper=$!
  while kill -0 "$stopper" 2>/dev/null; do
    sleep 1
    waited=$((SECONDS - started))
    if [ $((waited % 30)) -eq 0 ]; then
      # 0BB8 = 端口 3000，01 = ESTABLISHED；Caddy 到应用是一个连接一个请求。
      log "  已等 ${waited}s，还有 $(docker exec "$container" awk '$2 ~ /:0BB8$/ && $4 == "01"' /proc/net/tcp /proc/net/tcp6 2>/dev/null | wc -l | tr -d ' ') 个请求"
    fi
  done
  wait "$stopper" || die "停止容器 $container 失败。"

  if [ "$(docker inspect --format '{{.State.ExitCode}}' "$container")" = "137" ]; then
    warn "$container 等满 ${seconds}s 仍有请求没做完，已强制结束。"
  else
    ok "$container 已停止，用时 ${waited}s"
  fi
}

# --------------------------- 备用实例 ---------------------------
# compose_spare <image-ref> <compose 参数...> —— 叠加 compose.spare.yaml 执行 compose。
# 环境变量优先于 .env，所以不用先改 .env 就能用上新镜像。
compose_spare() {
  local ref="$1"
  shift
  APP_IMAGE="$ref" APP_COMPOSE_FILE="$COMPOSE_FILE" \
  SPARE_FRONTEND_IP="$SPARE_FRONTEND_IP" DRAIN_SECONDS="$DRAIN_SECONDS" \
    docker compose -f "$COMPOSE_FILE" -f "$SPARE_COMPOSE_FILE" \
      --project-directory "$COMPOSE_DIR" -p "$COMPOSE_PROJECT_NAME" "$@"
}

# ensure_spare_ready <image-ref> —— 校验备用实例流程的前提；不满足即 die。在备份之前调用。
ensure_spare_ready() {
  local ref="$1"
  local hint="也可以改用 --stop-first（有约 1 分钟中断）。"

  [ -f "$SPARE_COMPOSE_FILE" ] || die "缺少 $SPARE_COMPOSE_FILE。
修复：从仓库同步 ops/compose.spare.yaml。$hint"
  [ -n "$SPARE_FRONTEND_IP" ] || die "没有设置 SPARE_FRONTEND_IP（备用实例在 frontend 网络里的固定地址）。
修复：在 ${OPS_ENV_FILE:-/srv/new-api/ops/ops.env} 里写一个该网段内没有被占用的地址。$hint"
  compose_spare "$ref" --profile spare config -q || die "备用实例的 compose 配置无法解析（见上面的报错）。$hint"

  [ -w "$CADDYFILE" ] || die "不能写 $CADDYFILE。
修复：确认 CADDYFILE 的路径，并用有权限的账号执行。$hint"
  docker exec "$CADDY_CONTAINER" cat /etc/caddy/Caddyfile 2>/dev/null | cmp -s - "$CADDYFILE" \
    || die "$CADDY_CONTAINER 里的 /etc/caddy/Caddyfile 与 $CADDYFILE 内容不同，改文件不会生效。
原因通常是有人用 mv 或编辑器换掉了这个文件。$hint"
  grep -qE "^[[:space:]]*reverse_proxy[[:space:]]+(${APP_SERVICE}|${SPARE_SERVICE}):3000([[:space:]]|\$)" "$CADDYFILE" \
    || die "$CADDYFILE 里没有 'reverse_proxy ${APP_SERVICE}:3000'，不知道该改哪里。$hint"
  traffic_target >/dev/null || die "看不出 Caddy 正在把流量交给谁。
修复：检查 docker exec $CADDY_CONTAINER wget -qO- http://127.0.0.1:2019/config/ 的输出。$hint"
}

remove_spare() {
  local seconds="$1"
  docker container inspect "$SPARE_CONTAINER" >/dev/null 2>&1 || return 0
  [ "$(traffic_target)" = "$APP_SERVICE" ] || die "不能确认流量在 app 上，保留备用实例 $SPARE_CONTAINER。"
  drain_and_stop "$SPARE_CONTAINER" "$seconds"
  docker rm "$SPARE_CONTAINER" >/dev/null
  ok "已删除备用实例 $SPARE_CONTAINER"
}

# --------------------------- 换版本 ---------------------------
recreate_app() {
  local ref="$1"
  log "重建 app 服务：compose up -d --no-deps $APP_SERVICE"
  # 备用实例不在生产 compose 文件里，会被当成孤儿容器提示；这里是预期的。
  APP_IMAGE="$ref" COMPOSE_IGNORE_ORPHANS=true compose up -d --no-deps "$APP_SERVICE"
  if [ "$SKIP_HEALTH" -eq 1 ]; then
    warn "已跳过健康检查（--skip-health）。请人工确认服务正常。"
  else
    wait_app_ready || die "重建后的 app 没有通过健康检查。"
  fi
  # 通过健康检查后才写 .env：它始终是最近一个跑通的版本，发布失败时就是回滚目标。
  rewrite_app_image "$ref"
}

# 先停旧版本，再起新版本。上次没走完留下的备用实例也要先停：两个版本不能同时运行。
replace_app_stop_first() {
  local ref="$1"
  warn "--stop-first：停旧版本到新版本就绪之间，服务会中断。"
  drain_and_stop "$SPARE_CONTAINER" 60
  recreate_app "$ref"
  if docker container inspect "$SPARE_CONTAINER" >/dev/null 2>&1; then
    [ "$(traffic_target)" = "$APP_SERVICE" ] || switch_traffic "$SPARE_SERVICE" "$APP_SERVICE" || die "流量没能切回 app。"
    remove_spare 0
  fi
}

replace_app() {
  local ref="$1"
  if [ "$(traffic_target)" = "$SPARE_SERVICE" ]; then
    warn "上一次发布没有走完，流量在备用实例上。这次直接从重建 app 开始。"
  else
    remove_spare "$DRAIN_SECONDS"
    log "启动备用实例：$ref"
    if ! compose_spare "$ref" up -d --no-deps "$SPARE_SERVICE" || ! wait_healthy "$SPARE_CONTAINER"; then
      docker logs --tail 20 "$SPARE_CONTAINER" >&2 || true
      remove_spare 10
      die "新镜像没能在备用实例上跑起来，已放弃发布；app 没有动过。"
    fi
    if ! switch_traffic "$APP_SERVICE" "$SPARE_SERVICE"; then
      remove_spare "$DRAIN_SECONDS"
      die "流量没能切到备用实例，已放弃发布；app 没有动过。"
    fi
  fi

  drain_and_stop "$APP_CONTAINER" "$DRAIN_SECONDS"
  recreate_app "$ref"
  switch_traffic "$SPARE_SERVICE" "$APP_SERVICE" || die "流量没能切回 app。"
  remove_spare "$DRAIN_SECONDS"
}

# explain_failure —— 换版本期间的 EXIT trap：没走完就说明流量在哪、怎么办。
explain_failure() {
  local code=$?
  [ "$code" -ne 0 ] || return 0
  local target
  target="$(traffic_target || true)"
  {
    echo "------------------------------------------------------------------------"
    echo "没有走完，请人工处置。按生产规则**不做自动回滚**。"
    echo "流量现在在：${target:-未知，请检查 $CADDY_CONTAINER}"
    if [ "$target" = "$SPARE_SERVICE" ]; then
      echo "⚠️ 全部流量靠 $SPARE_CONTAINER 承接，切回 app 之前不要停它、删它。"
    fi
    docker ps -a --filter "name=^${APP_CONTAINER}\$" --filter "name=^${SPARE_CONTAINER}\$" --format '  {{.Names}}  {{.Image}}  {{.Status}}'
    echo "接着走完：重新执行刚才的命令。"
    if [ "$target" = "$APP_SERVICE" ] && [ "$(docker inspect --format '{{.Config.Image}}' "$APP_CONTAINER")" = "$PREV_REF" ]; then
      echo "app 仍是原来的版本，不需要回滚。"
    else
      echo "回到换版本之前（先核对数据库 schema 兼容性；着急时加 --drain 0，不等进行中的请求）："
      echo "  /srv/new-api/ops/rollback.sh ${PREV_REF:-<旧版本>}"
    fi
    echo "备份标识：$BACKUP_ID"
    echo "------------------------------------------------------------------------"
  } >&2
}

# release_image <sha> <image-ref> <期望 digest，可为空> <台账文件名> —— 换到指定镜像（在发布锁内执行）。
release_image() {
  local sha="$1" ref="$2" expect_digest="$3" ledger="$4"

  # 取锁之后、备份之前完成全部环境与目标校验（含 compose project/服务/容器，
  # 以便在「选错 project 会另起并行容器」时大声失败，绝不允许改完 .env 才发现）。
  ensure_env_ready
  [ "$STOP_FIRST" -eq 1 ] || ensure_spare_ready "$ref"
  PREV_REF="$(read_current_app_image)"
  log "当前 APP_IMAGE（回滚锚点）：${PREV_REF:-<空>}"
  if [ "$CHECK_ONLY" -eq 1 ]; then
    ok "前提检查通过（--check），没有改动任何东西。"
    return
  fi

  run_backup

  log "拉取镜像（linux/amd64）：$ref"
  docker pull --platform linux/amd64 "$ref"
  local digest
  digest="$(image_digest "$ref")"
  if [ -n "$expect_digest" ] && [ "$digest" != "$expect_digest" ]; then
    die "镜像 digest 不匹配！
  期望：$expect_digest
  实际：$digest
修复：确认 GHCR 上的 tag 与期望 digest 一致后重试；不要带着不一致的 digest 继续发布。"
  fi
  log "digest：${digest:-<未获取到>}"

  trap explain_failure EXIT
  if [ "$STOP_FIRST" -eq 1 ]; then
    replace_app_stop_first "$ref"
  else
    replace_app "$ref"
  fi
  trap - EXIT

  mkdir -p "$RELEASES_DIR"
  printf '%s sha=%s ref=%s digest=%s backup=%s prev=%s\n' \
    "$(now_utc)" "$sha" "$ref" "${digest:-unknown}" "$BACKUP_ID" "${PREV_REF:-}" \
    >> "$RELEASES_DIR/$ledger"

  ok "换版本完成。"
  printf '  旧 ref：%s\n' "${PREV_REF:-<空>}"
  printf '  新 ref：%s\n' "$ref"
  printf '  digest：%s\n' "${digest:-unknown}"
  printf '  备份  ：%s\n' "$BACKUP_ID"
}
