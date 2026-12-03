# Xin-api Docker 部署指南

## 目录

- [目录结构](#目录结构)
- [快速开始](#快速开始)
- [服务架构与端口](#服务架构与端口)
- [环境变量](#环境变量)
- [数据持久化](#数据持久化)
- [日常运维](#日常运维)
- [备份与恢复](#备份与恢复)
- [升级与回滚](#升级与回滚)
- [生产环境建议](#生产环境建议)
- [故障排查](#故障排查)

## 目录结构

```
build/
├── Dockerfile                   # Go 后端 + 前端多阶段构建
├── Dockerfile.nginx             # Nginx 反向代理镜像
├── docker-compose.yml           # 四服务编排（postgres / redis / app / nginx）
├── .dockerignore                # 部署目录构建忽略规则
├── nginx/
│   ├── nginx.conf               # Nginx 主配置
│   └── default.conf.template    # 站点配置模板（启动时注入 PROXY_PORT）
├── README.md                    # 本文件
└── README.en.md                 # 英文版
```

> 应用镜像的构建上下文是**仓库根目录**，因此构建缓存与排除规则由根目录的 `.dockerignore` 决定。

## 快速开始

### 1. 环境要求

- Docker Engine >= 24.0
- Docker Compose v2（`docker compose` 子命令，不再需要 `docker-compose`）
- 可用内存建议 >= 2 GB（前端 `vite build` 较吃内存）

### 2. 配置环境变量

```bash
cd build
cp ../.env.example .env
```

启动前至少修改以下三项：

```env
POSTGRES_PASSWORD=your-strong-password
REDIS_PASSWORD=your-redis-password
JWT_SECRET=your-random-secret-at-least-32-chars   # openssl rand -base64 48
```

### 3. 启动

```bash
# 在 build 目录执行
docker compose up -d --build
```

首次构建会依次完成：前端 `npm ci` + `vite build` → Go 编译 → 打包运行镜像。
`app` 会等待 PostgreSQL / Redis 健康检查通过后再启动，`nginx` 会等待 `app` 健康后再启动。

### 4. 验证

```bash
docker compose ps          # 四个服务均应为 healthy
curl http://localhost/     # 返回落地页 HTML
```

访问 `http://localhost/login`，使用 `admin` 登录。初始密码可在首次启动前通过 `ADMIN_INIT_PASSWORD` 指定。留空时，网关会生成随机密码，可在 `docker compose logs app` 的首次启动日志中查看。首次登录后须修改密码。

### 5. 停止

```bash
docker compose down        # 停止并删除容器，保留数据卷
```

## 服务架构与端口

```
浏览器 / SDK
    │
    ▼
┌───────────────┐        ┌──────────────────────────┐
│    nginx      │──────▶ │  app（Go，非 root 运行）  │
│  80 / 443     │        │  容器内 8080             │
└───────────────┘        └───────┬──────────┬───────┘
                                 │          │
                          ┌──────▼───┐  ┌───▼──────┐
                          │ postgres │  │  redis   │
                          │   5432   │  │  6379    │
                          └──────────┘  └──────────┘
```

| 服务 | 容器端口 | 主机端口 | 说明 |
|------|---------|---------|------|
| nginx | 80 / 443 | `${NGINX_HTTP_PORT:-80}` / `${NGINX_HTTPS_PORT:-443}` | 唯一对外入口 |
| app | `${PROXY_PORT:-8080}` | 不映射 | 仅集群内部访问，`expose` |
| postgres | 5432 | `127.0.0.1:${POSTGRES_PORT:-5432}` | 仅绑定回环地址，供本机调试 |
| redis | 6379 | `127.0.0.1:${REDIS_PORT:-6379}` | 仅绑定回环地址，供本机调试 |

> 443 端口已预留映射，但当前 Nginx 未配置 TLS 监听。需要 HTTPS 时请挂载证书并在 `default.conf.template` 中增加 `listen 443 ssl;` 的 server 块。

对外暴露的接口：

| 路径 | 协议 |
|------|------|
| `/v1/chat/completions` | OpenAI Chat Completions |
| `/v1/responses` | OpenAI Responses |
| `/v1beta/models/{model}:generateContent` | Gemini |

`/v1/` 与 `/v1beta/` 均已关闭 `proxy_buffering`，SSE 流式响应会逐块透传，不会被 Nginx 攒批。

## 环境变量

完整清单见仓库根目录 [.env.example](../.env.example)。常用项：

| 变量 | 默认值 | 说明 |
|------|--------|------|
| `PROXY_PORT` | `8080` | 后端监听端口，同时驱动 Nginx upstream 端口 |
| `NGINX_HTTP_PORT` / `NGINX_HTTPS_PORT` | `80` / `443` | Nginx 对外端口 |
| `GIN_MODE` | `release` | `release` 或 `debug` |
| `GATEWAY_NODE` | 空（取 hostname） | 写入 `request_logs.gateway_node` |
| `POSTGRES_USER` / `POSTGRES_PASSWORD` / `POSTGRES_DB` | `root` / `123456` / `gateway` | 首次启动时由 postgres 镜像初始化 |
| `REDIS_PASSWORD` / `REDIS_DB` | `123456` / `0` | Redis 密码与库号 |
| `JWT_SECRET` / `JWT_EXPIRE` | 必填 / `24h` | Admin API 签名密钥与有效期 |
| `ADMIN_INIT_PASSWORD` | 随机生成 | 首次创建管理员时使用的密码 |
| `CB_FAILURE_THRESHOLD` / `CB_RECOVERY_INTERVAL` | `5` / `60s` | 熔断阈值与恢复探测间隔 |
| `CACHE_CHANNEL_EXPIRE` | `300s` | 渠道缓存池过期时间 |
| `PROXY_REQUEST_TIMEOUT` | `120s` | 上游首字节（响应头）超时 / 非流式读取总超时 |
| `PROXY_MAX_BODY_MB` | `10` | 请求体大小上限（Nginx 侧为 50 MB） |
| `PROXY_STREAM_KEEPALIVE_INTERVAL` | `15s` | 下游 SSE 空闲保活间隔（`0` 禁用） |
| `PROXY_STREAM_IDLE_TIMEOUT` | `300s` | 流式上游静默上限，超时主动结束流（`0` 禁用） |
| `ENABLE_TIERED_PRICING_MIGRATION` | `false` | 存量账库所有旧节点退出后设为 `true` 并重启一次，开放多行价格方案。全新账库直接启用。 |
| `LOG_REQUEST_BODY` / `LOG_RESPONSE_BODY` | `false` | 是否落库请求/响应原文 |
| `USD_CNY_RATE` | `7.2` | 美元计价模型的结算汇率 |
| `BILLING_STATEMENT_PERIODS` | `[]` | 各账库与渠道的实际对账区间。期末部分或零扣款需匹配已结束的完整账期。格式见[环境变量示例](../.env.example)。 |

> 修改 `.env` 中端口、密码等值后，执行 `docker compose up -d` 让容器重建生效。
> 单独修改 `PROXY_PORT` 时无需改 Nginx 配置，模板会自动渲染新的 upstream 端口。

## 数据持久化

| 卷名 | 挂载点 | 内容 |
|------|--------|------|
| `xin-api_postgres_data` | `/var/lib/postgresql/data` | 全部业务数据 |
| `xin-api_redis_data` | `/data` | Redis AOF 持久化文件 |
| `xin-api_nginx_logs` | `/var/log/nginx` | 访问日志 / 错误日志 |

```bash
docker volume ls | grep xin-api
docker volume inspect xin-api_postgres_data
```

## 日常运维

### 模型定价滚动升级

新版网关在接收请求前安装价格绑定外键和删除保护。旧实例的绑定写入也受该外键约束，仍被模型引用的方案须先显式解绑或改绑。滚动升级时将模型编辑请求路由到已升级实例，让所有管理员使用带并发校验的编辑接口。

编辑模型时可省略 `model_price_id` 和 `ratio` 以保留当前定价。主动修改任一字段时，先读取模型的直接绑定与倍率，连同目标值一起提交 `"expected_pricing":{"model_price_id":7,"ratio":2}`。基准中的方案 ID 为 0 表示当前没有直接绑定。缺少有效基准或基准已变化时，接口返回业务码 `40901`，重新读取模型并确认改动后再提交。新增模型沿用原有参数。

### 结算补记与旧队列升级

每个 PostgreSQL 账库在 `settlement_ledgers` 保存一个 UUID。同库实例共用这个标识。前台入队、Redis 交接和 PostgreSQL 最终扣账都核对账库归属。灾备接管同一账库时保留 UUID，以便继续处理原待办。完整克隆为独立环境时，在副本停止全部网关的前提下执行 `UPDATE settlement_ledgers SET ledger_id = gen_random_uuid() WHERE slot = 1`，然后启动新版网关。源库的待办会保留在副本中供核对，不参与副本扣款。旧版网关没有这层归属检查。

运行中的新版网关若改接不同 UUID 的账库，会拒绝新的数据面请求。要为新账库提供服务，请重启网关。切换前已转发的消费继续归原账库，数据库连接已切换时经原账库的 Redis 队列补记。

升级前的 PostgreSQL 待办及滚动升级期间由旧实例写入的待办，可能没有账库标识。新版本保留这些记录，在启动日志中提示数量。所有旧实例退出后，执行 `SELECT request_id FROM pending_settlements WHERE ledger_id IS NULL` 清点剩余记录。对原账库或承接它的灾备实例，结合网关日志、原始单据确认归属后，运行 `docker compose exec app ./xin-api claim-legacy-pg-settlement LEDGER_UUID REQUEST_ID` 逐笔认领。在独立克隆的副本中，属于源库的旧单应留给源库处理。若从尚无 `settlement_ledgers` 表的老版本备份创建独立环境，新版启动时会生成 UUID，历史待办同样需要核对归属。

升级前的 Redis 哈希 `xin:billing:pending_settlements` 没有账库标识。升级时先停止使用该旧队列的旧版本实例。新版本会在启动日志中提示遗留记录，保留它们供逐笔认领。

1. 用 `redis-cli HSCAN xin:billing:pending_settlements 0` 检查遗留记录；继续扫描返回的游标直至为零。按请求 ID 结合网关日志或账务凭证确认归属。同一 Redis 库服务多个账库时，数值用户 ID 可能相同；归属待核实的记录保留在原处。
2. 在目标账库执行 `SELECT ledger_id FROM settlement_ledgers WHERE slot = 1`。使用目标实例的配置运行 `docker compose exec app ./xin-api claim-legacy-settlement LEDGER_UUID REQUEST_ID`，将两个参数替换为上步核对的值。命令核验目标 UUID 后原子转移这一条记录，后台按请求 ID 幂等补记。
3. 在目标账库的 `billing_records` 中按请求 ID 核对入账。

新版已定价待办使用 `pending_priced_v1` 标记，由支持分档计费的恢复任务按快照自动入账。需核实用量的待办使用 `awaiting_reconciliation` 标记，由管理员在「账单日志 → 异常对账」登记凭据、预览并确认关账。请保留这两类标记。Redis 按账库分别使用 `xin:billing:pending_settlements:<UUID>:priced:v1` 和 `xin:billing:pending_settlements:<UUID>:review:v1`，混部期间由新版网关接收与恢复。

用以下查询列出本账库中因无效数据暂停的待办。核对并修正快照后，同一事务中将新版已定价快照的 `last_error` 恢复为 `pending_priced_v1`、异常待核对快照恢复为 `awaiting_reconciliation`、旧格式已定价快照恢复为 SQL `NULL`。

```sql
SELECT request_id, last_error
FROM pending_settlements
WHERE ledger_id = (SELECT ledger_id FROM settlement_ledgers WHERE slot = 1)
  AND last_error IS NOT NULL
  AND last_error NOT IN ('pending_priced_v1', 'awaiting_reconciliation');
```

```bash
# 查看状态（含健康检查结果）
docker compose ps

# 跟踪日志
docker compose logs -f app
docker compose logs -f nginx

# 只重建并重启应用
docker compose up -d --build app

# 重启单个服务
docker compose restart nginx

# 进入应用容器排查
docker compose exec app sh

# 查看实际生效的环境变量
docker compose exec app env
```

日志已统一配置为 `json-file` 轮转（单文件 10 MB，保留 3 份），无需额外配置 logrotate。

## 备份与恢复

```bash
# 备份（在 build 目录执行）
docker compose exec -T postgres pg_dump -U root -d gateway \
  > backup_$(date +%Y%m%d_%H%M%S).sql

# 恢复
docker compose exec -T postgres psql -U root -d gateway < backup_20260101_030000.sql
```

数据库账号名取自 `.env` 中的 `POSTGRES_USER`，如已修改请同步替换命令中的 `root`。

## 升级与回滚

```bash
# 1. 拉取新代码
git pull

# 2. 重新构建并滚动更新（PostgreSQL / Redis 容器不会重建，数据保留）
docker compose up -d --build

# 3. 清理悬空镜像
docker image prune -f
```

回滚到上一个镜像时，可将 `docker-compose.yml` 中的 `image:` 改为固定 tag（如 `xin-api:20260101`），再执行 `docker compose up -d`。

## 生产环境建议

1. **改掉所有默认凭据**：`POSTGRES_PASSWORD`、`REDIS_PASSWORD`、`JWT_SECRET`，并在首次登录后修改管理员密码。
2. **仅暴露 80/443**：compose 已将数据库与 Redis 绑定到 `127.0.0.1`；如需完全移除此映射，删除对应 `ports` 段落。
3. **启用 HTTPS**：挂载证书到 `nginx` 容器，增加 443 server 块并配置 HTTP 跳转。
4. **限制资源**（compose v2 非 Swarm 模式下使用 `deploy.resources` 仅在 `docker compose --compatibility` 时生效，也可改用 `mem_limit` / `cpus`）：

   ```yaml
   services:
     app:
       mem_limit: 2g
       cpus: 2.0
   ```

5. **接入外部数据库**：将 `POSTGRES_HOST` / `REDIS_HOST` 指向托管实例，并从 compose 中移除对应服务。
6. **定期备份**：把上面的 `pg_dump` 命令加入 cron 或系统计划任务，并将备份文件转存到对象存储。

## 故障排查

### 1. 端口被占用

```bash
# Linux / macOS
ss -tlnp | grep -E ':(80|443|5432|6379)\b'
# Windows PowerShell
Get-NetTCPConnection -LocalPort 80,443 -State Listen
```

在 `.env` 中修改 `NGINX_HTTP_PORT` / `POSTGRES_PORT` / `REDIS_PORT` 后重新 `docker compose up -d`。

### 2. 应用一直 unhealthy

```bash
docker compose logs --tail=200 app
docker compose exec app wget -q --spider http://127.0.0.1:8080/ && echo OK
```

常见原因：数据库密码与已有数据卷中的初始化密码不一致（PostgreSQL 只在空数据目录时应用 `POSTGRES_PASSWORD`）。
此时需改回原密码，或删除卷后重建：`docker compose down -v`（会清空数据）。

### 3. Nginx 502 Bad Gateway

```bash
docker compose logs --tail=100 nginx
docker compose ps app
```

确认 `app` 为 healthy，且 `.env` 中的 `PROXY_PORT` 与实际监听端口一致。

### 4. 流式响应一次性返回

检查请求是否命中 `/v1/` 或 `/v1beta/` 前缀。只有这两个 location 关闭了 `proxy_buffering`；同时确认客户端未经过额外的 CDN / 网关缓冲。

### 5. 前端页面 404 或白屏

镜像内 `web/dist` 由构建阶段生成，若缺失说明前端构建失败：

```bash
docker compose build --no-cache app
docker compose exec app ls -l web/dist
```

### 6. 完全重建

```bash
docker compose down
docker compose build --no-cache
docker compose up -d
```
