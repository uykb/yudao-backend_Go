#!/usr/bin/env python3
"""
PostgreSQL -> SQLite (WAL) 生产数据一键平滑迁移脚本 (零第三方依赖，仅使用 Python 标准库 + psql)。

功能特性:
1. 读取 migrations/001_init.sql 初始化目标 SQLite Schema (WAL 模式)。
2. 显式跳过已下线的 CRM / 金蝶业务表 (crm_*)，仅迁移考勤、HRM、系统 RBAC、BPM、Infra 任务等 26 张核心表。
3. 自动从旧版 crm_config (config_key='feishu') 迁移飞书开放平台应用凭证至 system_feishu_app_config。
4. 自动将 PostgreSQL 布尔字段 ('t'/'f'/'true'/'false') 映射为 SQLite INTEGER (1/0)。
5. 在 system_menu 中自动软删除 CRM 系统菜单及其所有子孙菜单 (deleted=1)。
6. 重置所有自增表 sqlite_sequence = MAX(id)，并输出每张表的 PG vs SQLite 行数核对清单。

用法:
  python scripts/migrate_pg_to_sqlite.py \\
    --pg-dsn "postgres://yudao:password@127.0.0.1:5432/yudao?sslmode=disable" \\
    --sqlite-path "/opt/yw-attendance-engine/data/yudao.db"
"""

import argparse
import csv
import io
import os
import sqlite3
import subprocess
import sys
from pathlib import Path
from typing import Dict, List, Set, Tuple
from urllib.parse import parse_qsl, urlencode, urlparse, urlunparse

# SQLite 中需要迁移的 26 张保留表（顺序尊重外键/依赖习惯）
PRESERVED_TABLES: List[str] = [
    "system_dept",
    "system_post",
    "system_role",
    "system_menu",
    "system_users",
    "system_user_role",
    "system_role_menu",
    "system_dict_type",
    "system_dict_data",
    "attendance_shift_rule",
    "attendance_hikvision_config",
    "attendance_device",
    "attendance_employee",
    "attendance_raw_record",
    "attendance_daily_summary",
    "attendance_month_close",
    "attendance_feishu_config",
    "attendance_proxy_application",
    "attendance_weekly_rank_config",
    "attendance_leave_record",
    "hrm_employee",
    "hrm_attendance_leave",
    "bpm_process_instance",
    "bpm_task",
    "infra_job",
    "infra_job_log",
]

# SQLite 中按 INTEGER (0/1) 存储的原 PG boolean 列名
BOOLEAN_INT_COLUMNS: Set[str] = {
    "deleted",
    "visible",
    "keep_alive",
    "always_show",
    "is_cross_day",
    "is_manual_modified",
    "auto_recalculate",
    "enabled",
    "auto_sync_enabled",
    "auto_sync_employee",
    "applied_to_attendance",
    "notify_enabled",
    "is_synced",
    "need_recalculate",
}

csv.field_size_limit(min(sys.maxsize, 64 * 1024 * 1024))


def sanitize_pg_dsn(dsn: str) -> str:
    """Strip driver-specific query params (e.g. pgx TimeZone) rejected by libpq/psql."""
    if not (dsn.startswith("postgres://") or dsn.startswith("postgresql://")):
        return dsn
    parsed = urlparse(dsn)
    filtered = [(k, v) for k, v in parse_qsl(parsed.query, keep_blank_values=True) if k.lower() != "timezone"]
    return urlunparse(parsed._replace(query=urlencode(filtered)))


def run_psql(pg_dsn: str, sql: str) -> str:
    cmd = ["psql", pg_dsn, "-X", "-v", "ON_ERROR_STOP=1", "-c", sql]
    proc = subprocess.run(cmd, capture_output=True, text=True, encoding="utf-8")
    if proc.returncode != 0:
        raise RuntimeError(f"psql failed ({proc.returncode}): {proc.stderr.strip()}")
    return proc.stdout


def pg_table_exists(pg_dsn: str, table: str) -> bool:
    cmd = [
        "psql",
        pg_dsn,
        "-X",
        "-t",
        "-A",
        "-c",
        f"SELECT to_regclass('public.{table}') IS NOT NULL;",
    ]
    proc = subprocess.run(cmd, capture_output=True, text=True, encoding="utf-8")
    if proc.returncode != 0:
        return False
    return proc.stdout.strip().lower() in ("t", "true", "1")


