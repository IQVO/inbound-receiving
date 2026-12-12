Feature: A receiving hold retracts the held Good units from the handover (ADR 0029)
  The Good units of a line are handed to inventory-storage as soon as they are
  received (ReceiptLineReceived). When receiving then declares some of them
  held, for a pending quality check or because they are suspect, the hold is
  published as ReceiptLineHeld through the outbox, in the same unit of work as
  the receipt, so the units do not stay usable stock downstream.
  The scenario clock starts at 2026-10-09T07:00:00Z; ASN-1 has line 1 for
  40 units of SKU-1 and line 2 for 5 units of SKU-2.

  Background:
    Given the ASN "ASN-1" is registered
    And a walk-in receipt is open for the ASN "ASN-1"

  Scenario: A hold pending a quality check is published as ReceiptLineHeld
    Given 40 units of line 1 were received as "Good"
    When the operator holds 5 units of line 1 for "QC_PENDING"
    Then the outbox holds 1 ReceiptLineHeld event
    And the ReceiptLineHeld says line 1 of "SKU-1", 5 units held for "QC_PENDING" at "2026-10-09T07:00:00Z"
    And the outbox event types are "asn.ASNRegistered, receipt.ReceiptOpened, receipt.ReceiptLineReceived, receipt.ReceiptLineHeld"

  Scenario: Suspect units are held with the reason SUSPECT
    Given 5 units of line 2 were received as "Good"
    When the operator holds 2 units of line 2 for "SUSPECT"
    Then the ReceiptLineHeld says line 2 of "SKU-2", 2 units held for "SUSPECT" at "2026-10-09T07:00:00Z"

  Scenario: Each hold is its own fact and the advice adds them up
    Given 40 units of line 1 were received as "Good"
    When the operator holds 3 units of line 1 for "QC_PENDING"
    And the operator holds 2 units of line 1 for "SUSPECT"
    And the receipt is closed
    Then the outbox holds 2 ReceiptLineHeld events
    And the ReceiptLineHeld says line 1 of "SKU-1", 2 units held for "SUSPECT" at "2026-10-09T07:00:00Z"
    And the advice line 1 received 40, accepted 35, rejected 0 and held 5

  Scenario: A reason outside QC_PENDING and SUSPECT is refused and publishes nothing
    Given 40 units of line 1 were received as "Good"
    When the operator holds 5 units of line 1 for "DAMAGED"
    Then the hold is refused for an invalid reason
    And the outbox holds 0 ReceiptLineHeld events

  Scenario: A hold past the Good units publishes nothing
    Given 3 units of line 1 were received as "Good"
    And 4 units of line 1 were received as "Damaged"
    When the operator holds 4 units of line 1 for "QC_PENDING"
    Then the hold is refused
    And the outbox holds 0 ReceiptLineHeld events
