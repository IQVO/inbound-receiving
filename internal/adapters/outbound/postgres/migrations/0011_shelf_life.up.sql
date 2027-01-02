-- 0011_shelf_life.up.sql: expiry capture at the dock (ADR 0031). Additive
-- only; no backfill: every existing row stays valid and reads as undated.

-- product_shelf_life: the local copy of product-master's shelf-life rules.
CREATE TABLE product_shelf_life (
    sku                   TEXT COLLATE "C" PRIMARY KEY,
    date_basis            TEXT        NOT NULL CHECK (date_basis IN ('EXPIRY', 'BEST_BEFORE', 'NONE')),
    total_shelf_life_days INTEGER     NOT NULL CHECK (total_shelf_life_days >= 0),
    min_days_at_receipt   INTEGER     NOT NULL CHECK (min_days_at_receipt >= 0),
    min_days_at_ship      INTEGER     NOT NULL CHECK (min_days_at_ship >= 0),
    version               BIGINT      NOT NULL CHECK (version >= 1),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- dated: the Good units of a line per lot and date set, NULL while none.
ALTER TABLE receipt_lines ADD COLUMN dated JSONB;

-- The date refusals are carton findings.
ALTER TABLE receipt_carton_discrepancies DROP CONSTRAINT receipt_carton_discrepancies_kind_check;
ALTER TABLE receipt_carton_discrepancies ADD CONSTRAINT receipt_carton_discrepancies_kind_check CHECK (kind IN (
    'UnexpectedCarton', 'MissingCarton', 'DuplicateSscc', 'UnknownGtin', 'CaseQtyMismatch',
    'MixedCaseDeclaredAsCasePack', 'UnlabelledCarton', 'CartonOverLimit', 'MixedCartonContentMismatch',
    'LabelNonCompliant', 'WrongDestination', 'MissingContentGtin', 'ExpiryMissing', 'ShortShelfLife', 'Expired'));
