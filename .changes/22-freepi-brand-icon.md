### Fixed

- **free-pi's provider logo is its real mark.** The artwork shipped in #17 was a hand-drawn orange
  disc with a π glyph, not free-pi's logo. Replaced with the mark freepi.ai serves as its own
  `icon.svg` (white rounded square, orange-and-blue π strokes), rendered to the 128×128 RGBA PNG
  `getIconPath` requests — 1.6% RMSE against the site's `apple-icon.png`, i.e. resampling only.
