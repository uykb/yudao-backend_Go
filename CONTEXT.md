# 耀威智能制造（自动考勤与业务协同系统） - 项目上下文基线 (Context Baseline)

> 最后更新基线：`2026-12-15`（品牌名称 `sys.brand.name`：`耀威智能制造`；后端主线 `0e10d39`，前端主线 `bd146c3`）

## 1. 项目概述
- **项目目标**：构建零外部中间件、极低内存占用的多厂区自动考勤与业务协同后端引擎（支持海康互联第一阶段深度整合：统一网关 / `User-Access-Token` / 组织部门映射 / 员工全生命周期下发销权与反向比对补齐、云端兜底补拉、双班倒跨天状态机核算、双 Sheet 企业级 Excel 导出、飞书定时推送/排行榜/销售日报/车间代请假全链路双向联动与撤回重算、通用模块化飞书审批流配置中心、完整 BPM 流程视图与 HRM 员工同步，并配套四大轻量基础设施模块：**系统运行状态**、**文件与图纸库**、**系统参数配置**、**异常与回调日志**及全链路鉴权/扫描降噪加固）。
- **核心技术栈与版本**：
  - **语言与运行时**：Go `1.26.0`（`CGO_ENABLED=0` 静态编译，`GOMEMLIMIT=20MiB`、`GOGC=50`）
  - **Web 与路由框架**：`github.com/gin-gonic/gin v1.12.0` + `golang.org/x/crypto/acme/autocert`（原生 HTTPS/ACME 证书自动托管）
  - **嵌入式数据库**：`modernc.org/sqlite v1.64.0`（Pure-Go SQLite WAL 双连接池：`ReadDB` 4~6 只读连接 + `WriteDB` 单写连接 `_txlock=immediate` + Go `sync.Mutex` 写锁；`PRAGMA wal_autocheckpoint = 0`）
  - **进程内热缓存（零 Redis）**：`HotCache`（并发安全内存 TTL 映射 + `sys_kv_cache` L2 持久化兜底，支撑登录态、防重放、海康 `App-Access-Token`/`User-Access-Token`、系统参数热缓存与定时任务防重锁）
  - **异步削峰队列**：容量 `8192` 的内存带缓冲 channel（`queueCh`），双 Worker 消费并支持优雅停机 Drain 排空
  - **灾备同步**：Litestream v0.5.20 每 10 秒增量同步 WAL 至 Cloudflare R2，提供一键 `restore.sh`
  - **报表导出**：`github.com/xuri/excelize/v2 v2.11.1`
  - **部署与日志**：`systemd` 托管单二进制服务 + `systemd-journald` 标准流日志
- **精简移除与模块预留说明**：
  - CRM 业务模块、历史 CRM 角色（通过 `007_cleanup_crm_roles.sql` 软删并与 RBAC 角色去重）、历史 Java/Spring Boot (`yudao.service`)、GORM、Temporal 工作流、PostgreSQL、MariaDB、Redis、Caddy、`cad_cache` 及 `yudao-ui-admin-uniapp` 已全部清理下线；登录鉴权接口自动过滤 `"CRM系统"` 及其全部子菜单，历史 BPM CRM 测试数据已清零。
  - 与当前 Go + SQLite 生产架构不符的历史冗余/未实现菜单（如 Redis/MySQL/Java/SkyWalking 监控、代码生成、数据源配置、表单构建、Swagger API 文档、API 访问日志、WebSocket 演示、租户/短信/邮件/站内信/公告、审计日志、OAuth 2.0、三方登录、地区管理、BPM 用户分组与抄送我的等）已通过 `004_prune_obsolete_menus.sql` 软删下线并在运行时菜单过滤中兜底剔除。
  - 金蝶云星空（Kingdee ERP）对接当前在**飞书审批流配置中心**以模块化插件（`kingdee_erp` + API 字段对齐 + 服务端强制锁定 `isVerifyProcInst = "false"`）预留统一接入。

