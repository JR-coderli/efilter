# efilter 项目记忆 / 交接文档

> 本文件记录 risk-engine 项目的关键决策、运行环境和重要实现逻辑，方便后续继续开发或交接。

## 项目目标

构建本地部署的广告流量风控 API 系统，用于：

- IP 信息查询（IPv4 / IPv6）
- VPN / Proxy / 数据中心 / Tor 检测
- 国家地区判断
- 广告流量质量过滤（配合 PHP 落地页）

## 关键文件位置

| 文件 | 说明 |
|------|------|
| `backend/docs/risk-engine-development.md.md` | 原始开发 PRD |
| `backend/risk-engine/` | Go 服务代码 |
| `backend/risk-engine/configs/config.yaml` | 服务配置 |
| `backend/risk-engine/logs/app.log` | 运行日志 |
| `.env` | 本地环境变量配置（gitignored） |
| `.env.example` | 环境变量模板 |
| `frontend/index.html` | 风控记录面板 |
| `tools/go/` | 本地 Go 环境 |
| `tools/update-ipdb/` | IP 数据库自动更新脚本 |
| `tools/deploy/` | CentOS 一键部署脚本 |
| GitHub 仓库 | https://github.com/JR-coderli/efilter |

## 本地运行依赖

### Go 环境

无需系统安装 Go，使用项目内版本：

```bash
export PATH="/g/【CPL】/CODE/efilter/tools/go/bin:$PATH"
go version  # go1.25.0
```

### Redis

本机 6379 端口被占用，当前 Redis 运行在 **6380** 端口：

```bash
/c/laragon/bin/redis/redis-x64-5.0.14.1/redis-server.exe --port 6380 --daemonize yes
```

对应配置：

```yaml
# backend/risk-engine/configs/config.yaml
redis:
  addr: "127.0.0.1:6380"
```

### PostgreSQL

本地使用 PostgreSQL 18（Windows 安装版）：

```bash
export PATH="/c/Program Files/PostgreSQL/18/bin:$PATH"
export PGPASSWORD=admin123

# 启动服务
pg_ctl -D "C:/Program Files/PostgreSQL/18/data" start

# 连接
psql -U postgres -d risk_engine
```

注意：安装后 `postgresql.conf` 文件可能带 UTF-8 BOM 头，导致 PostgreSQL 启动失败。需要去掉 BOM 后再启动。

对应配置：

```yaml
# backend/risk-engine/configs/config.yaml
database:
  driver: "postgres"
  dsn: "host=localhost user=postgres password=admin123 dbname=risk_engine port=5432 sslmode=disable TimeZone=Asia/Shanghai"
```

如需切换回 SQLite/MySQL，可修改 `internal/database/db.go` 和 `configs/config.yaml`。

### Redis

| 类型 | 路径 | 用途 |
|------|------|------|
| IP2Location | `binfiles/IP2LOCATION-LITE-DB1.IPV6.BIN/IP2LOCATION-LITE-DB1.IPV6.BIN` | 国家/地区查询，支持 IPv4 + IPv6 |
| IP2Proxy | `binfiles/IP2PROXY-LITE-PX2.BIN/IP2PROXY-LITE-PX2.BIN` | 代理/VPN/数据中心检测（IPv4） |
| IP2Proxy IPv6 CSV | `binfiles/IP2PROXY-LITE-PX2.IPV6.CSV/IP2PROXY-LITE-PX2.IPV6.CSV` | IPv6 Public Proxy 检测（LITE 版仅含 PUB） |

**注意：**
- 文件名带 `.IPV6` 的版本才同时支持 IPv4 与 IPv6；不带 `.IPV6` 的 DB 文件（如 `IP2LOCATION-LITE-DB3.BIN`）通常为 IPv4 only，查询 IPv6 会报错。
- IP2Proxy `PX2LITEBIN` 为 IPv4 only，IPv6 代理检测通过 `PX2LITECSVIPV6` 在内存中查询。
- CSV 启动时加载到内存，约 276 万行、130MB 左右，查询用二分查找，延迟约 0.1ms。
- LITE 版 CSV 当前只有 `PUB`（Public Proxy）类型，因此 IPv6 命中时标记为公共代理；未命中时按正常流量放行。

## 接口说明

### 1. POST /api/v1/check

完整风控详情接口，返回 IP、国家、ISP、ASN、代理类型、风险评分、建议动作等。

支持 IPv4 和 IPv6。

