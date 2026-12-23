# 耀威智能制造（自动考勤与业务协同系统） - 项目上下文基线 (Context Baseline)

> 最后更新基线：`2026-12-23`（品牌名称 `sys.brand.name`：`耀威智能制造`；已完成单主体去 SaaS 多租户改造、顶栏 PC/移动端夜间模式切换、双厂区监控全链路优化（VLM 负样本短冷却与配额前置熔断、ISAPI 报警 JPEG 内联复用、鳌头 `video-gateway` WS-FLV 扇出 `Hub` 与 `pb_*` 空闲回收、`8.111` 流并发护栏与健康遥测、监控墙后台省流自愈/常用方案/告警深链定位）及主题自适应极简录像回放（底部日历弹窗、全宽连续时间轴、移动端双行触控坞与手势缩放）；双厂区 209 路视频与 Zero-GPU 混合 AI 识别闭环持续在线运行）

## 1. 项目概述
- **项目目标**：构建零外部中间件、极低内存占用的多厂区自动考勤、智能监控与业务协同后端引擎（支持海康互联第一阶段深度整合：统一网关 / `User-Access-Token` / 组织部门映射 / 员工全生命周期下发销权与反向比对补齐、云端兜底补拉、部门岗位标准化与花名册批量组织调整、双班倒跨天状态机核算、双 Sheet 企业级 Excel 导出（支持月度矩阵全天 `假` / 时段 `假XH` / 缺勤 `旷` 标识）、飞书定时推送/排行榜/销售日报/车间代请假全链路双向联动与撤回重算、通用模块化飞书审批流配置中心、完整 BPM 流程视图与 HRM 员工同步；已正式上线「双厂区监控 + Zero-GPU 混合 AI 智能识别闭环」：统一 `SurveillanceProvider` 支持海康 iSC Pro（新和 100 路）/ `VideoGatewayAdapter`（鳌头 109 路、2 台海康 `DS-8864N-R8(C)`，对接独立部署的 `video-gateway` + `go2rtc`）/ MediaMTX / Mock 源，联动超脑 NVR/IPC ISAPI 直推事件 + 云端多模态 VLM（`gemini-3.5-flash-lite` / `gemini-3-flash-preview`）语义复核 + 低频定时巡检，配套厂区 `192.168.8.111` 轻量化 ARMv7 中继服务（`cmd/rtsp-snap`：RTSP 抓图 + ISAPI 事件直推 + 鳌头 Tailscale SOCKS5/HMAC 代理）及前端双厂区混拼监控墙（新和 H5Player + 鳌头 Jessibuca v3 纯 `<canvas>` H.265）与多路同步回放；配套四大轻量基础设施模块：**系统运行状态**、**文件与图纸库**、**系统参数配置**、**异常回调日志**及全链路鉴权/扫描降噪/字典缓存加固）。
- **核心技术栈与版本**：
  - **语言与运行时**：Go `1.26.0`（`CGO_ENABLED=0` 静态编译，`GOMEMLIMIT=20MiB`、`GOGC=50`）
  - **Web 与路由框架**：`github.com/gin-gonic/gin v1.12.0` + `golang.org/x/crypto/acme/autocert`（原生 HTTPS/ACME 证书自动托管）+ `gorilla/websocket`（`WebSocketHandler.Broadcast` 线程安全实时推送）
  - **嵌入式数据库**：`modernc.org/sqlite v1.64.0`（Pure-Go SQLite WAL 双连接池：`ReadDB` 4~6 只读连接 + `WriteDB` 单写连接 `_txlock=immediate` + Go `sync.Mutex` 写锁；`PRAGMA wal_autocheckpoint = 0`）
  - **进程内热缓存（零 Redis）**：`HotCache`（并发安全内存 TTL 映射 + `sys_kv_cache` L2 持久化兜底，另提供纯内存无盘写 `SetMemory`/`GetMemory`/`SetNXMemory`，支撑登录态、防重放、海康 Token、系统参数与字典 `simple-list` 缓存、监控 384 路通道与 NVR 在线态/边缘节点心跳/AI 告警冷却、VLM 每日配额计数、iSC/ISAPI 事件当日统计、巡检节拍及定时任务防重锁）
  - **异步削峰队列**：3 条完全隔离的异步 channel——考勤专用 `8192` 容量 `queueCh`（双 Worker 消费 + 优雅停机 Drain）；边缘 GPU AI 安全告警专用 `256` 容量 `aiAlertCh`；iSC/ISAPI 混合事件专用 `256` 容量 `iscEventCh`（彻底隔离考勤主链路）
  - **灾备同步**：Litestream v0.5.20 每 10 秒增量同步 WAL 至 Cloudflare R2，提供一键 `restore.sh`
  - **报表导出**：`github.com/xuri/excelize/v2 v2.11.1`
  - **部署与日志**：`systemd` 托管单二进制服务 + `systemd-journald` 标准流日志
- **精简移除与模块预留说明**：
  - CRM 业务模块、历史 CRM 角色（通过 `007_cleanup_crm_roles.sql` 软删并与 RBAC 角色去重）、历史 Java/Spring Boot (`yudao.service`)、GORM、Temporal 工作流、PostgreSQL、MariaDB、Redis、Caddy、`cad_cache` 及 `yudao-ui-admin-uniapp` 已全部清理下线；登录鉴权接口自动过滤 `"CRM系统"` 及其全部子菜单，历史 BPM CRM 测试数据已清零。
  - 与当前 Go + SQLite 生产架构不符的历史冗余/未实现菜单（如 Redis/MySQL/Java/SkyWalking 监控、代码生成、数据源配置、表单构建、Swagger API 文档、API 访问日志、WebSocket 演示、租户/短信/邮件/站内信/公告、审计日志、OAuth 2.0、三方登录、地区管理、BPM 用户分组与抄送我的等）已通过 `004_prune_obsolete_menus.sql` 软删下线并在运行时菜单过滤中兜底剔除。
  - **SaaS 多租户已移除（单主体模式）**：公司仅单一主体，已移除前后端 SaaS 多租户登录选择、`/admin-api/system/tenant/*` 与 `/tenant-package/*` 管理接口及 `tenant-id`/`visit-tenant-id` 强制请求头校验；SQLite 内部表结构保留 `tenant_id = 1` 以兼容生产库与既有索引，飞书业务枚举 `viewerType: 'TENANT'` 保持不变。
  - 金蝶云星空（Kingdee ERP）对接当前在**飞书审批流配置中心**以模块化插件（`kingdee_erp` + API 字段对齐 + 服务端强制锁定 `isVerifyProcInst = "false"`）预留统一接入。

---

## 2. 系统架构与组件职责

项目采用 **DDD 六边形架构（Domain / Port / Adapter）**，各核心组件职责与数据流向如下：

1. **HTTPS 接入层（Go 原生 `autocert` / Gin）**：
   - 监听 `:80`（ACME HTTP-01 验证 + 301 跳转 HTTPS）、`:443`（TLS >= 1.2 自动续期证书，服务域名 `crm.gzyaowei.cn`、`api.uykb.eu.org`）及 `:48080`（本机内网 HTTP）。
   - 直接托管 `/m/*` 移动端 301 重定向，经过全局中间件链：`Recovery` → `LoggerMiddleware` → `ErrorLogMiddleware(store)` → `CORSMiddleware` → `TenantMiddleware`（单主体默认绑定 `tenant_id = 1`，不再因缺失 `tenant-id` 返回 400）→ `AuthMiddleware(hotCache, sysRepo)`（统一 Bearer Token 鉴权、强制 `session.TenantID = 1` 与白名单放行）。