---

## 2. 系统架构与组件职责

项目采用 **DDD 六边形架构（Domain / Port / Adapter）**，各核心组件职责与数据流向如下：

1. **HTTPS 接入层（Go 原生 `autocert` / Gin）**：
   - 监听 `:80`（ACME HTTP-01 验证 + 301 跳转 HTTPS）、`:443`（TLS >= 1.2 自动续期证书，服务域名 `crm.gzyaowei.cn`、`api.uykb.eu.org`）及 `:48080`（本机内网 HTTP）。
   - 直接托管 `/m/*` 移动端 301 重定向，经过全局中间件链：`Recovery` → `LoggerMiddleware` → `ErrorLogMiddleware(store)` → `CORSMiddleware` → `TenantMiddleware`（强制/默认租户 `tenant_id = 1`）→ `AuthMiddleware(hotCache, sysRepo)`（统一 Bearer Token 鉴权与白名单放行）。
2. **嵌入式 SQLite 双连接池（`internal/adapters/db/sqlite.go` + `migrations/*.sql`）**：
   - 启动时执行 `embed.FS` 内嵌 SQL 迁移，初始化 **33 张核心表**（`001_init.sql` 28 张 + `002_feishu_approval_center.sql` 1 张 `feishu_approval_definition` + `005_infra_modules.sql` 3 张 `infra_file`/`infra_config`/`infra_api_error_log` + `008_hikvision_deep_integration.sql` 1 张 `attendance_hik_dept_mapping` 并扩展海康账号及员工凭证状态字段）、**11 个热查询复合索引**（`003_indexes_and_fixes.sql` 10 个 + `008_hikvision_deep_integration.sql` 1 个），并完成冗余菜单清理（`004_prune_obsolete_menus.sql`）、扁平 2 级 4 大业务域菜单重排（`006_menu_restructure.sql`）与历史 CRM 角色清理（`007_cleanup_crm_roles.sql`）。
   - 幂等初始化默认白/夜班规则、5 条核心定时任务及动态菜单（包括挂接在 `审批与协同` `parent_id = 148` 下的 `飞书审批流配置` `id = 13050`，以及挂接在 `运维与平台` `parent_id = 2` 下的 `系统运行状态` `id = 13060`）。
   - **ReadDB** (`mode=ro&_query_only=on`, `MaxOpenConns=4..6`) 服务高频并发查询。
   - **WriteDB** (`_txlock=immediate`, `MaxOpenConns=1`, `writeMu sync.Mutex`, `wal_autocheckpoint=0`) 串行化写入，杜绝 `SQLITE_BUSY`，并将 WAL Checkpoint 控制权完全交由 Litestream。
   - 所有时间字段以 `Asia/Shanghai` 墙上时间文本 (`YYYY-MM-DD HH:MM:SS`) 存储，通过 `db.LocalTime` / `db.NullLocalTime` 扫码还原。
