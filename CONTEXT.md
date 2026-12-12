# 自动考勤系统 - 项目上下文基线 (Context Baseline)

## 1. 项目概述
- **项目目标**：构建轻量级、低内存占用的多厂区自动考勤与企业核心后端引擎（支持海康互联实时事件推送、云端兜底补拉、双班倒跨天状态机核算、双 Sheet 企业级 Excel 导出及 HRM 员工联动）。
- **核心技术栈与版本**：
  - **语言与运行时**：Go `1.26.0`（`CGO_ENABLED=0` 静态编译，`GOMEMLIMIT=20MiB`、`GOGC=50`）
  - **Web 与路由框架**：`github.com/gin-gonic/gin v1.12.0` + `golang.org/x/crypto/acme/autocert`（原生 HTTPS/ACME 证书自动托管）
  - **数据库**：PostgreSQL 15（驱动 `github.com/jackc/pgx/v5 v5.13.0`，连接池 `MaxOpenConns=5`、`MaxIdleConns=1`；辅以 `gorm.io/gorm v1.31.2`）
  - **缓存**：Redis（`github.com/redis/go-redis/v9 v9.24.1`，无密码本地连接 `127.0.0.1:6379`）
  - **报表导出**：`github.com/xuri/excelize/v2 v2.11.1`
  - **部署与日志**：`systemd` 托管单二进制服务 + `systemd-journald` 标准流日志（原生 `autocert` 已接管原 Caddy 反向代理与 HTTPS/静态路由职责）

---

## 2. 系统架构与组件职责

项目采用 **DDD 六边形架构（Domain / Port / Adapter）**，各核心组件职责与数据流向如下：

1. **HTTPS 接入层（Go 原生 `autocert` / Gin）**：
   - 监听 `:80`（ACME HTTP-01 验证 + 301 跳转 HTTPS）、`:443`（TLS >= 1.2 自动续期证书，服务域名 `crm.gzyaowei.cn`、`api.uykb.eu.org`）及 `:48080`（本机内网 HTTP）。
   - 直接托管 `/cad-models/*` 静态文件与 `/m/*` 移动端 301 重定向，经过全局中间件链：`Recovery` → `LoggerMiddleware` → `CORSMiddleware` → `TenantMiddleware`（强制/默认租户 `tenant_id`）。
2. **Go 核心引擎（`yw-attendance-engine`）**：
   - **HTTP Handlers**：提供考勤台账、原始流水、员工/HRM 同步、海康配置与回调、Excel 导出、系统鉴权等 REST 接口。
   - **Hikvision Adapter**：接收海康互联 Webhook 实时推送（`/hik-push`），同时内置后台定时调度器（每 15 分钟自动拉取最近 1 天；启动后 5 秒补拉最近 3 天）调用海康云端接口 `/attendance/v1/origin-record/page`（鳌头厂区启用 RSA 私钥加解密），落地原始打卡并触发重算。
   - **Attendance Domain**：纯内存确定性状态机（`Calculator`）按员工 + 日期计算班次、迟到/早退分钟、半小时向上取整扣减、就餐时间重叠扣除及最终工时。
3. **PostgreSQL 15**：唯一持久化数据源，存储员工档案、原始打卡流水、日汇总核算结果、班次规则、海康配置、设备心跳及 HRM 档案。所有时间字段为 `timestamp without time zone`（按 `Asia/Shanghai` 墙上时间存取）。
4. **Redis**：存储用户登录态 Access/Refresh Token 会话与海康双厂区 `AppAccessToken` 凭证缓存。
5. **systemd + systemd-journald**：以 `yw-attendance.service` 守护进程运行，`log.Printf` 输出至标准输出/错误流并由 `journald` 自动归集持久化。

**核心数据流向**：
`海康设备实时推送 / 定时云端拉取` → `工号按厂区加 a/x 前缀标准化` → `±50s 窗口去重` → `写入 attendance_raw_record` → `Calculator 状态机按前日夜班上下文核算` → `BatchSaveSummaries (ON CONFLICT DO UPDATE 且保护 is_manual_modified = true)` → `写入 attendance_daily_summary` → `前端展示 / Excel 双 Sheet 导出`

---

## 3. 项目目录结构