def export_pg_table_csv(pg_dsn: str, query: str) -> Tuple[List[str], List[Dict[str, str]]]:
    copy_sql = f"\\copy ({query}) TO STDOUT WITH (FORMAT csv, HEADER true, NULL '\\N')"
    raw = run_psql(pg_dsn, copy_sql)
    if not raw.strip():
        return [], []
    reader = csv.DictReader(io.StringIO(raw))
    headers = list(reader.fieldnames or [])
    rows = list(reader)
    return headers, rows


def normalize_value(col: str, val: str, col_type: str = "", notnull: int = 0):
    if val is None or val == r"\N":
        if notnull:
            upper_t = col_type.upper()
            if "INT" in upper_t:
                return 0
            if "REAL" in upper_t or "FLOAT" in upper_t or "DOUBLE" in upper_t:
                return 0.0
            return ""
        return None
    if col in BOOLEAN_INT_COLUMNS:
        low = val.strip().lower()
        if low in ("t", "true", "1", "yes"):
            return 1
        if low in ("f", "false", "0", "no"):
            return 0
    return val


def sqlite_table_schema(conn: sqlite3.Connection, table: str) -> Dict[str, Tuple[str, int]]:
    cur = conn.execute(f"PRAGMA table_info({table});")
    return {row[1]: (str(row[2] or "").upper(), int(row[3] or 0)) for row in cur.fetchall()}


def sqlite_table_columns(conn: sqlite3.Connection, table: str) -> List[str]:
    cur = conn.execute(f"PRAGMA table_info({table});")
    return [row[1] for row in cur.fetchall()]


def soft_delete_crm_menus(conn: sqlite3.Connection) -> int:
    rows = conn.execute(
        "SELECT id, parent_id, COALESCE(name,''), COALESCE(path,''), COALESCE(component,''), COALESCE(permission,'') "
        "FROM system_menu WHERE deleted = 0"
    ).fetchall()

    excluded: Set[int] = set()
    by_parent: Dict[int, List[int]] = {}
    for mid, pid, name, path, comp, perm in rows:
        by_parent.setdefault(pid or 0, []).append(mid)
        nl, pl, cl, prl = name.lower(), path.lower(), comp.lower(), perm.lower()
        stripped_path = pl.lstrip("/")
        if (
            "crm" in nl
            or stripped_path == "crm"
            or stripped_path.startswith("crm/")
            or "crm/" in cl
            or prl.startswith("crm:")
        ):
            excluded.add(mid)

    queue = list(excluded)
    while queue:
        curr = queue.pop()
        for child_id in by_parent.get(curr, []):
            if child_id not in excluded:
                excluded.add(child_id)
                queue.append(child_id)

    if not excluded:
        return 0

    placeholders = ",".join("?" for _ in excluded)
    conn.execute(
        f"UPDATE system_menu SET deleted = 1, update_time = datetime('now', '+8 hours') WHERE id IN ({placeholders})",
        tuple(excluded),
    )
    return len(excluded)


def reset_sqlite_sequences(conn: sqlite3.Connection) -> None:
    tables = [
        row[0]
        for row in conn.execute(
            "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'"
        ).fetchall()
    ]
    for tbl in tables:
        cols = sqlite_table_columns(conn, tbl)
        if "id" not in cols:
            continue
        max_id = conn.execute(f"SELECT COALESCE(MAX(id), 0) FROM {tbl}").fetchone()[0]
        if max_id > 0:
            conn.execute("DELETE FROM sqlite_sequence WHERE name = ?", (tbl,))
            conn.execute("INSERT INTO sqlite_sequence (name, seq) VALUES (?, ?)", (tbl, max_id))


def migrate_feishu_app_config(pg_dsn: str, conn: sqlite3.Connection) -> Tuple[int, int]:
    if not pg_table_exists(pg_dsn, "crm_config"):
        return 0, 0
    _, rows = export_pg_table_csv(
        pg_dsn,
        "SELECT tenant_id, COALESCE(config_data->>'appId', '') AS app_id, "
        "COALESCE(config_data->>'appSecret', '') AS app_secret, create_time, update_time "
        "FROM crm_config WHERE config_type = 'feishu'",
    )
    if not rows:
        return 0, 0
    inserted = 0
    for row in rows:
        tid = int(normalize_value("tenant_id", row.get("tenant_id", "1"), "INTEGER", 1) or 1)
        app_id = normalize_value("app_id", row.get("app_id", ""), "TEXT", 1) or ""
        app_secret = normalize_value("app_secret", row.get("app_secret", ""), "TEXT", 1) or ""
        ct = normalize_value("create_time", row.get("create_time", r"\N"))
        ut = normalize_value("update_time", row.get("update_time", r"\N"))
        conn.execute(
            """
            INSERT INTO system_feishu_app_config (tenant_id, app_id, app_secret, remark, create_time, update_time, deleted)
            VALUES (?, ?, ?, 'migrated from crm_config', COALESCE(?, datetime('now', '+8 hours')), COALESCE(?, datetime('now', '+8 hours')), 0)
            ON CONFLICT(tenant_id) DO UPDATE SET
                app_id = excluded.app_id,
                app_secret = excluded.app_secret,
                update_time = excluded.update_time,
                deleted = 0
            """,
            (tid, app_id, app_secret, ct, ut),
        )
        inserted += 1
    return len(rows), inserted


