# 自动考勤系统 - 项目上下文基线 (Context Baseline)

## 1. 项目概述
- **项目目标**：构建零外部中间件、极低内存占用的多厂区自动考勤与业务协同后端引擎（支持海康互联实时事件推送、云端兜底补拉、双班倒跨天状态机核算、双 Sheet 企业级 Excel 导出、飞书定时推送/排行榜/销售日报/车间代请假双向联动、通用模块化飞书审批流配置中心、完整 BPM 流程视图与 HRM 员工同步）。
- **核心技术栈与版本**：
  - **语言与运行时**：Go `1.26.0`（`CGO_ENABLED=0` 静态编译，`GOMEMLIMIT=20MiB`、`GOGC=50`）
  - **Web 与路由框架**：`github.com/gin-gonic/gin v1.12.0` + `golang.org/x/crypto/acme/autocert`（原生 HTTPS/ACME 证书自动托管）
  - **嵌入式数据库**：`modernc.org/sqlite v1.64.0`（Pure-Go SQLite WAL 双连接池：`ReadDB` 4~6 只读连接 + `WriteDB` 单写连接 `_txlock=immediate` + Go `sync.Mutex` 写锁；`PRAGMA wal_autocheckpoint = 0`）
  - **进程内热缓存（零 Redis）**：`HotCache`（并发安全内存 TTL 映射 + `sys_kv_cache` L2 持久化兜底，支撑登录态、防重放、海康 Token 与定时任务防重锁）
  - **异步削峰队列**：容量 `8192` 的内存带缓冲 channel（`queueCh`），双 Worker 消费并支持优雅停机 Drain 排空
  - **灾备同步**：Litestream v0.5.20 每 10 秒增量同步 WAL 至 Cloudflare R2，提供一键 `restore.sh`
  - **报表导出**：`github.com/xuri/excelize/v2 v2.11.1`
  - **部署与日志**：`systemd` 托管单二进制服务 + `systemd-journald` 标准流日志
- **精简移除与模块预留说明**：
  - CRM 业务模块、历史 Java/Spring Boot (`yudao.service`)、GORM、Temporal 工作流、PostgreSQL、MariaDB、Redis、Caddy、`cad_cache` 及 `yudao-ui-admin-uniapp` 已全部清理下线；登录鉴权接口自动过滤 `"CRM系统"` 及其全部子菜单，历史 BPM CRM 测试数据已清零。
  - 金蝶云星空（Kingdee ERP）对接当前在**飞书审批流配置中心**以模块化插件（`kingdee_erp` + API 字段对齐 + 服务端强制锁定 `isVerifyProcInst = "false"`）预留统一接入。

---

## 2. 系统架构与组件职责

项目采用 **DDD 六边形架构（Domain / Port / Adapter）**，各核心组件职责与数据流向如下：

1. **HTTPS 接入层（Go 原生 `autocert` / Gin）**：
   - 监听 `:80`（ACME HTTP-01 验证 + 301 跳转 HTTPS）、`:443`（TLS >= 1.2 自动续期证书，服务域名 `crm.gzyaowei.cn`、`api.uykb.eu.org`）及 `:48080`（本机内网 HTTP）。
   - 直接托管 `/m/*` 移动端 301 重定向，经过全局中间件链：`Recovery` → `LoggerMiddleware` → `CORSMiddleware` → `TenantMiddleware`（强制/默认租户 `tenant_id = 1`）。
2. **嵌入式 SQLite 双连接池（`internal/adapters/db/sqlite.go` + `migrations/*.sql`）**：
   - 启动时执行 `embed.FS` 内嵌 SQL 迁移，初始化 **29 张核心表**（`001_init.sql` 28 张 + `002_feishu_approval_center.sql` `feishu_approval_definition` 表），并幂等初始化默认班次、5 条核心定时任务及 `工作流程 -> 流程管理 -> 飞书审批流配置` 菜单（`id = 13050`）。
   - **ReadDB** (`mode=ro&_query_only=on`, `MaxOpenConns=4..6`) 服务高频并发查询。
   - **WriteDB** (`_txlock=immediate`, `MaxOpenConns=1`, `writeMu sync.Mutex`, `wal_autocheckpoint=0`) 串行化写入，杜绝 `SQLITE_BUSY`，并将 WAL Checkpoint 控制权完全交由 Litestream。
   - 所有时间字段以 `Asia/Shanghai` 墙上时间文本 (`YYYY-MM-DD HH:MM:SS`) 存储，通过 `db.LocalTime` / `db.NullLocalTime` 扫码还原。
