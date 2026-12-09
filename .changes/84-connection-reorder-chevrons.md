### dashboard

- **An account can be reordered in its provider's pool again.** The roster's
  priority chevrons were removed in #78 because the swap they performed was a
  client-side exchange of two rows on the page being viewed: it did not move
  the account in the provider's pool, and a partial failure between its two
  independent writes left two rows sharing a priority, which a stable sort
  then made permanently un-reorderable through the UI. The server endpoint
  that does this correctly has been there all along
  (`POST /api/connections/{id}/reorder`, one transaction over the provider's
  whole pool), so the chevrons are back and they call it. The position comes
  from the pool rather than from the page, because pagination cuts the pool
  into pages and a page's last row is not the pool's neighbour of the next
  page's first row. They are disabled while a search or a status filter is
  applied, since a filtered list's index is not the pool's index.
