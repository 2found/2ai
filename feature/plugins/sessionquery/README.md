# sessionquery

**Extension.** Ejectable: the loop never names it. Without it, compaction is
lossy in practice: once the loop summarizes an older span, the detail is gone
from the model's context even though the run's native checkpoint still holds
it intact.

This is the read path that makes compaction safe. With it, the context can
shrink freely, because anything dropped is one query away.

## Model Experience

### The model searches its own history

#### What the model sees

One tool, `session_query`, taking a free-text query and returning ranked
matches from this conversation: the restored checkpoint plus every message the
run has added, **including spans compaction has already summarized away**.

##### Verbatim text for this field

```
3 matches (searched 412 entries):

[seq 118, turn 9, tool] score 2.0
run_sql returned 1,284 rows; top account by spend was acct_9931 at $41,208.55…

[seq 61, turn 4, assistant] score 1.0
…
```

An empty query returns the most recent entries, which is how a model browses
rather than searches.

#### Token effect

**Capped.** `Limit` matches (default 10, hard cap 50) × `ExcerptBytes` per
excerpt (default 600). A query cannot return more than roughly 30 KB regardless
of how long the conversation is.

#### KV cache effect

**Append-only.** The result enters as an ordinary tool result.

### The host did not opt in

#### What the model sees

Nothing. Without `Plugin.Native` the plugin **declines the run**, so the tool
is never advertised.

That is deliberate: a tool that can only ever answer "nothing" is worse than no
tool, because the model will call it, wait, and learn nothing.

#### Token effect

**Zero-direct.**

#### KV cache effect

**Independent.**

## Impact on the agent

- Adds one tool that bypasses the permission gate. It is `SelfGated`: it reads
  only the run's own messages, text this agent already produced and was
  already shown, so no model-supplied value can widen the scope.
- Changes the economics of compaction. An agent with this plugin can be given a
  much more aggressive `KeepRecentTokens` without losing the ability to answer
  questions about its own earlier work.
- The index is built in memory from the messages the run observes and **scans
  one conversation**. That is a bounded, already-scoped set, which is the only
  reason a scan is acceptable here.

## Known limitations and deferred work

- **No cross-conversation search.** A host that wants one indexes it itself and
  exposes its own tool; the repo's standing search rule applies (typo/accent
  tolerant and index-backed, never a bare `ILIKE '%q%'` or a full scan).
- **Scoring is token-count then recency.** There is no phrase matching, no field
  weighting, and no relevance feedback. A query whose terms are common in the
  conversation returns near-arbitrary ordering.
- **No pagination.** Past `MaxLimit` there is no cursor; the model must
  re-query with narrower terms.
