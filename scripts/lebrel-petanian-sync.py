#!/usr/bin/env python3
"""Sync Petanian's Lebrel account pool into AxonRouter-Go.

Petanian's Collector keeps the lebrel.ai session accounts in its SQLite
database and refreshes them (new cookie, fresh free-allowance reading). The
gateway cannot see that database, so this job reads it READ-ONLY and POSTs
the pool to the gateway's machine-sync endpoint:

    POST https://axon.hijitoko.com/api/providers/lebrel/sync
    x-9r-sync-token: <the shared token>

The job is deliberately dull:

  * Python standard library only. A sync job that needs a pip install is a
    sync job that stops working when the box is in a strange state.
  * The database is opened read-only (``mode=ro``), so the Collector keeps
    sole ownership of its file. A sync that wrote to it would corrupt the
    source of truth.
  * Nothing secret is ever logged. The log lines carry counts and reasons;
    a cookie, a password and the API key stay in the payload and in the
    database.
  * Without a token the job logs ONE count-only line and exits 0. A missing
    token means "the operator has not turned the lane on yet", not "the sync
    is broken", and a job that fails every fifteen minutes for a reason
    nobody asked for is a job that gets ignored.

The counter mapping deserves a word, because it is the one place where the
two systems' clocks have to agree.

Upstream reports the free allowance as "left turns" plus the moment it
RESETS (``freeAllowance.resetsAt``, always midnight UTC, i.e. the END of
the window the allowance belongs to). The gateway counts SPENT turns and
owns the counter under a UTC DAY. So:

    day  = the UTC day the allowance window belongs to
         = the day just before the reset moment
    used = per_day - left

Two failure modes are avoided on purpose:

  * Mapping the counter onto the reset day itself would file the allowance
    under TOMORROW, and the gateway would then refuse to serve the account
    today because tomorrow's allowance looked spent.
  * When the source is stale (the Collector refreshes accounts at most once
    a day, so the metadata can be a day old), the derived day is simply an
    older day. The gateway's merge rule keeps the NEWEST day, so its own
    fresher record wins and a stale source can never undo the gateway's
    count.

Usage:
    lebrel-petanian-sync.py [--url URL] [--db PATH] [--token-file PATH]
                            [--dry-run]

Environment:
    AXONROUTER_URL            gateway base URL (default https://axon.hijitoko.com)
    AXONROUTER_LEBREL_SYNC_TOKEN_FILE   token file (default ~/.config/lebrel-sync/token)
    LEBREL_SYNC_URL           full override for the sync URL (wins over --url)
"""

from __future__ import annotations

import argparse
import datetime as dt
import json
import os
import sqlite3
import sys
import urllib.error
import urllib.request

#: The Collector database. Read-only, always.
DEFAULT_DB = "/workspaces/petanian/data/petanian.db"

#: The gateway's base URL.
DEFAULT_URL = "https://axon.hijitoko.com"

#: The sync endpoint, relative to the base URL.
SYNC_PATH = "/api/providers/lebrel/sync"

#: The header the token travels in.
TOKEN_HEADER = "x-9r-sync-token"

#: The default token file. The operator writes the shared token there; the
#: job never writes it and never creates it.
DEFAULT_TOKEN_FILE = os.path.expanduser("~/.config/lebrel-sync/token")

#: The connection the gateway's sync endpoint maintains.
CONNECTION_ID = "lebrel-petanian-sync"

#: The connection's display name.
CONNECTION_NAME = "Lebrel (Petanian sync)"

#: The upstream's session cookie. An account without one cannot spend the
#: free allowance, so it is not synced.
SESSION_COOKIE = "__Secure-lebrel_identity.session_token"

#: The upstream's session cookie names, in the order they are preferred.
#:
#: The gateway sends EVERY session cookie on the wire, not just the first
#: one: a hand-built Cookie header replaces the jar rather than merging with
#: it, so sending only the first name silently drops the Clerk JWT that
#: authorises the encrypted chat endpoint. The mapper therefore carries the
#: whole session cookie set, and the gateway picks the names it wants.
SESSION_COOKIE_NAMES = (
    SESSION_COOKIE,
    "lebrel_identity.session_token",
)

#: The free allowance per account per day.
#:
#: It is read from the source metadata; this is only the fallback for a
#: record whose per-day field is missing. It matches the gateway's own
#: constant (internal/lebrel/account.go, TurnsPerDay).
FALLBACK_TURNS_PER_DAY = 20

#: The ceiling on the request body, matching the gateway's own limit. A
#: pool that does not fit is a pool the gateway would refuse anyway, so the
#: job refuses it locally with a clear reason instead of a 413.
MAX_BODY_BYTES = 1 << 20


class SyncError(RuntimeError):
    """A failure the operator can act on. The message never carries a secret."""


# ── the source ────────────────────────────────────────────────────────────