3. **Go 核心引擎（`yw-attendance-engine`）**：
   - **HTTP Handlers**：提供考勤台账、原始流水、月结封档、员工/HRM 同步、海康配置与第一阶段深度整合接口（含根部门发现、组织映射、批量下发/销权、人员反向补齐）、海康回调、飞书管理群推送/代请假与直接撤回、周榜/销售部日报、飞书组织架构下拉选项（`/admin-api/attendance/feishu/org-options`）、通用模块化飞书审批流配置中心（`feishu_approval_center.go`）、框架原生定时任务与基础设施四大运维模块（`infra_handler.go` / `infra_job_handler.go` / `infra_modules_handler.go`）、Excel 导出、系统鉴权/RBAC 及完整 BPM 审批详情/BPMN 流程图/任务撤回接口（`bpm_handler.go`）。
   - **Feishu Approval & Webhook Adapter (`feishu/client.go` + `feishu_webhook.go` + `feishu_approval_center.go`)**：
     - 支持对**已存在**的飞书 API 审批定义执行带校验的就地覆写复用（`OverwriteApprovalDefinition` / `OverwriteGenericApprovalDefinition`）、事件订阅与反向结构导入；并支持对审批**实例**执行 `CancelApprovalInstance`（`POST /open-apis/approval/v4/instances/cancel`）。
     - 发起飞书代请假后立即同步 `hrm_attendance_leave`（状态 `1=审批中`）；通过 `DispatchFeishuApproval` + `RegisterModuleHandler` 模块化分发飞书审批回调事件（内置 `attendance_proxy`、`kingdee_erp`、`custom`），审批通过后自动回写 `attendance_leave_record` 并重算关联员工考勤汇总。
     - 支持从「代申请台账」与「请假与补卡」双入口直接撤回/撤销请假：尽力撤销飞书进行中实例、软删除 `attendance_leave_record`、保留 `hrm_attendance_leave` 记录为 `4=已取消` 并追加审计备注、自动触发考勤重算，并受月结封档锁账校验保护。
   - **Hikvision Adapter (`gateway.go` + `sync_manager.go` + `service.go` + `calibration.go` + `webhook_queue.go` + `crypto.go`)**：
     - 完成第一阶段深度整合：统一网关封装（`App-Access-Token` + 基于 `code2Token` `authCode` 换取的 `User-Access-Token`）、鳌头厂区启用 `querySecret` RSA 加解密与 `person/page` `departNo` 对齐、厂区根部门自动发现与本地班组/部门映射表（`attendance_hik_dept_mapping`）、员工入离职生命周期同步 / 凭证注销（`revoke-hikvision`）与云端人员反向拉取比对补齐（`pull-persons`）。
     - 接收海康互联 Webhook 实时推送（`/hik-push`），经 256 KB 限流、Token 校验、事件时间戳窗与 `HotCache.SetNXMemory` 防重放后入队 `8192` 容量 channel 异步削峰，由双 Worker 消费并结合 3 秒防抖合并重算；优雅停机时自动排空队列 (`Shutdown`)；内置单设备自适应时钟偏差校准（保留 `raw_punch_time`）与后台云端补拉调度器（每 15 分钟自动拉取最近 1 天；启动后 5 秒补拉最近 3 天）。
   - **Attendance Domain**：纯内存确定性状态机（`Calculator`）按员工 + 日期计算班次、迟到/早退分钟、半小时向上取整扣减、就餐时间重叠扣除及最终工时，并结合已批准请假记录（`attendance_leave_record`）自动标记 `StatusLeave (7)` 消除误判旷工。
   - **基础设施与原生定时任务调度器（`InfraHandler`：`infra_handler.go` + `infra_job_handler.go` + `infra_modules_handler.go`）**：
     - 四大运维实用模块：`系统运行状态`（Go 运行时内存/Goroutine + SQLite WAL 体积与连接池 + HotCache 与异常待办统计）、`文件与图纸库`（本地安全存储 + `/admin-api/infra/file/static/:filename` 鉴权访问）、`系统参数配置`（含 `infra:cfg:` HotCache 热缓存，如打卡防抖秒数/导出最大天数/异常日志保留天数/系统品牌名称）、`异常与回调日志`（`ErrorLogMiddleware` 自动采集 5xx/403/已知业务写接口 400 及回调异常并支持处理/忽略与 Excel 导出；自动过滤非业务路径扫描器 `POST /`/`/wp-json/*` 400 探测及 `http2: stream closed`、`context canceled`、`broken pipe` 等客户端断流错误）。
     - 兼容前端「运维与平台 → 定时任务」与「任务日志」，内置 Quartz 6 位 Cron 调度器与 `HotCache.SetNX` 分钟级防重触发，当前托管 **5 条**生产定时任务：
       1. `feishuWeeklyRankJob`（每周考勤排行榜推送）
       2. `feishuSalesReportDailySummaryJob`（销售部工作日报周一至周五 22:30 当日汇总，周末不触发）
       3. `feishuSalesReportMissingJob`（销售部工作日报周一至周六 08:00 未提交提醒，周日不触发）
       4. `attendanceDailyAnomalyNotifyJob`（车间管理群每日异常汇总）
       5. `feishuProxyApprovalSyncJob`（每 15 分钟飞书代请假/补卡状态兜底同步）