### 2. POST /api/v1/results

为 PHP 落地页提供的布尔过滤接口。

请求：`x-www-form-urlencoded`，字段 `ip`（必填）、`country`（可选）

响应：`{"result": true/false}`

判断逻辑：

1. 白名单 → true
2. 黑名单 → false
3. Proxy / VPN / Tor / 数据中心 → false
4. 查不到国家 → true（默认放行）
5. `country` 为 `ALL` 或空 → true
6. IP 国家在目标列表中 → true
7. 其他 → false

### 3. POST /api/v1/check/batch（批量详情）

JSON 请求 `{"ips": [...], "user_agent": "..."}`，单批最多 100 个 IP（超出 400）。返回 `data.total` + `data.results` 数组，元素在 CheckResult 基础上附加 `ip`、`valid`；无效 IP 该条 `valid:false` + `error:"invalid ip"`，不影响其他条目。动态规则整批只加载一次。批量请求的访问日志 `action` 记为 `batch`，不进面板放行/拦截统计。

### 4. POST /api/v1/results/batch（批量布尔过滤）

JSON 请求 `{"ips": [...], "country": "US,CA"}`，单批最多 100 个。返回 `{"total": n, "results": [{"ip","result"}...]}`，顺序与输入一致；无效 IP 与服务错误均 fail-open 返回 `true`。批量按 1 次请求计限流。

### 5. 其他

- `GET /api/v1/logs`：面板数据源（内部使用）。
- `GET /health`：健康检查，无需鉴权。

外部接入的完整接口文档（含批量查询指南、PHP/Python 示例）：`G:\【CPL】\Obsidian\Safari开发\efilter\给外部开发使用的接口文档.md`。

## 默认 API Key

```text
risk-engine-dev-key-2026
```

传递方式：`X-API-Key` 请求头、URL 参数 `api_key`、或 `Authorization: Bearer <key>`。

## 风险评分规则

| 条件 | 加分 | 说明 |
|------|------|------|
| VPN | +30 | |
| Proxy | +40 | |
| Datacenter / Hosting | +30 | |
| Tor | +80 | |
| 黑名单 | +100 | 直接 block |

分数区间：

- 0–29：safe
- 30–69：review
- 70–100：block

## 限流

每个 API Key 固定窗口限流。当前配置为 **QPS 2000**：窗口 1 秒，每个 API Key 每窗口最多 2000 次请求（生产实际 QPS 约 200，留有约 10 倍余量）。

## 重要实现细节

- `internal/database/ipdb.go`：统一封装 IP2Location、IP2Proxy BIN 和 IP2Proxy IPv6 CSV 查询，自动清理 `"UNAVAILABLE"`、`"NOT SUPPORTED"`、`"N/A"` 等占位字符串。
- `internal/database/ip2proxy_csv.go`：IPv6 CSV 内存加载与二分查找。
- `internal/service/risk.go`：`Filter()` 用于 `/api/v1/results`，`Check()` 用于 `/api/v1/check`。
- 数据库模型：`users`、`api_keys`、`risk_rules`、`ip_blacklists`、`ip_whitelists`。
- 启动时会自动迁移并写入默认用户、API Key 和风险规则。
- **IP 数据源使用本地 BIN 文件直接读取**，不进入 PostgreSQL。原因见下方「生产环境数据源方案」。
- **Redis 当前主要用于 API Key 限流**。由于广告流量 IP 重复率极低，缓存 IP 查询结果命中率不高，收益有限；且切换 IP 库时易造成缓存脏读，后续建议关闭 IP 结果缓存以简化链路。

## 生产环境数据源方案

**推荐：直接读取本地 BIN 文件 + 定时自动更新。**

不建议把 IP2Location / IP2Proxy 数据导入 PostgreSQL 或 Redis 作为查询源。

| 方案 | 查询延迟 | 稳定性 | 运维复杂度 | 建议 |
|------|---------|--------|------------|------|
| 直接读 BIN | 0.01~0.1ms | 高（无网络依赖） | 低 | ✅ 推荐 |
| 入库 PostgreSQL | 1~10ms | 中（受 DB/连接池影响） | 高（数据量大、导入重） | ❌ 不推荐 |
| 入 Redis | 0.2~1ms | 中（受网络 RTT 影响） | 中（数据量大、key 爆炸） | ❌ 不推荐 |

原因：