def main() -> int:
    default_schema = str(Path(__file__).resolve().parent.parent / "migrations" / "001_init.sql")
    parser = argparse.ArgumentParser(description="Migrate PostgreSQL yudao database to SQLite WAL")
    parser.add_argument("--pg-dsn", required=True, help="PostgreSQL connection string")
    parser.add_argument("--sqlite-path", required=True, help="Target SQLite DB path")
    parser.add_argument("--schema-sql", default=default_schema, help="Path to 001_init.sql")
    args = parser.parse_args()

    pg_dsn = sanitize_pg_dsn(args.pg_dsn)
    sqlite_path = Path(args.sqlite_path).resolve()
    sqlite_path.parent.mkdir(parents=True, exist_ok=True)

    schema_sql = Path(args.schema_sql).read_text(encoding="utf-8")
    conn = sqlite3.connect(str(sqlite_path))
    conn.execute("PRAGMA journal_mode = WAL;")
    conn.execute("PRAGMA synchronous = NORMAL;")
    conn.execute("PRAGMA wal_autocheckpoint = 0;")
    conn.execute("PRAGMA foreign_keys = OFF;")
    conn.executescript(schema_sql)

    report: List[Tuple[str, int, int, str]] = []
    with conn:
        for tbl in PRESERVED_TABLES:
            if not pg_table_exists(pg_dsn, tbl):
                report.append((tbl, 0, 0, "SKIP (missing in PG)"))
                continue

            pg_headers, pg_rows = export_pg_table_csv(pg_dsn, f"SELECT * FROM {tbl}")
            src_cnt = len(pg_rows)
            if src_cnt == 0:
                report.append((tbl, 0, 0, "OK (empty)"))
                continue

            target_schema = sqlite_table_schema(conn, tbl)
            common_cols = [c for c in pg_headers if c in target_schema]
            if not common_cols:
                report.append((tbl, src_cnt, 0, "SKIP (no matching columns)"))
                continue

            col_sql = ", ".join(common_cols)
            q_marks = ", ".join("?" for _ in common_cols)
            insert_sql = f"INSERT OR REPLACE INTO {tbl} ({col_sql}) VALUES ({q_marks})"

            batch = []
            for r in pg_rows:
                batch.append(
                    tuple(
                        normalize_value(c, r[c], target_schema[c][0], target_schema[c][1])
                        for c in common_cols
                    )
                )

            conn.executemany(insert_sql, batch)
            tgt_cnt = conn.execute(f"SELECT COUNT(*) FROM {tbl}").fetchone()[0]
            report.append((tbl, src_cnt, tgt_cnt, "OK" if src_cnt == tgt_cnt else "COUNT DIFF"))

        fs_src, fs_tgt = migrate_feishu_app_config(pg_dsn, conn)
        report.append(("system_feishu_app_config (from crm_config)", fs_src, fs_tgt, "OK"))

        crm_menu_disabled = soft_delete_crm_menus(conn)
        reset_sqlite_sequences(conn)

    integrity_res = conn.execute("PRAGMA integrity_check;").fetchone()[0]
    conn.close()
    if integrity_res != "ok":
        raise RuntimeError(f"SQLite integrity_check failed: {integrity_res}")

    print("\n=== PG -> SQLite 迁移核对清单 ===")
    print(f"{'Table':<42} {'PG Rows':>10} {'SQLite':>10}  Status")
    print("-" * 76)
    for tbl, s_cnt, t_cnt, status in report:
        print(f"{tbl:<42} {s_cnt:>10} {t_cnt:>10}  {status}")
    print("-" * 76)
    print(f"PRAGMA integrity_check: {integrity_res}")
    print(f"已软删除 CRM 相关菜单节点数: {crm_menu_disabled}")
    print(f"目标 SQLite 数据库: {sqlite_path}")
    print("提示: 同步完成后可启动 Litestream 将数据库增量备份至 Cloudflare R2。\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
