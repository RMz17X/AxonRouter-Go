#!/usr/bin/env python3
"""Tests for scripts/lebrel-petanian-sync.py.

The script is stdlib-only, so the tests are too: `python3 -m unittest
discover -s scripts` or directly `python3 scripts/test_lebrel_petanian_sync.py`.

The script's file name has a hyphen, so it is loaded through importlib
rather than imported by name.
"""

from __future__ import annotations

import datetime as dt
import importlib.util
import json
import os
import sqlite3
import tempfile
import unittest
from pathlib import Path
from unittest import mock

SCRIPT = Path(__file__).resolve().parent / "lebrel-petanian-sync.py"
_SPEC = importlib.util.spec_from_file_location("lebrel_petanian_sync", SCRIPT)
assert _SPEC is not None and _SPEC.loader is not None
sync = importlib.util.module_from_spec(_SPEC)
_SPEC.loader.exec_module(sync)


def make_db(path: str, rows: list[tuple]) -> None:
    """Write a Collector-like database with the given account rows."""
    conn = sqlite3.connect(path)
    conn.execute(
        "CREATE TABLE accounts ("
        "email TEXT, provider TEXT, password TEXT, api_key TEXT, "
        "status TEXT, provider_metadata TEXT)"
    )
    conn.executemany(
        "INSERT INTO accounts VALUES (?, ?, ?, ?, ?, ?)", rows
    )
    conn.commit()
    conn.close()


def meta(**overrides) -> str:
    """Render a metadata document with the lebrel fields."""
    payload = {
        "cookies": {sync.SESSION_COOKIE: "session-value"},
        "free_turns_per_day": 20,
        "free_turns_left": 20,
        "free_resets_at": "2026-12-11T00:00:00.000Z",
        "last_refreshed": "2026-12-10T13:14:49.780437+00:00",
    }
    payload.update(overrides)
    return json.dumps(payload)


class TestCounterDay(unittest.TestCase):
    """The reset moment is the END of the window, so the day is the day
    before it."""

    def test_the_day_is_the_day_before_the_reset(self):
        self.assertEqual(
            sync._counter_day({"free_resets_at": "2026-12-11T00:00:00.000Z"}),
            "2026-12-10",
        )

    def test_a_midnight_reset_names_the_previous_day(self):
        self.assertEqual(
            sync._counter_day({"free_resets_at": "2026-12-01T00:00:00.000Z"}),
            "2026-11-30",
        )

    def test_a_reset_later_in_the_day_names_that_same_day(self):
        # A reset at 12:00 means the window opened at 12:00 the previous
        # day — but the upstream always reports midnight. The rule stays
        # "the day before the reset moment", whatever the moment is.
        self.assertEqual(
            sync._counter_day({"free_resets_at": "2026-12-11T12:00:00.000Z"}),
            "2026-12-11",
        )

    def test_a_missing_reset_leaves_the_day_unknown(self):
        self.assertEqual(sync._counter_day({}), "")
        self.assertEqual(sync._counter_day({"free_resets_at": "nonsense"}), "")

    def test_an_offset_timestamp_is_normalised_to_utc(self):
        # 2026-12-11T07:00:00+07:00 is 2026-12-11T00:00:00Z.
        self.assertEqual(
            sync._counter_day({"free_resets_at": "2026-12-11T07:00:00+07:00"}),
            "2026-12-10",
        )


class TestTurnsUsed(unittest.TestCase):
    """The upstream counts what is LEFT; the gateway counts what was SPENT."""

    def test_a_full_allowance_is_zero_spent(self):
        self.assertEqual(
            sync._turns_used({"free_turns_per_day": 20, "free_turns_left": 20}), 0
        )

    def test_the_spent_turns_are_the_difference(self):
        self.assertEqual(
            sync._turns_used({"free_turns_per_day": 20, "free_turns_left": 13}), 7
        )

    def test_an_exhausted_allowance_is_the_whole_day(self):
        self.assertEqual(
            sync._turns_used({"free_turns_per_day": 20, "free_turns_left": 0}), 20
        )

    def test_a_missing_reading_costs_nothing(self):
        self.assertEqual(sync._turns_used({}), 0)

    def test_a_missing_per_day_falls_back_to_twenty(self):
        self.assertEqual(sync._turns_used({"free_turns_left": 18}), 2)

    def test_a_left_reading_above_the_allowance_costs_nothing(self):
        # The upstream reporting MORE left than the allowance means
        # nothing was spent (or the allowance was topped up). Claiming
        # turns were spent there would take a working account out of
        # the rotation, so the spent count is 0.
        self.assertEqual(
            sync._turns_used({"free_turns_per_day": 20, "free_turns_left": 25}), 0
        )

    def test_a_negative_left_reading_is_clamped_to_the_allowance(self):
        # A negative "left" is an upstream glitch that means "at least
        # the whole allowance is gone". Clamping to the allowance marks
        # the account exhausted, which is the safe reading: the upstream
        # would answer 402 anyway.
        self.assertEqual(
            sync._turns_used({"free_turns_per_day": 20, "free_turns_left": -1}), 20
        )


