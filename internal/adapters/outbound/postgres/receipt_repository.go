package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/claudioed/inbound-receiving/internal/application/ports"
	"github.com/claudioed/inbound-receiving/internal/application/repository"
	"github.com/claudioed/inbound-receiving/internal/domain/asn"
	"github.com/claudioed/inbound-receiving/internal/domain/receipt"
	"github.com/claudioed/inbound-receiving/internal/domain/shared/gs1"
)

// uniqueViolation is the SQLSTATE of a unique-index violation.
const uniqueViolation = "23505"

// oneOpenPerAsnIndex is the partial unique index of ADR 0002.
const oneOpenPerAsnIndex = "receipts_one_open_per_asn"

// ReceiptRepo is the pgx-backed ports.ReceiptRepository over receipts and
// receipt_lines. Save is version-guarded like the other repositories; the
// partial unique index receipts_one_open_per_asn makes "one open receipt per
// ASN" a database fact.
type ReceiptRepo struct {
	pool *pgxpool.Pool
}

// NewReceiptRepo constructs a ReceiptRepo over pool.
func NewReceiptRepo(pool *pgxpool.Pool) *ReceiptRepo { return &ReceiptRepo{pool: pool} }

var _ ports.ReceiptRepository = (*ReceiptRepo)(nil)

const receiptColumns = `id, asn_number, owner_ref, appointment_id, door_code, state, opened_at, closed_at, last_received_at, version`

type receiptRow struct {
	id            string
	asnNumber     string
	ownerRef      *string
	appointmentID *string
	doorCode      *string
	state         string
	openedAt      time.Time
	closedAt      *time.Time
	// lastReceivedAt is NULL while nothing was received (ADR 0023).
	lastReceivedAt *time.Time
	version        int64
}

func (r *receiptRow) targets() []any {
	return []any{&r.id, &r.asnNumber, &r.ownerRef, &r.appointmentID, &r.doorCode, &r.state, &r.openedAt, &r.closedAt, &r.lastReceivedAt, &r.version}
}

