# 生产运维脚本（ops/）

本目录是「GitHub Actions 构建镜像 → 推 GHCR → 生产服务器只拉取」方案的服务器侧脚本。
镜像由 CI 构建并推送到 GHCR（**public**），生产服务器**零 GitHub 凭据**（无需 `docker login`），
只做 `docker pull` + 换掉 `app` 容器（compose project `newapi-prod`），换的过程不中断服务。

> 所有脚本：`#!/usr/bin/env bash` + `set -euo pipefail`；均支持 `--help`；
> 环境不符时**大声失败并给出可执行的修复指引**，绝不静默继续。

---

## 1. 脚本签名清单

| 脚本 | 签名 | 作用 |
| --- | --- | --- |
| `lib/common.sh` | 被 source | 共用库：日志、环境载入、镜像引用解析、发布锁、compose 封装、环境校验 |
| `pull-image.sh` | `pull-image.sh <sha\|image-ref> [--record]` | 从 GHCR 拉取镜像（linux/amd64），可选记录到 `pulled.log` |
| `lib/release.sh` | 被 source | `deploy.sh` 与 `rollback.sh` 共用的换版本流程（备用实例顶班） |
| `compose.spare.yaml` | 由 `lib/release.sh` 叠加使用 | 备用实例 `app-spare` 的定义，继承生产 compose 的 `app` |
| `deploy.sh` | `deploy.sh <sha\|image-ref> [--image-digest <sha256:..>] [--check] [--drain <秒>] [--stop-first] [--no-backup] [--skip-health]` | **发布核心**：备份 → 拉取 → 备用实例顶班 → 重建 app → 切回 app → 记录 |
| `rollback.sh` | `rollback.sh <prev-sha\|image-ref> [--image-digest <sha256:..>] [--check] [--drain <秒>] [--stop-first] [--no-backup]` | 回滚到旧镜像（**不回滚数据库**），流程与发布相同 |
| `prune-images.sh` | `prune-images.sh [preview\|cleanup] [--apply] [--keep N]` | 安全清理旧镜像（**仅** `$GHCR_PREFIX`，按显式镜像 ID） |
| `healthcheck.sh` | `healthcheck.sh [local\|public]` | **只读**健康巡检 |

---

## 2. 环境变量表

所有变量都可用环境变量覆盖，或固化到 `ops.env`（`OPS_ENV_FILE`，默认 `/srv/new-api/ops/ops.env`）。

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `OPS_ENV_FILE` | `/srv/new-api/ops/ops.env` | 操作人固化服务器实际路径的配置文件；存在则被 source |
| `GHCR_PREFIX` | `ghcr.io/shiyujie167-ui/niu-dali` | 镜像前缀（GHCR public） |
| `COMPOSE_DIR` | `/srv/new-api/production` | compose 项目目录（含 `.env`） |
| `COMPOSE_FILE` | 自动探测 | 探测顺序见下（生产为 `/srv/new-api/production/compose.yaml`） |
| `COMPOSE_PROJECT_NAME` | `newapi-prod` | compose project 名（**必须显式绑定**，否则会另起并行容器） |
| `APP_SERVICE` | `app` | compose 服务名 |
| `APP_CONTAINER` | `newapi-prod-app-1` | 容器名 |
| `LOCK_DIR` | `/srv/new-api/ops/locks` | 锁目录 |
| `PUBLISH_LOCK` | `$LOCK_DIR/publish.lock` | 发布锁文件 |
| `LOCK_WAIT_SECONDS` | `600` | 获取发布锁的最长等待秒数 |
| `RELEASES_DIR` | `/srv/new-api/releases` | 发布台账目录 |
| `BACKUP_SCRIPT` | `/srv/new-api/ops/backup.sh` | 备份脚本（发布/回滚前置） |
| `GC_MAINTENANCE_SCRIPT` | `/srv/new-api/ops/build-cache-maintenance.sh` | 只做 `docker buildx prune` 的维护脚本 |
| `KEEP_IMAGES` | `3` | `prune-images.sh` 保留最新的 N 个 `sha-*` |
| `APP_PORT` | `3000` | 应用端口 |
| `HEALTH_URL_LOCAL` | `http://127.0.0.1:3000/api/status` | 本机健康地址 |
| `HEALTH_TIMEOUT_SECONDS` | `180` | 健康等待上限 |
| `SPARE_FRONTEND_IP` | 空（**必填**） | 备用实例在 frontend 网络里的固定地址；必须是该网段内没人用的地址 |
| `DRAIN_SECONDS` | `900` | 停一个实例前，最多等它把进行中的请求做完多久（`--drain` 可临时改） |
| `SWITCH_SETTLE_SECONDS` | `5` | 切换流量后，等多久再停旧实例 |
| `CADDYFILE` | `$COMPOSE_DIR/Caddyfile` | 切换流量时要改的 Caddyfile |
| `PUBLIC_HEALTH_URL` | 空 | `healthcheck.sh public` 时的对外地址（未设则跳过） |
| `POSTGRES_CONTAINER` / `REDIS_CONTAINER` / `CADDY_CONTAINER` | `newapi-prod-postgres-1` / `newapi-prod-redis-1` / `newapi-prod-caddy-1` | 巡检用的容器名 |

