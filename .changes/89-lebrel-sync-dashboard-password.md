### fix(lebrel): the machine sync uses the dashboard password, like every other sync
`POST /api/providers/lebrel/sync` was gated by a bespoke credential of its
own — `AXONROUTER_LEBREL_SYNC_TOKEN`, presented in the `x-9r-sync-token`
header — mounted outside the dashboard group behind
`middleware.RequireLebrelSyncToken`. That was the wrong design: Petanian
already syncs its other providers' accounts into the gateway through the
dashboard password path, and the Lebrel sync had become the only sync in
the fleet that needed a second secret.

The sync now sits in the dashboard group, right next to the operator's
`POST /api/providers/lebrel/import`, and takes the same gates:
`RequireDashboardAuth` plus `RequireOperatorForWrites`.
- **The credential is the dashboard session.** The sync job logs in with
  `POST /api/auth/login` and the dashboard password, keeps the
  `auth_token` cookie, and presents it on the sync POST — exactly what
  `hub/axon_client.py` and `scripts/sync_accounts_to_axon.py` already do.
  A 401 costs one re-login, not a new secret to provision.
- **An engine API key is still refused.** The write sweep is what makes
  the route operator-only, and the sync is not on its exemption list.
  The endpoint writes provider credentials into the gateway, so the
  lowest-trust principal in the system does not reach it.
- **No new secret, and none removed from the operator's hands.** The
  token machinery is gone: `internal/auth/lebrel_sync_token.go` and its
  test, `internal/middleware/lebrel_sync.go`, the handler's own token
  re-check, the `AXONROUTER_LEBREL_SYNC_TOKEN` passthrough in the three
  compose stacks, and the `.env.example` entry. The endpoint's own
  behaviour is unchanged otherwise: the same fixed connection id, the
  same in-place upsert, the same counter merge that never moves
  backwards, the same refusal of another provider's connection, the same
  bounded body, the same counts-only answer and the same cache pruning.

The auth matrix moved with the gate: it is now the router test that pins
it, because that is the only place the gate can be observed. A caller
with no credential, an engine API key, or a forged session cookie all
answer the same flat 401, and a refused sync writes nothing.

`scripts/lebrel-petanian-sync.py` follows: the token file is gone, the
job authenticates with the password from `AXONROUTER_PASSWORD` /
`AXONROUTER_GO_PASSWORD`, and without one it logs a single count-only
line and exits 0 — the lane is off, not broken.