2. **嵌入式 SQLite 双连接池（`internal/adapters/db/sqlite.go` + `migrations/*.sql`）**：
   - 启动时执行 `embed.FS` 内嵌 SQL 迁移，初始化 **42 张核心表**（`001_init.sql` 28 张 + `002_feishu_approval_center.sql` 1 张 `feishu_approval_definition` + `005_infra_modules.sql` 3 张 `infra_file`/`infra_config`/`infra_api_error_log` + `008_hikvision_deep_integration.sql` 1 张 `attendance_hik_dept_mapping` + `011_surveillance_mvp.sql` 6 张 `surveillance_*` 监控与 AI 安全表 + `014_surveillance_isc_pro.sql` 1 张 `surveillance_region` 多级区域表 + `016_surveillance_ai_hybrid.sql` 2 张 `surveillance_vlm_config`/`surveillance_isc_subscription` 及 `surveillance_ai_rule` 混合触发字段扩展）、热查询复合索引与幂等唯一索引（`003`、`008`、`011`、`014`、`016`），并完成冗余菜单清理（`004`）、扁平 2 级 4 大业务域菜单重排（`006`）、历史 CRM 角色清理（`007`）、历史扫描误报清理（`009_ignore_historical_scanner_error_logs.sql`）、员工部门/岗位标准化迁移（`010_normalize_employee_dept_and_post.sql`）、4 项生产菜单名称简化（`012_simplify_menu_names.sql`）、销售部周/月汇报汇总任务迁移（`013_sales_report_weekly_monthly_jobs.sql`）、切换真实平台后的演示数据条件清理（`015_cleanup_surveillance_mock.sql`）及 Gemini VLM 默认预设模型升级至 `gemini-3.5-flash-lite` / `gemini-3-flash-preview`（`017_upgrade_gemini_vlm_models.sql`）。
   - 幂等初始化默认白/夜班规则、**10 条**核心定时任务、3 条试点混合 AI 规则（`PILOT_DOCK_SAFETY`、`PILOT_SHOE_ZONE`、`PILOT_LOBBY_GUARD`）、双厂 NVR 占位（新和现场在网 4 台海康 NVR：`192.168.7.245~247` `DS-8632NX-K9` + `192.168.7.248` `iDS-8632NX-I9/FA` 超脑 NVR 托管 `12栋卸货平台`/`.68` 与 `12栋1楼换鞋区`/`.69` 等深眸 IPC，共 100 路；另已登记鳌头 `video_gateway` 接入源 `id=3`、`factoryCode=AOTOU`，托管 2 台海康 `DS-8864N-R8(C)` 共 109 路，双厂区合计 209 路点位）及待上线 `xinhe-gpu-01` 节点，并挂载动态菜单（`审批与协同` 下 `飞书审批流(13050)`；`运维与平台` `parent_id = 2` 下 `系统运行状态(13060)`、`视频监控墙(13070)`、`AI告警配置(13071)`）。
   - **ReadDB** (`mode=ro&_query_only=on`, `MaxOpenConns=4..6`) 服务高频并发查询。
   - **WriteDB** (`_txlock=immediate`, `MaxOpenConns=1`, `writeMu sync.Mutex`, `wal_autocheckpoint=0`) 串行化写入，杜绝 `SQLITE_BUSY`，并将 WAL Checkpoint 控制权完全交由 Litestream。
   - 所有时间字段以 `Asia/Shanghai` 墙上时间文本 (`YYYY-MM-DD HH:MM:SS`) 存储，通过 `db.LocalTime` / `db.NullLocalTime` 扫码还原。
3. **Go 核心引擎（`yw-attendance-engine`）**：
   - **HTTP Handlers**：提供考勤台账、原始流水、月结封档、员工/HRM 同步与部门岗位批量规范化（含部门树/岗位筛选）、海康配置与第一阶段深度整合接口（含根部门发现、组织映射、批量下发/销权、人员反向补齐）、海康回调、飞书管理群推送/代请假与直接撤回、周榜/销售部日报、飞书组织架构下拉选项（`/admin-api/attendance/feishu/org-options`）、通用模块化飞书审批流配置中心（`feishu_approval_center.go`）、监控终端与 AI 安全告警闭环接口及边缘 Webhook 接入（`surveillance_handler.go`）、框架原生定时任务与基础设施四大运维模块（`infra_handler.go` / `infra_job_handler.go` / `infra_modules_handler.go`）、Excel 导出、系统鉴权/RBAC（含 `dict-data/simple-list` 内存+gzip 缓存）及完整 BPM 审批详情/BPMN 流程图/任务撤回接口（`bpm_handler.go`）。
   - **Feishu Approval & Webhook Adapter (`feishu/client.go` + `feishu_webhook.go` + `feishu_approval_center.go`)**：
     - 支持对**已存在**的飞书 API 审批定义执行带校验的就地覆写复用（`OverwriteApprovalDefinition` / `OverwriteGenericApprovalDefinition`）、事件订阅与反向结构导入；并支持对审批**实例**执行 `CancelApprovalInstance`（`POST /open-apis/approval/v4/instances/cancel`）。
     - 发起飞书代请假后立即同步 `hrm_attendance_leave`（状态 `1=审批中`）；通过 `DispatchFeishuApproval` + `RegisterModuleHandler` 模块化分发飞书审批回调事件（内置 `attendance_proxy`、`kingdee_erp`、`custom`），审批通过后自动回写 `attendance_leave_record` 并重算关联员工考勤汇总。
     - 支持从「代申请台账」与「请假与补卡」双入口直接撤回/撤销请假：尽力撤销飞书进行中实例、软删除 `attendance_leave_record`、保留 `hrm_attendance_leave` 记录为 `4=已取消` 并追加审计备注、自动触发考勤重算，并受月结封档锁账校验保护。
   - **Hikvision Adapter (`gateway.go` + `sync_manager.go` + `service.go` + `calibration.go` + `webhook_queue.go` + `crypto.go`)**：
     - 完成第一阶段深度整合：统一网关封装（`App-Access-Token` + 基于 `code2Token` `authCode` 换取的 `User-Access-Token`）、鳌头厂区启用 `querySecret` RSA 加解密与 `person/page` `departNo` 对齐、厂区根部门自动发现与本地班组/部门映射表（`attendance_hik_dept_mapping`，屏蔽海康占位默认部门）、员工入离职生命周期同步 / 凭证注销（`revoke-hikvision`）与云端人员反向拉取比对补齐（`pull-persons`）。
     - 接收海康互联 Webhook 实时推送（`/hik-push`），经 256 KB 限流、Token 校验、事件时间戳窗与 `HotCache.SetNXMemory` 防重放后入队 `8192` 容量 channel 异步削峰，由双 Worker 消费并结合 3 秒防抖合并重算；优雅停机时自动排空队列 (`Shutdown`)；内置单设备自适应时钟偏差校准（保留 `raw_punch_time`）与后台云端补拉调度器（每 15 分钟自动拉取最近 1 天；启动后 5 秒补拉最近 3 天）。
   - **Surveillance Domain & Adapters (`domain/surveillance/` + `adapters/surveillance/` + `surveillance_handler.go` + `surveillance_ai_pipeline.go`)**：
     - 统一 `SurveillanceProvider` 接口，实现 `ISecureCenterAdapter`（海康 iSC Pro Artemis HMAC-SHA256 签名；经内网 `192.168.8.111` Caddy 反代：`isc.gzyaowei.cn:18443` 媒体流 / `:18444` 仅 AWS 可达的 Artemis 控制面；WSS 媒体 URL 统一包装 `/proxy/<origHost>` 以兼容 H5Player v2.3.0；默认 `protocol=ws`、`expand=streamform=ps`、`recordLocation=1` NVR 本地录像存储，回放返回 `segments[]` 及时间对；支持 `v2/camera/search` 降级 `v1/cameras`、`encodeDevice/search` NVR 同步及 `nms/v1/online/{encode_device,camera}/get` 200 路分批巡检）、`EdgeMediaMTXAdapter`（预留 License 溢出零授权扩容）与 `MockAdapter`（无 GPU/无现场网络离线联调）。
     - 新增 `VideoGatewayAdapter`（`video_gateway_adapter.go`）：对接鳌头独立模块化网关 `video-gateway`（`100.97.60.100:8080`，启用 `VG_AUTH_ENABLED=true` + `X-API-Key`），支持多 Provider 并行 `SyncCameras`（修复 `refreshCameraOnlineForTenant` 短路问题）、2 台海康 `DS-8864N-R8(C)` NVR 与 109 路点位同步、预览/回放（实现 `PlaybackCloser` 与 `POST /admin-api/surveillance/stream/playback/stop` 主动销毁 + 30 分钟空闲自动回收）、PTZ 控制、ISAPI 抓图及 `RewriteGo2RTCMediaURL`（HMAC-SHA256 短期签名改写至 `https/wss://isc.gzyaowei.cn:18443/at-media/...`，默认 `playerMode: "jessibuca"` 指向 `/at-media/api/ws-flv`，保留 `go2rtc-mse`/`mp4` 兼容降级）。
     - 扩展 `SurveillanceSnapshotBytesProvider` / `ISCAdapter.CaptureSnapshotBytes`：经 `192.168.8.111` `/_snap` 中继实时抓取 RTSP 关键帧 JPEG（绕过海康 iSC 缺少 ASW 图片存储池引发的 `0x01902015` 报错，零修改 `7.250` 平台配置、零 `8.111` 磁盘写入），手动抓拍 ≤5 MiB 落盘至本地上传目录并写 `infra_file` 元数据，零 SQLite BLOB。
     - 内置 OpenAI 兼容多模态 VLM 客户端（`vlm_client.go`，默认 `gemini-3.5-flash-lite` `PRIMARY` 主巡检 + 可选 `gemini-3-flash-preview` `TIER2_VERIFIER` 二阶复核，支持 `reasoning_effort` / `media_resolution`、每日调用额度熔断、并发信号量与抓拍试跑 `test-run`）与混合 AI 管线（`surveillance_ai_pipeline.go`）：`256` 容量 `iscEventCh` 异步消费 iSC/ISAPI 事件（支持 `1 MiB` 请求体接收内联 `snapshotBase64` JPEG `4KB..512KB` 并优先复用，跳过二次 RTSP 抓图；抓图前执行 `PRIMARY` 当日配额前置熔断与 `10 分钟` 限频告警日志；VLM 判定正常后写入 `90s`（上限 `120s`）负样本短冷却；带结构化 INFO/WARN 可观测日志、通道/规则冷却、飞书卡片与 WebSocket 推送），与原有 `256` 容量 `aiAlertCh`（HMAC-SHA256 + 300s Nonce 防重放 + `is_backfill` 静默补传）协同工作。
   - **Attendance Domain**：纯内存确定性状态机（`Calculator`）按员工 + 日期计算班次、迟到/早退分钟、半小时向上取整扣减、就餐时间重叠扣除及最终工时，并结合已批准请假记录（`attendance_leave_record`）自动标记 `StatusLeave (7)` 消除误判旷工；`employee_no.go` 与 `attendance_employee_hrm_handler.go` 协同统一部门/岗位标准化校验。
   - **基础设施与原生定时任务调度器（`InfraHandler`：`infra_handler.go` + `infra_job_handler.go` + `infra_modules_handler.go`）**：
     - 四大运维实用模块：`系统运行状态`、`文件与图纸库`（本地安全存储 + `/admin-api/infra/file/static/:filename` 鉴权访问）、`系统参数配置`（含 `infra:cfg:` HotCache 热缓存）、`异常回调日志`（`ErrorLogMiddleware` 自动采集 5xx/403/已知业务写接口 400 及回调异常，支持单条/批量更新状态与 Excel 导出；自动过滤 `POST /`/`/wp-json/*`/CORS 预检探测及客户端断流噪声）。
     - 兼容前端「运维与平台 → 定时任务」与「任务日志」，内置 Quartz 6 位 Cron 调度器（支持日字段 `L` / `L-n` 月末表达式）与 `HotCache.SetNX` 分钟级防重触发，当前托管 **10 条**生产定时任务：
       1. `feishuWeeklyRankJob`（每周考勤排行榜推送）
       2. `feishuSalesReportDailySummaryJob`（销售部工作日报周一至周五 22:30 当日汇总，周末不触发）
       3. `feishuSalesReportMissingJob`（销售部工作日报周一至周六 08:00 未提交提醒，周日不触发）
       4. `feishuSalesReportWeeklySummaryJob`（销售部工作日报每周日 22:30 当周汇报统计，Cron `0 30 22 ? * SUN`）
       5. `feishuSalesReportMonthlySummaryJob`（销售部工作日报每月最后一天 22:30 当月汇报统计，Cron `0 30 22 L * ?`）
       6. `attendanceDailyAnomalyNotifyJob`（车间管理群每日异常汇总）
       7. `feishuProxyApprovalSyncJob`（每 15 分钟飞书代请假/补卡状态兜底同步）
       8. `surveillanceOnlineRefreshJob`（监控通道在线状态纯内存 `HotCache` 定时刷新，零写盘）
       9. `surveillanceVLMPatrolJob`（监控 AI 云端 VLM 定时巡检，Cron `0 */1 * * * ?`，默认 `status=2` 暂停待按需开启）
       10. `surveillanceSnapshotPruneJob`（监控抓拍图片 30 天自动清理，Cron `0 30 3 * * ?`，默认启用）