class TestReadAccounts(unittest.TestCase):
    """Only ACTIVE accounts with a session cookie are synced."""

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.path = os.path.join(self.dir.name, "petanian.db")
        make_db(
            self.path,
            [
                (
                    "b@example.com",
                    "lebrel",
                    "pw-b",
                    "leb_live_b",
                    "active",
                    meta(free_turns_left=15),
                ),
                (
                    "a@example.com",
                    "lebrel",
                    "pw-a",
                    "leb_live_a",
                    "active",
                    meta(),
                ),
                (
                    "c@example.com",
                    "lebrel",
                    "pw-c",
                    "leb_live_c",
                    "expired",
                    meta(),
                ),
                (
                    "d@example.com",
                    "lebrel",
                    "pw-d",
                    "leb_live_d",
                    "active",
                    json.dumps({"free_turns_per_day": 20, "free_turns_left": 20}),
                ),
                (
                    "e@example.com",
                    "openai",
                    "pw-e",
                    "sk-e",
                    "active",
                    meta(),
                ),
            ],
        )

    def read(self):
        conn = sync.open_database(self.path)
        try:
            return sync.read_lebrel_accounts(conn)
        finally:
            conn.close()

    def test_only_active_lebrel_accounts_with_a_session_are_read(self):
        accounts = self.read()
        emails = [account["email"] for account in accounts]
        self.assertEqual(emails, ["a@example.com", "b@example.com"])

    def test_the_pool_is_sorted_by_email(self):
        accounts = self.read()
        self.assertEqual(
            [account["email"] for account in accounts],
            sorted(account["email"] for account in accounts),
        )

    def test_the_counter_is_the_spent_turns_of_the_window_day(self):
        accounts = {a["email"]: a for a in self.read()}
        self.assertEqual(accounts["b@example.com"]["turnsUsed"], 5)
        self.assertEqual(accounts["b@example.com"]["day"], "2026-12-10")

    def test_the_picture_counter_is_zero_because_the_source_has_no_reading(self):
        # The upstream meters pictures separately and the Collector's
        # metadata carries no reading of the picture allowance, so the sync
        # reports 0 spent pictures and the gateway keeps its own count.
        accounts = {a["email"]: a for a in self.read()}
        self.assertEqual(accounts["b@example.com"]["imagesUsed"], 0)
        self.assertEqual(accounts["b@example.com"]["imageDay"], "2026-12-10")
    def test_the_session_cookie_is_carried(self):
        accounts = {a["email"]: a for a in self.read()}
        self.assertEqual(
            accounts["a@example.com"]["cookies"], {sync.SESSION_COOKIE: "session-value"}
        )

    def test_the_session_moment_is_carried(self):
        # The gateway compares cookies on this moment, so a cookie without
        # one is the oldest of all and would lose to a stale cookie the
        # gateway renewed.
        accounts = {a["email"]: a for a in self.read()}
        self.assertEqual(
            accounts["a@example.com"]["sessionUpdatedAt"], "2026-12-10T13:14:49Z"
        )

    def test_an_unknown_session_moment_is_empty(self):
        # The metadata without the field says nothing about the cookie's
        # age, and an empty moment is the safe reading.
        self.assertEqual(sync._session_updated_at({}), "")
        self.assertEqual(sync._session_updated_at({"last_refreshed": "nonsense"}), "")

    def test_the_session_moment_is_normalised_to_utc(self):
        self.assertEqual(
            sync._session_updated_at({"last_refreshed": "2026-12-11T07:00:00+07:00"}),
            "2026-12-11T00:00:00Z",
        )

    def test_the_database_is_opened_read_only(self):
        conn = sync.open_database(self.path)
        try:
            with self.assertRaises(sqlite3.OperationalError):
                conn.execute("INSERT INTO accounts VALUES ('x', 'lebrel', '', '', 'active', '{}')")
        finally:
            conn.close()

    def test_a_missing_database_is_a_clear_error(self):
        with self.assertRaises(sync.SyncError):
            sync.open_database(os.path.join(self.dir.name, "not-there.db"))


