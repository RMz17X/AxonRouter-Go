### Added

- **free-pi's allowance seats are marked FREE in the dashboard.** The catalog never said which of its
  21 seats the daily allowance covers — `particle` and `deepseek-v4-pro` look alike — so an operator
  picked a credit-only seat and met `model_requires_credits`. The catalogue now splits into
  `FreePiFreeModels` (9, allowance-covered) and `FreePiPremiumModels` (12, credit-only), and
  `isModelFree` consults that table for this provider instead of the generic `:free`-suffix and
  zero-price heuristics, which cannot see an access tier. The detail page's existing FREE pill renders
  the rest; unknown ids answer "not free", so the dashboard never promises something the account may
  be charged for.
