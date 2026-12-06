### Provider roster: filter accounts by status

`GET /api/connections` accepts `status=active|inactive` next to `search`, and
Provider Detail shows a status dropdown beside the search box.

The filter is a whole-table SQL predicate (`active` = `isActive = 1`), not a
pass over the loaded page slice — a provider's disabled accounts sit hundreds
of pages down, and the pager's `X-Total-Count` is now the filtered count, so it
no longer promises pages that hold nothing. It composes with the identity
search in the same `WHERE`, and unknown values normalize to "no filter" so a
stale bookmark cannot silently empty the list.
