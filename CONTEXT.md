# 自动考勤系统 - 项目上下文基线 (Context Baseline)

## 1. 项目概述
- **项目目标**：构建零外部中间件、极低内存占用的多厂区自动考勤与消息推送后端引擎（支持海康互联实时事件推送、云端兜底补拉、双班倒跨天状态机核算、双 Sheet 企业级 Excel 导出、飞书定时推送/排行榜/汇报/代申请联动及 HRM 员工同步）。
- **核心技术栈与版本**：
  - **语言与运行时**：Go `1.26.0`（`CGO_ENABLED=0` 静态编译，`GOMEMLIMIT=20MiB`、`GOGC=50`）
  - **Web 与路由框架**：`github.com/gin-gonic/gin v1.12.0` + `golang.org/x/crypto/acme/autocert`（原生 HTTPS/ACME 证书自动托管）
  - **嵌入式数据库**：`modernc.org/sqlite v1.64.0`（Pure-Go SQLite WAL 双连接池：`ReadDB` 4~6 只读连接 + `WriteDB` 单写连接 `_txlock=immediate` + Go `sync.Mutex` 写锁；`PRAGMA wal_autocheckpoint = 0`）
  - **进程内热缓存（零 Redis）**：`HotCache`（并发安全内存 TTL 映射 + `sys_kv_cache` L2 持久化兜底，支撑登录态、防重放、海康 Token 与定时任务防重锁）
  - **异步削峰队列**：容量 `8192` 的内存带缓冲 channel（`queueCh`），双 Worker 消费并支持优雅停机 Drain 排空
  - **灾备同步**：Litestream 每 10 秒增量同步 WAL 至 Cloudflare R2，提供一键 `restore.sh`
  - **报表导出**：`github.com/xuri/excelize/v2 v2.11.1`
  - **部署与日志**：`systemd` 托管单二进制服务 + `systemd-journald` 标准流日志
- **精简移除项**：已完整移除 CRM 业务模块、金蝶（Kingdee）对接、GORM、Temporal 工作流及外部 PostgreSQL / Redis 依赖；登录鉴权接口自动过滤 `"CRM系统"` 及其全部子菜单。

---

## 2. 系统架构与组件职责

项目采用 **DDD 六边形架构（Domain / Port / Adapter）**，各核心组件职责与数据流向如下：

1. **HTTPS 接入层（Go 原生 `autocert` / Gin）**：
   - 监听 `:80`（ACME HTTP-01 验证 + 301 跳转 HTTPS）、`:443`（TLS >= 1.2 自动续期证书，服务域名 `crm.gzyaowei.cn`、`api.uykb.eu.org`）及 `:48080`（本机内网 HTTP）。
   - 直接托管 `/m/*` 移动端 301 重定向，经过全局中间件链：`Recovery` → `LoggerMiddleware` → `CORSMiddleware` → `TenantMiddleware`（强制/默认租户 `tenant_id`）。
2. **嵌入式 SQLite 双连接池（`internal/adapters/db/sqlite.go` + `migrations/*.sql`）**：
   - 启动时执行 `embed.FS` 内嵌 SQL 迁移初始化 28 张核心表及默认规则/定时任务种子。
   - **ReadDB** (`mode=ro&_query_only=on`, `MaxOpenConns=4..6`) 服务高频并发查询。
   - **WriteDB** (`_txlock=immediate`, `MaxOpenConns=1`, `writeMu sync.Mutex`, `wal_autocheckpoint=0`) 串行化写入，杜绝 `SQLITE_BUSY`，并将 WAL Checkpoint 控制权完全交由 Litestream。
   - 所有时间字段以 `Asia/Shanghai` 墙上时间文本 (`YYYY-MM-DD HH:MM:SS`) 存储，通过 `db.LocalTime` / `db.NullLocalTime` 扫码还原。
