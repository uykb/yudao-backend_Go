# yudao-backend_Go (`yw-attendance-engine`)

> **耀威包装容器多厂区自动考勤与协同核心引擎**  
> 基于 **Go 1.26 + DDD 六边形架构 (Hexagonal Architecture) + 嵌入式 SQLite (`modernc.org/sqlite` WAL 双连接池) + 进程内 `HotCache` + Litestream (Cloudflare R2 增量灾备)** 构建。  
> **零外部数据库 / 零 Redis / 零 Docker / 零 CGO**，单个静态二进制即可运行，原生接管 HTTPS (ACME `autocert`)，常驻堆内存仅 **~3.5 MiB**（整体 RSS ~45 MiB），冷启动 **<100ms**。

---

## 🏗️ 架构全景与核心设计

```
                     ┌──────────────────────────────────────────────────┐
                     │     前端客户端 (Vue3 Web 管理端 / 移动端 H5)      │
                     └───────────────────────┬──────────────────────────┘
                                             │ HTTP/HTTPS (统一携带 tenant-id: 1)
                                             ▼
┌────────────────────────────────────────────────────────────────────────────────────────┐
│            yw-attendance-engine (Go 1.26 单二进制 · 原生 :80/:443 autocert + :48080)     │
│                                                                                        │
│  [Inbound Adapters]                                                                    │
│   ├── HTTP Handlers (Gin) : 考勤核算/月结/导出、HRM同步、海康配置、RBAC、BPM、Infra任务  │
│   ├── Hikvision Webhook   : 256KB限流 + Token校验 + HotCache内存防重放 + 8192队列削峰   │
│   ├── Quartz Cron Scheduler: 原生 infra_job 调度器（周榜/销售部日报/车间异常汇总推送）   │
│   ├── WebSocket & Metrics : RFC 6455 保活 (/infra/ws) + Prometheus (/metrics) + /health│
│   └── Feishu Webhook      : 飞书审批回调验签与考勤代申请状态同步                        │
│                                                                                        │
│  [Domain Core - 纯内存领域层，零外部 IO 依赖]                                            │
│   ├── attendance          : 双厂区工号前缀(a/x)、跨天夜班状态机、半小时向上取整与就餐扣除 │
│   └── system              : 用户、角色、菜单树（自动剔除已下线 CRM 菜单）、部门、字典实体 │
│                                                                                        │
│  [Storage & In-Memory Cache - 零外部中间件]                                             │
│   ├── ReadDB  (4~6 RO conns) : mode=ro&_query_only=on 并发低延迟查询                   │
│   ├── WriteDB (1 RW conn)    : _txlock=immediate + sync.Mutex 串行写 (wal_autocheckpoint=0)│
│   ├── embed.FS Migrations    : 启动自动迁移 28 张表与默认班次/定时任务种子                │
│   └── HotCache (L1+L2)       : 并发安全内存 TTL 缓存 + sys_kv_cache SQLite 持久化兜底    │
└────────────────────────────────────────────┬───────────────────────────────────────────┘
                                             │ WAL (每 10s 增量 LTX 同步)
                                             ▼
                     ┌──────────────────────────────────────────────────┐
                     │     Litestream v0.5 ──▶ Cloudflare R2 灾备存储桶   │
                     └──────────────────────────────────────────────────┘
```

### 核心架构特性
- **读写显式分离的 SQLite WAL 双连接池**（`internal/adapters/db/sqlite.go`）：
  - `ReadDB`：强制 `mode=ro&_query_only=on`，默认 **4–6 个只读连接** 支撑高并发列表与台账查询。
  - `WriteDB`：锁定 `SetMaxOpenConns(1)` 与 `_txlock=immediate`，并由 Go 层 `sync.Mutex` 串行化写入事务，彻底杜绝 `SQLITE_BUSY`。
  - 显式设置 `journal_mode=WAL`、`synchronous=NORMAL`、`mmap_size=33554432` (32MiB)、`cache_size=-8000` (8MiB)、`wal_autocheckpoint=0`（将 WAL Checkpoint 控制权完全交给 Litestream，确保增量同步链不断裂）。
- **热路径全内存化（`HotCache`）**：
  - 彻底移除外部 Redis，使用 [kv_cache.go](internal/adapters/db/kv_cache.go) 管理登录会话 Token、海康 `App-Access-Token`、定时任务防重锁及 Webhook 防重放（纯内存 `SetNXMemory` 零磁盘 IO，关键会话通过 `sys_kv_cache` 重启自动预热恢复）。