3. **Go 核心引擎（`yw-attendance-engine`）**：
   - **HTTP Handlers**：提供考勤台账、原始流水、月结封档、员工/HRM 同步、海康配置与回调、飞书管理群推送/代请假/周榜/销售部日报、飞书组织架构下拉选项（`/admin-api/attendance/feishu/org-options`）、通用模块化飞书审批流配置中心（`feishu_approval_center.go`）、框架原生定时任务（`infra_job` / `infra_job_log`）、Excel 导出、系统鉴权/RBAC 及完整 BPM 审批详情/BPMN 流程图/任务撤回接口（`bpm_handler.go`）。
   - **Feishu Approval & Webhook Adapter (`feishu/client.go` + `feishu_webhook.go` + `feishu_approval_center.go`)**：
     - 支持对**已存在**的飞书 API 审批定义执行带校验的就地覆写复用（`OverwriteApprovalDefinition` / `OverwriteGenericApprovalDefinition`）、事件订阅与反向结构导入。
     - 通过 `DispatchFeishuApproval` + `RegisterModuleHandler` 模块化分发飞书审批回调事件（内置 `attendance_proxy`、`kingdee_erp`、`custom`），审批通过后自动回写 `attendance_leave_record` 并重算关联员工考勤汇总。
   - **Hikvision Adapter**：接收海康互联 Webhook 实时推送（`/hik-push`），经 256 KB 限流、Token 校验、事件时间戳窗与 `HotCache.SetNXMemory` 防重放后入队 `8192` 容量 channel 异步削峰，由双 Worker 消费并结合 3 秒防抖合并重算；优雅停机时自动排空队列 (`Shutdown`)；内置单设备自适应时钟偏差校准（保留 `raw_punch_time`）与后台云端补拉调度器（每 15 分钟自动拉取最近 1 天；启动后 5 秒补拉最近 3 天，鳌头厂区启用 RSA 私钥加解密）。
   - **Attendance Domain**：纯内存确定性状态机（`Calculator`）按员工 + 日期计算班次、迟到/早退分钟、半小时向上取整扣减、就餐时间重叠扣除及最终工时，并结合已批准请假记录（`attendance_leave_record`）自动标记 `StatusLeave (7)` 消除误判旷工。
   - **原生定时任务调度器（`InfraHandler`）**：兼容前端「基础设施 → 定时任务」与「任务日志」，内置 Quartz 6 位 Cron 调度器与 `HotCache.SetNX` 分钟级防重触发，当前托管 **5 条**生产定时任务：
     1. `feishuWeeklyRankJob`（每周考勤排行榜推送）
     2. `feishuSalesReportDailySummaryJob`（销售部工作日报周一至周五 22:30 当日汇总，周末不触发）
     3. `feishuSalesReportMissingJob`（销售部工作日报周一至周六 08:00 未提交提醒，周日不触发）
     4. `attendanceDailyAnomalyNotifyJob`（车间管理群每日异常汇总）
     5. `feishuProxyApprovalSyncJob`（每 15 分钟飞书代请假/补卡状态兜底同步）
4. **systemd + Litestream + systemd-journald**：
   - `yw-attendance.service` 守护单二进制运行，`litestream.service` 每 10 秒向 Cloudflare R2 同步增量 WAL，日志统一由 `journald` 采集检索。

**核心数据流向**：
`海康设备实时推送（限流/防重放 → 8192 内存 channel 队列削峰 → 双 Worker） / 定时云端拉取` → `单设备自适应时钟校准（保留 raw_punch_time）` → `工号按厂区加 a/x 前缀标准化` → `±50s 双时间窗去重` → `WriteDB 串行写入 attendance_raw_record` → `3s 防抖合并触发 Calculator 状态机（含前日夜班上下文 + 请假消旷工）` → `BatchSaveSummaries (ON CONFLICT DO UPDATE 且保护 is_manual_modified = 1)` → `写入 attendance_daily_summary` → `次月月结封档锁账并清理上月原始流水 / ReadDB 并发查询展示 / Excel 双 Sheet 导出 / 飞书群机器人与审批中心双向联动`

---

## 3. 项目目录结构

