### fix(usage): "usage by API key" means the AxonRouter key, "usage by account" states its provider

The dashboard's breakdown dimensions did not say what they meant:

- **Usage by API Key** grouped on the UPSTREAM provider credential
  (`usageHistory.apiKey`), so the table listed masked backend credentials
  instead of the gateway's own keys. The key names it resolved against
  (`GetApiKeys`) are the gateway's keys, so almost every row showed an
  unmapped mask rather than a configured key's name.
- **Usage by Account** stated the account but not its provider, and on the
  daily path it keyed on the connection id alone — so one account serving two
  models collapsed into a single bucket, and the first model/provider won for
  the whole day.

The per-key breakdown now groups on `usageHistory.clientKey`, the AxonRouter
key the CALLER presented (#365): the raw window fold, the daily fold and the
retention rollup all bucket on it, and a keyless request reads as
"Local (No Key)". No upstream credential appears in that dimension any more.
The account breakdown keys the daily path on connection + model + provider —
the grain the raw path already used — and the Account dimension gained an
explicit **Provider** column (desktop) and a provider label on the group row
(mobile), so each account row states which provider it belongs to without
being expanded.

Days already folded into `usageDaily` carry the old attribution and cannot be
re-attributed; they keep reading as they were written. A daily window that
spans old and new days therefore shows both kinds of rows until the old days
age out of the window.
