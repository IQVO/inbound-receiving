# ADR 0029: Receiving holds are published as `ReceiptLineHeld`

## Status

Accepted (2026-12-12). Supersedes the **"Good only. ... Quarantine is a later
ADR."** bullet of [ADR 0003](./0003-local-copies-and-handover.md)'s handover
decision. Extends [ADR 0004](./0004-cloudevents-envelope-and-type-catalogue.md)
(one new type) and [ADR 0023](./0023-receiving-advice-at-close-with-standard-discrepancy-vocabulary.md)
(the Hold command now carries a reason and raises an event). ADR 0003's body is
immutable, so the supersession is recorded here and in the [index](./index.md).

## Context

- ADR 0003 hands Good units to inventory-storage with `ReceiptLineReceived` as
  soon as they are received and says Damaged units are not booked, with
  "Quarantine is a later ADR".
- inventory-storage has since taken that step on its side: its ADR 0052 books
  the `Damaged` lines of `ReceiptLineReceived` as **held stock** (reason
  `DAMAGED`) and defines the hold reasons `DAMAGED`, `QC_PENDING`, `SUSPECT`
  and `OTHER`. So "Damaged is not booked" is no longer true downstream.
- ADR 0023 added the explicit Hold command (`HoldReceiptLine`): the receiver
  declares Good units of a line held. Before this ADR it raised **no event**;
  the hold only appeared as `held_qty` on `ReceivingAdviceIssued` at close.
  The held Good units had already been handed over and stayed usable stock in
  inventory-storage, so a unit held at the dock could be stowed, reserved and
  picked.
- Deriving the hold downstream from the advice's `held_qty` would arrive only
  at close, as a per-line total, without a reason.

## Decision

1. **The Hold command takes a reason.** `Receipt.HoldLine(lineNo, qty, reason,
   at)` accepts `QC_PENDING` or `SUSPECT` (the receiving-side subset of
   inventory-storage's hold reasons). Any other reason is refused with
   `ErrInvalidHoldReason` and changes nothing. The other rules of ADR 0023 stay:
   the receipt is Open, the line is on the ASN, and the total held never
   exceeds the Good units received.
2. **Each hold raises `ReceiptLineHeld`** through the transactional outbox, in
   the same unit of work as the receipt save:
   `com.warehouse.wms.inbound-receiving.receipt.ReceiptLineHeld`, dataschema
   `urn:warehouse:inbound-receiving:events:ReceiptLineHeld:v1`, subject = the
   receipt id, key = the ASN number (the partition of the line's
   `ReceiptLineReceived`, so the hold follows the handover it retracts), plus
   the analytics copy every receipt event has.
   `data` = `{receipt_id, asn_number, line_no, sku, quantity, reason,
   owner_ref?, held_at}`. `quantity` is the Good units of THIS hold: each hold
   is its own fact, and the advice's `held_qty` stays their sum.
3. **The handover rule becomes:** Good units are handed over by
   `ReceiptLineReceived`; Good units later declared held are announced by
   `ReceiptLineHeld`, which is the only signal a consumer books a receiving
   hold from (never `ReceivingAdviceIssued.held_qty`). `Damaged` units are
   recorded and counted on the receipt as before; how a consumer books them is
   that consumer's decision (inventory-storage: held stock, its ADR 0052).
4. **No consumer yet.** The message carries `x-no-consumer-reason` on the
   AsyncAPI contract until inventory-storage declares the consumer; its
   follow-up removes the reason here.

## Consequences

- Additive v1: a new type on the existing topic; consumers that ignore unknown
  types are unaffected. No payload of an existing type changes.
- A hold is not undone by this context (there is no release command); release
  and disposition stay inventory-storage's (its ADR 0052).
- If units were already stowed or reserved when the hold arrives, resolving the
  rest is the consumer's concern; this context sends the fact only.
- The command is not naturally idempotent (ADR 0023): a retry with the expected
  version is refused, but a retry without it holds again and raises a second
  `ReceiptLineHeld`, which a consumer books as more held units. Any future REST
  or MCP route for `HoldReceiptLine` must therefore require `If-Match` (the
  expected version) or an `Idempotency-Key`.