4. **前端配套基线（`yudao-ui-admin-vue3-2026.07`，Vercel `main` 自动部署）**：
   - 「耀威智能制造」品牌化登录页（简洁厂区协同文案与企业使命价值观）与工作台首页，全面落地 **Apple Liquid Glass 液态玻璃 + Dinggao 弹簧物理动效设计系统**（`src/styles/liquid-glass.scss` + `src/styles/var.css` 完整日间/夜间双主题语义色阶 + `BRAND_THEME_VERSION = 'yw-liquid-glass-v3'`：日间高饱和透光毛玻璃与 `#205faa` 钴蓝主色、夜间深色板岩钴蓝 `#0b1220`/`#111b2e`/`#4b8ef1`、分层级嵌套卡片/表格/分段控制器与高对比主次按钮）。
   - 扁平 2 级 **4 大业务域**菜单体系（`考勤与人事` / `审批与协同` / `运维与平台` / `组织与权限`），全量统一 `ep:*` 线性图标，标签栏图标与文字垂直水平居中对齐。
   - 业务功能同步完善：「个人中心」移除失效社交绑定 404 标签并适配主题 Banner；「考勤核算台账」默认展示 `核算台账(日)` 并简化切换标签为 `核算台账(日)` / `算薪工时(月)`；「班次与设备配置」接入海康第一阶段深度配置、部门映射与反向比对 UI；「请假与补卡」及代申请台账补全来源标识与带撤回原因的桌面端/移动端「撤回」交互；全站 `<768px` / `<640px` 移动端响应式卡片视图兼容。
5. **systemd + Litestream + systemd-journald**：
   - `yw-attendance.service` 守护单二进制运行，`litestream.service` 每 10 秒向 Cloudflare R2 同步增量 WAL，日志统一由 `journald` 采集检索。