def open_database(path: str) -> sqlite3.Connection:
    """Open the Collector's database READ-ONLY.

    The URI form with ``mode=ro`` is the read-only guarantee at the SQLite
    level: the connection cannot write, so a mistake in this script cannot
    touch the Collector's data.
    """
    if not os.path.exists(path):
        raise SyncError(f"the collector database is not there: {path}")
    uri = f"file:{path}?mode=ro"
    try:
        return sqlite3.connect(uri, uri=True, timeout=15)
    except sqlite3.Error as exc:
        raise SyncError(f"could not open the collector database: {exc}") from exc


def read_lebrel_accounts(conn: sqlite3.Connection) -> list[dict]:
    """Read the active lebrel accounts that carry a session cookie.

    An account that is not ACTIVE is not one Petanian is maintaining, and an
    account without a session cookie cannot spend the free allowance. Both
    are left out here, and the counts say so, so an operator can see the
    difference between "the pool shrank" and "the pool was always smaller".
    """
    query = (
        "SELECT email, password, api_key, status, provider_metadata "
        "FROM accounts WHERE provider = 'lebrel'"
    )
    try:
        rows = conn.execute(query).fetchall()
    except sqlite3.Error as exc:
        raise SyncError(f"could not read the lebrel accounts: {exc}") from exc

    accounts: list[dict] = []
    for email, password, api_key, status, metadata in rows:
        if (status or "").strip().lower() != "active":
            continue
        meta = _decode_metadata(metadata)
        cookies = _session_cookies(meta.get("cookies"))
        if not cookies:
            continue
        accounts.append(
            {
                "email": (email or "").strip(),
                "password": password or "",
                "cookies": cookies,
                "apiKey": api_key or "",
                "turnsUsed": _turns_used(meta),
                "day": _counter_day(meta),
            }
        )
    accounts.sort(key=lambda account: account["email"])
    return accounts


def _session_cookies(raw: object) -> dict[str, str]:
    """The account's session cookies, or an empty mapping.

    Only the session cookies are carried: the other cookies a browser
    collected are not what the gateway sends, and the upstream authorises
    the encrypted endpoint with the session set alone.
    """
    if not isinstance(raw, dict):
        return {}
    cookies: dict[str, str] = {}
    for name in SESSION_COOKIE_NAMES:
        value = raw.get(name)
        if isinstance(value, str) and value.strip():
            cookies[name] = value
    return cookies


def _decode_metadata(raw: object) -> dict:
    """Decode the metadata JSON, tolerating a broken record."""
    if not isinstance(raw, str) or not raw.strip():
        return {}
    try:
        decoded = json.loads(raw)
    except (ValueError, TypeError):
        return {}
    return decoded if isinstance(decoded, dict) else {}


def _parse_timestamp(raw: object) -> dt.datetime | None:
    """Parse the upstream's ISO-8601 timestamp.

    The upstream writes ``2026-12-11T00:00:00.000Z``; the ``Z`` suffix is
    not what ``fromisoformat`` accepts on every Python, so it is normalised.
    """
    if not isinstance(raw, str) or not raw.strip():
        return None
    text = raw.strip()
    if text.endswith("Z"):
        text = text[:-1] + "+00:00"
    try:
        stamp = dt.datetime.fromisoformat(text)
    except ValueError:
        return None
    if stamp.tzinfo is None:
        stamp = stamp.replace(tzinfo=dt.timezone.utc)
    return stamp.astimezone(dt.timezone.utc)


def _counter_day(meta: dict) -> str:
    """The UTC day the account's allowance window belongs to.

    The upstream reports the moment the allowance RESETS, so the window
    belongs to the day BEFORE that moment. Returning "" means "no day is
    known", which is the safe answer: the gateway then keeps its own
    counter instead of adopting a wrong one.
    """
    resets_at = _parse_timestamp(meta.get("free_resets_at"))
    if resets_at is None:
        return ""
    window_end = resets_at - dt.timedelta(seconds=1)
    return window_end.strftime("%Y-%m-%d")


def _turns_used(meta: dict) -> int:
    """How many turns of the day's allowance are spent.

    The upstream reports what is LEFT, the gateway counts what was SPENT.
    A record without a usable reading yields 0 spent turns: understating
    the spend costs one 402 from the upstream, while overstating it takes a
    working account out of the rotation.
    """
    left = meta.get("free_turns_left")
    if not isinstance(left, (int, float)) or isinstance(left, bool):
        return 0
    per_day = meta.get("free_turns_per_day")
    if not isinstance(per_day, (int, float)) or isinstance(per_day, bool):
        per_day = FALLBACK_TURNS_PER_DAY
    used = int(round(per_day - float(left)))
    if used < 0:
        return 0
    if used > int(per_day):
        return int(per_day)
    return used


# ── the destination ───────────────────────────────────────────────────────


def read_token(path: str) -> str:
    """Read the shared sync token, or an empty string when there is none.

    A missing file is not an error: the operator has not turned the lane on
    yet. The caller decides what to do about it.
    """
    try:
        with open(path, "r", encoding="utf-8") as handle:
            return handle.read().strip()
    except FileNotFoundError:
        return ""
    except OSError as exc:
        raise SyncError(f"could not read the token file: {exc}") from exc