4. **前端配套基线（`yudao-ui-admin-vue3-2026.07`，Vercel `main` 自动部署）**：
   - 「耀威智能制造」品牌化登录页与工作台首页，完整保留 **Apple Liquid Glass 液态玻璃 + Dinggao 弹簧物理动效设计系统**（`src/styles/liquid-glass.scss` + `src/styles/var.css` + `src/styles/theme.scss`）；登录页移除左栏长句副标；首页工作台采用紧凑中性色玻璃页头 + 单行 5 项核心指标条（移除蓝色渐变背景、欢迎标语、厂区绿点及重复 KPI 卡片）。
   - 侧边栏流体布局动画与导航体系：实现 `--sidebar-transition`（`280ms` 临界阻尼曲线）侧栏/顶栏/主内容区同帧同步过渡、`32px` 图标零偏移中轴对齐、文字透明度+位移渐入（禁用 `ElMenu` 默认 `collapseTransition` 并锁定子菜单展开箭头防重叠）；扁平 2 级 **4 大业务域**菜单体系（`考勤与人事` / `审批与协同` / `运维与平台` / `组织与权限`），全量统一 `ep:*` 线性图标，标签栏图标与文字垂直水平居中对齐。
   - 全站 UI 细节与层级统一：完成考勤/人事、监控/运维、审批/权限页面去容器嵌套（移除多处内层 `el-card` 与冗余 `<el-alert>`）、BPM 列表筛选栏改用弹性流式布局修复窄屏重叠、统一检索（`primary`）与工具栏/危险操作按钮权重、监控规则/告警本地化中文枚举并精简 Mock HUD 噪点；移动端（`<768px` / `<640px`）通过 `.v-content-wrap:has(.yw-mobile-card)` 去除双重卡片边框阴影；顶栏移除 `SizeDropdown`（`ConfigGlobal` 固定 `size="default"`、`Pagination` 固定 `:small="isMobile"`），在 `ToolHeader.vue` 替换为 PC + 移动端通用的日间/夜间模式切换按钮（`ep:moon`/`ep:sunny`，移动端 `min-width: 36px`）。
   - 业务与监控功能：字典 `simple-list` 请求去重、异常回调日志批量操作、员工花名册部门树筛选/岗位展示与单/批量组织编辑、「`班次与设备`」接入海康第一阶段深度配置与映射、双入口请假「撤回」交互；
     - `视频监控墙 (13070)`（`src/views/surveillance/wall/index.vue` + `public/h5player/` H5Player v2.3.0 单实例画布 `H5PlayerWallCanvas.vue` + `public/jessibuca/` Jessibuca v3 `5.6.2` 纯 `<canvas>` 解码器 `CanvasFlvPlayer.vue` + 多协议 `VideoPlayerTile.vue`，支持真实 WebRTC WHEP、多级区域树、流异常自动重试、单格最大化/还原、轮巡、PTZ 停转保护、抓拍及 `/infra/ws?token=${getAccessToken()}` 实时联动；`vercel.json` 已为 `/h5player/` 与 `/jessibuca/*.{wasm,js}` 配置 `Content-Type` 与缓存头）：
       - **双厂区混拼监控墙与纯 `<canvas>` 统一解码**：`H5PlayerWallCanvas.vue` 支持桌面端混合叠加 `VideoPlayerTile.vue`，实现新和（H5Player v2.3.0）与鳌头（Jessibuca v3 `5.6.2`）同屏共存；自托管 `public/jessibuca/{jessibuca.js,decoder.js,decoder.wasm}`，新增 `jessibucaLoader.ts`、`CanvasFlvPlayer.vue`（显式 `isFlv: true`、`useWCS: false` 直连 WASM + WebGL `<canvas>`、`timeout`/`loadingTimeout`/`heartTimeout=15s`、关闭过期 URL 内部重试 `loadingTimeoutReplay`/`heartTimeoutReplay: false` 及异常/超时重置首帧态，彻底消除移动端 `<video>` 全屏弹窗劫持与 Windows 无 HEVC 扩展黑屏）与 `useGo2RtcMsePlayer.ts`（兼容降级）。
       - **桌面端监控室体验与韧性增强**：进墙自动收起全局侧边栏（离页恢复）、左右面板（点位树/PTZ）默认折叠且状态持久化（`yw_surv_wall_layout_v1`）、桌面悬停显示视频 HUD（保持 `.h5-wall-hud` `pointer-events-none` 画布穿透）、键盘长按云台移动/松手停转（`W/A/S/D`/方向键、`Q/E/+/-`）及回放/全屏快捷键速查表（直接复用系统主题自带夜间模式，不设独立深色开关）；`wall/index.vue` 支持新鲜 URL 指数退避重试 `[3s,6s,12s,20s]`（最多 4 次 / `120s` 窗口）、`window.online` 断网恢复、`document.visibilitychange` `20s` 后台暂停/恢复、常用视图方案（`yw_surv_wall_presets_v1`，最多 6 个）与上次视图自动恢复（`yw_surv_wall_last_v1`），并支持告警深链定位回放（`?playback=&at=`）。
       - **极简主题自适应录像回放与多路同步**：`PlaybackDialog.vue` 与 `PlaybackTimeline.vue` 遵循「时间点看指定录像」极简 NVR 交互——移除顶部查询栏、5 个快捷时段预设、NVR/中心存储切换、常驻提示条、时间轴左侧名称、右侧缩放按钮及多段录像分段标签；相邻片段合并为全宽连续色带，界面框架跟随系统亮/暗模式与 `--el-color-primary`（仅视频画布保持纯黑，避免 `:global(html.dark)` 泄漏）；底部时间戳点击弹出交互式日历与时间选择面板（保留 `?` 帮助气泡与 3 段式播控、`-15s`/播放暂停/`+15s`/单帧、`0.25x~8x` 倍速、声音/抓拍/全屏），支持 `1x~16x` 缩放时间轴与最多 **4 路 `2×2` 同步回放**；修复海康 H5Player `-8h` 时区偏移（`JS_Play`/`JS_Seek` 统一传入本地墙上时间字面量 + `'Z'`，同步修复 `AlertLedgerTab.vue` 15 秒 NVR 回放）；针对 `video_gateway` 通道支持 `400ms` `refetch` 重协商防抖，并在关闭/切换时调用 `POST /admin-api/surveillance/stream/playback/stop` 释放远端临时回放流；移动端（`<640px`）适配双行对称触控坞（`36px` 触控目标）、大号日历格与 `inputmode="numeric"`、加高轨道与圆形拖珠、双指捏合缩放及双击 `1x ↔ 4x`。
       - **移动端重构**：移除 `1画/4格` 切换，改为全宽 `16:9` 纵向画廊（最多 4 路稀疏槽位，关闭单路不触发其余画面重连）、底部 `+ 添加监控画面` 按钮与双模式抽屉（`向下新增画面`/`替换画面 X`）、点击画面唤出工具栏并 4 秒自动隐藏（含本地截图/服务端抓拍/录像回放/声音/全屏/关闭 6 项完整操作）。
     - `AI告警配置 (13071)`（`src/views/surveillance/center/index.vue`）：`AlertLedgerTab.vue` 支持 `clipUrl` MP4 短视频直放、切换 iSC NVR 回放、`定位回放` 深链跳转（`?playback=&at=`）及 `video_gateway` 回放销毁，`AiRuleTab.vue` 支持云端 VLM 模型预设（`gemini-3.5-flash-lite` / `gemini-3-flash-preview`）与规则实时抓图试跑（`试跑`），`PlatformDeviceTab.vue` 支持 `video_gateway` 平台类型表单、`preferredPlayerMode`（`jessibuca` / `go2rtc-mse` / `mp4`）与结构化 `extraConfigJson` 配置、iSC 事件订阅状态管理及抓图自检入口，并保留模拟告警、误报标注、样本导出、NVR 台账与 `.env` 部署配置生成。