**`COMPOSE_FILE` 自动探测顺序**（`COMPOSE_DIR` 之下）：
`compose.yaml` → `compose.yml` → `docker-compose.yml` → `docker-compose.yaml`。
生产真实文件为 `/srv/new-api/production/compose.yaml`（`COMPOSE_DIR=/srv/new-api/production` 时第一个即命中）。

**`ops.env` 用法示例**（把服务器实际路径固化，脚本每次运行自动载入）：
```sh
# /srv/new-api/ops/ops.env
COMPOSE_DIR=/srv/new-api/production
COMPOSE_FILE=/srv/new-api/production/compose.yaml
COMPOSE_PROJECT_NAME=newapi-prod
LOCK_DIR=/srv/new-api/ops/locks
RELEASES_DIR=/srv/new-api/releases
KEEP_IMAGES=3
SPARE_FRONTEND_IP=<frontend 网段内没人用的地址>
```

---

## 3. 三把锁的语义

生产已存在三把锁（语义如下，**锁文件真实路径需人工核对后写入 `ops.env`**）：

| 锁 | 语义 | 谁持有 |
| --- | --- | --- |
| 发布锁 | 序列化「备份→拉取→备用实例顶班→重建 app→切回 app」，防止并发发布互相踩踏 | `deploy.sh` / `rollback.sh` 通过 `with_publish_lock`（`flock -x`） |
| 构建缓存锁 | 保护 BuildKit 缓存维护（`docker buildx prune`）不与构建/发布竞争 | `build-cache-maintenance.sh`（迁移后本机不再构建，仅保留） |
| 容量锁 | 保护磁盘清理动作，避免清理与发布窗口重叠 | 容量维护脚本 |

> `with_publish_lock` 在 `flock` 不存在时**直接 die**，不 fallback 到无锁运行。

---

## 4. 发布 / 回滚步骤

### USD 钱包兼容性（发布和回滚共用）

- **回退前先冻结开户和改价，按账号排空。** 在仍使用正确价表的实例上暂停 USD 账户（费率清空），停止新请求、充值和套餐变更，等待同步及异步在途请求、支付回调、批量写和令牌补偿全部结束。暂停已写库但准备检查失败时仍然保持暂停；刷新版本重查，不要继续切流。
- 已准备、未切换的客户存放在 `usd_drafts`，仍按原钱包计费，旧版会忽略该表，回退时无需排空。但旧版后台看不到这些准备和已入账金额，在那里开户会建出余额为零的正式账户；回退期间不要为这些客户开户，升回新版后再切换。
- 结算或退款写库失败时，进程会在后台重试（最长 12 小时），停机时在剩余的等待时间内补写。进程已退出、超过 24 小时仍未了结的预扣，由主节点每小时处理一次：用量日志里有这次请求的计费金额就按该金额扣，没有就退回。用量日志读不到或缺金额时不处理，日志里会出现 `USD hold recovery failed`（中文日志为“美元预扣处理失败”）和请求编号，需人工核对。关闭消费日志会失去这项依据，不要对有美元账户的站点关闭。
- 每个账户须同时满足 `open_reservations=0`（包含零额预扣，用 `GET /api/user/:id/usd?open_reservations=true` 查询，会读该客户的全部流水）、冻结额为零、累计实收减实扣等于可用余额。确认已清除目标用户及全部令牌的缓存；批量写未排空、Redis 操作失败、账目不平或无法核实均停止。不要只修改数据库的令牌状态、清空整个缓存或删除美元表。
- 发布入口校验镜像能力，不代替以上逐账户准备检查。回退前还需在所有入口验证已开户用户确实被拒绝且无新增扣费，普通客户原价/特价/订阅对照正常。再升级时必须先保证主备价表版本一致，核账完毕后才逐户恢复原实付比例。

