# ADR 0028: Consumer groups wait for their topics before joining

## Status

Accepted (2026-11-28). Closes the known limit [ADR 0011](./0011-postgres-and-kafka-are-the-only-runtime.md)
recorded in its Consequences: "A consumer that starts while its topic does not
exist yet ... does not pick the topic up once it appears ... Failing readiness
or the worker on a missing consumed topic is a follow-up." That body is
immutable, so the closure is recorded here and in the
[index](./index.md)'s status notes.

## Context

ADR 0011's consequence was verified again for this decision, on
kafka-go v0.4.51 and `confluentinc/confluent-local:7.6.1`
(`auto.create.topics.enable=false`, the group coordinator bootstrapped first
so the join succeeds while the topic is missing):

- `kafkago.NewReader` starts the consumer group join at **construction**
  time, not at the first fetch.
- kafka-go's group leader tolerates a missing topic ("it's not a failure if
  the topic doesn't exist yet. it results in no assignments for the topic")
  and returns a generation with **empty assignments**.
- `WatchPartitionChanges` is off by default (and on this repo's readers), so
  nothing ever triggers the rebalance when the topic later comes into being:
  the heartbeat keeps the empty generation alive and the reader stays silent
  until the process restarts.

The red-first test (`TestProductConsumerPicksUpTopicCreatedAfterStart`,
`internal/adapters/inbound/kafka/topic_wait_integration_test.go`) reproduces
exactly that on unmodified `develop`: the consumer starts before its topic
exists, the topic is created and one valid `ProductRegistered` published 3 s
later, and the consumer never picks it up —
`the consumer picked the topic up after it appeared: not reached within 60s`.

Two near-misses hide the defect on other setups and are worth naming, because
both were observed while writing that test:

- On a broker with `auto.create.topics.enable=true` the consumer's own
  offset/metadata round trips create the topic, so the missing-topic window
  never really exists there.
- On a fresh cluster the FIRST group join fails for several seconds with
  `[15] Group Coordinator Not Available` while the internal offsets topic
  bootstraps; a topic appearing within that window beats the first successful
  join and the defect is masked.

## Decision

1. Every consumer in `internal/adapters/inbound/kafka` — the six local-copy
   consumers of `cmd/api` (product, dock-door, packaging, dock-appointment,
   visit-arrival, carton-stow) and the analytics consumer of
   `cmd/inbound-projector` — waits before its group joins: a `topicWait`
   polls the broker metadata (`kafkago.Client.Metadata` with the explicit
   topic list) until every consumed topic exists with a leader.
2. The reader itself is built **after** the wait (`lazyReader`): the join
   starts inside `kafkago.NewReader`, so a reader constructed before its
   topic exists joins against nothing. The constructors no longer build the
   reader; `Run` does, exactly once. A `Reader` injected on the consumer
   struct (unit-test fakes) is used as-is, so every existing unit test is
   unchanged.
3. Wait semantics: capped exponential backoff (250 ms doubling to 5 s), **no
   upper bound** (a fresh cluster may take arbitrarily long to publish its
   first sibling event), one INFO log per ~10 s naming the missing topics, and
   a cancelled context exits cleanly with the context error (gap 18's rule:
   a clean stop is a success). A probe error — broker down at boot — is
   retried exactly like a missing topic.
4. Topics stay OUT of `/readyz`: ADR 0011's "topics are never required"
   is unchanged. The wait lives in the consumer startup path only, so a
   fresh cluster converges without pod restarts while readiness semantics
   stay as they were.
5. The probe never creates a topic. Each poll uses a FRESH
   `kafkago.Transport` (a shared transport serves metadata from its cached
   cluster layout and would keep answering "does not exist" after the topic
   appeared), whose cache is populated only by the transport's own
   all-topics discovery request — it never names a missing topic and never
   asks for auto-creation, so the wait observes the cluster without creating
   anything. ADR 0011 decision 7 ("The service never creates topics") is
   preserved; the e2e phase asserting the output topics are never created by
   the service still passes.

## Consequences

- A fresh cluster converges on its own: the first sibling event creates the
  consumed topic, the wait ends, the group joins, the local copy builds. The
  quickstart/runbook workaround from ADR 0011 (publish the first events
  before starting the service, or restart it afterwards) is no longer needed.
- A Kafka outage at boot no longer takes the consumers down with dial
  errors: the wait retries (logging at most every ~10 s) and the pod stays
  not-ready until Kafka answers. A broker going away AFTER a successful boot
  is unchanged: the reader's dial error still returns from `Run` and the
  process still exits naming the dead worker (ADR 0011 decision 11).
- `Close()` before `Run` (or during the wait) is a no-op on the reader: the
  worker stop path cancels first, so the wait exits cleanly and there is
  nothing to release.
- Consumers constructed as struct literals with an injected `Reader` skip the
  wait entirely (a zero-value `topicWait` is a no-op).
- The same gap exists on every other kafka-go consumer in the fleet; rolling
  the wait out to the sibling repos is a separate wave, scheduled after this
  reference lands.

## Out of scope

- Any `/readyz` change (rejected: ADR 0011's "topics are never required").
- kafka-go's `WatchPartitionChanges` as the alternative fix: it polls for
  partition changes and triggers rebalances for every partition event, a
  broader behavioural change than waiting once at startup, and it was not
  verified against this defect.
- Topic creation by the service (rejected: ADR 0011 decision 7).
- The other fleet repositories (see above).
