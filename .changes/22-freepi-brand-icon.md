### Fixed

- **free-pi's provider logo is its real mark.** The artwork shipped in #17 was a hand-drawn orange
  disc with a π glyph, not free-pi's logo. Replaced with the mark freepi.ai serves as its own
  `icon.svg` (white rounded square, orange-and-blue π strokes), rendered to the 128×128 RGBA PNG
  `getIconPath` requests — 1.6% RMSE against the site's `apple-icon.png`, i.e. resampling only.

- **Invented provider logos replaced by the providers' own marks.** Six more providers shipped a
  hand-drawn disc with initials instead of a logo — `atmorouter` ("AR"), `daoxe` ("DX"),
  `nan` ("NaN"), `openadapter` ("OD"), `runcrate` ("RC"), plus `kimchi`'s shape-only disc. Each now
  carries the artwork its own site serves (`icon.svg` / `apple-touch-icon.png` / the largest `.ico`
  frame), rendered to the 128×128 RGBA PNG the icon resolver requests; the invented SVG sources are
  gone. `clixad` and `infinall` were already byte-identical to their sites' SVGs and are untouched.
  `hcnsec` could not be resolved — `api.hcnsec.cn`, `hcnsec.cn` and `hcnsec.com` all refuse
  connections, so its initials disc stays until someone supplies the mark.