**核心数据流向**：
`海康设备实时推送（限流/防重放 → 8192 内存 channel 队列削峰 → 双 Worker） / 定时云端拉取` → `单设备自适应时钟校准（保留 raw_punch_time）` → `工号按厂区加 a/x 前缀标准化` → `±50s 双时间窗去重` → `WriteDB 串行写入 attendance_raw_record` → `3s 防抖合并触发 Calculator 状态机（含前日夜班上下文 + 请假消旷工）` → `BatchSaveSummaries (ON CONFLICT DO UPDATE 且保护 is_manual_modified = 1)` → `写入 attendance_daily_summary` → `次月月结封档锁账并清理上月原始流水 / ReadDB 并发查询展示 / Excel 双 Sheet 导出 / 飞书群机器人与审批中心双向联动及撤回重算`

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
│   ├── 002_seed_defaults.sql                       # 默认白/夜班规则与预设定时任务种子
│   ├── 003_indexes_and_fixes.sql                   # 10 个热查询复合索引（考勤流水/请假/代申请/RBAC/BPM）
│   ├── 004_prune_obsolete_menus.sql                # 历史冗余/未实现基础设施与系统菜单软删清理
│   ├── 005_infra_modules.sql                       # 第 30~32 张表 (infra_file/infra_config/infra_api_error_log) 与运维菜单
│   ├── 006_menu_restructure.sql                    # 扁平 2 级 4 大业务域菜单重排与 ep:* 图标统一
│   ├── 007_cleanup_crm_roles.sql                   # 历史冗余 CRM 角色与用户角色绑定清理
│   └── 008_hikvision_deep_integration.sql          # 第 33 张表 attendance_hik_dept_mapping 及海康团队账号/凭证回执字段扩展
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
│       │   ├── attendance_ui_handler.go            # 路由注册、日汇总/HRM 请假与原始流水分页、重算触发（含月结锁账）、人工修正、班次配置
│       │   ├── attendance_employee_hrm_handler.go  # 考勤员工 CRUD、批量同步/注销海康凭证、同步至 HRM (hrm_employee)
│       │   ├── attendance_hikvision_handler.go     # 海康配置 CRUD、连通性测试、手动补拉、根部门/部门映射/人员反向拉取、设备重校准、hik-push 入队入口
│       │   ├── attendance_month_close_handler.go   # 考勤财务式月结封档与反结账 + attendance_month_close_test.go
│       │   ├── attendance_feishu_handler.go        # 飞书管理群异常推送、代请假/补卡双向联动、直接撤回 HRM 请假及飞书审批取消、组织架构下拉选项 + attendance_feishu_test.go
│       │   ├── attendance_weekly_rank_handler.go   # 飞书上周考勤排行榜 + attendance_weekly_rank_test.go
│       │   ├── attendance_excel_exporter.go        # 考勤双 Sheet 企业级 Excel 导出 + attendance_excel_exporter_test.go
│       │   ├── feishu_approval_center.go           # 模块化飞书审批流配置中心 CRUD、反向导入、就地发布、订阅与插件路由 + feishu_approval_center_test.go
│       │   ├── feishu_report_job.go                # 飞书汇报「销售部工作日报」推送任务（MON-FRI 22:30 / MON-SAT 08:00）
│       │   ├── feishu_webhook.go                   # 飞书审批事件回调验签与 DispatchFeishuApproval 统一分发
│       │   ├── bpm_handler.go                      # 完整 BPM 流程实例、审批详情、BPMN 视图与任务撤回接口
│       │   ├── infra_handler.go / infra_job_handler.go # /metrics Prometheus 探针、HotCache 状态、原生 infra_job 调度器 + infra_job_test.go
│       │   ├── infra_modules_handler.go            # 文件与图纸库、参数配置、轻量异常日志采集 (ErrorLogMiddleware 含扫描与断流过滤) 与系统运行状态监控 + infra_modules_test.go
│       │   ├── system_handler.go                   # RBAC 鉴权与系统管理（菜单过滤自动剔除 CRM 及冗余运维/系统节点）
│       │   ├── websocket_handler.go / handler.go / middleware.go
│       │   ├── security_and_fixes_test.go          # 鉴权/CORS、月结保护、飞书防重放、文件上传、Cron、菜单过滤及四大运维模块单测
│       │   └── attendance_sqlite_integration_test.go # HTTP + SQLite 端到端集成测试
│       ├── hikvision/
│       │   ├── gateway.go                          # 海康互联统一网关（App/User-Access-Token 缓存与 code2Token、RSA 加解密对齐、REST 请求封装）+ gateway_test.go
│       │   ├── sync_manager.go                     # 海康第一阶段深度同步（根部门发现、部门映射同步、人员下发/销权、云端人员分页拉取比对补齐）
│       │   ├── service.go                          # 海康 Token (HotCache)、人员同步、云端分页拉取与定时调度
│       │   ├── calibration.go                      # 单设备自适应时钟偏差校准与历史流水重校准 + calibration_test.go
│       │   ├── webhook_queue.go                    # 8192 容量异步削峰队列、双 Worker、防重放、3s 防抖及 Shutdown Drain + webhook_queue_test.go
│       │   └── crypto.go                           # RSA PKCS8 加解密与 AES 密钥加解密 + crypto_test.go
│       ├── repositories/
│       │   ├── sqlite_attendance_repo.go           # SQLite 考勤仓储实现（ReadDB/WriteDB 显式分离 + is_manual_modified 保护）
│       │   ├── sqlite_system_repo.go               # SQLite 系统 RBAC 仓储实现（角色查询去重 + 用户角色清理）
│       │   └── sqlite_repo_test.go                 # 仓储 CRUD、角色去重与手工修改保护单测
│       └── feishu/
│           ├── client.go                           # 飞书开放平台客户端（组织同步、就地安全覆写审批定义、审批实例查询与撤回、反向读取 schema、事件订阅、群机器人卡片）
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
- **核心业务表（共 33 张：`001_init.sql` 28 张 + `002_feishu_approval_center.sql` 1 张 + `005_infra_modules.sql` 3 张 + `008_hikvision_deep_integration.sql` 1 张；另含 `003_indexes_and_fixes.sql` 10 个与 `008` 1 个热查询复合索引）**：
  - **考勤与 HRM**：`attendance_employee`、`attendance_raw_record`、`attendance_daily_summary`、`attendance_shift_rule`、`attendance_hikvision_config`、`attendance_hik_dept_mapping`、`attendance_device`、`attendance_month_close`、`attendance_feishu_config`、`attendance_proxy_application`、`attendance_weekly_rank_config`、`attendance_leave_record`、`hrm_employee`、`hrm_attendance_leave`
  - **系统 RBAC 与缓存**：`system_users`、`system_role`、`system_user_role`、`system_menu`、`system_role_menu`、`system_dept`、`system_post`、`system_dict_type`、`system_dict_data`、`system_feishu_app_config`、`sys_kv_cache`
  - **审批与调度**：`bpm_process_instance`、`bpm_task`、`feishu_approval_definition`、`infra_job`、`infra_job_log`
  - **基础设施与运维**：`infra_file`、`infra_config`、`infra_api_error_log`