3. **Go 核心引擎（`yw-attendance-engine`）**：
   - **HTTP Handlers**：提供考勤台账、原始流水、月结封档、员工/HRM 同步、海康配置与回调、飞书管理群推送/代申请/周榜/销售部日报、框架原生定时任务（`infra_job` / `infra_job_log`）、Excel 导出、系统鉴权/RBAC 及简化 BPM 接口。
   - **Hikvision Adapter**：接收海康互联 Webhook 实时推送（`/hik-push`），经 256 KB 限流、Token 校验、事件时间戳窗与 `HotCache.SetNXMemory` 防重放后入队 `8192` 容量 channel 异步削峰，由双 Worker 消费并结合 3 秒防抖合并重算；优雅停机时自动排空队列 (`Shutdown`)；内置单设备自适应时钟偏差校准（保留 `raw_punch_time`）与后台云端补拉调度器（每 15 分钟自动拉取最近 1 天；启动后 5 秒补拉最近 3 天，鳌头厂区启用 RSA 私钥加解密）。
   - **Attendance Domain**：纯内存确定性状态机（`Calculator`）按员工 + 日期计算班次、迟到/早退分钟、半小时向上取整扣减、就餐时间重叠扣除及最终工时，并结合已批准请假记录（`attendance_leave_record`）自动标记 `StatusLeave (7)` 消除误判旷工。
   - **原生定时任务调度器（`InfraHandler`）**：兼容前端「基础设施 → 定时任务」与「任务日志」，内置 Quartz 6 位 Cron 调度器与 `HotCache.SetNX` 分钟级防重触发，托管飞书每周考勤排行榜、销售部工作日报（周一至周五 22:30 当日汇总 + 周一至周六 08:00 未提交提醒）及车间管理群每日异常汇总（统一通过飞书自定义群机器人 Webhook URL 推送）。
4. **systemd + Litestream + systemd-journald**：
   - `yw-attendance.service` 守护单二进制运行，`litestream.service` 每 10 秒向 Cloudflare R2 同步增量 WAL，日志统一由 `journald` 采集检索。

**核心数据流向**：
`海康设备实时推送（限流/防重放 → 8192 内存 channel 队列削峰 → 双 Worker） / 定时云端拉取` → `单设备自适应时钟校准（保留 raw_punch_time）` → `工号按厂区加 a/x 前缀标准化` → `±50s 双时间窗去重` → `WriteDB 串行写入 attendance_raw_record` → `3s 防抖合并触发 Calculator 状态机（含前日夜班上下文 + 请假消旷工）` → `BatchSaveSummaries (ON CONFLICT DO UPDATE 且保护 is_manual_modified = 1)` → `写入 attendance_daily_summary` → `次月月结封档锁账并清理上月原始流水 / ReadDB 并发查询展示 / Excel 双 Sheet 导出 / 飞书群机器人卡片推送`

---

## 3. 项目目录结构

