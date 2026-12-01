### Changed

- **The provider detail page leads with what the operator came to do.** The header is now one card:
  a 3px rail in the provider's own colour, the identity line (icon, name, `providerId`, website), a
  single presence verdict (`Serving` / `Paused` / `No connections`) with the account-health strip
  beside it, and the page's primary action — **Add connection** (or **Add API Key** on a compatible
  node) — at the top instead of buried in the Connections section. The four stats sit in a band with
  the glyph that names each one, `2×2` on a phone and four across on desktop, values in tabular
  figures.

  Measured on the built page at 1440×900 and 390×844: no horizontal overflow, title never clipped,
  stat tiles equal width and aligned (four at one y on desktop, two rows of two on mobile), primary
  button 32px tall. The old header had no primary action at all — adding an account meant scrolling
  to the second section first.