- **不能直接回到未实现钱包保护的旧镜像（包括原版 #145）**，即使当前实例没有 USD 账户也不例外。先准备并演练保留保护逻辑的回退版本，记录已审核的完整 SHA 和 CI digest，并将 `仓库@sha256:...` 加入 `$RELEASES_DIR/rollback-keep.txt` 保留。没有可用的兼容回退版本时不要启用 USD 账户。
- 在所有发布入口同步本版脚本；确认共享数据库的旧实例、备用实例及后台任务全部退出后，才能启用 USD 账户。旧脚本、手动运行容器和其他主机不受此入口保护。标签是团队 CI 声明的能力，不是来源或业务正确性的证明，不可给旧镜像补标签代替实现。
- 在停实例、切流和更新 `.env` 前，脚本按团队仓库 digest 校验 linux/amd64 镜像的 `io.niudali.usd-wallet-guard=1` 和 OCI revision。主备 Compose 必须解析出通过验证的 `仓库@sha256:...`；启动和 `.env` 都固定该摘要。需要 Python 3 解析 Compose JSON。`--stop-first` 也检查主实例；`--build-local` 已禁用。
- `--check` **会取发布锁**，只查环境和本地镜像；缺镜像、摘要不明或校验失败均中止。不会拉取镜像，不代表已经备份、已检查运行健康或验证了远端 tag。生产操作仍须核定授权、备份、数据兼容性及健康检查，不能跳过。
- 离线回归：`bash ops/tests/usd-wallet-guard.sh`（临时目录及模拟命令，不连接 Docker 或数据库）。

### 发布（唯一发布操作人执行）
```sh
# 1) CI 在 main 上构建并推送 GHCR；从 Actions 的 Job Summary 拿到完整 40 位 sha 和 digest
# 2) 在 tmux 里执行（可能要半小时，见下）：
tmux new -s release
/srv/new-api/ops/deploy.sh <full-40-sha> --image-digest <CI-digest>
# 3) 查看可回收镜像（先预览，再确认执行）：
/srv/new-api/ops/prune-images.sh preview
/srv/new-api/ops/prune-images.sh cleanup --apply --keep 3
# 4) 巡检：
/srv/new-api/ops/healthcheck.sh local
```

### 回滚
```sh
# ⚠️ 先人工核对：旧应用与当前数据库 schema 的兼容性（本脚本不回滚数据库）
/srv/new-api/ops/rollback.sh <兼容回退版本完整SHA> --image-digest <CI-digest>
```

### 换版本的过程（备用实例顶班）

平时只有 `app` 一个实例。发布和回滚时：

| 步骤 | 谁在接流量 | 失败会怎样 |
| --- | --- | --- |
| ① 用新镜像启动 `app-spare`，等它健康 | `app`（旧版本） | 删掉 `app-spare`，放弃；线上没有动过 |
| ② Caddy 改指 `app-spare` 并 reload | 切到 `app-spare`（新版本） | 恢复 Caddyfile，删掉 `app-spare`，放弃 |
| ③ 等 `app` 上的请求做完再停；重建 `app`，等它健康，再改 `.env` | `app-spare`（新版本） | 流量留在 `app-spare`，服务不中断，告警退出 |
| ④ Caddy 改指回 `app` 并 reload | 切到 `app`（新版本） | 同上 |
| ⑤ 等 `app-spare` 上的请求做完，删掉它 | `app`（新版本） | 留下一个不接流量的 `app-spare`，下次发布自动清理 |

- ③ 和 ⑤ 各自最多等 `DRAIN_SECONDS`（15 分钟），所有请求做完就立刻往下走。超时仍没做完的请求会被切断。
- **中途断开、被打断或失败后，重新执行 `deploy.sh` 或 `rollback.sh` 即可接着走完**：脚本会看流量在哪，从那一步继续。
- 流量还在 `app-spare` 上时，**不要**停它、删它，也不要执行 `docker compose up --remove-orphans`。
- 换版本期间有几分钟 `127.0.0.1:3000`（`app`）不通，这是正常的；对外流量走 `app-spare`。
- Caddy reload 会断开 WebSocket 连接（Realtime 接口），普通请求和流式请求不受影响。