- **8192 容量异步队列 + 优雅停机 Drain**：
  - 海康实时打卡推送入队内存有界 `channel`（容量 `8192`），双 Worker 消费结合 3 秒防抖合并重算；进程退出按 **HTTP 停服 → 排空 `8192` 队列与防抖器 → 关闭双连接池** 顺序优雅停机，防止丢卡。
- **CRM / 金蝶 / PG / Redis / Temporal 精简清理**：
  - 已完整移除 CRM、金蝶对接、GORM、Temporal 及 PostgreSQL/Redis 依赖；RBAC 鉴权响应自动过滤 `"CRM系统"` 及其全部子菜单。

---

## 📁 目录结构

```text
yw-attendance-engine/
├── cmd/server/main.go                         # 唯一入口：SQLite WAL 初始化、HotCache、路由与 autocert、有序停机
├── configs/config.go                          # 环境变量加载（PORT, DB_DRIVER, DB_DSN, SQLITE_MMAP_SIZE 等）
├── migrations/
│   ├── embed.go                               # embed.FS 内嵌 SQL 迁移脚本
│   ├── 001_init.sql                           # 28 张 SQLite 表与索引定义（Asia/Shanghai 墙上时间文本）
│   ├── 002_seed_defaults.sql                  # 默认白/夜班规则与 4 条预置飞书定时任务种子
│   └── 013_sales_report_weekly_monthly_jobs.sql # 销售部工作日报周报/月报汇总定时任务迁移（status=2）
├── deploy/
│   ├── litestream/
│   │   ├── litestream.yml                     # Litestream v0.5 配置（每 10s 增量同步至 Cloudflare R2）
│   │   └── restore.sh                         # 一键从 Cloudflare R2 恢复并做 PRAGMA integrity_check 校验
│   └── systemd/
│       ├── yw-attendance.service              # 主服务 systemd 单元（CAP_NET_BIND_SERVICE 绑定 :80/:443）
│       └── litestream.service                 # Litestream 伴生增量同步 systemd 单元
├── scripts/
│   └── migrate_pg_to_sqlite.py                # 历史 PostgreSQL -> SQLite 迁移工具（跳过 crm_*、软删 CRM 菜单）
├── internal/
│   ├── domain/
│   │   ├── attendance/                        # 纯内存考勤领域：工号前缀(a/x)、班次规则、Calculator 状态机、Recalculate 服务
│   │   └── system/                            # 系统 RBAC 与组织架构实体
│   └── adapters/
│       ├── db/                                # SQLite 双池封装、HotCache 与 Asia/Shanghai LocalTime 扫描器 + 单测
│       ├── handlers/http/                     # 考勤、HRM、海康、月结、飞书、Excel导出、Quartz 定时任务、RBAC、BPM、健康探针 + 集成测试
│       ├── hikvision/                         # 海康云端同步、单设备自适应时钟校准、8192 异步削峰队列、RSA/AES 加解密 + 单测
│       ├── repositories/                      # SQLite 仓储实现（is_manual_modified = 1 保护 + 仓储单测）
│       └── feishu/client.go                   # 飞书开放平台与群机器人卡片客户端
├── .env.example                               # 环境变量模板（SQLite + R2 备份配置）
├── CONTEXT.md                                 # 项目上下文工程基线文档
├── go.mod / go.sum                            # Go 1.26 纯 Go 依赖（核心驱动 modernc.org/sqlite）
└── README.md                                  # 本文档
```

---

## 🚀 核心业务能力

1. **多厂区考勤核算与月结导出 (`attendance`)**：
   - **双厂区工号规范**：内部统一按厂区加小写 `a`（鳌头）/ `x`（新和）前缀防重，同步至海康时自动剥离前缀。
   - **跨夜状态机 (`Calculator`)**：严格隔离前日夜班次日凌晨下班卡、防夜班缺上班卡级联错班，精准执行迟到/早退半小时向上取整扣减、白班 `11.0H` / 晚班 `11.5H` 满勤就餐重叠扣除及请假自动消旷工。
   - **财务式月结封档 & Excel 双 Sheet 导出**：次月封上月（封档后清理上月原始打卡流水并永久锁定历史汇总），基于 `excelize/v2` 高速导出双 Sheet 企业级月报。
2. **海康互联实时推送与自适应时钟校准 (`hikvision`)**：
   - 支持 `/hik-push` 实时事件接收、单设备 `AUTO/MANUAL/NONE` 时钟偏差自动修正（保留 `raw_punch_time`）及每 15 分钟云端补偿拉取。
