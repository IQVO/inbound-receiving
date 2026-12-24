# Mutation testing

gremlins v0.6.0 with `.gremlins.yaml` (efficacy 99, mutant-coverage 99, plain numbers: they gate; gremlins fails
when the measured value is `<=` the threshold). Fleet rule: `.claude/rules/fleet/property-and-fuzz-testing.md`
section 4.

## On every PR: `mutation-fast`

The CI job and `make mutation` loop over `MUTATION_FAST_PKGS`, which is every package under `internal/domain`:

| Package | Class (PBT.md) | In the PR loop |
|---|---|---|
| `./internal/domain/receipt` | A | yes |
| `./internal/domain/asn` | A | yes |
| `./internal/domain/policy` | A | yes (added by this change: it was missing from the loop) |
| `./internal/domain/appointment` | B | yes |
| `./internal/domain/shared` | B | yes |

The loop runs under `ulimit -v 4000000` (also the weekly `mutation` job and the drift coverage-quality step), so a
runaway mutant that allocates without bound is KILLED instead of exhausting the runner; each `gremlins unleash`
ends with `|| exit 1`; the job timeout is 30 minutes (was 15: the model-based tests make every receipt mutant run
about a second of rapid checks). The weekly `mutation` job keeps the full `./internal/domain` run.

## Measurements (local, `go clean -testcache`, private GOCACHE, gremlins v0.6.0, macOS under heavy load)

| Package | Before (origin/develop 665d777) | After (this change) |
|---|---|---|
| receipt | 356 killed, 0 lived, 0 not covered: 100.00 % efficacy, 100.00 % mutator coverage | 356 killed, 0 lived, 0 not covered: 100.00 % / 100.00 % |
| asn | 105 killed: 100.00 % / 100.00 % | 105 killed: 100.00 % / 100.00 % |
| policy | 25 killed: 100.00 % / 100.00 % | 25 killed: 100.00 % / 100.00 % |
| appointment | 23 killed: 100.00 % / 100.00 % | 23 killed: 100.00 % / 100.00 % |
| shared | 235 killed: 100.00 % / 100.00 % | 235 killed: 100.00 % / 100.00 % |

Every package already met the 99/99 gate, so no threshold changed and no package is left out of the loop. No
equivalent mutant is recorded. Run time locally for receipt went from 6.5 to about 28 minutes under a load
average above 100 (the package's tests now take about 1.1 s of CPU, mostly the model test and its coverage twin);
on the CI runner the loop measured about 5.5 minutes before this change.

## Hand mutations of the new properties (fleet rule: a property must be able to fail)

Applied with `go test -overlay` (the worktree is never edited), each killed and shrunk, then dropped:

- receipt: hold guard `>` to `>=`; tolerance `variance <= tolerance` to `<` (killed at the 1000 checks of
  `make prop`); case-count bound; audit `got > 0` to `>= 0`; flat carton not stamping `lastReceivedAt`;
  MissingCarton raised only for cartons on a pallet; stow `at.After(last)` replaced (killed at 1000 checks);
  Rehydrate dropping `LastReceivedAt`.
- asn: Cancel's Receiving guard; BeginReceiving bumping the version when already Receiving; LateForArrival
  `!After` to `Before` (equal instants).
- policy: `tolerance < stop` to `<=`; loaded version `< 0` to `< -1`.
- appointment: window `!end.After(start)` to `end.Before(start)`; door-code rule without the whitespace check;
  door-code length bound +1.
- shared: owner-reference length bound +1; SKU length bound +1; quantity lower bound 1 to 0.
- application (router model): `receipt-closed` replay class FINAL to RETRYABLE; close not completing the ASN.
  Two candidates were equivalent at this level and are not counted: skipping `requireNoOpenReceipt` (the memory
  receipt repository refuses a second open receipt itself) and re-saving an ASN already Receiving (same state, no
  event).