class TestPayload(unittest.TestCase):
    """The payload is the shape the gateway's endpoint accepts."""

    def test_the_payload_names_the_connection_and_the_accounts(self):
        body = sync.build_payload(
            [{"email": "a@example.com", "cookies": {sync.SESSION_COOKIE: "v"}}]
        )
        decoded = json.loads(body)
        self.assertEqual(decoded["id"], sync.CONNECTION_ID)
        self.assertEqual(decoded["name"], sync.CONNECTION_NAME)
        self.assertEqual(len(decoded["accounts"]), 1)

    def test_an_oversized_pool_is_refused_locally(self):
        accounts = [
            {"email": f"{index}@example.com", "cookies": {sync.SESSION_COOKIE: "x" * 1024}}
            for index in range(2000)
        ]
        with self.assertRaises(sync.SyncError):
            sync.build_payload(accounts)


class TestPasswordlessRun(unittest.TestCase):
    """No password means the lane is off: one count-only line, exit 0."""

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.db = os.path.join(self.dir.name, "petanian.db")
        make_db(
            self.db,
            [
                (
                    "a@example.com",
                    "lebrel",
                    "pw",
                    "leb_live",
                    "active",
                    meta(),
                )
            ],
        )

    def test_a_missing_password_exits_zero_and_says_nothing_secret(self):
        with mock.patch.dict(os.environ, {}, clear=False):
            os.environ.pop("AXONROUTER_PASSWORD", None)
            os.environ.pop("AXONROUTER_GO_PASSWORD", None)
            out = self.run_job()
        self.assertEqual(out[0], 0)
        self.assertIn("1 active lebrel accounts", out[1])
        self.assertNotIn("session-value", out[1])
        self.assertNotIn("pw", out[1].replace("lebrel", ""))

    def test_a_missing_password_makes_no_call(self):
        with mock.patch.dict(os.environ, {}, clear=False):
            os.environ.pop("AXONROUTER_PASSWORD", None)
            os.environ.pop("AXONROUTER_GO_PASSWORD", None)
            with mock.patch.object(sync, "post_pool") as post:
                with mock.patch.object(sync, "login") as login:
                    self.run_job()
            post.assert_not_called()
            login.assert_not_called()

    def run_job(self):
        """Run the job with the prints captured."""
        import io
        import contextlib

        buffer = io.StringIO()
        with contextlib.redirect_stdout(buffer):
            code = sync.main(
                [
                    "--db",
                    self.db,
                    "--url",
                    "https://example.invalid",
                ]
            )
        return code, buffer.getvalue()