- BIN 文件本身是为高速 IP 查询优化的压缩索引结构，比 SQL/CIDR 查询快 1~2 个数量级。
- 生产 QPS 200，目标 1000~10000，单机 BIN 完全能支撑。
- 广告流量 IP 重复率低，Redis 缓存命中率有限，反而多一次网络往返。

**BIN/CSV 自动更新机制建议：**

已实现脚本：`tools/update-ipdb/update-ipdb.sh`

1. 每天凌晨低峰期从 IP2Location/IP2Proxy 官方下载最新 **zip**。
2. 解压 zip 到临时目录。
3. 查找 `.BIN`/`.CSV` 文件，复制到目标目录的临时文件，再用 `mv` 原子替换正式文件。
4. 清理临时目录。
5. 更新完成后重启 `risk-engine` 服务加载新 BIN/CSV。
6. 多机部署时，可每台机器独立跑更新脚本，或从对象存储/NFS 同步。

下载地址记录在 `.env`（本地）和 `.env.example`（模板）：

```text
IP2LOCATION_URL=https://www.ip2location.com/download?token=...&file=DB1LITEBINIPV6
IP2PROXY_URL=https://www.ip2location.com/download?token=...&file=PX2LITEBIN
```

> Linux 不能直接读取 zip 内的 BIN，必须先解压成文件再供服务读取。

## 访问记录与前端面板

**访问记录模型：** `models.AccessLog`

每次 API 请求（`/api/v1/check`、`/api/v1/results`）都会异步写入 PostgreSQL：

- `request_id`、`client_ip`、`method`、`path`
- `country`、`risk_score`、`action`、`rule_hit`
- `request_body`、`response_body`
- `status_code`、`response_time_ms`、`created_at`

**数据保留策略：** 2 小时。服务启动后会在后台启动一个每小时运行一次的清理任务，删除 `created_at < now() - 2h` 的记录。

**前端面板：**

- URL：`/` 或 `/dashboard/`
- 实时展示最近访问记录、放行/拦截统计、最近 1 小时请求数
- 支持按 IP、接口路径筛选
- 手动刷新（无自动刷新，避免反复触发全表扫描统计）
- 数据来源：`GET /api/v1/logs?limit=100&offset=0&ip=&path=`

## 生产部署

GitHub 仓库：https://github.com/JR-coderli/efilter

**当前生产（2026-09-28 起）：新的 CentOS 服务器 + 宝塔 Docker 编排部署**，容器化运行 risk-engine + PostgreSQL 18 + Redis 7，安装目录 `/opt/efilter`。部署与运维教程：

- 宝塔面板方案（生产在用）：[docs/docker-bt-deployment.md](docs/docker-bt-deployment.md)，编排文件 `docker/docker-compose.bt.yml`
- 纯命令行方案：[docs/docker-deployment.md](docs/docker-deployment.md)，编排文件 `docker/docker-compose.yml`
- 先测后上（test 镜像并行验证，通过后转正）：[docs/docker部署测试版本.md](docs/docker部署测试版本.md)
- Docker 概念速查（rm/tag/编排原理）：[docs/docker扫盲.md](docs/docker扫盲.md)

容器名：`efilter-app` / `efilter-postgres` / `efilter-redis`。**升级必须重新构建镜像 + 删容器重建，只 restart 不生效**：

```bash
cd /opt/efilter && git pull
docker build -f /opt/efilter/docker/Dockerfile -t efilter/risk-engine:latest /opt/efilter
docker rm -f efilter-app   # 宝塔编排点启动，或 docker compose 拉起
```

日常运维（Docker 生产）：

```bash
docker ps --filter name=efilter                 # 状态
docker logs --tail 100 -f efilter-app           # 日志
docker exec -i efilter-postgres psql -U postgres -d risk_engine -c "..."   # 数据库
```

**另有旧版 CentOS 一键部署脚本（systemd 方式，旧服务器在用，新部署不推荐）：**

```bash
sudo bash tools/deploy/deploy.sh
```

脚本会自动完成：安装 Go/PostgreSQL/Redis/Nginx、拉取代码、编译服务、初始化数据库、下载 IP 数据库、配置 systemd + Nginx、启动服务。

生产部署后：

- 面板：`http://服务器IP/`
- API：`http://服务器IP/api/v1/`
- 健康检查：`http://服务器IP/health`

**部署后必做事项：**

