### Fixed
- **The narration detector no longer misses a promise whose verb it did not
  know.** An agent session on the Lebrel native lane ran one tool call and
  then answered "I'll start by mapping the repository structure and the core
  paths before reading code" — and stopped there, with no analysis and no
  further tool call. The sentence itself was already caught by the detector,
  but the shapes AROUND it were not: "I'll start by understanding the
  codebase", "Before reading code, I need the entry point", and "Time to
  read the config" all announced a step and were read as answers, so the
  session died mid-task.

  The detector decided by asking "is this verb an action?", and the list of
  actions was the wrong shape: the ways a model can promise to act are open
  — read, search, understand, assess, identify, triage, correlate — so the
  list was always one verb short, and the verb it was short of was the one
  that ended the session. It now asks the general question instead — "does
  this reply announce a step that has not happened yet?" — which is decided
  by markers (a promise frame, "start by", a temporal clause, "I need to")
  rather than by an open-ended verb list.

  The two guards that keep the general rule from firing on a finished answer
  are unchanged in substance and explicit now: the reply must not have
  delivered a finding, whatever else it opens with, and the announced step
  must not be a report ("I'll explain how the router picks an account"),
  because talking is the work the client asked for. The one list that
  remains is the list of REPORTING verbs, which is closed — a model can
  invent new ways to act, but the ways to merely talk about what it found
  are the same handful every time.

  The false-positive risk is the expensive one, so it is pinned from both
  sides: the delivered answers of every existing shape stay unretried, and
  the new shapes are pinned as answers too ("Before reading the config, the
  port is 3177" delivered, "the integration suite needs PostgreSQL" is a
  finding, and a first-person "I need the entry point" is an intention, not
  a finding). The retry is still ONE per turn and the allowance bounds are
  unchanged.
