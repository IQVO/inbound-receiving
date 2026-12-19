# Property-based and fuzz tests

> Fleet rule: `.claude/rules/fleet/property-and-fuzz-testing.md`. Run: `make prop` (rapid, 1000 checks), `make fuzz-smoke` (every `Fuzz*`, 10s each).

## Fuzz targets (Go native fuzzing)

| Target | Package | Input | Contract |
|---|---|---|---|
| `FuzzParseScan` | `internal/domain/shared/gs1` | raw scanner string | never panics |
| `FuzzDecodeStrictAcceptsOnlyOneJSONValue` | `internal/adapters/inbound/a2a` | skill request bytes | accepted only if one JSON value (or empty) |
| `FuzzDecodeJSONAcceptsOnlyOneJSONValue` | `internal/adapters/inbound/http` | request body | accepted only if exactly one JSON value |
| `FuzzDecodeOptionalJSONAcceptsOnlyOneJSONValue` | `internal/adapters/inbound/http` | optional request body | same, or empty |
| `FuzzContainsNULAgreesWithJSONStrings` | `internal/adapters/inbound/http` | any bytes / JSON string | no panic; agrees with the string's own NUL |
| `FuzzDockAppointmentConsumerEventData` | `internal/adapters/inbound/kafka` | valid CloudEvent, any data, any known type | returns nil, never panics |
| `FuzzDockAppointmentConsumerRawMessage` | `internal/adapters/inbound/kafka` | any bytes on the topic | returns nil, never panics |

## Properties (pgregory.net/rapid)

Every rapid test name contains `Prop`, so `make prop` and the CI `prop-fuzz` job run them at 1000 checks
(audited: no rapid test without `Prop` in its name).

| Test | Package | Property |
|---|---|---|
| `TestReceiptModelProp`, `TestReceiptModelPropCoverage` | `internal/domain/receipt` | model-based Receipt, see below |
| `TestAsnModelProp`, `TestAsnModelPropCoverage` | `internal/domain/asn` | model-based Asn, see below |
| `TestReceivingPolicyModelProp`, `TestReceivingPolicyModelPropCoverage` | `internal/domain/policy` | model-based ReceivingPolicy, see below |
| `TestAppointmentRehydratePostconditionsProp` | `internal/domain/appointment` | postconditions: a valid copy comes back exactly as given (window in UTC, ASN list in order, returned as a copy); `Covers` equals a linear search; duplicate ASNs refused |
| `TestWindowShiftInvariantProp` | `internal/domain/appointment` | metamorphic: valid iff end after start; shifting both ends or changing their zone keeps the verdict and the length |
| `TestDoorCodeOracleProp` | `internal/domain/appointment` | reference oracle: 1..64 runes without `/`, space or control; lengths drawn on the bounds |
| `TestAppointmentRehydrateRefusalsProp` | `internal/domain/appointment` | bad state, negative version, bad carrier, no ASN: each refused with its own error, nothing built; carrier at the 100-rune bound accepted |
| `TestOwnerRefOracleProp`, `TestSKUOracleProp` | `internal/domain/shared` | reference oracles of the owner-reference and SKU rules (length drawn on 0, 1, max, max+1; one bad rune in a third of the draws); accepted text round-trips |
| `TestQuantityAndReasonBoundsProp` | `internal/domain/shared` | quantity valid exactly on 1..MaxQuantity; reason exactly at most 200 runes and no control character |
| `TestPackLevelRoundTripProp` | `internal/domain/shared` | exactly the four levels parse; `String` round-trips |
| `TestReceivingRouterModelProp`, `TestReceivingRouterModelPropCoverage` | `internal/adapters/inbound/http` | application-layer model over the real router, see below |
| `TestCursorRoundTripProp`, `TestPagesConcatenateToTheFullListProp`, `TestLimitProp` | `internal/adapters/inbound/http/page` | cursor round trip; pages concatenate to the full list; `limit` accepted on 1..500 |
| `TestIdempotencyKeyShapeProp` | `internal/adapters/inbound/http` | 1..128 printable ASCII valid; too long or control/non-ASCII invalid |