```text
yw-attendance-engine/
├── cmd/
│   └── server/
│       └── main.go                              # 唯一入口：初始化 PG/Redis/DDD 依赖、调度器、HTTP/autocert 服务及优雅退出
├── configs/
│   └── config.go                                # 环境变量加载（PORT, DB_DRIVER, DB_DSN 等）
├── internal/
│   ├── domain/
│   │   ├── attendance/
│   │   │   ├── entity.go                        # 领域实体：Employee, ShiftRule, MealBreak, RawPunch, DailySummary, 状态常量
│   │   │   ├── employee_no.go                   # 双厂区工号前缀规范（鳌头 a / 新和 x）与 StripFactoryPrefix
│   │   │   ├── shift_rules.go                   # 默认白班(11.0H)/晚班(11.5H)班次与就餐时段规则
│   │   │   ├── calculator.go                    # 考勤状态机与工时核算核心引擎
│   │   │   ├── service.go                       # Recalculate 批量重算领域应用服务
│   │   │   ├── repository.go                    # 领域仓储接口定义 (Port)
│   │   │   ├── calculator_test.go               # 状态机、半小时取整、午间早退、跨夜级联等单测
│   │   │   └── employee_no_test.go              # 工号前缀标准化单测
│   │   ├── crm/                                 # CRM 客户与合同领域模型及服务
│   │   ├── system/                              # 系统用户、部门、角色等实体
│   │   └── workflow/                            # 审批流与金蝶/飞书集成活动
│   └── adapters/
│       ├── handlers/http/
│       │   ├── attendance_ui_handler.go         # 路由注册、日汇总/原始流水分页、重算触发、人工修正、班次配置
│       │   ├── attendance_employee_hrm_handler.go # 考勤员工 CRUD、同步至海康、同步至 HRM (hrm_employee)
│       │   ├── attendance_hikvision_handler.go  # 海康配置 CRUD、连通性测试、手动补拉、设备管理、hik-push 入口
│       │   ├── attendance_excel_exporter.go     # 考勤月度矩阵 + 出勤逐日流水明细双 Sheet Excel 导出
│       │   ├── attendance_excel_exporter_test.go # Excel 导出结构与时间格式单测
│       │   ├── handler.go                       # /health 探针与 /admin-api/attendance/engine/recalculate
│       │   ├── middleware.go                    # 日志、CORS、tenant-id 校验与免鉴权白名单
│       │   └── system_handler.go / crm_*.go / bpm_handler.go / infra_handler.go / feishu_webhook.go / websocket_handler.go
│       ├── hikvision/
│       │   ├── service.go                       # 海康 Token 管理、人员同步、云端分页拉取、Webhook 解析与定时调度
│       │   └── crypto.go                        # 鳌头厂区 RSA PKCS8 加解密与 AES 密钥加解密
│       ├── repositories/
│       │   ├── pg_attendance_repo.go            # PostgreSQL 考勤仓储实现（含 BatchSaveSummaries 幂等 Upsert）
│       │   ├── pg_system_repo.go                # PostgreSQL 系统权限仓储
│       │   └── gorm_crm_repo.go                 # GORM CRM 仓储
│       ├── feishu/client.go                     # 飞书开放平台客户端
│       └── kingdee/client.go                    # 金蝶云星空客户端
├── CONTEXT.md                                   # 项目上下文基线文档
├── go.mod
└── go.sum
```

---

## 4. 数据库与缓存设计

### PostgreSQL（库名：`yudao`，Schema：`public`）

