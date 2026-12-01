### Fixed

- `/v1/images/edits` for the MiniMax H3-Image lane now returns an honest 400 instead of forwarding the mavis OAuth credential to MiniMax's platform edits endpoint and surfacing a confusing 401 "login fail". The matrix account API is text-to-image only; reference-image editing needs a MiniMax platform API key.
