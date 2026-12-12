### fix(lebrel): baca id model dari kolom yang memang memuatnya

The upstream catalogue names a model in more than one field, and the fields
do not always agree. The live payload carries a release id next to the
model id the free endpoint is served under:

```json
{"id":"release-lebrel/deepseek-v4.1-flash-uncensored",
 "modelId":"lebrel/deepseek-v4.1-flash-uncensored",
 "selectable":true,"availability":"online"}
```

`walkCatalogue` read `id` first and only fell back to `modelId` when `id`
was empty, so the deepseek entry was skipped entirely: its `id` starts with
`release-`, not `lebrel/`, and `modelId` was never consulted. The one model
that actually serves on the free tier was invisible to the native-catalogue
discovery, and the dashboard reported zero selectable models.

The reader now inspects both fields and takes the field value that names a
lebrel model. Membership is decided on the prefix alone: an id that merely
CONTAINS `lebrel/` (`release-lebrel/...`) is a release artifact, not a model
id, and is never recorded as one. The recursive walk and the `selectable`
semantics are unchanged, so an unselectable model is still excluded from
`SelectableCatalogue`.