### 什么时候用 `--stop-first`

换版本期间新旧两个版本会同时连一个数据库。**新增表、列、索引没有问题**；如果这次发布**改名、删除或修改类型**了
旧版本还在用的表或列，就要加 `--stop-first`：先停旧版本，再起新版本，服务会中断约 1 分钟。发布前这样核对：

```sh
git diff <线上sha> <新sha> -- model/
```

### 关键行为
- 只重建 `app`，以及创建、删除备用实例 `app-spare`；都带 `--no-deps`，不动其它服务。
- 新版本的 `app` 通过健康检查后才改 `.env`，前一个镜像仅供追溯，不等于可安全回滚的目标。
- 改 `.env` 前先备份 `.env.bak.<UTC ts>`，再用**临时文件 + `mv` 原子替换**只改 `APP_IMAGE=` 一行。`.env` 位于 `/srv/new-api/production/.env`。
- 改 Caddyfile 时只改 `reverse_proxy app:3000` / `reverse_proxy app-spare:3000` 里的服务名，**原地写入**（它是单文件挂载，用 `mv` 换文件容器看不到），改之前的内容留在 `Caddyfile.before-switch`。
- 取锁后、备份前完成 `ensure_env_ready` 与 `ensure_spare_ready`（见下）。
- 失败**不自动回滚**（生产规则：维护失败只告警），打印流量在哪和回滚命令后非零退出。
- 成功后把 `<UTC> sha=.. ref=.. digest=.. backup=.. prev=..` 追加到 `$RELEASES_DIR/releases.log`（回滚为 `rollbacks.log`）。

### 发布前置校验（`ensure_env_ready`，取锁后、备份前）
1. `COMPOSE_FILE` 存在且 app 服务的 `image:` 引用 `${APP_IMAGE}`；`/srv/new-api/production/.env` 含 `APP_IMAGE=`。
2. `docker compose -f "$COMPOSE_FILE" -p "$COMPOSE_PROJECT_NAME" config --services` 的服务列表**包含** `$APP_SERVICE`。
3. 目标容器 `$APP_CONTAINER` **已存在**（`docker container inspect` 成功）。
4. 该容器的 `com.docker.compose.project` 标签**等于** `$COMPOSE_PROJECT_NAME`。

> 这三条（2/3/4）专门把「project 名选错 → 另起一套并行容器」变成**大声失败**：任一项不满足即 `die` 并给出修复指引，**绝不允许改完 `.env` 才发现**。

不带 `--stop-first` 时还有 `ensure_spare_ready`：备用实例的 compose 配置能解析、`SPARE_FRONTEND_IP` 已设置、
容器里看到的 Caddyfile 与宿主机上的一致、能看出 Caddy 正在把流量交给谁。

---

## 5. 一次性服务器迁移步骤

> 目标：把服务器从「本机构建」切换为「从 GHCR 拉取」。**只是把既有 `ops/` 换成仓库版本并补齐路径配置，不重建数据。**

```sh
# ① 备份既有 ops 目录
cp -a /srv/new-api/ops /srv/new-api/ops.bak.$(date -u +%Y%m%dT%H%M%SZ)

# ② 同步本仓库的 ops/ 到服务器（保持 backup.sh / build-cache-maintenance.sh 等既有脚本不被覆盖）
#    推荐逐一 diff 后再放置，避免误覆盖生产专用脚本：
#      rsync -av --exclude='ops.env' --exclude='locks/' ops/ /srv/new-api/ops/

# ③ 核对并写入 ops.env（服务器真实值）：
#      COMPOSE_DIR=/srv/new-api/production
#      COMPOSE_FILE=/srv/new-api/production/compose.yaml
#      COMPOSE_PROJECT_NAME=newapi-prod
#      以及 锁路径 / RELEASES_DIR 等
$EDITOR /srv/new-api/ops/ops.env

# ④ 只读校验：能只读地确认 compose 结构与环境符合发布预期
/srv/new-api/ops/deploy.sh --help
/srv/new-api/ops/healthcheck.sh local

# ⑤ 【关键】确认 project 名正确：
docker compose ls        # 必须能看到 project = newapi-prod 的编排
#    若显示的 project 不是 newapi-prod，请**立即停止**并核对 ops.env 的 COMPOSE_PROJECT_NAME。

# ⑥ 验证可拉取（不改变运行态）：拉一个已存在或已知的 tag
/srv/new-api/ops/pull-image.sh <full-40-sha> --record

# ⑦ 首次以新方式发布（内部会在取锁后校验 project/服务/容器）
/srv/new-api/ops/deploy.sh <full-40-sha> --image-digest <CI-digest>
```

