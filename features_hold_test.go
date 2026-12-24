package main_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cucumber/godog"

	"github.com/claudioed/inbound-receiving/internal/application/usecases"
	"github.com/claudioed/inbound-receiving/internal/domain/receipt"
)

// Step definitions of features/receiving_hold.feature (ADR 0029).

const lineHeldType = eventTypePrefix + "receipt.ReceiptLineHeld"

type lineHeldPayload struct {
	ReceiptID string `json:"receipt_id"`
	AsnNumber string `json:"asn_number"`
	LineNo    int    `json:"line_no"`
	SKU       string `json:"sku"`
	Quantity  int64  `json:"quantity"`
	Reason    string `json:"reason"`
	HeldAt    string `json:"held_at"`
}

func (w *world) theOperatorHoldsFor(ctx context.Context, qty int64, line int, reason string) error {
	_, err := (&usecases.HoldReceiptLine{Writer: w.writer}).Handle(ctx,
		usecases.HoldLineCommand{ReceiptID: w.receipt, LineNo: line, Quantity: qty, Reason: reason})
	w.holdErr = err
	return nil
}

func (w *world) theHoldIsRefusedForAnInvalidReason() error {
	if !errors.Is(w.holdErr, receipt.ErrInvalidHoldReason) {
		return fmt.Errorf("want ErrInvalidHoldReason, got: %w", w.holdErr)
	}
	return nil
}

func (w *world) theLineHeldSays(line int, sku string, qty int64, reason, heldAt string) error {
	all := w.messagesOf(lineHeldType)
	if len(all) == 0 {
		return fmt.Errorf("no ReceiptLineHeld in the outbox %v", w.outboxTypes())
	}
	var env struct {
		Subject string          `json:"subject"`
		Data    lineHeldPayload `json:"data"`
	}
	if err := json.Unmarshal(all[len(all)-1], &env); err != nil {
		return err
	}
	want := lineHeldPayload{ReceiptID: w.receipt, AsnNumber: "ASN-1", LineNo: line, SKU: sku, Quantity: qty, Reason: reason, HeldAt: heldAt}
	if env.Subject != w.receipt || env.Data != want {
		return fmt.Errorf("ReceiptLineHeld subject %q data %+v, want subject %q data %+v", env.Subject, env.Data, w.receipt, want)
	}
	return nil
}

func (w *world) registerHold(sc *godog.ScenarioContext) {
	sc.Step(`^the operator holds (\d+) units of line (\d+) for "([^"]*)"$`, func(ctx context.Context, qty int64, line int, reason string) error {
		return w.theOperatorHoldsFor(ctx, qty, line, reason)
	})
	sc.Step(`^the hold is refused for an invalid reason$`, w.theHoldIsRefusedForAnInvalidReason)
	sc.Step(`^the outbox holds (\d+) ReceiptLineHeld events?$`, func(n int) error { return w.theOutboxHoldsOfType(n, lineHeldType) })
	sc.Step(`^the ReceiptLineHeld says line (\d+) of "([^"]*)", (\d+) units held for "([^"]*)" at "([^"]*)"$`, w.theLineHeldSays)
}