```text
yw-attendance-engine/
├── cmd/
│   └── server/
│       └── main.go                              # 唯一入口：初始化 SQLite WAL Store、HotCache、DDD 依赖、调度器、HTTP/autocert 服务及有序优雅退出
├── configs/
│   └── config.go                                # 环境变量加载（PORT, DB_DRIVER, DB_DSN, DB_READ_MAX_CONNS, SQLITE_MMAP_SIZE, SQLITE_CACHE_SIZE 等）
├── migrations/
│   ├── embed.go                                 # embed.FS 内嵌 *.sql 迁移脚本
│   ├── 001_init.sql                             # 28 张 SQLite 表结构与索引 DDL
│   └── 002_seed_defaults.sql                    # 默认白/夜班规则与 4 条预设定时任务种子
├── deploy/
│   ├── litestream/
│   │   ├── litestream.yml                       # 每 10s 增量同步至 Cloudflare R2 配置
│   │   └── restore.sh                           # 停服、备份原库、Litestream R2 一键恢复与 integrity_check 校验脚本
│   └── systemd/
│       ├── yw-attendance.service                # 主引擎 systemd 单元
│       └── litestream.service                   # Litestream 伴生同步 systemd 单元
├── scripts/
│   └── migrate_pg_to_sqlite.py                  # PostgreSQL -> SQLite 一次性数据迁移与核对脚本（跳过 CRM 表、软删除 CRM 菜单）
├── internal/
│   ├── domain/
│   │   ├── attendance/                          # 纯内存考勤领域模型、工号规范、班次规则、Calculator 状态机与 Recalculate 服务
│   │   └── system/                              # 系统用户、部门、角色、菜单、字典实体
│   └── adapters/
│       ├── db/
│       │   ├── sqlite.go                        # ReadDB / WriteDB 双连接池封装、PRAGMA 初始化、迁移执行与指标暴露
│       │   ├── kv_cache.go                      # HotCache（内存 TTL + sys_kv_cache L2 持久化 + 过期清理 Sweeper）
│       │   ├── time.go                          # Asia/Shanghai LocalTime / NullLocalTime SQLite Scanner
│       │   └── sqlite_test.go                   # PRAGMA、只读池写拦截、LocalTime 及 HotCache 持久化单测
│       ├── handlers/http/
│       │   ├── attendance_ui_handler.go         # 路由注册、日汇总/原始流水分页、重算触发（含月结锁账）、人工修正、班次配置
│       │   ├── attendance_employee_hrm_handler.go # 考勤员工 CRUD、同步至海康、同步至 HRM (hrm_employee)
│       │   ├── attendance_hikvision_handler.go  # 海康配置 CRUD、连通性测试、手动补拉、设备管理与重校准、hik-push 入队入口
│       │   ├── attendance_month_close_handler.go # 考勤财务式月结封档与反结账
│       │   ├── attendance_feishu_handler.go     # 飞书管理群异常推送、代申请、应用凭证配置 (system_feishu_app_config)
│       │   ├── attendance_weekly_rank_handler.go # 飞书上周考勤排行榜
│       │   ├── feishu_report_job.go             # 飞书汇报「销售部工作日报」推送任务
│       │   ├── attendance_excel_exporter.go     # 考勤双 Sheet 企业级 Excel 导出
│       │   ├── infra_handler.go / infra_job_handler.go # /metrics Prometheus 探针、HotCache 状态、原生 infra_job 调度器
│       │   ├── system_handler.go                # RBAC 鉴权与系统管理（GetPermissionInfo 过滤 CRM 菜单树）
│       │   ├── bpm_handler.go / feishu_webhook.go / websocket_handler.go / handler.go / middleware.go
│       │   └── attendance_sqlite_integration_test.go # HTTP + SQLite 端到端集成测试
│       ├── hikvision/
│       │   ├── service.go                       # 海康 Token (HotCache)、人员同步、云端分页拉取与定时调度
│       │   ├── calibration.go                   # 单设备自适应时钟偏差校准与历史流水重校准
│       │   ├── webhook_queue.go                 # 8192 容量异步削峰队列、双 Worker、防重放、3s 防抖及 Shutdown Drain
│       │   └── crypto.go                        # RSA PKCS8 加解密与 AES 密钥加解密
│       ├── repositories/
│       │   ├── sqlite_attendance_repo.go        # SQLite 考勤仓储实现（ReadDB/WriteDB 显式分离 + is_manual_modified 保护）
│       │   ├── sqlite_system_repo.go            # SQLite 系统 RBAC 仓储实现
│       │   └── sqlite_repo_test.go              # 仓储 CRUD 与手工修改保护单测
│       └── feishu/client.go                     # 飞书开放平台客户端与群机器人 Webhook 卡片推送
├── .env.example
├── CONTEXT.md
├── go.mod
└── go.sum
```

---

## 4. 数据库与缓存设计

### SQLite (WAL 模式，默认路径 `/opt/yw-attendance-engine/data/yudao.db`)

- **核心 PRAGMA 基线**：
  - `WriteDB`: `journal_mode=WAL`、`synchronous=NORMAL`、`mmap_size=33554432` (32MiB)、`cache_size=-8000` (8MiB)、`wal_autocheckpoint=0`、`busy_timeout=10000`、`_txlock=immediate`、`SetMaxOpenConns(1)`
  - `ReadDB`: `mode=ro&_query_only=on`、`query_only(ON)`、`SetMaxOpenConns(4..6)`
- **核心业务表（共 28 张，均由 `migrations/001_init.sql` 管理）**：
  - 考勤与 HRM：`attendance_employee`、`attendance_raw_record`、`attendance_daily_summary`、`attendance_shift_rule`、`attendance_hikvision_config`、`attendance_device`、`attendance_month_close`、`attendance_feishu_config`、`attendance_proxy_application`、`attendance_weekly_rank_config`、`attendance_leave_record`、`hrm_employee`、`hrm_attendance_leave`
  - 系统 RBAC 与缓存：`system_users`、`system_role`、`system_user_role`、`system_menu`、`system_role_menu`、`system_dept`、`system_post`、`system_dict_type`、`system_dict_data`、`system_feishu_app_config`、`sys_kv_cache`
  - 审批与调度：`bpm_process_instance`、`bpm_task`、`infra_job`、`infra_job_log`

### HotCache Key 规范（替代原 Redis）

