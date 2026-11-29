### Redesign

- Redesigned the shared provider-detail page used by every provider, including Infinall, without changing the Axon design tokens or any route.
- Added an at-a-glance hero with connection/model/usable/flagged counters and a labelled enable/disable control, plus a sticky in-page section nav with smooth scrolling.
- Consolidated secondary model actions into overflow menus, made the model toolbar sticky on desktop, and switched the model list to a responsive grid with always-visible row actions and bounded paging instead of one DOM node per model.
- Collapsed the new/suggested/disabled model panels and shared the capability chips between the registered and compatible-node branches.
