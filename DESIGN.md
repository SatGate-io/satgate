# Design addendum: receipt refusal before charge, round 2

Use the reversible hold, not a second billing record. On a priced dispatch whose route opts in to prepared dispatch, sign the hold's `budget_authorized` decision with `cost_credits` and remaining before staging the link. The same bytes are published only after the stage ACK; the hold becomes a debit only after successful publication (or via the existing journal for sign-every-action hold modes). A proof/sign/publication failure releases the hold and the unsent call's spend-window reservation. There is no post-Spend refund dependency in this branch. Non-enrolled direct Spend retains the original compensation on Control evidence failure. No switch, migration, wire-release or recovery change.

| Mode | Pinned base `c345ae09` | Prepared dispatch after round 2 |
|---|---|---|
| Control hold | `budget_authorized`, cost, remaining from the hold | Same facts and signed parent; sign → stage exact frame → ACK → publish/keep → commit. |
| Billable Observe hold | `budget_authorized`, cost, remaining from the hold; durable pending settlement when configured | Same; an independent proof or link-stage failure prevents send on the enrolled route. |
| Direct Spend, sign-every-action off | Spend, then `budget_authorized` with cost and remaining | Hold with an attempt-specific ID, sign the same facts, ACK, publish, then commit; keep the enterprise adapter's session-scoped Spend identity for dedupe. |
| Explicitly read-only Observe | The adapter's non-debit Spend result supplies its existing budget facts | Same non-debit result, signed and staged before publish/release; this exemption requires the adapter's explicit guarantee of no Spend side effects. |
| Unpriced / no budget | Policy allow with every-action on; no legacy priced receipt with it off | Policy allow signed with budget not evaluated, then staged and published with every-action on; the switch-off no-receipt path is unchanged. |

Public: `pkg/mcpserver/proxy.go:1148–1190` chooses the hold and keeps a separate legacy identity; `:1364–1398` signs, stages, publishes or releases; `:1424–1464` keeps/commits. The non-enrolled Control compensation remains at `:1417–1422`. `pkg/mcpserver/prepared_dispatch.go:86–94` conveys the old Spend key solely to the hold adapter.

Enterprise: `gateway/internal/mcpgateway/redis_budget_hold.go:72–106` derives the same canonical Spend identity as before while keeping a unique hold. `gateway/internal/cloud/budget/hold.go:239–250` rejects an already committed identity or a matching open reservation atomically; a released or expired attempt cannot poison a new hold or publish a reused parent. `gateway/internal/evidence/receipt.go:785–795,868–892,908–915` signs existing billing fields, with no reader/schema change. `gateway/internal/mcpgateway/receipt_link_admission.go:15–17,37–39` confines the revised wording to confirmed pre-send stage refusal (owner ok copy pending).

The timing boundary, dormant lost-ACK candidate and independent-proof failure behavior from round 1 still apply. A separate Redis outage can delay hold release until expiry; proof failure is not presented as safe to retry. A later transport or commit ambiguity is not a confirmed refusal. The signed balance is the budget store's admission result, not a read of the account after concurrent unrelated activity.