| 表名 | 关键字段 | 核心索引 / 约束 | 说明 |
| :--- | :--- | :--- | :--- |
| `attendance_employee` | `id`, `tenant_id`, `employee_no`, `name`, `factory_name`, `dept_id`, `dept_name`, `card_number`, `status` (`0`在职/`1`离职), `entry_date`, `hik_person_no`, `sync_status`, `deleted` | `attendance_employee_pkey(id)`<br>`idx_att_emp_tenant(tenant_id, employee_no, factory_name)`<br>`uk_att_emp_tenant_empno UNIQUE(tenant_id, employee_no) WHERE deleted = false` | 考勤员工档案；`employee_no` 含厂区前缀（`a` 鳌头 / `x` 新和），全局唯一 |
| `attendance_raw_record` | `id`, `tenant_id`, `device_sn`, `direction`, `employee_no`, `employee_name`, `card_number`, `punch_time` (`timestamp without time zone`), `verify_mode`, `source_type` (`HIKVISION_OPEN` / `HIKVISION_CLOUD`), `process_status`, `raw_payload`, `factory_name`, `deleted` | `attendance_raw_record_pkey(id)`<br>`idx_att_raw_punch(tenant_id, punch_time)`<br>`idx_att_raw_emp(tenant_id, employee_no, factory_name)` | 原始打卡流水；读取时需显式锚定 `Asia/Shanghai` |
| `attendance_daily_summary` | `id`, `tenant_id`, `attendance_date` (`date`), `employee_no`, `employee_name`, `factory_name`, `dept_id`, `dept_name`, `shift_code` (`DAY_SHIFT`/`NIGHT_SHIFT`), `clock_in_time`, `clock_out_time`, `clock_in_device`, `clock_out_device`, `actual_work_hours`, `status` (`0`~`8`), `late_minutes`, `early_minutes`, `is_manual_modified`, `modify_reason`, `modify_user`, `modify_time`, `deleted` | `attendance_daily_summary_pkey(id)`<br>`attendance_daily_summary_tenant_id_attendance_date_employee_key UNIQUE(tenant_id, attendance_date, employee_no, factory_name)` | 日考勤核算结果；`BatchSaveSummaries` 仅在 `is_manual_modified = false` 时更新 |
| `attendance_shift_rule` | `id`, `tenant_id`, `shift_code`, `shift_name`, `start_time`, `end_time`, `is_cross_day`, `late_tolerance_minutes`, `early_tolerance_minutes`, `standard_work_hours` (`11.0`/`11.5`), `deleted` | 主键 `id` | 班次规则配置表 |
| `attendance_hikvision_config` | `id`, `tenant_id`, `factory_code` (`XINHE`/`AOTOU`), `factory_name`, `app_key`, `app_secret` (AES加密), `verification_token`, `api_base_url`, `enabled`, `deleted` | 主键 `id` | 双厂区海康互联开放平台凭证配置 |
| `attendance_device` | `id`, `tenant_id`, `device_sn`, `channel_no`, `name`, `factory_code`, `factory_name`, `status`, `last_heartbeat_time`, `deleted` | 唯一约束 `(tenant_id, device_sn, channel_no, deleted)` | 门禁/考勤机设备与厂区映射及心跳 |
| `attendance_leave_record` | `id`, `tenant_id`, `factory_name`, `employee_no`, `employee_name`, `leave_type`, `start_time`, `end_time`, `leave_hours`, `approval_status`, `deleted` | 主键 `id` | 考勤请假记录表 |
| `hrm_employee` | `id`, `tenant_id`, `name`, `job_number`, `mobile`, `dept_id`, `post_name`, `work_address`, `entry_status` (`1`在职/`4`离职), `entry_time`, `deleted` | `hrm_employee_pkey(id)` | HRM 正式员工档案，与 `attendance_employee` 通过 `job_number = employee_no` 同步 |

### Redis Key 规范

| Key 格式 | 数据结构 | TTL | 用途 |
| :--- | :--- | :--- | :--- |
| `yw_go_token:<accessToken>` | String (JSON) | 24 小时 | 用户登录访问令牌会话缓存 |
| `yw_go_refresh:<refreshToken>` | String (JSON) | 7 天 | 用户刷新令牌会话缓存 |
| `attendance:hik:app_token:<tenantID>:<factoryCode>` | String | 按海康返回有效期（默认 24h） | 海康互联开放平台 `App-Access-Token` 缓存（按租户+厂区 `XINHE`/`AOTOU` 隔离） |

*注：打卡防重逻辑（`isDuplicatePunch`）当前基于 PostgreSQL `attendance_raw_record` 索引在 `±50s` 时间窗内直接查询去重，不依赖 Redis Key。*

---

## 5. 核心 API 与业务逻辑

### 核心 API 列表