**生产真实坐标（务必对齐）**：编排文件 `/srv/new-api/production/compose.yaml`、compose project `newapi-prod`、
服务名 `app`、`.env` 位于 `/srv/new-api/production/.env`。

> ⚠️ **project 名检查**：若 `docker compose ls` 显示的相关 project 不是 `newapi-prod`（例如落到 `production`），
> **立即停止**，把 `ops.env` 的 `COMPOSE_PROJECT_NAME` 改回 `newapi-prod`。project 名选错会让 `up -d` 另起一套并行容器。
> （`deploy.sh` / `rollback.sh` 的 `ensure_env_ready` 会在取锁后、备份前再次硬校验并 `die`，作为最后一道闸。）

若 ④ 报「未找到生产 compose 文件」或「image: 未引用 `${APP_IMAGE}`」：
说明 `ops.env` 路径不对，或现网 compose 仍在用 `build:`。按提示修正后再继续。**不要直接覆盖生产 compose**——
请先与 `deploy/docker-compose.prod.yml`（参考模板）做 `diff`。

### 5.1 启用备用实例（一次性）

```sh
# ① 同步 ops/（新增 lib/release.sh 与 compose.spare.yaml）

# ② 查 frontend 网络里已占用的地址，选一个没人用的写进 ops.env
docker network inspect newapi-prod_frontend --format '{{range .Containers}}{{.Name}} {{.IPv4Address}}{{println}}{{end}}'
echo 'SPARE_FRONTEND_IP=<选好的地址>' >> /srv/new-api/ops/ops.env

# ③ 在生产 compose 的 app.environment 里加一行，让程序愿意等 15 分钟（不加则最多等 120 秒）：
#      SHUTDOWN_TIMEOUT_SECONDS: "900"
#    下一次发布重建 app 时生效，所以第一次发布停旧实例仍只等 120 秒。stop_grace_period 保持 60s 不变。

# ④ 取锁并检查已拉取的兼容镜像，不切换版本
/srv/new-api/ops/deploy.sh <已拉取的完整SHA> --image-digest <CI-digest> --check
```

可选：在 Caddyfile 的两处 `reverse_proxy app:3000 {` 里加下面两行并 reload，让 `--stop-first` 期间的新请求排队等新版本，而不是立刻 502：

```
lb_try_duration 90s
lb_try_interval 250ms
```

### 5.2 迁移后的一次性回收（构建缓存）

构建搬到 CI 之后，**服务器不再产生 BuildKit 构建缓存**；但历史累计的构建缓存需要**人工一次性**回收。
请通过既有的 `build-cache-maintenance.sh`（`GC_MAINTENANCE_SCRIPT`，默认 `/srv/new-api/ops/build-cache-maintenance.sh`）执行：

```sh
# ① 只读预览：确认将要回收的 buildx 缓存规模，不做任何删除
/srv/new-api/ops/build-cache-maintenance.sh preview

# ② 确认此刻无活跃构建、且未处于发布窗口（必要时先取发布锁，避免与发布重叠）
# ③ 在持锁前提下执行清理
/srv/new-api/ops/build-cache-maintenance.sh cleanup
```

**红线**：只做 buildx 缓存回收（`docker buildx prune`）。**严禁** `docker system prune` / `docker image prune` / `docker volume prune`。
实际释放量**以执行前后 `df -h /` 与 `docker system df` 的实测为准**（镜像与 BuildKit 缓存存在重叠引用统计，**不可相加**）。
镜像本身的历史回收走 `prune-images.sh cleanup --apply`（见第 4 节）。

---

## 6. 严禁事项清单

**脚本中严禁出现**（任何人不得加入）：
- `docker system prune`
- `docker image prune`
- `docker volume prune`
- `docker compose down -v`
- `docker rmi $(...)`（宽泛/命令替换式批量删除）