5. **systemd + Litestream + systemd-journald + 厂区边缘中继 (`192.168.8.111`) + 鳌头独立监控网关 (`100.97.60.100`)**：
   - `yw-attendance.service` 守护单二进制运行，`litestream.service` 每 10 秒向 Cloudflare R2 同步增量 WAL，日志统一由 `journald` 采集检索。
   - 厂区 `192.168.8.111`（`onecloud-xh`，Debian ARMv7，Tailscale `100.119.29.96`，`tailscaled --tun=userspace-networking --socks5-server=127.0.0.1:1055`）双服务边缘中继（AWS 主机侧仍保持零 Caddy / 零外部数据库 / 零 Redis）：
     - **Caddy**：`:18443`（媒体流 WSS，含 `/at-media/*` 转发至 `127.0.0.1:18085`，广东 IP 白名单）、`:18444`（Artemis API + `/_snap` 抓图代理 + `/_at/*` 转发至 `127.0.0.1:18085`，仅限 AWS `18.191.119.90`）、`:18080`（局域网事件入口：`@isc_event` 放行 `192.168.7.250/32` 与 `127.0.0.1/32`；`@hik_isapi_event` 放行 `192.168.7.0/24`）。
     - **`yw-rtsp-snap.service`（`cmd/rtsp-snap`，监听 `127.0.0.1:18085`）**：
       1. `/snap`：`ffmpeg -fflags +discardcorrupt -skip_frame nokey -frames:v 1 -q:v 3` 内存管道抓取 HEVC 关键帧 JPEG（校验 `>=4096B`，零磁盘写入）；`/_snap/health` 暴露 `snapInFlight`、`aotouActiveStreams`、`aotouMaxStreams` 健康遥测；AWS 侧通过 `/opt/yw-attendance-engine/snap.env` + systemd drop-in `rtsp-snap.conf` 注入 URL 与认证 Token。
       2. `/isapi-event`（`isapi_relay.go`）：接收海康 NVR/IPC `httpHosts` XML/multipart 报警推流、纯内存提取有效 JPEG（`4KB..512KB`）、按 `(ip, channel)` 映射 iSC `cameraIndexCode`，执行分级防抖（`VMD` 默认 `60s`，通过 `ISAPI_VMD_DEBOUNCE_SEC` 可调 `15..300s`；智能事件维持 `20s`）后转为标准 iSC JSON（附带 `snapshotBase64` / `snapshotContentType`）+ `X-YW-ISC-Token` 转发至 AWS `/webhook/surveillance/isc-event`（`8.111` 上不存任何 NVR/IPC 密码）。
       3. `/_at/*` 与 `/at-media/*`（`aotou_proxy.go`）：纯 Go RFC 1928 SOCKS5 Dialer 经本机 `127.0.0.1:1055` 穿透 Tailscale 代理至鳌头节点，并内置流并发上限护栏（`AOTOU_MAX_STREAMS`，默认 `16`，超限返回 HTTP `429`）；`/_at/*` 代理 AWS 控制面调用；`/at-media/*` 校验 HMAC-SHA256 短期签名与 CORS 白名单（默认放行 `https://crm.uykb.eu.org` 与 `https://*.uykb.eu.org`）并在验签后剥离 `Origin` 头（其中 `/at-media/api/ws-flv` 注入 `X-API-Key` 路由至 `100.97.60.100:8080/api/v1/stream/ws-flv`，其余路径路由至 `go2rtc` `:1984`）；相关密钥与上游地址存于 `8.111:/etc/caddy/snap.env`（`chmod 600`）。
   - **鳌头远端独立监控网关（`100.97.60.100` `onecloud-at`，Debian ARMv7）**：
     - 独立解耦项目 `wvp-pro + ZLMediaKit/video-gateway`（Go 单二进制，端口 `:8080`，RSS ~16 MiB）+ `go2rtc v1.11.0`（`:1984`，`ProtectSystem=strict` 只读配置保护 eMMC）。
     - 已启用 `VG_AUTH_ENABLED=true` + 32 字节随机 `VG_AUTH_API_KEY`（`/etc/video-gateway/env`，`chmod 640 root:videogw`）；内置纯 Go 零转码 `fMP4 -> WS-FLV` 封装器（`internal/flv/fmp4_to_flv.go`，输出 FLV HEVC `CodecID=12` `0x1c00`/`0x1c01`/`0x2c01` 与 AAC）、共享 `*http.Client` 与 WS-FLV 扇出 `Hub`（`internal/flv/hub.go`，同 `src` 单路上游复用、缓存 FLV 头与 SeqHeader 及 `<=4 MiB` GOP、慢消费端自动驱逐、无观众取消上游）及 `GET /api/v1/stream/ws-flv?src=<stream>`（`PlayResult`/`PlaybackResult` 返回 `ws_flv`）；`internal/service/nvr_service.go` 内置本地空闲 `pb_*` 回放流回收器（每 `2m` 巡检回收空闲 `>= 4m` 且无观众的 `pb_*` 流）；修复海康 `DS-8864N-R8(C)` 录像查询 `<searchID>` 需 RFC 4122 UUID v4（`hik_isapi.go`）及 `pb_*` 临时回放流改用 `PATCH /api/streams` 纯内存注册兼容 `go2rtc` 只读配置（`go2rtc.go`）。

