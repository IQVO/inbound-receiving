# ADR 0031: Goods dates are captured and checked at receiving

## Status

Accepted (2027-01-02). Builds on [ADR 0003](./0003-local-copies-and-handover.md).

## Context

A product that expires must be received with its date. `ReceiptLineReceived` is
the only quantity authority and carried no date. product-master owns the
shelf-life rule of a product and publishes it as `ProductShelfLifeDeclared`
(full state, versioned). This context calls no sibling (ADR 0003).

## Decision

1. The rule is kept as a local copy, `product_shelf_life`, fed by the consumer
   group that already feeds the packaging view, and applied only when newer.
2. Only a date-controlled product (`EXPIRY` or `BEST_BEFORE`) is checked and
   publishes dates. A product with no rule, or `NONE`, behaves as before: its
   events are unchanged, even when its label carries a date.
3. `ReceiptLineReceived` and `ReceiptLineHeld` gain the optional `lot`,
   `expiry`, `best_before` and `production_date`, as read at the dock, with a
   `-00` day resolved to the end of the month. No derived date is published.
4. The date goods expire on is the basis date, else the production date plus
   the total shelf life. "Today" is the calendar date in
   `RECEIVING_SITE_TIMEZONE` (default UTC).
5. Good units are refused when the date is missing (`ExpiryMissing`), in the
   past (`Expired`; a past `expiry` counts whatever the basis) or closer than
   `minDaysAtReceipt` (`ShortShelfLife`). The date itself is still usable.
6. `shelfLifeOverrideReason` (`supplier-agreed`, `quality-approved`,
   `urgent-demand`) accepts short-dated goods only and is published as
   `shelf_life_override_reason`. It is separate from the quantity tolerance
   reason of ADR 0026, so confirming a count never waives a date.
7. A scan refused for a date is a carton finding (HTTP 200, nothing booked).
   A line count (`POST /receipts/{receiptId}/lines`) and an SSCC assignment are
   commands and answer 422 `expiry-missing`, `goods-expired` or
   `short-shelf-life`.
8. Damaged units are not checked: they never become usable stock. Their dates
   are recorded.
9. A hold carries dates only when every Good unit of the line shares them. A
   hold is never refused for a date.

## Consequences

- A rule declared before this service could read the type was consumed and
  skipped; the product's rule has to change to be published again.
- A receiver can count expired goods in as Damaged; they are held, not sold.
- A hold on a line with several lots names none, so the consumer cannot tell
  which lot is held.
- inventory-storage has to book the new fields into staged stock.

## Alternatives considered

- Accept short or expired goods and put them on hold: rejected, goods that
  should go back on the truck would enter the building.
- Publish dates for every product: rejected, products with no rule must not
  change behaviour.
- One site timezone published by facility-layout: none exists yet.
