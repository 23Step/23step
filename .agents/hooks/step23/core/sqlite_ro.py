"""Read-only SQLite helpers for reading live harness state databases safely."""
import os
import urllib.request


def _query_sqlite_ro_one(db_path: str, sql: str, params: tuple) -> tuple:
    if not db_path or not os.path.isfile(db_path):
        return ()
    try:
        import sqlite3
    except Exception:
        return ()
    for q_suffix in ("mode=ro", "immutable=1"):
        conn = None
        try:
            uri = "file:" + urllib.request.pathname2url(os.path.abspath(db_path)) + "?" + q_suffix
            conn = sqlite3.connect(uri, uri=True, timeout=0.4)
            row = conn.cursor().execute(sql, params).fetchone()
            conn.close()
            return tuple(row) if row else ()
        except Exception:
            if conn is not None:
                try:
                    conn.close()
                except Exception:
                    pass
            continue
    return ()


def _query_sqlite_ro_all(db_path: str, sql: str, params: tuple) -> list:
    if not db_path or not os.path.isfile(db_path):
        return []
    try:
        import sqlite3
    except Exception:
        return []
    for q_suffix in ("mode=ro", "immutable=1"):
        conn = None
        try:
            uri = "file:" + urllib.request.pathname2url(os.path.abspath(db_path)) + "?" + q_suffix
            conn = sqlite3.connect(uri, uri=True, timeout=0.4)
            rows = conn.cursor().execute(sql, params).fetchall()
            conn.close()
            return [tuple(r) for r in rows] if rows else []
        except Exception:
            if conn is not None:
                try:
                    conn.close()
                except Exception:
                    pass
    return []
