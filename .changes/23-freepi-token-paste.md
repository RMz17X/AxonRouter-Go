

### Documented

- **free-pi has two login types, both permanent.** `docs/FREE_PI_PROVIDER_SPEC.md` records them —
  OAuth sign-in (`authType: "oauth"`: browser connect for Google/email/GitHub, GitHub device code as
  the fallback) and a pasted session token (`authType: "apikey"`, via
  `POST /api/providers/free-pi/token`) — together with the wire facts, the shared naming rule and the
  per-model error policy. The provider's dashboard notice now says both doors exist instead of
  describing only the token.