```text
yw-attendance-engine/
├── cmd/
│   └── server/
│       └── main.go                                 # 唯一入口：初始化 SQLite WAL Store、HotCache、DDD 依赖、调度器、HTTP/autocert 服务及有序优雅退出
├── configs/
│   └── config.go                                   # 环境变量加载（PORT, DB_DRIVER, DB_DSN, DB_READ_MAX_CONNS, SQLITE_MMAP_SIZE, SQLITE_CACHE_SIZE 等）
├── migrations/
│   ├── embed.go                                    # embed.FS 内嵌 *.sql 迁移脚本
│   ├── 001_init.sql                                # 28 张基础 SQLite 表结构与索引 DDL
│   ├── 002_feishu_approval_center.sql              # 第 29 张核心表 feishu_approval_definition（通用飞书审批流配置中心）
│   └── 002_seed_defaults.sql                       # 默认白/夜班规则与预设定时任务种子
├── deploy/
│   ├── litestream/
│   │   ├── litestream.yml                          # 每 10s 增量同步至 Cloudflare R2 配置
│   │   └── restore.sh                              # 停服、备份原库、Litestream R2 一键恢复与 integrity_check 校验脚本
│   └── systemd/
│       ├── yw-attendance.service                   # 主引擎 systemd 单元
│       └── litestream.service                      # Litestream 伴生同步 systemd 单元
├── scripts/
│   └── migrate_pg_to_sqlite.py                     # 历史 PostgreSQL -> SQLite 一次性迁移参考脚本（跳过 CRM 表、软删除 CRM 菜单）
├── internal/
│   ├── domain/
│   │   ├── attendance/                             # 纯内存考勤领域模型、工号规范(employee_no_test.go)、班次规则、Calculator 状态机(calculator_test.go)与 Recalculate 服务
│   │   └── system/                                 # 系统用户、部门、角色、菜单、字典实体
│   └── adapters/
│       ├── db/
│       │   ├── sqlite.go                           # ReadDB / WriteDB 双连接池封装、PRAGMA 初始化、迁移执行与指标暴露
│       │   ├── kv_cache.go                         # HotCache（内存 TTL + sys_kv_cache L2 持久化 + 过期清理 Sweeper）
│       │   ├── time.go                             # Asia/Shanghai LocalTime / NullLocalTime SQLite Scanner
│       │   └── sqlite_test.go                      # PRAGMA、只读池写拦截、LocalTime 及 HotCache 持久化单测
│       ├── handlers/http/
│       │   ├── attendance_ui_handler.go            # 路由注册、日汇总/原始流水分页、重算触发（含月结锁账）、人工修正、班次配置
│       │   ├── attendance_employee_hrm_handler.go  # 考勤员工 CRUD、同步至海康、同步至 HRM (hrm_employee)
│       │   ├── attendance_hikvision_handler.go     # 海康配置 CRUD、连通性测试、手动补拉、设备管理与重校准、hik-push 入队入口
│       │   ├── attendance_month_close_handler.go   # 考勤财务式月结封档与反结账 + attendance_month_close_test.go
│       │   ├── attendance_feishu_handler.go        # 飞书管理群异常推送、代请假/补卡双向联动、组织架构下拉选项、应用凭证配置 + attendance_feishu_test.go
│       │   ├── attendance_weekly_rank_handler.go   # 飞书上周考勤排行榜 + attendance_weekly_rank_test.go
│       │   ├── attendance_excel_exporter.go        # 考勤双 Sheet 企业级 Excel 导出 + attendance_excel_exporter_test.go
│       │   ├── feishu_approval_center.go           # 模块化飞书审批流配置中心 CRUD、反向导入、就地发布、订阅与插件路由 + feishu_approval_center_test.go
│       │   ├── feishu_report_job.go                # 飞书汇报「销售部工作日报」推送任务（MON-FRI 22:30 / MON-SAT 08:00）
│       │   ├── feishu_webhook.go                   # 飞书审批事件回调验签与 DispatchFeishuApproval 统一分发
│       │   ├── bpm_handler.go                      # 完整 BPM 流程实例、审批详情、BPMN 视图与任务撤回接口
│       │   ├── infra_handler.go / infra_job_handler.go # /metrics Prometheus 探针、HotCache 状态、原生 infra_job 调度器 + infra_job_test.go
│       │   ├── system_handler.go                   # RBAC 鉴权与系统管理（GetPermissionInfo 自动过滤 CRM 菜单树）
│       │   ├── websocket_handler.go / handler.go / middleware.go
│       │   └── attendance_sqlite_integration_test.go # HTTP + SQLite 端到端集成测试
│       ├── hikvision/
│       │   ├── service.go                          # 海康 Token (HotCache)、人员同步、云端分页拉取与定时调度
│       │   ├── calibration.go                      # 单设备自适应时钟偏差校准与历史流水重校准 + calibration_test.go
│       │   ├── webhook_queue.go                    # 8192 容量异步削峰队列、双 Worker、防重放、3s 防抖及 Shutdown Drain + webhook_queue_test.go
│       │   └── crypto.go                           # RSA PKCS8 加解密与 AES 密钥加解密 + crypto_test.go
│       ├── repositories/
│       │   ├── sqlite_attendance_repo.go           # SQLite 考勤仓储实现（ReadDB/WriteDB 显式分离 + is_manual_modified 保护）
│       │   ├── sqlite_system_repo.go               # SQLite 系统 RBAC 仓储实现
│       │   └── sqlite_repo_test.go                 # 仓储 CRUD 与手工修改保护单测
│       └── feishu/
│           ├── client.go                           # 飞书开放平台客户端（组织同步、就地安全覆写审批定义、反向读取 schema、事件订阅、群机器人卡片）
│           └── client_test.go                      # 飞书客户端结构解析与安全覆写校验单测
├── .env.example
├── CONTEXT.md
├── README.md
├── go.mod
└── go.sum
```