| 分组 | Method | 路径 | 简述 |
| :--- | :--- | :--- | :--- |
| 健康/引擎 | `GET` | `/health` | 服务健康检查与 Go 运行时内存指标 |
| 引擎重算 | `POST/GET` | `/admin-api/attendance/engine/recalculate` | 指定日期/员工/厂区批量重算状态机 |
| 日汇总台账 | `GET` | `/admin-api/attendance/daily-summary/page` | 分页查询日考勤核算结果（兼容原始/前缀工号） |
| | `POST` | `/admin-api/attendance/daily-summary/recalculate` | 触发指定日期/月份重算并标记流水 `process_status=1` |
| | `PUT` | `/admin-api/attendance/daily-summary/manual-modify` | 人工修正工时、状态与上下班时间（置 `is_manual_modified=true`） |
| | `GET` | `/admin-api/attendance/daily-summary/month-payroll-summary` | 车间算薪月汇总（白/夜班工时、周末加班、迟到早退次数） |
| | `GET` | `/admin-api/attendance/daily-summary/export-excel` | 导出双 Sheet 企业级考勤 Excel |
| 原始流水 | `GET` | `/admin-api/attendance/raw-record/page` | 分页查询原始打卡记录 |
| 员工与 HRM | `GET/POST/PUT/DELETE` | `/admin-api/attendance/employee/{page,list-active,get,create,update,delete}` | 员工档案管理（创建/更新自动规范 `a`/`x` 前缀） |
| | `POST` | `/admin-api/attendance/employee/sync-hikvision` / `batch-sync-hikvision` | 下发员工至海康云端（自动 `StripFactoryPrefix`） |
| | `POST` | `/admin-api/attendance/employee/sync-hrm` | 全量同步车间员工与请假至 `hrm_employee` |
| | `GET` | `/admin-api/hrm/employee/page` | HRM 员工列表查询 |
| | `GET` | `/admin-api/hrm/attendance/statistics/{month-record-page,month-record-export-excel}` | HRM 月度统计与导出 |
| 海康对接 | `GET/POST` | `/admin-api/attendance/device/hik-push`（及不带 `/admin-api` 兼容路径） | 海康事件订阅握手与实时打卡推送接收（白名单免 JWT） |
| | `GET/PUT/POST` | `/admin-api/attendance/hikvision-config/{get,list,save,test-connection,sync-raw-records}` | 双厂区海康配置管理与云端补拉 |
| | `GET/POST/PUT/DELETE` | `/admin-api/attendance/device-config/*` | 考勤设备配置管理 |

### 核心业务逻辑说明

1. **双厂区工号唯一性规范（`employee_no.go`）**：
   - 海康侧两厂区允许存在相同工号（如 `10035`），系统内部统一使用 `FormatFactoryEmployeeNo` 转换：**鳌头厂区加小写 `a` 前缀**（`a10035`、`aC031`），**新和厂区加小写 `x` 前缀**（`x10035`、`xA104`），大小写敏感防重。向海康下发人员时通过 `StripFactoryPrefix` 剥离前缀。
2. **班次识别与跨天防串班（`calculator.go`）**：
   - 将数据库扫出的打卡时间按年月日时分秒重新锚定至 `Asia/Shanghai`。
   - **前日夜班隔离**：若 `prevSummary` 为 `NIGHT_SHIFT` 且有打卡记录，当日 `00:00–10:30` 的打卡归属前一日下班卡，不参与当日研判。
   - **夜班缺上班卡防级联**：白天（`06:00–16:00`）无卡，且满足「傍晚 `18:00+` 有卡」**或**「次日 `00:00–05:30` 有凌晨卡」**或**「延续夜班排班且次日无 `10:30–16:00` 日间卡但有 `18:00+` 傍晚卡」时，判定为 `NIGHT_SHIFT`，防止次日下班卡误算成次日白班造成连续多日错班。
   - **上下班卡窗口**：
     - 白班（`DAY_SHIFT`）：上班取 `06:00–13:00` 最早卡；下班优先取 `16:00–23:59:59` 最晚卡，若无则兜底取与上班卡间隔 `>= 30 分钟` 的当日最晚卡（兼容午间早退）。
     - 晚班（`NIGHT_SHIFT`）：上班取当日 `18:00–23:59:59` 最早卡；下班取次日 `00:00–10:30` 最晚卡，若无则兜底取当日 `>= 22:30` 且晚于上班卡的最晚卡。
3. **工时核算与半小时向上取整规则**：
   - **迟到/早退分钟**：迟到满 `>= 60s` 起按 `ceil(秒数 / 60)` 计分钟；早退只要 `< 标准下班时间`（`> 0s`）即按 `ceil(秒数 / 60)` 计分钟。
   - **半小时向上取整扣减**：迟到/早退 1 分钟起按 `((分钟数 + 29) / 30) * 30` 分钟向标准区间内收缩有效区间 `[effStart, effEnd]`。
   - **就餐时段重叠扣除**：
     - **白班（`08:00–20:00`）**：扣除 `12:00–12:30` 与 `18:00–18:30` 共 `1.0` 小时 → 满勤 **`11.0H`**。
     - **晚班（`20:00–次日08:00`）**：扣除次日 `00:00–00:30` 共 `0.5` 小时 → 满勤 **`11.5H`**。
     - 仅扣除与 `[effStart, effEnd]` 实际重叠的就餐时间。
