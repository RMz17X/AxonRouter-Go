### TokenSaver request compression

- Avoid rewriting unchanged request bodies, preserve large JSON integers, and process message compression and auto-clarity bypass from one parsed request.
- Bound repeated tool-result compression caching and cap oversized output with head/tail context, including oversized errors.
- Reduce content-filter scans to an 8 KiB prefix while keeping command matching authoritative.