**核心数据流向**：
`海康设备实时推送（限流/防重放 → 8192 内存 channel 队列削峰 → 双 Worker） / 定时云端拉取` → `单设备自适应时钟校准（保留 raw_punch_time）` → `工号按厂区加 a/x 前缀标准化` → `±50s 双时间窗去重` → `WriteDB 串行写入 attendance_raw_record` → `3s 防抖合并触发 Calculator 状态机（含前日夜班上下文 + 请假消旷工）` → `BatchSaveSummaries (ON CONFLICT DO UPDATE 且保护 is_manual_modified = 1)` → `写入 attendance_daily_summary` → `次月月结封档锁账并清理上月原始流水 / ReadDB 并发查询展示 / Excel 双 Sheet 导出 / 飞书群机器人与审批中心双向联动及撤回重算`

---

## 3. 项目目录结构

```text
yw-attendance-engine/
├── cmd/
│   ├── server/
│   │   └── main.go                                 # 唯一主服务入口：初始化 SQLite WAL Store、HotCache、DDD 依赖、调度器、HTTP/autocert 服务及有序优雅退出
│   └── rtsp-snap/                                  # 部署于 192.168.8.111 (ARMv7) 的轻量化无盘 RTSP 抓图、ISAPI 事件与鳌头代理中继
│       ├── main.go                                 # /snap 关键帧 JPEG 内存管道抓取（ffmpeg）、/_snap/health 遥测与服务入口（127.0.0.1:18085）
│       ├── isapi_relay.go                          # /isapi-event 海康 NVR/IPC httpHosts XML/multipart 接收、4KB~512KB JPEG 提取内联、分级防抖(VMD 60s/智能 20s)与 iSC JSON 转发
│       ├── aotou_proxy.go                          # Tailscale SOCKS5 拨号、流并发护栏(AOTOU_MAX_STREAMS/429)、/_at/* 控制面代理与 /at-media/* HMAC 验签/CORS/WS-FLV X-API-Key 注入代理
│       ├── aotou_proxy_test.go                     # 鳌头代理签名校验、CORS 过滤与 WS-FLV 路由单测
│       ├── proc_unix.go / proc_other.go            # 跨平台子进程组回收封装
│       └── main_test.go                            # 抓图校验与 ISAPI 事件映射/防抖单测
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
│   ├── 008_hikvision_deep_integration.sql          # 第 33 张表 attendance_hik_dept_mapping 及海康团队账号/凭证回执字段扩展
│   ├── 009_ignore_historical_scanner_error_logs.sql # 历史外网扫描探测异常日志忽略标记
│   ├── 010_normalize_employee_dept_and_post.sql    # 员工部门、班组与岗位名称历史数据标准化
│   ├── 011_surveillance_mvp.sql                    # 第 34~39 张表 (surveillance_* 6张表)、6台 NVR/GPU 节点占位、菜单 13070/13071 与刷新任务
│   ├── 012_simplify_menu_names.sql                 # 简化 4 项生产菜单名称（飞书审批流/班次与设备/AI告警配置/异常回调日志）
│   ├── 013_sales_report_weekly_monthly_jobs.sql    # 幂等初始化销售部工作日报周报/月报汇总定时任务（status=2）
│   ├── 014_surveillance_isc_pro.sql                # 第 40 张表 surveillance_region（iSC Pro 多级区域树与唯一/父级索引）
│   ├── 015_cleanup_surveillance_mock.sql           # 启用真实监控平台后幂等软删 Mock 演示平台/区域/NVR/点位/告警
│   ├── 016_surveillance_ai_hybrid.sql              # 第 41~42 张表 (surveillance_vlm_config/surveillance_isc_subscription)、AI 规则混合触发字段、3 条试点规则与 2 条定时任务
│   └── 017_upgrade_gemini_vlm_models.sql           # 将默认 Gemini 2.5 预设升级为 gemini-3.5-flash-lite / gemini-3-flash-preview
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
│   │   ├── surveillance/                           # 监控终端与 AI 告警领域实体(entity.go)及统一 SurveillanceProvider 接口(port.go)
│   │   └── system/                                 # 系统用户、部门、角色、菜单、字典实体
│   └── adapters/
│       ├── db/
│       │   ├── sqlite.go                           # ReadDB / WriteDB 双连接池封装、PRAGMA 初始化、迁移执行与指标暴露
│       │   ├── kv_cache.go                         # HotCache（L1 内存 TTL + sys_kv_cache L2 持久化 + 纯内存 SetMemory/GetMemory/SetNXMemory）
│       │   ├── time.go                             # Asia/Shanghai LocalTime / NullLocalTime SQLite Scanner
│       │   └── sqlite_test.go                      # PRAGMA、只读池写拦截、LocalTime 及 HotCache 持久化单测
│       ├── handlers/http/
│       │   ├── attendance_ui_handler.go            # 路由注册、日汇总/HRM 请假与原始流水分页、重算触发（含月结锁账）、人工修正、班次配置
│       │   ├── attendance_employee_hrm_handler.go  # 考勤员工 CRUD、批量同步/注销海康凭证、部门/岗位标准化与组织批量调整(employee_dept_post_test.go)、同步至 HRM
│       │   ├── attendance_hikvision_handler.go     # 海康配置 CRUD、连通性测试、手动补拉、根部门/部门映射/人员反向拉取、设备重校准、hik-push 入队入口
│       │   ├── attendance_month_close_handler.go   # 考勤财务式月结封档与反结账 + attendance_month_close_test.go
│       │   ├── attendance_feishu_handler.go        # 飞书管理群异常推送、代请假/补卡双向联动、直接撤回 HRM 请假及飞书审批取消、组织架构下拉选项 + attendance_feishu_test.go
│       │   ├── attendance_weekly_rank_handler.go   # 飞书上周考勤排行榜 + attendance_weekly_rank_test.go
│       │   ├── attendance_excel_exporter.go        # 考勤双 Sheet 企业级 Excel 导出（Sheet 1 月表含全天假/时段假XH/旷标识）+ attendance_excel_exporter_test.go
│       │   ├── feishu_approval_center.go           # 模块化飞书审批流配置中心 CRUD、反向导入、就地发布、订阅与插件路由 + feishu_approval_center_test.go
│       │   ├── feishu_report_job.go                # 飞书汇报「销售部工作日报」推送任务（MON-FRI 22:30 / MON-SAT 08:00 / 周日 22:30 周报 / 月末 22:30 月报）
│       │   ├── feishu_webhook.go                   # 飞书审批事件回调验签与 DispatchFeishuApproval 统一分发
│       │   ├── bpm_handler.go                      # 完整 BPM 流程实例、审批详情、BPMN 视图与任务撤回接口
│       │   ├── infra_handler.go / infra_job_handler.go # /metrics Prometheus 探针、HotCache 状态、原生 infra_job 调度器 + infra_job_test.go
│       │   ├── infra_modules_handler.go            # 文件与图纸库、参数配置、轻量异常日志采集(含批量更新状态与扫描/断流过滤)与系统运行状态监控 + infra_modules_test.go
│       │   ├── surveillance_handler.go             # 监控墙/NVR/AI 规则与误报飞轮/HMAC Webhook/256 容量 aiAlertCh 异步闭环 + surveillance_handler_test.go
│       │   ├── surveillance_ai_pipeline.go         # Zero-GPU 混合 AI 管线：VLM 配置与试跑、负样本短冷却/配额前置熔断、内联 JPEG 复用、iSC 订阅管理、256 容量 iscEventCh 消费、定时巡检与清理任务
│       │   ├── system_handler.go                   # RBAC 鉴权、字典内存+gzip 缓存与菜单过滤(放行 13050/13060/13070/13071)
│       │   ├── websocket_handler.go / handler.go / middleware.go # WebSocket 线程安全广播(wsClient)与全局中间件链
│       │   ├── security_and_fixes_test.go          # 鉴权/CORS、月结保护、飞书防重放、文件上传、Cron、菜单过滤及四大运维模块单测
│       │   └── attendance_sqlite_integration_test.go # HTTP + SQLite 端到端集成测试
│       ├── surveillance/
│       │   ├── isc_adapter.go                      # 海康 iSecure Center Artemis OpenAPI 客户端（HMAC-SHA256、200路巡检、预览/回放/PTZ/抓拍及 /_snap 中继）
│       │   ├── video_gateway_adapter.go            # 鳌头 video-gateway 适配器（多路同步、预览/回放/主动停止/PTZ/抓图及 WS-FLV 默认模式）
│       │   ├── video_gateway_adapter_test.go       # video-gateway 适配器单测
│       │   ├── vlm_client.go                       # OpenAI 兼容多模态 VLM 客户端（Gemini 3.5 Flash-Lite / 3 Flash 二阶复核、reasoning_effort 适配）+ vlm_client_test.go
│       │   ├── mediamtx_adapter.go                 # EdgeMediaMTXAdapter（预留 License 溢出 WebRTC/HLS 扩容）
│       │   ├── mock_adapter.go                     # 离线联调用 MockAdapter（playerMode="mock"）
│       │   ├── validator.go / factory.go           # WSS URL 安全改写与 RewriteGo2RTCMediaURL、边缘 Webhook HMAC-SHA256 验签及工厂装配
│       │   └── surveillance_test.go                # Artemis 签名、WSS 改写与 Webhook 验签单测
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

*(独立解耦同级项目：`wvp-pro + ZLMediaKit/video-gateway/`，部署于鳌头 `100.97.60.100`，独立演进不与 `yw-attendance-engine` 耦合，核心模块含 `internal/flv/{fmp4_to_flv.go,hub.go}`、`internal/service/nvr_service.go`、`internal/handler/stream_handler.go` 及 `internal/client/{hik_isapi.go,go2rtc.go}`。)*

---

## 4. 数据库与缓存设计

### SQLite (WAL 模式，默认路径 `/opt/yw-attendance-engine/data/yudao.db`)

- **核心 PRAGMA 基线**：
  - `WriteDB`: `journal_mode=WAL`、`synchronous=NORMAL`、`mmap_size=33554432` (32MiB)、`cache_size=-8000` (8MiB)、`wal_autocheckpoint=0`、`busy_timeout=10000`、`_txlock=immediate`、`SetMaxOpenConns(1)`
  - `ReadDB`: `mode=ro&_query_only=on`、`query_only(ON)`、`SetMaxOpenConns(4..6)`
- **核心业务表（共 42 张：`001` 28 张 + `002_feishu_approval_center` 1 张 + `005_infra_modules` 3 张 + `008_hikvision` 1 张 + `011_surveillance_mvp` 6 张 + `014_surveillance_isc_pro` 1 张 + `016_surveillance_ai_hybrid` 2 张；另含 `003`/`008`/`011`/`014`/`016` 热查询与幂等索引）**：
  - **考勤与 HRM**：`attendance_employee`、`attendance_raw_record`、`attendance_daily_summary`、`attendance_shift_rule`、`attendance_hikvision_config`、`attendance_hik_dept_mapping`、`attendance_device`、`attendance_month_close`、`attendance_feishu_config`、`attendance_proxy_application`、`attendance_weekly_rank_config`、`attendance_leave_record`、`hrm_employee`、`hrm_attendance_leave`
  - **监控与 AI 安全**：`surveillance_provider_config`、`surveillance_region`、`surveillance_nvr`、`surveillance_camera`（无 `online_status` 盘字段）、`surveillance_ai_rule`（含混合触发/多点位/巡检间隔字段）、`surveillance_ai_alert`（纯元数据与 R2/MinIO URL，零 BLOB）、`surveillance_edge_node`、`surveillance_vlm_config`（云端 VLM 配置，`api_key_enc` 加密）、`surveillance_isc_subscription`（iSC 事件订阅状态，`webhook_token_enc` 加密）
  - **系统 RBAC 与缓存**：`system_users`、`system_role`、`system_user_role`、`system_menu`、`system_role_menu`、`system_dept`、`system_post`、`system_dict_type`、`system_dict_data`、`system_feishu_app_config`、`sys_kv_cache`
  - **审批与调度**：`bpm_process_instance`、`bpm_task`、`feishu_approval_definition`、`infra_job`、`infra_job_log`
  - **基础设施与运维**：`infra_file`、`infra_config`、`infra_api_error_log`

*(注：监控与 AI 安全识别架构设计 RFC 位于工作区根目录 `docs/camera-gateway-rfc.md` 与 `docs/camera-ai-safety-rfc.md`。)*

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
| `surv:cam_online:<cameraIndexCode>` | 纯内存 (`SetMemory`) | 10 分钟 | 监控通道实时在线状态与最近巡检时间（零写盘） |
| `surv:nvr_online:<nvrCode>` | 纯内存 (`SetMemory`) | 10 分钟 | NVR（编码设备）实时在线状态与最近巡检时间（零写盘） |
| `surv:edge_hb:<nodeID>` | 纯内存 (`SetMemory`) | 120 秒 | 边缘 GPU 推理节点在线态与显存/FPS/队列遥测 |
| `surv:cooldown:<tenantID>:<ruleID>:<camCode>` | 纯内存 (`SetNXMemory`) | `cooldown_seconds` | AI 安全告警规则+通道防刷屏冷却锁（兼容旧 `<rule>` 格式，补传跳过） |
| `surv:wh_nonce:<tenantID>:<nodeID>:<nonce>` | 纯内存 (`SetNXMemory`) | 300 秒 | 边缘 Webhook `X-YW-Nonce` 防重放锁定 |
| `surv:vlm:calls:<tenantID>:<role>:<YYYY-MM-DD>` | 纯内存 (`SetMemory`) | 36 小时 | 云端 VLM 每日调用配额计数（熔断保护） |
| `surv:vlm:neg_cool:<tenantID>:<ruleID>:<camCode>` | 纯内存 (`SetMemory`) | 90s~120s | VLM 判定正常后的负样本检测节流冷却（避免重复消耗配额） |
| `surv:vlm:budget_warn:<tenantID>` | 纯内存 (`SetNXMemory`) | 10 分钟 | VLM 当日额度耗尽前置熔断告警日志限频 |
| `surv:isc:stats:<tenantID>:<providerID>:<YYYY-MM-DD>` | 纯内存 (`SetMemory`) | 36 小时 | iSC/ISAPI 事件当日接收/过滤/命中实时计数 |
| `surv:patrol:last:<tenantID>:<ruleID>` | 纯内存 (`SetMemory`) | 7 天 | VLM 定时巡检规则上次执行时间记录 |

### 生产菜单域结构（`006_menu_restructure.sql` + `011_surveillance_mvp.sql` + `012_simplify_menu_names.sql` 扁平 2 级）

| 顶级业务域 (menu_id) | 二级菜单与 `menu_id` | 核心前端路由/说明 |
| :--- | :--- | :--- |
| **考勤与人事** (`1476`) | `考勤核算台账(1524)`、`打卡流水日志(1510)`、`请假与补卡(1521)`、`员工花名册(1478)`、`班次与设备(1520)` | `/hrm/attendance/{month,clock,leave,config}`、`/hrm/employee/list` |
| **审批与协同** (`148`) | `待办审批(166)`、`发起申请(753)`、`我的申请(164)`、`已办记录(167)`、`飞书审批流(13050)` | `/bpm/task/{todo,create,my,done}`、`/bpm/manager/feishu-approval-flow` |
| **运维与平台** (`2`) | `系统运行状态(13060)`、`定时任务(14)`、`文件与图纸库(95)`、`异常回调日志(89)`、`系统参数配置(10)`、`视频监控墙(13070)`、`AI告警配置(13071)` | `/infra/{monitor,job,file,api-error-log,config}`、`/infra/surveillance/{wall,center}` |
| **组织与权限** (`1`) | `部门管理(7)`、`岗位管理(8)`、`用户管理(4)`、`角色管理(5)`、`字典管理(9)`、`菜单管理(6)` | `/system/{dept,post,user,role,dict,menu}` |

---

## 5. 核心 API 与业务逻辑

- **API 路由兼容与新增能力**：
  - 基础探针与系统接口：`/health`（含内存与 SQLite 池/PRAGMA 状态）、`/metrics`、`/admin-api/attendance/**`、`/admin-api/hrm/**`、`/admin-api/system/**`（含内存+gzip 缓存 `dict-data/simple-list` 与菜单树）、`/admin-api/bpm/**`、`/admin-api/infra/**`、`/admin-api/surveillance/**`、`/hik-push`、`/webhook/feishu`、`/webhook/surveillance/*`。
  - **员工部门/岗位规范化与批量组织接口**：员工花名册列表/详情/保存支持标准化部门名称与岗位显示，提供部门树筛选及单/批量组织部门岗位更新接口（拦截非法的海康占位部门名称）。
  - **海康互联深度整合接口**：`/admin-api/attendance/hikvision-config/{discover-root-depart,dept-mappings,dept-mappings/save,dept-mappings/create-hik,pull-persons}` 与 `/admin-api/attendance/employee/{batch-sync-hikvision,revoke-hikvision}`，实现 `User-Access-Token` 鉴权、部门树映射、批量下发/注销门禁凭证及反向同步比对。
  - **管理监控终端与 AI 安全告警闭环接口**：
    - `/admin-api/surveillance/{overview,provider/*,nvr/*,camera/*,stream/*,ptz/control,ai/rule/*,ai/vlm-config/*,ai/alert/*,isc/subscription/*,edge-node/*}`：覆盖概览看板、接入源（含 `isc` / `video_gateway` / `mediamtx` / `mock`）连通性测试与抓图自检（`provider/snapshot-self-test`）、NVR/摄像头台账、预览/回放/主动停止回放流（`POST /admin-api/surveillance/stream/playback/stop`，辅以 30 分钟空闲自动回收）/PTZ/抓拍、AI 规则及实时抓图试跑（`ai/rule/test-run`，不写台账不推飞书）、云端 VLM 配置与测试（`ai/vlm-config/{list,save,test}`）、iSC 事件订阅状态管理（`isc/subscription/{status,sync,unsubscribe}`）、告警台账/误报标注/样本导出/模拟告警及边缘 `.env` 部署配置生成（全接口密钥 AES 加密存储、`****` 脱敏保留、飞书 Webhook SSRF 校验）。
    - `/webhook/surveillance/{ai-alert,edge-heartbeat}`：无需登录拦截但强制校验 `HMAC-SHA256` + `X-YW-Timestamp`（`±300s`）+ `X-YW-Nonce`（`300s` 防重放），仅写纯内存热缓存与事件元数据 URL。
    - `/webhook/surveillance/isc-event`：Token 鉴权（`?token=` 或 `X-YW-ISC-Token`），入 `256` 容量 `iscEventCh` 异步执行 RTSP 抓图 + VLM 语义复核与冷却推送。
  - **基础设施与运维模块**：`/admin-api/infra/monitor/status`、`/admin-api/infra/file/{upload,static/:filename,page,create,delete,delete-list}`、`/admin-api/infra/config/{get-value-by-key,page,get,create,update,delete,delete-list,export-excel}`、`/admin-api/infra/api-error-log/{page,update-status,batch-update-status,export-excel}`；全站接入 `AuthMiddleware` 及 `ErrorLogMiddleware`（自动捕获 5xx/403/已知业务写接口 400 与回调异常，过滤扫描探测与断流噪声）。
  - **模块化飞书审批流配置中心**：`/admin-api/bpm/feishu-approval/{presets,list,get,save,delete,import-from-feishu,publish,subscribe}`，支持 `attendance_proxy` / `kingdee_erp` / `custom` 模块、从飞书反向导入控件结构、API 字段对齐映射（含 `fieldList` 明细数组如 `FEntity[].FMaterialId`）与插件式回调分发（`DispatchFeishuApproval`）。
  - **飞书组织与车间人员选项**：`/admin-api/attendance/feishu/org-options`（返回已同步部门及主管 `leaderOpenId`、飞书员工与车间在职员工名册）。
  - **BPM 详情与任务流转**：`/admin-api/bpm/process-instance/{get-approval-detail,get-bpmn-model-view,get-print-data,get-next-approval-nodes,get-form-fields-permission,cancel-by-admin}`、`/admin-api/bpm/task/{list-by-process-instance-id,withdraw}`。
  - **车间代请假/补卡双向联动与撤回闭环**：复用已存在 API 模版 `FC604070-4F34-4EC3-AEED-936D3BE3ACE1`（7 个结构化控件含 `fieldList` `proxy_details`），支持单次批量代多人申请、提交即同步 `hrm_attendance_leave`、飞书审批通过后自动回写 `attendance_leave_record` 并重算日汇总、每 15 分钟 `feishuProxyApprovalSyncJob` 兜底同步；并提供 `POST/DELETE /admin-api/hrm/attendance/leave/cancel` 与 `DELETE /admin-api/attendance/proxy-apply/cancel?id=...&reason=...`，支持带原因撤回请假（含进行中飞书审批实例撤回、HRM 状态置为 `4=已取消`、考勤假单撤销重算与月结封档锁账校验）；`PageHrmLeave` 同步返回 `processInstanceId` 与 `factoryName`。
- **已下线路由与菜单角色过滤**：已移除所有 `/admin-api/crm/**` 接口；`/admin-api/system/auth/get-permission-info` 自动剔除 `"CRM系统"` 及其全部子菜单节点，过滤与当前架构不符的冗余/未实现基础设施与系统菜单节点，并保障用户角色查询去重与无残留 CRM 角色。
- **考勤核心核算规则与 Excel 月表导出标识**：
  - 核心核算保持双厂区工号前缀（`a`/`x`）、跨天夜班状态机、半小时向上取整扣减、满勤就餐重叠扣除、单设备自适应时钟校准及财务式月结封档一致（详见域模型与单测）。
  - **Excel 月度考勤矩阵（Sheet 1 逐日单元格）请假与旷工标识**：结合 `attendance_leave_record` 已审批请假记录及租户班次规则核算输出——全天请假标注 **`假`**；时段请假剔除重叠就餐时长后按剩余可出勤工时标注 **`假XH`**（如白班 `08:30-11:00` 请假 `2.5H` → `11.0 - 2.5 = 8.5` → **`假8.5H`**）；其余无打卡且未输入请假的缺勤统一标注 **`旷`**；Sheet 1 右侧现有 `上班天数` / `COUNTIF("白*")` 等汇总公式与 Sheet 2 明细保持不变。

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
5. **厂区边缘中继（`192.168.8.111`，ARMv7）交叉编译与发布**：
   ```powershell
   # Windows PowerShell 交叉编译 yw-rtsp-snap (ARMv7, 零 CGO)
   cd yw-attendance-engine
   $env:CGO_ENABLED="0"; $env:GOOS="linux"; $env:GOARCH="arm"; $env:GOARM="7"
   go build -ldflags="-s -w" -trimpath -o yw-rtsp-snap-arm ./cmd/rtsp-snap
   ```
   - 上传至 `192.168.8.111:/usr/local/bin/yw-rtsp-snap` 并重启 `yw-rtsp-snap.service`（Caddy 配置变更后执行 `caddy reload`）。
   - `8.111:/etc/caddy/snap.env`（`chmod 600`）同时管理 `AOTOU_SOCKS5_ADDR` / `AOTOU_API_UPSTREAM` / `AOTOU_MEDIA_UPSTREAM` / `AOTOU_MEDIA_SIGN_SECRET` / `AOTOU_VG_API_KEY` / `AOTOU_CORS_ORIGINS`；工作区 `tools_remote.py` 已统一支持 `aws`、`8.111` 及 `aotou`（经 `192.168.8.111:2080` SOCKS5 登录 `100.97.60.100:1024`）。
   - AWS 侧通过独立 `/opt/yw-attendance-engine/snap.env`（`chmod 600`，与 Litestream R2 `.env` 隔离）及 systemd drop-in `rtsp-snap.conf` 注入中继地址与认证 Token。
6. **鳌头独立网关（`100.97.60.100`，ARMv7）交叉编译与发布**：
   ```powershell
   # Windows PowerShell 交叉编译 video-gateway (ARMv7, 零 CGO)
   cd "wvp-pro + ZLMediaKit\video-gateway"
   $env:CGO_ENABLED="0"; $env:GOOS="linux"; $env:GOARCH="arm"; $env:GOARM="7"
   go build -ldflags="-s -w" -trimpath -o video-gateway-arm ./cmd/server
   ```
   - 通过 `tools_remote.py upload/run aotou` 滚动更新 `video-gateway.service`（认证环境变量存于 `100.97.60.100:/etc/video-gateway/env`，权限 `chmod 640 root:videogw`）。
7. **配套前端验证与发布（`yudao-ui-admin-vue3-2026.07`）**：
   ```bash
   cd yudao-ui-admin-vue3-2026.07
   pnpm ts:check && pnpm build:prod
   git push origin main   # 推送后自动触发 Vercel 生产构建与部署
   ```
8. **历史迁移脚本（仅供参考）**：生产环境 PostgreSQL 已下线销毁，`scripts/migrate_pg_to_sqlite.py` 仅作为历史上 PG → SQLite 一次性迁移核对归档留存。

---

## 7. 后续开发指南 (Dev Guidelines)

1. **Schema 变更与菜单兼容**：在 `migrations/` 增量新增 SQL 文件（使用 `INTEGER` 布尔与 `Asia/Shanghai` 文本时间，保留 `tenant_id`、`deleted` 软删字段），确保幂等兼容旧库启动升级；注意 `ensureAttendanceFeishuSchema()` 需保持菜单 `13050` 名称为 `'飞书审批流'`（与 `012_simplify_menu_names.sql` 一致）并挂接在 `parent_id = 148`、`path = 'manager/feishu-approval-flow'`；`运维与平台` 下新菜单（`13060`、`13070`、`13071`）须同步写入 `system_handler.go` `isObsoleteMenu` 白名单，且严禁使用 `iot`/`ai`/`im`/`mp`/`cms` 前缀或 `monitors` 路径。
2. **Domain / Repository 层与测试覆盖**：纯内存领域计算放在 `internal/domain/`；SQL 读写严格区分 `store.ReadDB` 与 `store.WithWriteTx` / `store.ExecWrite` / `store.WriteQueryRowInt64`，日期字段使用 `db.LocalTime` / `db.NullLocalTime`；新增鉴权、菜单或运维接口需同步补充 `security_and_fixes_test.go` 与集成测试验证。
3. **工程红线与注意事项**：
   - **严禁通过 API 新建飞书审批定义**：绝不允许调用空 `approval_code` 的 `POST /open-apis/approval/v4/approvals`。仅允许对**已存在**的 API 模版通过 `OverwriteApprovalDefinition` / `OverwriteGenericApprovalDefinition` 执行「先 `GET` 校验存在 → 显式传 `approval_code` 覆写 → 校验返回 `approval_code == targetCode`」的安全就地覆写；同步遵守已验证的飞书 v4 协议细节（`config.can_update_process: true`；POST `form_content` 用 `"value"`，GET 返回 `"option"` / `"children"`）。
   - **金蝶 WebAPI 审核约束**：调用金蝶审核接口必须强制传递 `"IsVerifyProcInst": "false"`（配置中心 `kingdee_erp` 模块已由服务端强制锁定）。
   - **密钥安全**：严禁在源码、日志或数据库中硬编码、明文打印或明文保存飞书 `app_secret`、海康 `app_secret`/`auth_password`、VLM `api_key_enc`、iSC `webhook_token_enc`、Edge `webhook_secret`、`SNAP_TOKEN`、`ISAPI_FORWARD_TOKEN`、`VG_AUTH_API_KEY`、`AOTOU_VG_API_KEY`、`AOTOU_MEDIA_SIGN_SECRET`、`DNSPOD_API_TOKEN`、Webhook URL、金蝶密钥及 Cloudflare R2 凭证（DB 必须经 AES 加解密；AWS `.env`/`snap.env` 与 `8.111:/etc/caddy/snap.env` 权限保持 `chmod 600`，`100.97.60.100:/etc/video-gateway/env` 保持 `chmod 640 root:videogw`）。
   - **海康 H5Player 回放时间协议**：`JS_Play` / `JS_Seek` **必须**传入中国本地墙上时间字面量 + `'Z'` 后缀（如 `2026-12-21T00:00:00Z`），严禁换算为真实 UTC−8，否则播放器画面会出现 `-8h` 时间偏移。
   - **Jessibuca WS-FLV 与纯 `<canvas>` 播放规范**：对不含 `.flv` 后缀的 WSS 流（如 `/at-media/api/ws-flv`）**必须**显式传入 `isFlv: true`（否则 Jessibuca 默认回落 `m7s` 解复用导致心跳超时）；开源版 Jessibuca v3 的 WebCodecs 固定拒绝 H.265，必须传入 `useWCS: false` 直连 WASM + WebGL `<canvas>`，并保持 `loadingTimeout`/`heartTimeout >= 15s` 以适配 Tailscale DERP 冷启动。
   - **鳌头 `video-gateway` 模块解耦与只读 eMMC 约束**：保持 `wvp-pro + ZLMediaKit/video-gateway` 独立解耦，不与业务后端代码纠缠；`100.97.60.100` 上 `go2rtc.service` 维持 `ProtectSystem=strict` 只读保护，临时回放流仅允许通过 `PATCH /api/streams` 内存注册（禁止写盘）；海康 `DS-8864N-R8(C)` ISAPI 录像检索 `<searchID>` 必须使用合法 RFC 4122 UUID v4。
   - **HEVC RTSP 抓图与边缘中继规范**：`ffmpeg` 单帧抓图必须传递 `-fflags +discardcorrupt -skip_frame nokey` 且校验 JPEG `>=4096B`，避免抓取 GOP 中间 P 帧导致灰屏；`192.168.8.111` 仅做无盘内存管道与 ISAPI 事件映射，严禁存放任何 NVR/IPC 密码；NVR（如 `192.168.7.248`）对其托管通道的移动侦测/布防配置拥有权威同步权，修改规则须在 NVR 侧完成以免被覆写。
   - **全链路请求头与工号/WS 规范**：系统已切换为单主体模式，不再强制要求客户端携带 `tenant-id` 请求头，前端不再选择主体或透传 `tenant-id`/`visit-tenant-id`（后端统一绑定 `tenant_id = 1` 以兼容 SQLite 表结构）；海康等外部实体工号入库/查询务必经过 `FormatFactoryEmployeeNo` 处理；前端连接 `/infra/ws` 必须传递 `getAccessToken()`（严禁误传 `getRefreshToken()`）。
   - **WAL Checkpoint 与零 BLOB / 零高频写盘隔离**：`WriteDB` 必须保持 `PRAGMA wal_autocheckpoint = 0`，严禁在应用代码中手动执行 `PRAGMA wal_checkpoint`；监控 384 路通道与 NVR 在线状态、边缘 GPU 心跳、VLM 每日调用计数与 iSC 事件统计**仅允许驻留纯内存 `HotCache.SetMemory`**；证据图/视频严禁写入 SQLite BLOB，手动抓拍仅经 ≤5 MiB 限流代理落盘至本地上传目录并记录 `infra_file` 元数据。