## Model-based coverage

Classes of the fleet standard (section 1): A stateful aggregate (model-based test), B pure policy/value object
(stateless properties), C projection (replay), D untrusted-input decoder (fuzz), E nothing to test.

| Package | Class | Why | Test |
|---|---|---|---|
| `internal/domain/receipt` | A | the Receipt aggregate: ReceiveLine, HoldLine, AcceptCarton (with audit counts and handling limits), ReceiveCases, AssignSscc, ReceiveFlatCarton, RejectUnknownGtin, RejectLabel, RejectDestination, Close, CloseUnderPolicy; reads IssueAdvice, AdviceOverdue, CompleteStow/StowCompleted | `TestReceiptModelProp` (new; replaces wave 1's `TestReceiptReceivingProp`, which covered ReceiveLine/Close only, had no event postconditions, no Restore check and no coverage assertion) |
| `internal/domain/receipt` pure helpers (`EarliestDate`, `ClassifyLabelError`, `SafeScanned`, `ParseSiteGLNs`, `CompanyPrefix`, vocabulary) | B | pure functions inside the class-A package | example tests; the package is at 100 % mutation efficacy (MUTATION.md) |
| `internal/domain/asn` | A | the Asn aggregate: Cancel, BeginReceiving, Complete; LateForArrival is a read | `TestAsnModelProp` (new) |
| `internal/domain/policy` | A | the ReceivingPolicy declaration chain: Declare creates (loaded version 0) or replaces (loaded version n gives n+1) one (owner, supplier) key | `TestReceivingPolicyModelProp` (new) |
| `internal/domain/appointment` | B | a read-only local copy of dock-scheduling's appointment: no command, rebuilt whole by Rehydrate on every applied event (ADR 0019) | the four appointment properties (new) |
| `internal/domain/shared` | B | value objects (SKU, OwnerRef, PackLevel, quantity, reason) | the four shared properties (new) |
| `internal/domain/shared/gs1` | D | the scanner-string parser; byte-identical to the harness template, never edited here | `FuzzParseScan` (wave 1) |
| `internal/application/usecases` (service) | application | the use cases behind the REST routes; the Idempotency-Key guard lives in the HTTP adapter, so the model drives the real router | `TestReceivingRouterModelProp` (new) |

### What each model test checks

- **Receipt** (`receipt_model_prop_test.go`, `..._lines_prop_test.go`, `..._cartons_prop_test.go`): the model is
  per line expected/good/damaged/held, the carton ledger (manifest cartons of a carton ASN, cases, assigned and
  flat cartons), the raised findings, version, state and clock. Every command runs in every state, with
  illegal forms (closed receipt, unknown line, quantity 0/-1/MaxQuantity overflow, bad condition, bad hold
  reason, hold beyond the Good units, 0 or 1001 cases, LPN count mismatch, an assigned SSCC on the case route,
  a reused SSCC, counted contents on a non-mixed carton, a negative or repeated count, an unknown counted SKU)
  asserting `errors.Is` and an unchanged receipt. Each return value (ScanResult with carton views and
  findings, the `ToleranceError` fields, the advice and overdue facts, the stow completion) and every event is
  compared with `reflect.DeepEqual` against events the model builds; instants are passed in a non-UTC zone and
  must come back in UTC. The invariant compares every getter and `Rehydrate(Persisted())` with the model.
  Close under a policy draws bands whose boundaries are exact ratios of the small expected quantities, so the
  `<=` tolerance and `>=` hard stop boundaries are hit. Closing is gated (1 in 4 draws) so runs stay open long
  enough to reach the deep states; the coverage twin pools five 100-check runs and requires 48 outcomes and 8
  states (verified with `-count=200`, 0 misses).
- **Asn**: state, version and the registration facts as literals from the draft (flat, with cartons and dims,
  or a legacy row without `registered_at`); Cancel/BeginReceiving/Complete in every state (BeginReceiving on
  Receiving is a no-op without a version bump); LateForArrival at the exact instant, a millisecond either side
  and a legacy row; invariant: getters, snapshot, `Receivable`, terminal states stay terminal,
  `RehydrateDraft(Persisted())`.
- **ReceivingPolicy**: a map from key to band, version and declaration time; declarations draw valid and
  invalid suppliers, owners, loaded versions (current, -1, current+2) and bands (unset, equal ends, inverted,
  above 1, negative, NaN, +Inf); the event, getters, lookup key and `Rehydrate(Persisted())` match the model;
  a stored policy without a declaration time or at version 0 is refused.
- **Application (router)**: two flat ASNs, their receipts, the ACME policy, the outbox and the Idempotency-Key
  table, over the real router, the memory repositories, the memory idempotency store, the advice and policy
  stores, one rolling-back unit of work and the real CloudEvents encoder. Each fresh command's status and
  problem slug, the ASN/receipt state, tallies and ETag version, and the CloudEvents appended to the outbox
  (decoded with `cloudevents.Decode`; type, subject, count) match the model; the minted receipt id must be
  fresh and is the ReceiptOpened subject. `retry` re-sends the previous request with its key: a 2xx or FINAL
  problem replays byte-identically with `Idempotency-Replayed: true` and publishes nothing, a RETRYABLE
  problem is not stored and runs again; `reuse` gives 409 idempotency-key-reused; no key gives 400. The
  coverage twin pools three runs and requires 23 outcomes (200 reps, 0 misses).

All three domain models use `t.Repeat` with a harness struct (one method per action, `""` = invariant); no
explicit step loop was needed.

## Not covered, and why

- The other consumers (carton stow, dock door, packaging, product, visit arrival, analytics): same contract as the dock appointment consumer, next pass.
- HoldReceiptLine, ReceiveScan and AssignSscc are exercised by the Receipt model at the domain level; the router
  model drives the REST commands open / receive line / close / cancel / declare policy (the scan routes need the
  PackagingView seeded per GTIN; their use cases keep their example tests).

## Findings

- `decodeJSON`, `decodeOptionalJSON` and the A2A `decodeStrict` accepted a body with a stray closing bracket (`{}}`): `dec.More()` is false before `}`/`]`. Fixed (second token must be EOF); the seeds `{}}` and `{}]` are in the fuzz targets.
- cloudevents.Decode tolerates member order and numbers beyond float64 inside `data` (harness-template decision 0003): the SDK failed the envelope, dropped the members after `data` or cut `data` short, so a valid event was rejected as not-a-CloudEvent. `cloudevents_order_test.go` pins it.

## Observations (for the owner; behaviour unchanged)

- **O1 accepted-but-unrestorable mixed carton.** AcceptCarton of a MIXED carton whose audit count is 0 for every
  SKU is accepted: the carton becomes Accepted with no contents and the mismatches are raised. `Rehydrate`
  then refuses the stored receipt (`ErrInvalidCarton`: an accepted carton must have contents), so on Postgres
  the next load of that receipt fails. Reproduced by the model's Restore check; the generator keeps one count
  positive (commented in `drawCount`). Open decision: refuse an all-zero count at the scan (a new refusal on
  `POST /receipts/{id}/scans`), or let Rehydrate accept an Accepted carton without contents.
- **O2 UnlabelledCarton on a flat ASN.** `hasManifest()` is "the ledger holds a carton with an SSCC". On a flat ASN
  that becomes true after a flat-carton scan (ADR 0025) or an assigned SSCC (ADR 0024), so every later case-GTIN
  scan or assignment raises UnlabelledCarton, although ReceiveCases documents "against a flat ASN nobody
  promised a label". The model pins today's rule (`ledgerLabelled`, commented). Open decision: keep it, or track
  "the ASN announced a manifest" explicitly (fewer CartonDiscrepancyRaised events: a visible change).
