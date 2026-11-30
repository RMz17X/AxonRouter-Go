### Fixed

- **Provider artwork that never rendered.** `getIconPath` builds a `.png` URL, but seven
  providers — `free-pi`, `atmorouter`, `codewhale`, `hcnsec`, `infinall`, `runcrate`, `smelt` —
  shipped only an SVG, so every surface drew the initials badge instead of the logo while the
  artwork assertion in `web/src/lib/providers.test.ts` happily accepted the SVG. 128×128 RGBA
  PNGs now ship for all seven (the SVG stays as the editable source), and the assertion requires
  the `.png` the runtime actually requests, so an SVG-only provider fails the test instead of
  disappearing silently.