4. **Excel 导出规范（`attendance_excel_exporter.go`）**：
   - Sheet 1「X月考勤」为在职/离职分区的月度矩阵及公式统计；Sheet 2「出勤逐日流水明细」保留选定日期内全量记录（含 1 号旷工行），`实际上班/下班打卡时间` 仅输出 `15:04:05`，`当日所有打卡记录` 按 `Asia/Shanghai` 窗口完整聚合且不跨天重复。

---

## 6. 部署、运维与日志规范

- **HTTPS / 路由接管（替代 Caddy）**：
  - 生产环境已停用独立 Caddy 进程，由 `cmd/server/main.go` 启用 `ENABLE_TLS=true` 直接监听 `:80` 与 `:443`，使用 `autocert.Manager` 将证书缓存至 `/opt/yw-attendance-engine/certs`，并在 Gin 中直接服务 `/cad-models/*` 与 `/m/*` 301 重定向。
- **systemd 服务配置（`/etc/systemd/system/yw-attendance.service`）**：
  - 运行用户：`admin`（通过 `AmbientCapabilities=CAP_NET_BIND_SERVICE` 绑定 `:80/:443`）
  - 工作目录与二进制：`/opt/yw-attendance-engine/yw-attendance-engine`
  - 核心环境变量：`PORT=48080`、`REDIS_ADDR=127.0.0.1:6379`、`DB_DRIVER=postgres`、`DB_DSN=postgres://yudao:***@127.0.0.1:5432/yudao?sslmode=disable&TimeZone=Asia/Shanghai`、`GOMEMLIMIT=20MiB`、`GOGC=50`、`ENABLE_TLS=true`、`TLS_HOSTS=crm.gzyaowei.cn,api.uykb.eu.org`、`CAD_CACHE_DIR=/opt/yudao/script/cad_cache`
  - 重启策略：`Restart=always`、`RestartSec=3`、`LimitNOFILE=65535`
  - 构建发布命令：
    ```bash
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -trimpath -o yw-attendance-engine ./cmd/server
    ```
- **日志规范（对接 `systemd-journald`）**：
  - 统一使用 Go 标准库 `log.Printf` / `log.Println` 输出至标准输出/标准错误（不自建本地滚动日志文件），通过 `[INFO]`、`[WARN]`、`[ERROR]`、`[FATAL]` 及模块前缀（如 `[Hikvision][Webhook]`、`[HTTP]`）分级标识，由 `systemd-journald` 统一采集检索（`journalctl -u yw-attendance`）。

---

## 7. 后续开发指南 (Dev Guidelines)

- **标准迭代流程**：
  1. **Schema 变更**：先在 PostgreSQL 确认或变更表结构与索引（保留 `tenant_id`、`deleted` 软删字段，时间字段使用 `timestamp without time zone`）。
  2. **Domain 层**：更新 `internal/domain/<module>/entity.go` 与纯内存领域逻辑（如 `calculator.go`），确保无外部 IO 依赖并编写单元测试（`*_test.go`）。
  3. **Adapter / Repository 层**：实现或更新 `pg_*_repo.go` SQL 读写（注意 `Scan` 出的时间必须显式用 `time.Date(..., loc)` 锚定 `Asia/Shanghai`）。
  4. **HTTP Handler & 路由**：在 `internal/adapters/handlers/http/` 注册路由，遵循统一响应 `{code, msg, data}` 与多租户头 `tenant-id`。
  5. **测试与上线**：本地执行 `go test -v -count=1 ./...` 全部通过后，交叉编译 Linux AMD64 精简二进制，上传替换并执行 `systemctl restart yw-attendance`，如涉及考勤规则变更需调用 `/admin-api/attendance/engine/recalculate` 重算历史数据。
- **工程红线与注意事项**：
  - 严禁在代码中硬编码或明文打印飞书 `app_secret`、海康 `app_secret`、金蝶密钥等敏感凭证（必须经 AES 加解密落库）。
  - 所有内部 API 均需携带 `tenant-id` 请求头（默认 `1`）；对海康等外部实体工号入库/查询务必经过 `FormatFactoryEmployeeNo` 处理。
  - 金蝶审核接口必须显式传递 `"IsVerifyProcInst": "false"`；严禁通过 API 调用飞书审批定义创建接口。
