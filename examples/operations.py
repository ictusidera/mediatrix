"""Durable business operations for a single-writer Python handler.

Every mutation and its receipt share one SQLite transaction. The trusted
caller is the peer, not an individual application behind that peer.
"""
from contextlib import closing
import sqlite3


def operate(database, caller, method, params):
    if not isinstance(params, dict):
        raise ValueError("invalid params")
    operation = params.get("operation")
    if not isinstance(operation, str) or not 1 <= len(operation) <= 128:
        raise ValueError("invalid operation")
    if method == "increment":
        amount = params.get("amount")
        if set(params) != {"operation", "amount"} or type(amount) is not int or not 1 <= amount <= 1000:
            raise ValueError("invalid increment")
    elif method != "lookup" or set(params) != {"operation"}:
        raise ValueError("invalid lookup")

    with closing(sqlite3.connect(database, timeout=2)) as db, db:
        db.execute("BEGIN IMMEDIATE")
        db.execute("""CREATE TABLE IF NOT EXISTS receipts(
            caller TEXT, operation TEXT, amount INTEGER, result INTEGER,
            PRIMARY KEY(caller, operation))""")
        db.execute("CREATE TABLE IF NOT EXISTS counters(caller TEXT PRIMARY KEY, value INTEGER)")
        row = db.execute("SELECT amount, result FROM receipts WHERE caller=? AND operation=?",
                         (caller, operation)).fetchone()
        if row:
            if method == "increment" and row[0] != amount:
                return {"error": {"code": "operation_conflict", "message": "different increment"}}
            return {"result": row[1]}
        if method == "lookup":
            return {"error": {"code": "unknown", "message": "no committed receipt"}}

        db.execute("""INSERT INTO counters VALUES (?, ?)
                      ON CONFLICT(caller) DO UPDATE SET value=value+excluded.value""", (caller, amount))
        value, = db.execute("SELECT value FROM counters WHERE caller=?", (caller,)).fetchone()
        db.execute("INSERT INTO receipts VALUES (?, ?, ?, ?)", (caller, operation, amount, value))
        return {"result": value}