3. **原生定时任务与飞书协同推送 (`infra_job` / `feishu`)**：
   - 兼容前端「基础设施 → 定时任务」，内置 Quartz 6 位 Cron 调度器（支持日字段 `L` / `L-n` 月末表达式），预置 **飞书上周考勤排行榜**、**销售部工作日报 周一至周五 22:30 当日汇总**、**销售部日报 周一至周六 08:00 未提交提醒**、**销售部日报每周日 22:30 当周汇报统计（`feishuSalesReportWeeklySummaryJob`）**、**销售部日报每月最后一天 22:30 当月汇报统计（`feishuSalesReportMonthlySummaryJob`，Cron `0 30 22 L * ?`）**、**车间管理群每日异常汇总**，以及领班代申请与审批事件回调同步。
4. **系统鉴权、BPM 与监控 (`system` / `bpm` / `infra`)**：
   - 提供登录会话、动态菜单树（自动过滤 CRM 菜单）、角色/部门/字典管理、`HotCache` 监控、`/health` 运行时与 SQLite PRAGMA 探针以及 Prometheus `/metrics`。

---

## 🔴 核心工程红线 (Hard Redlines)

1. **全链路多租户请求头 (`tenant-id`)**：除 `/health`、`/metrics`、`/infra/ws`、`/webhook/*`、`/hik-push`、`/admin-api/system/auth/*` 等白名单路径外，所有接口必须携带 `tenant-id: 1`，否则网关拦截返回 400。
2. **严禁通过 API 创建飞书审批定义**：绝不允许调用 `POST /open-apis/approval/v4/approvals`（会产生不可删除/不可停用的脏审批模版），审批模版必须在飞书管理后台开发者模式下手工配置并绑定 `approval_code`。
3. **敏感密钥严禁明文落库与打印**：飞书 `app_secret`、海康 `app_secret` 与 Webhook URL 均需通过 AES 算法密文落库；R2 API 凭证仅通过权限 `600` 的 `.env` 注入，严禁硬编码或打印至日志。
4. **WAL Checkpoint 控制权隔离**：当启用 Litestream 实时复制时，`WriteDB` 必须保持 `PRAGMA wal_autocheckpoint = 0`，禁止应用层私自触发全量 Checkpoint 破坏增量同步链。

---

## 🛠️ 本地开发、测试与生产部署

### 1. 环境准备与本地运行（零外部依赖）
仅需 **Go 1.26+**（无需安装 Docker、PostgreSQL 或 Redis）：

```bash
cd yw-attendance-engine

# 运行全量单元测试与 SQLite WAL 集成测试
go test -v -count=1 ./...

# 本地直接启动（将自动在指定路径初始化 SQLite 数据库与 28 张表）
DB_DSN=./data/yudao.db go run ./cmd/server
```

### 2. 交叉编译（纯 Go 静态二进制，无 CGO）

```bash
# Linux / macOS
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -trimpath -o yw-attendance-engine ./cmd/server

# Windows PowerShell
$env:CGO_ENABLED="0"; $env:GOOS="linux"; $env:GOARCH="amd64"
go build -ldflags="-s -w" -trimpath -o yw-attendance-engine ./cmd/server
```

### 3. Systemd 部署与 Litestream R2 增量灾备

1. 将编译产物部署至 `/opt/yw-attendance-engine/yw-attendance-engine`，并按 `.env.example` 创建 `/opt/yw-attendance-engine/.env`（`chmod 600`）填入 R2 凭证：
   ```env
   LITESTREAM_R2_BUCKET=your_bucket
   LITESTREAM_R2_ENDPOINT=https://<ACCOUNT_ID>.r2.cloudflarestorage.com
   LITESTREAM_ACCESS_KEY_ID=your_access_key_id
   LITESTREAM_SECRET_ACCESS_KEY=your_secret_access_key
   ```
2. 安装并启动系统服务（参考 [yw-attendance.service](deploy/systemd/yw-attendance.service) 与 [litestream.service](deploy/systemd/litestream.service)）：
   ```bash
   sudo systemctl daemon-reload
   sudo systemctl enable --now yw-attendance.service litestream.service
   sudo journalctl -u yw-attendance -u litestream -f
   ```
3. **灾难恢复一键还原**：
   ```bash
   sudo bash /opt/yw-attendance-engine/deploy/litestream/restore.sh
   ```
4. *(可选)* 若需从旧 PostgreSQL 库迁移历史数据至 SQLite，请使用 [scripts/migrate_pg_to_sqlite.py](scripts/migrate_pg_to_sqlite.py)。

---

## 📄 版本与架构演进说明
本项目为**耀威包装容器内部核心业务系统**专属引擎。后续迭代请保持六边形分层约束：在 `internal/domain/` 编写无 IO 依赖的纯内存领域逻辑，在 `internal/adapters/` 严格区分 `store.ReadDB` 与 `store.WithWriteTx`/`ExecWrite`。
