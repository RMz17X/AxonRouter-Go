### Fixed

- **free-pi connections are named like accounts, not like handles.** The row was labelled with
  the freepi.ai handle read from `/me`, which showed up in the dashboard as an email address or a
  random username. Connections are now labelled `free-pi`, `free-pi 2`, `free-pi 3`, … in the
  order they are connected; a removed number is reused and a re-login keeps the number it already
  holds (the row being written is excluded from the scan). The handle still anchors the identity,
  so re-login keeps updating the same row.
