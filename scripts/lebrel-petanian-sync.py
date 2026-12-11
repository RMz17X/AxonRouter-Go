#!/usr/bin/env python3
"""Sync Petanian's Lebrel account pool into AxonRouter-Go.

Petanian's Collector keeps the lebrel.ai session accounts in its SQLite
database and refreshes them (new cookie, fresh free-allowance reading). The
gateway cannot see that database, so this job reads it READ-ONLY and POSTs
the pool to the gateway's sync endpoint:

    POST https://axon.hijitoko.com/api/providers/lebrel/sync
    Cookie: auth_token=<the session from POST /api/auth/login>

The authentication is the dashboard password path, exactly like Petanian's
other syncs use (hub/axon_client.py, scripts/sync_accounts_to_axon.py):
log in with POST /api/auth/login, keep the auth_token cookie, present it
on the sync POST, and log in again once if the gateway answers 401.

The job is deliberately dull:

  * Python standard library only. A sync job that needs a pip install is a
    sync job that stops working when the box is in a strange state.
  * The database is opened read-only (``mode=ro``), so the Collector keeps
    sole ownership of its file. A sync that wrote to it would corrupt the
    source of truth.
  * Nothing secret is ever logged. The log lines carry counts and reasons;
    a cookie, a password and the API key stay in the payload and in the
    database.
  * Without a password the job logs ONE count-only line and exits 0. A
    missing password means "the operator has not turned the lane on yet",
    not "the sync is broken", and a job that fails every fifteen minutes
    for a reason nobody asked for is a job that gets ignored.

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
    lebrel-petanian-sync.py [--url URL] [--db PATH] [--dry-run]

Environment:
    AXONROUTER_URL            gateway base URL (default https://axon.hijitoko.com)
    AXONROUTER_PASSWORD        dashboard password (or AXONROUTER_GO_PASSWORD)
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

#: The login endpoint, relative to the base URL.
LOGIN_PATH = "/api/auth/login"

#: The session cookie the login answers with.
SESSION_COOKIE_NAME = "auth_token"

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

#: The metadata field that says WHEN the session cookie was issued.
#:
#: The gateway renews a stale cookie itself and remembers when it did, and it
#: keeps the fresher of the two cookies when a sync arrives. A cookie without
#: a moment cannot be compared with one that has it, so the gateway would
#: have to take the incoming cookie blindly — and that would undo a renewal
#: the gateway just made.
#:
#: The Collector's refresh writes this field, so it is the moment the cookie
#: in the Collector was issued. It is a timestamp, never a credential.
SESSION_REFRESHED_FIELD = "last_refreshed"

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

#: The password environment variables, in the order they are read. The
#: second spelling is what the Petanian worker fleet uses; both name the
#: same dashboard password.
PASSWORD_ENV_VARS = ("AXONROUTER_PASSWORD", "AXONROUTER_GO_PASSWORD")


class SyncError(RuntimeError):
    """A failure the operator can act on. The message never carries a secret."""


class SessionExpired(SyncError):
    """The gateway refused the session cookie.

    A separate class because it is the one answer that another login can
    fix: the caller logs in once more and retries the POST, exactly like
    Petanian's other syncs do.
    """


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
                # The picture allowance is metered separately upstream, and
                # the Collector's metadata carries no reading of it. The
                # gateway therefore keeps its own picture counter: the sync
                # sends 0 spent pictures and the merge rule (newest day
                # wins, highest count on that day) leaves the gateway's
                # own count in place.
                "imagesUsed": _images_used(meta),
                "imageDay": _counter_day(meta),
                "sessionUpdatedAt": _session_updated_at(meta),
            }        )
    accounts.sort(key=lambda account: account["email"])
    return accounts


def _session_updated_at(meta: dict) -> str:
    """When the session cookie was issued, as an RFC 3339 moment in UTC.

    The gateway compares cookies on this moment: it renews a stale cookie
    itself and remembers when it did, and the merge keeps the fresher of the
    two. A cookie without a moment is the oldest of all, so a Collector's
    cookie that carries no moment would lose to anything the gateway timed
    — including a cookie that is actually older.

    An empty string means "not known": the gateway then treats the cookie as
    untimed, which is the safe reading.
    """
    stamp = _parse_timestamp(meta.get(SESSION_REFRESHED_FIELD))
    if stamp is None:
        return ""
    return stamp.strftime("%Y-%m-%dT%H:%M:%SZ")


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


def _images_used(meta: dict) -> int:
    """How many pictures of the day's allowance are spent.

    The upstream meters pictures separately from chat turns (20/day each),
    and the Collector's account metadata carries NO reading of the picture
    allowance — only the chat one. A source without a reading yields 0
    spent pictures: understating the spend costs one refusal from the
    upstream, while overstating it takes a working account out of the
    picture rotation. The gateway's merge rule keeps the higher count on
    the newer day, so its own counter survives the sync.
    """
    return 0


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


def read_password() -> str:
    """The dashboard password, or an empty string when there is none.

    The two spellings are the same password: AXONROUTER_PASSWORD is what
    the collector fleet uses, AXONROUTER_GO_PASSWORD is what the worker
    fleet's endpoints module reads. A missing password is not an error: the
    operator has not turned the lane on yet, and the caller decides what to
    do about it.

    The value is NOT trimmed: a password is taken as it is, the way
    Petanian's endpoints module takes it. A value that is only whitespace
    counts as no password, though — that is a blank configuration, not a
    secret.
    """
    for name in PASSWORD_ENV_VARS:
        value = os.environ.get(name, "")
        if value and value.strip():
            return value
    return ""


def login(base: str, password: str, timeout: float = 30.0) -> str:
    """Log in with the dashboard password and return the auth_token cookie.

    The request mirrors hub/axon_client.py: POST /api/auth/login with a
    JSON body, and read the auth_token out of the Set-Cookie header. The
    cookie value is a session token; it is never logged.
    """
    request = urllib.request.Request(
        base.rstrip("/") + LOGIN_PATH,
        data=json.dumps({"password": password}).encode("utf-8"),
        method="POST",
        headers={
            "Content-Type": "application/json",
            "Accept": "application/json",
            "User-Agent": "axonrouter-lebrel-petanian-sync/1",
        },
    )
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            cookie_header = response.headers.get("Set-Cookie", "")
    except urllib.error.HTTPError as exc:
        detail = _safe_snippet(exc.read())
        raise SyncError(f"the gateway refused the login with HTTP {exc.code}: {detail}") from exc
    except urllib.error.URLError as exc:
        raise SyncError(f"could not reach the gateway: {exc.reason}") from exc
    except OSError as exc:
        raise SyncError(f"could not reach the gateway: {exc}") from exc

    for part in cookie_header.split(";"):
        part = part.strip()
        if part.startswith(SESSION_COOKIE_NAME + "="):
            return part[len(SESSION_COOKIE_NAME) + 1:]
    raise SyncError("the gateway login did not return an auth_token cookie")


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


def post_pool(url: str, session: str, body: bytes, timeout: float = 60.0) -> dict:
    """POST the pool to the gateway and return its answer.

    The gateway's answer carries counts only, so it is safe to log in
    part. The request body is never logged.

    A 401 is raised as SessionExpired rather than a plain SyncError: it
    is the one answer that a fresh login can fix, and the caller uses it
    to log in once more.
    """
    request = urllib.request.Request(
        url,
        data=body,
        method="POST",
        headers={
            "Content-Type": "application/json",
            "Cookie": f"{SESSION_COOKIE_NAME}={session}",
            "User-Agent": "axonrouter-lebrel-petanian-sync/1",
        },
    )
    try:
        with urllib.request.urlopen(request, timeout=timeout) as response:
            raw = response.read()
            status = response.status
    except urllib.error.HTTPError as exc:
        raw = exc.read()
        if exc.code == 401:
            raise SessionExpired(
                f"the gateway answered HTTP 401: {_safe_snippet(raw)}"
            ) from exc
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

    password = read_password()
    if not password:
        # No password: the lane is off. One count-only line, exit 0.
        print(
            f"lebrel-sync: {len(accounts)} active lebrel accounts with a session "
            "cookie in the collector database; no dashboard password configured, "
            "nothing sent",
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

    base = args.url.rstrip("/")
    url = os.environ.get("LEBREL_SYNC_URL") or (base + SYNC_PATH)

    # Log in, then sync. A 401 on the sync costs ONE more login: the
    # session expired between the login and the write, and a second
    # attempt with a fresh session is the whole remedy.
    try:
        session = login(base, password)
    except SyncError as exc:
        print(f"lebrel-sync: {exc}", flush=True)
        return 1

    try:
        answer = post_pool(url, session, body)
    except SessionExpired:
        try:
            session = login(base, password)
        except SyncError as exc:
            print(f"lebrel-sync: {exc}", flush=True)
            return 1
        try:
            answer = post_pool(url, session, body)
        except SyncError as exc:
            print(f"lebrel-sync: {exc}", flush=True)
            return 1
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
    # One clean line, never a traceback. A systemd job that dies with a
    # stack trace is a job whose log nobody reads; the operator wants the
    # reason in one line, and the reason never carries a secret (the
    # messages in this script are written for that).
    #
    # KeyboardInterrupt is deliberately not caught: a job stopped by the
    # operator should stop, not print a failure line about itself.
    try:
        raise SystemExit(main())
    except (KeyboardInterrupt, SystemExit):
        raise
    except Exception as exc:
        print(f"lebrel-sync: unexpected failure: {exc}", flush=True)
        raise SystemExit(1)