func (r receiptRow) toReceipt(lines []receipt.LineState, cartons []receipt.CartonState, findings []receipt.CartonFindingState) (*receipt.Receipt, error) {
	p := receipt.Persisted{
		ID: r.id, AsnNumber: r.asnNumber, OwnerRef: deref(r.ownerRef), AppointmentID: deref(r.appointmentID), DoorCode: deref(r.doorCode),
		State: receipt.State(r.state), Lines: lines, Cartons: cartons, CartonDiscrepancies: findings, OpenedAt: r.openedAt.UTC(), Version: r.version,
	}
	if r.closedAt != nil {
		p.ClosedAt = r.closedAt.UTC()
	}
	if r.lastReceivedAt != nil {
		p.LastReceivedAt = r.lastReceivedAt.UTC()
	}
	x, err := receipt.Rehydrate(p)
	if err != nil {
		return nil, fmt.Errorf("rehydrate receipt %s: %w", r.id, err)
	}
	return x, nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func optString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Get implements ports.ReceiptRepository.
func (r *ReceiptRepo) Get(ctx context.Context, id receipt.ID) (*receipt.Receipt, error) {
	q := queryFor(ctx, r.pool)
	var row receiptRow
	err := q.QueryRow(ctx, `SELECT `+receiptColumns+` FROM receipts WHERE id = $1`, string(id)).Scan(row.targets()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, repository.ErrReceiptNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get receipt %s: %w", id, err)
	}
	return r.withLines(ctx, q, row)
}

// OpenByAsn implements ports.ReceiptRepository.
func (r *ReceiptRepo) OpenByAsn(ctx context.Context, number asn.Number) (*receipt.Receipt, error) {
	q := queryFor(ctx, r.pool)
	var row receiptRow
	err := q.QueryRow(ctx, `SELECT `+receiptColumns+` FROM receipts WHERE asn_number = $1 AND state = 'Open'`, string(number)).Scan(row.targets()...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, repository.ErrReceiptNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("open receipt of asn %s: %w", number, err)
	}
	return r.withLines(ctx, q, row)
}

func (r *ReceiptRepo) withLines(ctx context.Context, q querier, row receiptRow) (*receipt.Receipt, error) {
	out, err := rehydrateReceipts(ctx, q, []receiptRow{row})
	if err != nil {
		return nil, err
	}
	return out[0], nil
}

// rehydrateReceipts loads the lines and the carton ledger of the given rows
// and rebuilds the receipts.
func rehydrateReceipts(ctx context.Context, q querier, rows []receiptRow) ([]*receipt.Receipt, error) {
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.id)
	}
	lines, err := loadReceiptLines(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	cartons, err := loadReceiptCartons(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	findings, err := loadReceiptFindings(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	out := make([]*receipt.Receipt, 0, len(rows))
	for _, row := range rows {
		x, err := row.toReceipt(lines[row.id], cartons[row.id], findings[row.id])
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, nil
}

func loadReceiptLines(ctx context.Context, q querier, ids []string) (map[string][]receipt.LineState, error) {
	rows, err := q.Query(ctx, `SELECT receipt_id, line_no, sku, expected_qty, received_good, received_damaged, held_qty, dated
		FROM receipt_lines WHERE receipt_id = ANY($1) ORDER BY receipt_id, line_no`, ids)
	if err != nil {
		return nil, fmt.Errorf("load receipt lines: %w", err)
	}
	defer rows.Close()
	out := make(map[string][]receipt.LineState, len(ids))
	for rows.Next() {
		var id string
		var l receipt.LineState
		var dated []byte
		if err := rows.Scan(&id, &l.LineNo, &l.SKU, &l.ExpectedQty, &l.ReceivedGood, &l.ReceivedDamaged, &l.Held, &dated); err != nil {
			return nil, fmt.Errorf("scan receipt line: %w", err)
		}
		if l.Dated, err = datedFromJSON(dated); err != nil {
			return nil, fmt.Errorf("receipt %s line %d dates: %w", id, l.LineNo, err)
		}
		out[id] = append(out[id], l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load receipt lines: %w", err)
	}
	return out, nil
}

// Save implements ports.ReceiptRepository (see AsnRepo.Save for the
// version-guard contract). An insert that violates the one-open-receipt
// index is repository.ErrReceiptAlreadyOpen.
func (r *ReceiptRepo) Save(ctx context.Context, x *receipt.Receipt, loadedVersion int64) error {
	return inTx(ctx, r.pool, func(q querier) error {
		if loadedVersion == 0 {
			return insertReceipt(ctx, q, x)
		}
		tag, err := q.Exec(ctx, `UPDATE receipts SET state = $2, closed_at = $3, last_received_at = $4, version = $5, updated_at = now()
			WHERE id = $1 AND version = $6`, string(x.ID()), string(x.State()), closedAt(x), lastReceivedAt(x), x.Version(), loadedVersion)
		if err != nil {
			return fmt.Errorf("update receipt %s: %w", x.ID(), err)
		}
		if tag.RowsAffected() != 1 {
			return repository.ErrConcurrentModification
		}
		if err := updateReceiptLines(ctx, q, x); err != nil {
			return err
		}
		if err := upsertReceiptCartons(ctx, q, x); err != nil {
			return err
		}
		return insertReceiptFindings(ctx, q, x)
	})
}

func updateReceiptLines(ctx context.Context, q querier, x *receipt.Receipt) error {
	for _, l := range x.Lines() {
		dated, err := datedToJSON(l.Dated())
		if err != nil {
			return fmt.Errorf("marshal line %d dates of %s: %w", l.LineNo(), x.ID(), err)
		}
		if _, err := q.Exec(ctx, `UPDATE receipt_lines SET received_good = $3, received_damaged = $4, held_qty = $5, dated = NULLIF($6, '')::jsonb
			WHERE receipt_id = $1 AND line_no = $2`, string(x.ID()), l.LineNo(), l.ReceivedGood(), l.ReceivedDamaged(), l.Held(), dated); err != nil {
			return fmt.Errorf("update receipt line %d of %s: %w", l.LineNo(), x.ID(), err)
		}
	}
	return nil
}

func closedAt(x *receipt.Receipt) *time.Time {
	if t := x.ClosedAt(); !t.IsZero() {
		return &t
	}
	return nil
}

func lastReceivedAt(x *receipt.Receipt) *time.Time {
	if t := x.LastReceivedAt(); !t.IsZero() {
		return &t
	}
	return nil
}

// insertReceipt inserts inside a SAVEPOINT: a violation of the
// one-open-receipt index aborts only the savepoint, leaving the surrounding
// transaction (for example the idempotency middleware's) usable.
func insertReceipt(ctx context.Context, q querier, x *receipt.Receipt) (err error) {
	tx, ok := q.(pgx.Tx)
	if !ok {
		return errors.New("insert receipt: a transaction is required")
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin savepoint: %w", err)
	}
	defer func() { _ = sp.Rollback(context.WithoutCancel(ctx)) }()

	tag, err := sp.Exec(ctx, `INSERT INTO receipts (`+receiptColumns+`) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (id) DO NOTHING`,
		string(x.ID()), string(x.AsnNumber()), optString(string(x.OwnerRef())), optString(string(x.AppointmentID())), optString(string(x.DoorCode())),
		string(x.State()), x.OpenedAt(), closedAt(x), lastReceivedAt(x), x.Version())
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation && pgErr.ConstraintName == oneOpenPerAsnIndex {
		return repository.ErrReceiptAlreadyOpen
	}
	if err != nil {
		return fmt.Errorf("insert receipt %s: %w", x.ID(), err)
	}
	if tag.RowsAffected() != 1 {
		return repository.ErrConcurrentModification
	}
	for _, l := range x.Lines() {
		if _, err := sp.Exec(ctx, `INSERT INTO receipt_lines (receipt_id, line_no, sku, expected_qty, received_good, received_damaged, held_qty)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, string(x.ID()), l.LineNo(), string(l.SKU()), l.ExpectedQty(), l.ReceivedGood(), l.ReceivedDamaged(), l.Held()); err != nil {
			return fmt.Errorf("insert receipt line %d of %s: %w", l.LineNo(), x.ID(), err)
		}
	}
	if err := upsertReceiptCartons(ctx, sp, x); err != nil {
		return err
	}
	if err := insertReceiptFindings(ctx, sp, x); err != nil {
		return err
	}
	return sp.Commit(ctx)
}

// List implements ports.ReceiptRepository: ascending id (byte order, the
// column is COLLATE "C"), strictly after the cursor.
func (r *ReceiptRepo) List(ctx context.Context, filter repository.ReceiptFilter, after receipt.ID, limit int) ([]*receipt.Receipt, error) {
	q := queryFor(ctx, r.pool)
	rows, err := q.Query(ctx, `SELECT `+receiptColumns+` FROM receipts
		WHERE id > $1 AND ($2 = '' OR asn_number = $2) AND ($3 = '' OR state = $3)
		ORDER BY id LIMIT $4`, string(after), string(filter.AsnNumber), string(filter.State), limit)
	if err != nil {
		return nil, fmt.Errorf("list receipts: %w", err)
	}
	defer rows.Close()
	var page []receiptRow
	for rows.Next() {
		var row receiptRow
		if err := rows.Scan(row.targets()...); err != nil {
			return nil, fmt.Errorf("scan receipt: %w", err)
		}
		page = append(page, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list receipts: %w", err)
	}
	rows.Close()
	return rehydrateReceipts(ctx, q, page)
}

// ReceivedSsccs implements ports.ReceiptRepository: the given SSCCs already
// accepted on any receipt.
func (r *ReceiptRepo) ReceivedSsccs(ctx context.Context, ssccs []gs1.SSCC) ([]gs1.SSCC, error) {
	raw := make([]string, 0, len(ssccs))
	for _, s := range ssccs {
		raw = append(raw, s.String())
	}
	rows, err := queryFor(ctx, r.pool).Query(ctx, `SELECT sscc FROM receipt_cartons
		WHERE status = 'Accepted' AND sscc = ANY($1) ORDER BY sscc`, raw)
	if err != nil {
		return nil, fmt.Errorf("received ssccs: %w", err)
	}
	defer rows.Close()
	return scanSsccs(rows)
}