### HotCache Key 规范（替代原 Redis）

| Key 格式 | 存储级别 | TTL | 用途 |
| :--- | :--- | :--- | :--- |
| `yw_go_token:<accessToken>` | 内存 + `sys_kv_cache` | 24 小时 | 用户登录访问令牌会话缓存（重启自动预热恢复） |
| `yw_go_refresh:<refreshToken>` | 内存 + `sys_kv_cache` | 7 天 | 用户刷新令牌会话缓存 |
| `attendance:hik:app_token:<tenantID>:<factoryCode>` | 内存 + `sys_kv_cache` | ~24 小时 | 海康互联开放平台 `App-Access-Token` 缓存 |
| `attendance:hik:user_token:<tenantID>:<factoryCode>` | 内存 + `sys_kv_cache` | ~24 小时 | 海康互联开放平台 `User-Access-Token` 缓存（用于部门/人员组织接口） |
| `attendance:hik:dedup:<tenantID>:<eventKey>` | 纯内存 (`SetNXMemory`) | 24 小时 | 海康 Webhook 事件级防重放去重（零磁盘 I/O） |
| `attendance:feishu:notify:<tenantID>:<factory>:<date>` | 内存 + `sys_kv_cache` (`SetNX`) | 24 小时 | 车间管理群每日异常汇总防重复推送锁 |
| `attendance:feishu:weekly_rank:<tenantID>:<fromDate>` | 内存 + `sys_kv_cache` (`SetNX`) | 7 天 | 飞书每周考勤排行榜防重复推送锁 |
| `infra:job:run:<jobID>:<YYYYMMDDHHMM>` | 内存 + `sys_kv_cache` (`SetNX`) | 90 秒 | 原生定时任务分钟级防重触发锁 |
| `infra:cfg:<configKey>` | 内存 | 5 分钟 | 系统参数配置（`infra_config`）按 Key 读取热缓存 |

### 生产菜单域结构（`006_menu_restructure.sql` 扁平 2 级）