---

## 4. 数据库与缓存设计

### SQLite (WAL 模式，默认路径 `/opt/yw-attendance-engine/data/yudao.db`)

- **核心 PRAGMA 基线**：
  - `WriteDB`: `journal_mode=WAL`、`synchronous=NORMAL`、`mmap_size=33554432` (32MiB)、`cache_size=-8000` (8MiB)、`wal_autocheckpoint=0`、`busy_timeout=10000`、`_txlock=immediate`、`SetMaxOpenConns(1)`
  - `ReadDB`: `mode=ro&_query_only=on`、`query_only(ON)`、`SetMaxOpenConns(4..6)`
- **核心业务表（共 29 张：`001_init.sql` 28 张 + `002_feishu_approval_center.sql` 1 张）**：
  - **考勤与 HRM**：`attendance_employee`、`attendance_raw_record`、`attendance_daily_summary`、`attendance_shift_rule`、`attendance_hikvision_config`、`attendance_device`、`attendance_month_close`、`attendance_feishu_config`、`attendance_proxy_application`、`attendance_weekly_rank_config`、`attendance_leave_record`、`hrm_employee`、`hrm_attendance_leave`
  - **系统 RBAC 与缓存**：`system_users`、`system_role`、`system_user_role`、`system_menu`、`system_role_menu`、`system_dept`、`system_post`、`system_dict_type`、`system_dict_data`、`system_feishu_app_config`、`sys_kv_cache`
  - **审批与调度**：`bpm_process_instance`、`bpm_task`、`feishu_approval_definition`、`infra_job`、`infra_job_log`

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

- **API 路由兼容与新增能力**：
  - 基础探针与系统接口：`/health`（含内存与 SQLite 池/PRAGMA 状态）、`/metrics`、`/admin-api/attendance/**`、`/admin-api/hrm/**`、`/admin-api/system/**`、`/admin-api/bpm/**`、`/admin-api/infra/**`、`/hik-push`、`/webhook/feishu`。
  - **模块化飞书审批流配置中心**：`/admin-api/bpm/feishu-approval/{presets,list,get,save,delete,import-from-feishu,publish,subscribe}`，支持 `attendance_proxy` / `kingdee_erp` / `custom` 模块、从飞书反向导入控件结构、API 字段对齐映射（含 `fieldList` 明细数组如 `FEntity[].FMaterialId`）与插件式回调分发（`DispatchFeishuApproval`）。
  - **飞书组织与车间人员选项**：`/admin-api/attendance/feishu/org-options`（返回已同步部门及主管 `leaderOpenId`、飞书员工与车间在职员工名册）。
  - **BPM 详情与任务流转**：`/admin-api/bpm/process-instance/{get-approval-detail,get-bpmn-model-view,get-print-data,get-next-approval-nodes,get-form-fields-permission,cancel-by-admin}`、`/admin-api/bpm/task/{list-by-process-instance-id,withdraw}`。
  - **车间代请假/补卡双向联动**：复用已存在 API 模版 `FC604070-4F34-4EC3-AEED-936D3BE3ACE1`（7 个结构化控件含 `fieldList` `proxy_details`），支持单次批量代多人申请、飞书审批通过后自动回写 `attendance_leave_record` 并重算日汇总，以及每 15 分钟 `feishuProxyApprovalSyncJob` 兜底同步。
- **已下线路由**：已移除所有 `/admin-api/crm/**` 接口；`/admin-api/system/auth/get-permission-info` 自动剔除 `"CRM系统"` 及其全部子菜单节点。
- **考勤核心核算规则**：双厂区工号前缀（`a`/`x`）、跨天夜班状态机、半小时向上取整扣减、满勤就餐重叠扣除、单设备自适应时钟校准、财务式月结封档与双 Sheet Excel 导出保持一致（详见域模型与单测）。