def build_payload(accounts: list[dict]) -> bytes:
    """Render the account pool as the gateway's sync payload."""
    payload = {
        "id": CONNECTION_ID,
        "name": CONNECTION_NAME,
        "accounts": accounts,
    }
    body = json.dumps(payload, separators=(",", ":")).encode("utf-8")
    if len(body) > MAX_BODY_BYTES:
        raise SyncError(
            f"the pool is {len(body)} bytes, over the {MAX_BODY_BYTES} byte limit"
        )
    return body


def post_pool(url: str, token: str, body: bytes, timeout: float = 60.0) -> dict:
    """POST the pool to the gateway and return its answer.

    The gateway's answer carries counts only, so it is safe to log in
    part. The request body is never logged.
    """
    request = urllib.request.Request(
        url,
        data=body,
        method="POST",
        headers={
            "Content-Type": "application/json",
            TOKEN_HEADER: token,
            "User-Agent": "axonrouter-lebrel-petanian-sync/1",
        },
    )
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            raw = response.read()
            status = response.status
    except urllib.error.HTTPError as exc:
        raw = exc.read()
        raise SyncError(f"the gateway answered HTTP {exc.code}: {_safe_snippet(raw)}")
    except urllib.error.URLError as exc:
        raise SyncError(f"could not reach the gateway: {exc.reason}") from exc
    except OSError as exc:
        raise SyncError(f"could not reach the gateway: {exc}") from exc

    try:
        decoded = json.loads(raw.decode("utf-8"))
    except (ValueError, UnicodeDecodeError):
        raise SyncError(f"the gateway answered HTTP {status} with no readable body")
    if not isinstance(decoded, dict):
        raise SyncError(f"the gateway answered HTTP {status} with an unexpected body")
    return decoded


def _safe_snippet(raw: bytes, limit: int = 200) -> str:
    """A short, single-line excerpt of the gateway's answer.

    The gateway never echoes a credential (there is a test for it), so the
    excerpt is safe to log. Newlines are folded away so one failure is one
    log line.
    """
    text = raw.decode("utf-8", "replace").replace("\n", " ").replace("\r", " ")
    text = " ".join(text.split())
    if len(text) > limit:
        text = text[:limit] + "..."
    return text


# ── the job ───────────────────────────────────────────────────────────────


def parse_args(argv: list[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="Sync Petanian's Lebrel account pool into AxonRouter-Go."
    )
    parser.add_argument("--url", default=os.environ.get("AXONROUTER_URL", DEFAULT_URL))
    parser.add_argument("--db", default=DEFAULT_DB)
    parser.add_argument(
        "--token-file",
        default=os.environ.get(
            "AXONROUTER_LEBREL_SYNC_TOKEN_FILE", DEFAULT_TOKEN_FILE
        ),
    )
    parser.add_argument(
        "--dry-run",
        action="store_true",
        help="read the pool and report the counts without calling the gateway",
    )
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(sys.argv[1:] if argv is None else argv)

    try:
        conn = open_database(args.db)
    except SyncError as exc:
        print(f"lebrel-sync: {exc}", flush=True)
        return 1
    try:
        accounts = read_lebrel_accounts(conn)
    except SyncError as exc:
        print(f"lebrel-sync: {exc}", flush=True)
        return 1
    finally:
        conn.close()

    if not accounts:
        print(
            f"lebrel-sync: {len(accounts)} active lebrel accounts with a session "
            "cookie in the collector database; nothing to sync",
            flush=True,
        )
        return 0

    try:
        token = read_token(args.token_file)
    except SyncError as exc:
        print(f"lebrel-sync: {exc}", flush=True)
        return 1

    if not token:
        # No token: the lane is off. One count-only line, exit 0.
        print(
            f"lebrel-sync: {len(accounts)} active lebrel accounts with a session "
            "cookie in the collector database; no sync token configured, nothing sent",
            flush=True,
        )
        return 0

    try:
        body = build_payload(accounts)
    except SyncError as exc:
        print(f"lebrel-sync: {exc}", flush=True)
        return 1

    if args.dry_run:
        print(
            f"lebrel-sync: {len(accounts)} accounts ready ({len(body)} bytes); "
            "dry run, nothing sent",
            flush=True,
        )
        return 0

    url = os.environ.get("LEBREL_SYNC_URL") or (args.url.rstrip("/") + SYNC_PATH)
    try:
        answer = post_pool(url, token, body)
    except SyncError as exc:
        print(f"lebrel-sync: {exc}", flush=True)
        return 1

    print(
        "lebrel-sync: synced {synced} accounts "
        "(skipped without a session: {no_session}, unreadable entries: {invalid})".format(
            synced=answer.get("accounts", len(accounts)),
            no_session=answer.get("skippedNoSession", 0),
            invalid=answer.get("skippedInvalid", 0),
        ),
        flush=True,
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