| 顶级业务域 (menu_id) | 二级菜单与 `menu_id` | 核心前端路由/说明 |
| :--- | :--- | :--- |
| **考勤与人事** (`1476`) | `考勤核算台账(1524)`、`打卡流水日志(1510)`、`请假与补卡(1521)`、`员工花名册(1478)`、`班次与设备配置(1520)` | `/hrm/attendance/{month,clock,leave,config}`、`/hrm/employee/list` |
| **审批与协同** (`148`) | `待办审批(166)`、`发起申请(753)`、`我的申请(164)`、`已办记录(167)`、`飞书审批流配置(13050)` | `/bpm/task/{todo,create,my,done}`、`/bpm/manager/feishu-approval-flow` |
| **运维与平台** (`2`) | `系统运行状态(13060)`、`定时任务(14)`、`文件与图纸库(95)`、`异常与回调日志(89)`、`系统参数配置(10)` | `/infra/{monitor,job,file,api-error-log,config}` |
| **组织与权限** (`1`) | `部门管理(7)`、`岗位管理(8)`、`用户管理(4)`、`角色管理(5)`、`字典管理(9)`、`菜单管理(6)` | `/system/{dept,post,user,role,dict,menu}` |

---

## 5. 核心 API 与业务逻辑

- **API 路由兼容与新增能力**：
  - 基础探针与系统接口：`/health`（含内存与 SQLite 池/PRAGMA 状态）、`/metrics`、`/admin-api/attendance/**`、`/admin-api/hrm/**`、`/admin-api/system/**`、`/admin-api/bpm/**`、`/admin-api/infra/**`、`/hik-push`、`/webhook/feishu`。
  - **海康互联深度整合接口**：`/admin-api/attendance/hikvision-config/{discover-root-depart,dept-mappings,dept-mappings/save,dept-mappings/create-hik,pull-persons}` 与 `/admin-api/attendance/employee/{batch-sync-hikvision,revoke-hikvision}`，实现 `User-Access-Token` 鉴权、部门树映射、批量下发/注销门禁凭证及反向同步比对。
  - **基础设施与运维模块**：`/admin-api/infra/monitor/status`、`/admin-api/infra/file/{upload,static/:filename,page,create,delete,delete-list}`、`/admin-api/infra/config/{get-value-by-key,page,get,create,update,delete,delete-list,export-excel}`、`/admin-api/infra/api-error-log/{page,update-status,export-excel}`；全站接入 `AuthMiddleware`（Bearer 鉴权与白名单隔离）及 `ErrorLogMiddleware`（自动捕获 5xx/403/已知业务写接口 400 与回调异常，自动过滤外网扫描探测与客户端断流噪声）。
  - **模块化飞书审批流配置中心**：`/admin-api/bpm/feishu-approval/{presets,list,get,save,delete,import-from-feishu,publish,subscribe}`，支持 `attendance_proxy` / `kingdee_erp` / `custom` 模块、从飞书反向导入控件结构、API 字段对齐映射（含 `fieldList` 明细数组如 `FEntity[].FMaterialId`）与插件式回调分发（`DispatchFeishuApproval`）。
  - **飞书组织与车间人员选项**：`/admin-api/attendance/feishu/org-options`（返回已同步部门及主管 `leaderOpenId`、飞书员工与车间在职员工名册）。
  - **BPM 详情与任务流转**：`/admin-api/bpm/process-instance/{get-approval-detail,get-bpmn-model-view,get-print-data,get-next-approval-nodes,get-form-fields-permission,cancel-by-admin}`、`/admin-api/bpm/task/{list-by-process-instance-id,withdraw}`。
  - **车间代请假/补卡双向联动与撤回闭环**：复用已存在 API 模版 `FC604070-4F34-4EC3-AEED-936D3BE3ACE1`（7 个结构化控件含 `fieldList` `proxy_details`），支持单次批量代多人申请、提交即同步 `hrm_attendance_leave`、飞书审批通过后自动回写 `attendance_leave_record` 并重算日汇总、每 15 分钟 `feishuProxyApprovalSyncJob` 兜底同步；并提供 `POST/DELETE /admin-api/hrm/attendance/leave/cancel` 与 `DELETE /admin-api/attendance/proxy-apply/cancel?id=...&reason=...`，支持带原因撤回请假（含进行中飞书审批实例撤回、HRM 状态置为 `4=已取消`、考勤假单撤销重算与月结封档锁账校验）；`PageHrmLeave` 同步返回 `processInstanceId` 与 `factoryName`。