| Key 格式 | 存储级别 | TTL | 用途 |
| :--- | :--- | :--- | :--- |
| `yw_go_token:<accessToken>` | 内存 + `sys_kv_cache` | 24 小时 | 用户登录访问令牌会话缓存（重启自动预热恢复） |
| `yw_go_refresh:<refreshToken>` | 内存 + `sys_kv_cache` | 7 天 | 用户刷新令牌会话缓存 |
| `attendance:hik:app_token:<tenantID>:<factoryCode>` | 内存 + `sys_kv_cache` | ~24 小时 | 海康互联开放平台 `App-Access-Token` 缓存 |
| `attendance:hik:dedup:<tenantID>:<eventKey>` | 纯内存 (`SetNXMemory`) | 24 小时 | 海康 Webhook 事件级防重放去重（零磁盘 I/O） |
| `attendance:feishu:notify:<tenantID>:<factory>:<date>` | 内存 + `sys_kv_cache` (`SetNX`) | 24 小时 | 车间管理群每日异常汇总防重复推送锁 |
| `attendance:feishu:weekly_rank:<tenantID>:<fromDate>` | 内存 + `sys_kv_cache` (`SetNX`) | 7 天 | 飞书每周考勤排行榜防重复推送锁 |
| `infra:job:run:<jobID>:<YYYYMMDDHHMM>` | 内存 + `sys_kv_cache` (`SetNX`) | 90 秒 | 原生定时任务分钟级防重触发锁 |

---

## 5. 核心 API 与业务逻辑

- **API 路由兼容保留**：`/health`（含内存与 SQLite 池/PRAGMA 状态）、`/metrics`、`/admin-api/attendance/**`、`/admin-api/hrm/**`、`/admin-api/system/**`、`/admin-api/bpm/**`、`/admin-api/infra/**`、`/hik-push`、`/webhook/feishu`。
- **已下线路由**：已移除所有 `/admin-api/crm/**` 接口；`/admin-api/system/auth/get-permission-info` 自动剔除 `"CRM系统"` 及其全部子菜单节点。
- **考勤状态机、双厂区工号前缀（`a`/`x`）、设备时钟校准、月结封档与飞书定时推送业务规则**：保持与 1.x 完全一致（详见域模型与单测）。

---

## 6. 部署、迁移与运维规范

1. **PG 到 SQLite 一次性迁移**：
   ```bash
   python scripts/migrate_pg_to_sqlite.py \
     --pg-dsn "postgres://yudao:<password>@127.0.0.1:5432/yudao?sslmode=disable" \
     --sqlite-path "/opt/yw-attendance-engine/data/yudao.db"
   ```
2. **静态编译与部署**：
   ```bash
   CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -trimpath -o yw-attendance-engine ./cmd/server
   ```
3. **systemd + Litestream R2 灾备**：
   - 将 `deploy/systemd/yw-attendance.service` 与 `deploy/systemd/litestream.service` 安装至 `/etc/systemd/system/` 并配合 `.env`（包含 `LITESTREAM_R2_*` 环境变量）启用服务。
   - 如需从 R2 灾备恢复，执行 `bash deploy/litestream/restore.sh`。
4. **日志规范**：统一使用 Go 标准库 `log.Printf` 输出至标准流，由 `systemd-journald` 采集（`journalctl -u yw-attendance`）。

---

## 7. 后续开发指南 (Dev Guidelines)

1. **Schema 变更**：在 `migrations/` 增量新增 SQL 文件（使用 `INTEGER` 布尔与 `Asia/Shanghai` 文本时间，保留 `tenant_id`、`deleted` 软删字段）。
2. **Domain / Repository 层**：纯内存领域计算放在 `internal/domain/`；SQL 读写在 `internal/adapters/repositories/` 严格区分 `store.ReadDB` 与 `store.WithWriteTx` / `store.ExecWrite` / `store.WriteQueryRowInt64`，日期字段使用 `db.LocalTime` / `db.NullLocalTime`。
3. **工程红线与注意事项**：
   - 严禁在代码中硬编码或明文打印飞书 `app_secret`、海康 `app_secret` 等敏感凭证（必须经 AES 加解密落库）。
   - 所有内部 API 均需携带 `tenant-id` 请求头（默认 `1`）；对海康等外部实体工号入库/查询务必经过 `FormatFactoryEmployeeNo` 处理。
   - 严禁通过 API 调用飞书审批定义创建接口（`POST /open-apis/approval/v4/approvals`）；禁止在 `WriteDB` 事务外自行触发 `PRAGMA wal_checkpoint` 以免破坏 Litestream WAL 复制链。