**发布/回滚/清理的共同红线**：
- 不删数据卷；不动 `postgres` / `redis` / `caddy` 容器；不改它们的数据或配置。唯一例外：发布脚本会在 Caddyfile 里切换流量目标（`app` / `app-spare`）并 reload，不重启 caddy。
- 发布只允许重建 `app`，以及创建、删除备用实例 `app-spare`（project 固定 `newapi-prod`）。
- 禁止 `docker compose down`（尤其 `-v`）。
- **不修改** compose 的 `stop_grace_period: 60s`：它是手工重启时服务中断的上限。发布脚本需要更久时，用 `docker stop -t` 单独指定，那时流量已经切走。
- 脚本/配置中**不得写入任何真实密钥、真实 token、真实 IP**；`.env` 内容不得进仓库。

清理**只**由 `prune-images.sh` 用**显式镜像 ID** 执行，且候选集**仅**来自 `$GHCR_PREFIX` 前缀。

---

## 7. 常见故障排查

| 现象 | 原因 | 处理 |
| --- | --- | --- |
| `未找到生产 compose 文件` | `COMPOSE_FILE` 未探测到 | 写真实路径：`echo 'COMPOSE_FILE=/srv/new-api/production/compose.yaml' >> $OPS_ENV_FILE` |
| `image: 未引用 ${APP_IMAGE}` | 现网 compose 仍使用 `build:` | 改为 `image: ${APP_IMAGE}`；先 `diff` 参考模板 `deploy/docker-compose.prod.yml` 再改 |
| `缺少 APP_IMAGE= 行` | `.env` 未含该项 | 在 `/srv/new-api/production/.env` 增加 `APP_IMAGE=...` |
| 服务列表中不包含 `app` | `COMPOSE_PROJECT_NAME`/`COMPOSE_FILE` 指向错误 | 核对并写回 `ops.env`（project `newapi-prod`、compose `/srv/new-api/production/compose.yaml`） |
| 目标容器不存在 `newapi-prod-app-1` | project 名选错，或容器名不对 | 核对 `APP_CONTAINER` / `COMPOSE_PROJECT_NAME`；确认现网真实容器名 |
| compose project 标签不一致 | 容器实际 project ≠ `COMPOSE_PROJECT_NAME` | 把 `COMPOSE_PROJECT_NAME` 设为实际值（生产应为 `newapi-prod`） |
| `docker compose ls` 的 project 不是 `newapi-prod` | project 名选错 | **立即停止**，核对 `COMPOSE_PROJECT_NAME`（见第 5 节） |
| 获取发布锁超时 | 另一个发布正在进行 | 等待其结束；确认无残留进程后重试 |
| 没有设置 `SPARE_FRONTEND_IP` | 还没启用备用实例 | 按 5.1 节设置；急用可加 `--stop-first` |
| 容器里的 Caddyfile 与宿主机内容不同 | 有人用 `mv` 或编辑器换掉了文件，单文件挂载仍指向旧文件 | 比较两份内容，确认后安排重建 caddy；在此之前用 `--stop-first` |
| 巡检报「流量在 app-spare」 | 上一次发布没有走完 | 重新执行同一条 `deploy.sh`，或 `rollback.sh` 回旧版本 |
| `SHUTDOWN_TIMEOUT_SECONDS 是 120` | 生产 compose 没有设置它 | 按 5.1 节设置，下一次发布起生效 |
| healthcheck 未通过 | 应用启动失败/依赖未就绪 | 查 `docker logs newapi-prod-app-1`；核对 `curl $HEALTH_URL_LOCAL` |
| 清理无候选 | 保留集覆盖了所有镜像 | 正常；`--keep N` 可调，或检查 `rollback-keep.txt` |
| `docker pull` 403/权限 | 网络或 GHCR 未 public | 确认包可见性为 public；本方案服务器无需登录 |

---

## 8. 磁盘收益说明（严谨口径）

迁移后服务器**不再产生构建期内容**（Go 编译缓存 / node_modules / Go 模块缓存 / Bun 缓存 / BuildKit 缓存都不再增长）。
一次性可回收量以**执行前后 `df -h /` 与 `docker system df` 实测为准**，预期量级约 **10–13 GiB 分阶段回收**，
**不承诺单一数字**。注意：镜像与 BuildKit 缓存存在**重叠引用统计，不可相加**。详见
[`docs/operations/cicd-ghcr.md`](../docs/operations/cicd-ghcr.md)。