- **已下线路由与菜单角色过滤**：已移除所有 `/admin-api/crm/**` 接口；`/admin-api/system/auth/get-permission-info` 自动剔除 `"CRM系统"` 及其全部子菜单节点，过滤与当前架构不符的冗余/未实现基础设施与系统菜单节点，并保障用户角色查询去重与无残留 CRM 角色。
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
5. **配套前端验证与发布（`yudao-ui-admin-vue3-2026.07`）**：
   ```bash
   cd yudao-ui-admin-vue3-2026.07
   pnpm build:prod
   git push origin main   # 推送后自动触发 Vercel 生产构建与部署
   ```
6. **历史迁移脚本（仅供参考）**：生产环境 PostgreSQL 已下线销毁，`scripts/migrate_pg_to_sqlite.py` 仅作为历史上 PG → SQLite 一次性迁移核对归档留存。

---

## 7. 后续开发指南 (Dev Guidelines)

1. **Schema 变更与菜单兼容**：在 `migrations/` 增量新增 SQL 文件（使用 `INTEGER` 布尔与 `Asia/Shanghai` 文本时间，保留 `tenant_id`、`deleted` 软删字段），确保幂等兼容旧库启动升级；注意 `ensureAttendanceFeishuSchema()` 需保持菜单 `13050`（飞书审批流配置）挂接在 `parent_id = 148`、`path = 'manager/feishu-approval-flow'` 下，避免重启回退至废弃目录 `149`。
2. **Domain / Repository 层与测试覆盖**：纯内存领域计算放在 `internal/domain/`；SQL 读写在 `internal/adapters/repositories/` 与 `handlers/http/` 严格区分 `store.ReadDB` 与 `store.WithWriteTx` / `store.ExecWrite` / `store.WriteQueryRowInt64`，日期字段使用 `db.LocalTime` / `db.NullLocalTime`；新增鉴权、菜单或运维接口需同步补充 `security_and_fixes_test.go` 与集成测试验证。
3. **工程红线与注意事项**：
   - **严禁通过 API 新建飞书审批定义**：绝不允许调用空 `approval_code` 的 `POST /open-apis/approval/v4/approvals`。仅允许对**已存在**的 API 模版通过 `OverwriteApprovalDefinition` / `OverwriteGenericApprovalDefinition` 执行「先 `GET` 校验存在 → 显式传 `approval_code` 覆写 → 校验返回 `approval_code == targetCode`」的安全就地覆写；同步遵守已验证的飞书 v4 协议细节（`config.can_update_process: true`；POST `form_content` 用 `"value"`，GET 返回 `"option"` / `"children"`）。
   - **金蝶 WebAPI 审核约束**：调用金蝶审核接口必须强制传递 `"IsVerifyProcInst": "false"`（配置中心 `kingdee_erp` 模块已由服务端强制锁定）。
   - **密钥安全**：严禁在源码、日志或数据库中硬编码、明文打印或明文保存飞书 `app_secret`、海康 `app_secret`/`auth_password`、Webhook URL、金蝶密钥及 Cloudflare R2 凭证（DB 必须经 AES 加解密，R2 凭证仅存于权限 `600` 的 `.env`）。
   - **全链路请求头与工号规范**：所有非白名单内部 API 均需携带 `tenant-id: 1` 请求头；海康等外部实体工号入库/查询务必经过 `FormatFactoryEmployeeNo` 处理。
   - **WAL Checkpoint 隔离**：`WriteDB` 必须保持 `PRAGMA wal_autocheckpoint = 0`，严禁在应用代码中手动执行 `PRAGMA wal_checkpoint`，以免破坏 Litestream WAL 复制链。