class TestLoginFlow(unittest.TestCase):
    """The job logs in with the dashboard password and presents the cookie."""

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.db = os.path.join(self.dir.name, "petanian.db")
        make_db(
            self.db,
            [
                (
                    "a@example.com",
                    "lebrel",
                    "pw",
                    "leb_live",
                    "active",
                    meta(),
                )
            ],
        )

    def run_job(self):
        import io
        import contextlib

        buffer = io.StringIO()
        with contextlib.redirect_stdout(buffer):
            code = sync.main(
                ["--db", self.db, "--url", "https://example.invalid"]
            )
        return code, buffer.getvalue()

    def test_the_password_is_read_from_the_environment(self):
        with mock.patch.dict(
            os.environ, {"AXONROUTER_PASSWORD": "the-password"}, clear=False
        ):
            os.environ.pop("AXONROUTER_GO_PASSWORD", None)
            self.assertEqual(sync.read_password(), "the-password")

    def test_the_worker_fleet_spelling_is_read_too(self):
        with mock.patch.dict(
            os.environ, {"AXONROUTER_GO_PASSWORD": "the-password"}, clear=False
        ):
            os.environ.pop("AXONROUTER_PASSWORD", None)
            self.assertEqual(sync.read_password(), "the-password")

    def test_the_first_spelling_wins(self):
        with mock.patch.dict(
            os.environ,
            {"AXONROUTER_PASSWORD": "first", "AXONROUTER_GO_PASSWORD": "second"},
            clear=False,
        ):
            self.assertEqual(sync.read_password(), "first")

    def test_a_blank_password_is_no_password(self):
        # A configuration that holds only whitespace is a blank
        # configuration, not a secret. The job treats it as "the lane is
        # off" rather than logging in with a blank password.
        with mock.patch.dict(
            os.environ, {"AXONROUTER_PASSWORD": "   "}, clear=False
        ):
            os.environ.pop("AXONROUTER_GO_PASSWORD", None)
            self.assertEqual(sync.read_password(), "")

    def test_a_password_is_taken_verbatim(self):
        # No trimming: a password is what the operator set, and Petanian's
        # endpoints module reads it the same way.
        with mock.patch.dict(
            os.environ, {"AXONROUTER_PASSWORD": " pad ded "}, clear=False
        ):
            os.environ.pop("AXONROUTER_GO_PASSWORD", None)
            self.assertEqual(sync.read_password(), " pad ded ")

    def test_a_password_makes_exactly_one_login_and_one_post(self):
        env = {"AXONROUTER_PASSWORD": "the-password"}
        with mock.patch.dict(os.environ, env, clear=False):
            with mock.patch.object(sync, "login", return_value="the-session") as login:
                with mock.patch.object(sync, "post_pool") as post:
                    post.return_value = {
                        "accounts": 1,
                        "skippedNoSession": 0,
                        "skippedInvalid": 0,
                    }
                    out = self.run_job()
        login.assert_called_once()
        post.assert_called_once()
        self.assertEqual(post.call_args.args[1], "the-session")
        self.assertEqual(out[0], 0)
        self.assertIn("synced 1 accounts", out[1])

    def test_a_401_costs_one_more_login_and_one_more_post(self):
        env = {"AXONROUTER_PASSWORD": "the-password"}
        answers = [sync.SessionExpired("expired"), {"accounts": 1}]
        with mock.patch.dict(os.environ, env, clear=False):
            with mock.patch.object(
                sync, "login", side_effect=["first-session", "second-session"]
            ) as login:
                with mock.patch.object(sync, "post_pool", side_effect=answers) as post:
                    out = self.run_job()
        self.assertEqual(login.call_count, 2)
        self.assertEqual(post.call_count, 2)
        self.assertEqual(post.call_args.args[1], "second-session")
        self.assertEqual(out[0], 0)
        self.assertIn("synced 1 accounts", out[1])

    def test_a_second_401_exits_non_zero(self):
        env = {"AXONROUTER_PASSWORD": "the-password"}
        with mock.patch.dict(os.environ, env, clear=False):
            with mock.patch.object(sync, "login", return_value="the-session"):
                with mock.patch.object(
                    sync,
                    "post_pool",
                    side_effect=sync.SessionExpired("expired"),
                ):
                    out = self.run_job()
        self.assertEqual(out[0], 1)
        self.assertIn("expired", out[1])

    def test_a_gateway_failure_exits_non_zero(self):
        env = {"AXONROUTER_PASSWORD": "the-password"}
        with mock.patch.dict(os.environ, env, clear=False):
            with mock.patch.object(sync, "login", return_value="the-session"):
                with mock.patch.object(
                    sync, "post_pool", side_effect=sync.SyncError("boom")
                ):
                    out = self.run_job()
        self.assertEqual(out[0], 1)
        self.assertIn("boom", out[1])

    def test_a_login_failure_exits_non_zero(self):
        env = {"AXONROUTER_PASSWORD": "the-password"}
        with mock.patch.dict(os.environ, env, clear=False):
            with mock.patch.object(
                sync, "login", side_effect=sync.SyncError("no login for you")
            ):
                with mock.patch.object(sync, "post_pool") as post:
                    out = self.run_job()
        post.assert_not_called()
        self.assertEqual(out[0], 1)
        self.assertIn("no login for you", out[1])


class TestLogin(unittest.TestCase):
    """The login request itself: the path, the body and the cookie."""

    def test_the_login_posts_the_password_to_the_login_path(self):
        captured = {}

        class FakeResponse:
            headers = {"Set-Cookie": "auth_token=the-session-value; Path=/; HttpOnly"}

            def __enter__(self):
                return self

            def __exit__(self, *exc):
                return False

        def fake_urlopen(request, timeout=None):
            captured["url"] = request.full_url
            captured["body"] = request.data.decode("utf-8")
            captured["headers"] = request.headers
            return FakeResponse()

        with mock.patch.object(sync.urllib.request, "urlopen", fake_urlopen):
            token = sync.login("https://example.invalid", "the-password")

        self.assertEqual(captured["url"], "https://example.invalid/api/auth/login")
        self.assertEqual(json.loads(captured["body"]), {"password": "the-password"})
        self.assertEqual(token, "the-session-value")

    def test_a_login_without_a_cookie_is_a_clear_error(self):
        class FakeResponse:
            headers = {"Set-Cookie": ""}

            def __enter__(self):
                return self

            def __exit__(self, *exc):
                return False

        with mock.patch.object(sync.urllib.request, "urlopen", lambda *a, **k: FakeResponse()):
            with self.assertRaises(sync.SyncError) as caught:
                sync.login("https://example.invalid", "the-password")
        self.assertIn("auth_token", str(caught.exception))


class TestNoSecretsInLogs(unittest.TestCase):
    """Nothing secret is ever printed."""

    def test_the_snippet_of_an_answer_is_one_line(self):
        snippet = sync._safe_snippet(b'{"error": "Unauthorized"}\n')
        self.assertNotIn("\n", snippet)
        self.assertIn("Unauthorized", snippet)

    def test_a_long_snippet_is_truncated(self):
        snippet = sync._safe_snippet(b"x" * 5000)
        self.assertLessEqual(len(snippet), 210)


if __name__ == "__main__":
    unittest.main()
