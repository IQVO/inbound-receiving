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

| Test | Package | Property |
|---|---|---|
| `TestReceiptReceivingProp` | `internal/domain/receipt` | model-based ReceiveLine/Close: closed is terminal, refused receives change nothing, version +1 per accepted change, discrepancies are exactly Short/Over/Damaged per line |
| `TestCursorRoundTripProp`, `TestPagesConcatenateToTheFullListProp`, `TestLimitProp` | `internal/adapters/inbound/http/page` | cursor round trip; pages concatenate to the full list; `limit` accepted on 1..500 |
| `TestIdempotencyKeyShapeProp` | `internal/adapters/inbound/http` | 1..128 printable ASCII valid; too long or control/non-ASCII invalid |

## Not covered, and why

- The other consumers (carton stow, dock door, packaging, product, visit arrival, analytics): same contract as the dock appointment consumer, next pass.
- Carton acceptance and ASN aggregates: no property yet (example and BDD tests only).

## Findings

- `decodeJSON`, `decodeOptionalJSON` and the A2A `decodeStrict` accepted a body with a stray closing bracket (`{}}`): `dec.More()` is false before `}`/`]`. Fixed (second token must be EOF); the seeds `{}}` and `{}]` are in the fuzz targets.

- cloudevents.Decode tolerates member order and numbers beyond float64 inside `data` (harness-template decision 0003): the SDK failed the envelope, dropped the members after `data` or cut `data` short, so a valid event was rejected as not-a-CloudEvent. `cloudevents_order_test.go` pins it.