1. 修改 `.env` 中的默认 PostgreSQL 密码（当前为 `admin123`）。
2. 修改 `backend/risk-engine/configs/config.yaml` 中的数据库 DSN 密码。
3. 修改默认 API Key：`risk-engine-dev-key-2026`。
4. 替换 `.env` / `.env.example` 中的 `YOUR_TOKEN` 为真实 IP2Location 下载 token。
5. 配置服务器防火墙，只开放 80/443 端口。
6. 建议配置 HTTPS（certbot 或自签证书）。
7. 设置 crontab 定时更新 IP 数据库并重启服务。

**查看服务状态：**

Docker（当前生产）：

```bash
docker ps --filter name=efilter
docker logs --tail 100 -f efilter-app
```

systemd（旧服务器）：

**手动更新 IP 数据库：**

```bash
sudo bash /opt/efilter/tools/update-ipdb/update-ipdb.sh
sudo systemctl restart efilter
```

**设置定时自动更新：**

Docker（当前生产，重启容器即重新加载挂载的 IP 库）：

```bash
sudo crontab -e
# 添加：
0 3 * * * /opt/efilter/tools/update-ipdb/update-ipdb.sh >> /opt/efilter/logs/ipdb-update.log 2>&1 && /usr/bin/docker restart efilter-app
```

systemd（旧服务器）：

```bash
sudo crontab -e
# 添加：
0 3 * * * /opt/efilter/tools/update-ipdb/update-ipdb.sh >> /opt/efilter/logs/ipdb-update.log 2>&1 && /usr/bin/systemctl restart efilter
```

## 后续扩展方向

- 后台管理接口（规则/黑白名单/API Key CRUD）
- Docker / Systemd / Nginx 部署
- Device Fingerprint
- Click Tracking + ClickHouse 分析
- 更细粒度的 results 策略（如单独允许 residential proxy）
- 关闭或可选化 Redis IP 查询结果缓存，简化请求链路

## 最后更新

- 2026-12-01：新增批量接口 `/api/v1/check/batch` 与 `/api/v1/results/batch`（单批上限 100 IP，服务层 CheckBatch/FilterBatch 动态规则整批加载一次；access log 标记 action=batch 不进面板统计）。为外部接入方补写两份 Obsidian 文档：接口文档（含批量查询指南）与部署说明，位于 `G:\【CPL】\Obsidian\Safari开发\efilter\`。
- 2026-09-28：生产迁移至新 CentOS 服务器，改用宝塔 Docker 编排部署（容器 efilter-app/postgres/redis，安装目录 /opt/efilter），详见 docs/docker-bt-deployment.md；旧 systemd 部署降级为旧服务器专用。修复：DB 不可用时 /api/v1/check 不再 500（loadActiveRules nil 保护）；数据库连接 30 分钟回收 + Go 软内存上限 512MB（修 PG backend 膨胀）；GORM 模型显式列名对齐手写 SQL。
- 2026-08-10：项目已推送至 GitHub（https://github.com/JR-coderli/efilter），正在 CentOS 生产环境部署中。
- 2026-08-10：新增前端访问记录面板 `/dashboard/`，访问日志写入 PostgreSQL 并保留 24 小时；新增 `GET /api/v1/logs`。
- 2026-08-28：访问日志保留从 24 小时缩短为 2 小时（dashboard 统计查询为全表扫描，行数过多导致 PostgreSQL backend 内存膨胀；前端面板已改为手动刷新，无自动刷新）。
- 2026-08-10：新增 `.gitignore`、`tools/deploy/deploy.sh` CentOS 一键部署脚本；`.env.production.example` 重命名为 `.env`（本地），并新增 `.env.example` 模板。
- 2026-08-10：新增 `tools/update-ipdb/update-ipdb.sh` 自动更新脚本，支持下载 zip、解压、原子替换 BIN；下载地址记录到 `.env` / `.env.example`。
- 2026-08-10：IP 数据库和日志路径改为相对路径，BIN 文件统一放到项目根目录 `binfiles/`，便于生产环境路径一致。
- 2026-08-10：补充生产环境 IP 数据源方案说明：推荐直接读 BIN + 定时更新，不入库；Redis 主要用于限流，IP 结果缓存收益有限。
- 2026-08-10：本地数据库从 SQLite 切换到 PostgreSQL，新增 `.env.production.example` 环境变量示例。
- 2026-08-10：新增 `/api/v1/results` 接口，接入 IPv6 数据源，Redis 改用 6380 端口。