---

## 6. 部署、迁移与运维规范

1. **本地测试与验证**：
   ```bash
   cd yw-attendance-engine
   go test -v -count=1 ./...
   ```
2. **纯 Go 静态交叉编译（零 CGO）**：
   ```powershell
   # Windows PowerShell
   cd yw-attendance-engine
   $env:CGO_ENABLED="0"; $env:GOOS="linux"; $env:GOARCH="amd64"
   go build -ldflags="-s -w" -trimpath -o yw-attendance-engine-linux ./cmd/server
   ```
3. **AWS 生产滚动发布（通过工作区根目录 `tools_remote.py`）**：
   ```bash
   python tools_remote.py upload aws yw-attendance-engine/yw-attendance-engine-linux /tmp/yw-attendance-engine-new
   python tools_remote.py run aws "sudo systemctl stop yw-attendance && sudo mv /tmp/yw-attendance-engine-new /opt/yw-attendance-engine/yw-attendance-engine && sudo chmod +x /opt/yw-attendance-engine/yw-attendance-engine && sudo systemctl start yw-attendance && sudo systemctl is-active yw-attendance"
   ```
4. **健康检查、日志与 Litestream R2 灾备**：
   - 将 `deploy/systemd/yw-attendance.service` 与 `deploy/systemd/litestream.service` 安装至 `/etc/systemd/system/`，并在 `/opt/yw-attendance-engine/.env`（`chmod 600`）配置 `LITESTREAM_R2_*` 等环境变量。
   - 日常健康与备份状态核验：
     ```bash
     python tools_remote.py run aws "curl -sS http://127.0.0.1:48080/health && echo '' && sudo systemctl is-active litestream"
     python tools_remote.py run aws "sudo journalctl -u yw-attendance -n 50 --no-pager"
     ```
   - 灾难恢复一键还原：`sudo bash /opt/yw-attendance-engine/deploy/litestream/restore.sh`。
5. **历史迁移脚本（仅供参考）**：生产环境 PostgreSQL 已下线销毁，`scripts/migrate_pg_to_sqlite.py` 仅作为历史上 PG → SQLite 一次性迁移核对归档留存。

---

## 7. 后续开发指南 (Dev Guidelines)

1. **Schema 变更**：在 `migrations/` 增量新增 SQL 文件（使用 `INTEGER` 布尔与 `Asia/Shanghai` 文本时间，保留 `tenant_id`、`deleted` 软删字段），确保幂等兼容旧库启动升级。
2. **Domain / Repository 层**：纯内存领域计算放在 `internal/domain/`；SQL 读写在 `internal/adapters/repositories/` 与 `handlers/http/` 严格区分 `store.ReadDB` 与 `store.WithWriteTx` / `store.ExecWrite` / `store.WriteQueryRowInt64`，日期字段使用 `db.LocalTime` / `db.NullLocalTime`。
3. **工程红线与注意事项**：
   - **严禁通过 API 新建飞书审批定义**：绝不允许调用空 `approval_code` 的 `POST /open-apis/approval/v4/approvals`。仅允许对**已存在**的 API 模版通过 `OverwriteApprovalDefinition` / `OverwriteGenericApprovalDefinition` 执行「先 `GET` 校验存在 → 显式传 `approval_code` 覆写 → 校验返回 `approval_code == targetCode`」的安全就地覆写；同步遵守已验证的飞书 v4 协议细节（`config.can_update_process: true`；POST `form_content` 用 `"value"`，GET 返回 `"option"` / `"children"`）。
   - **金蝶 WebAPI 审核约束**：调用金蝶审核接口必须强制传递 `"IsVerifyProcInst": "false"`（配置中心 `kingdee_erp` 模块已由服务端强制锁定）。
   - **密钥安全**：严禁在源码、日志或数据库中硬编码、明文打印或明文保存飞书 `app_secret`、海康 `app_secret`、Webhook URL、金蝶密钥及 Cloudflare R2 凭证（DB 必须经 AES 加解密，R2 凭证仅存于权限 `600` 的 `.env`）。
   - **全链路请求头与工号规范**：所有非白名单内部 API 均需携带 `tenant-id: 1` 请求头；海康等外部实体工号入库/查询务必经过 `FormatFactoryEmployeeNo` 处理。
   - **WAL Checkpoint 隔离**：`WriteDB` 必须保持 `PRAGMA wal_autocheckpoint = 0`，严禁在应用代码中手动执行 `PRAGMA wal_checkpoint`，以免破坏 Litestream WAL 复制链。
