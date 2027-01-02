-- 0011_shelf_life.down.sql: the inverse of 0011 (ADR 0031). It fails while a
-- date refusal is recorded, rather than deleting receiving history.
ALTER TABLE receipt_carton_discrepancies DROP CONSTRAINT receipt_carton_discrepancies_kind_check;
ALTER TABLE receipt_carton_discrepancies ADD CONSTRAINT receipt_carton_discrepancies_kind_check CHECK (kind IN (
    'UnexpectedCarton', 'MissingCarton', 'DuplicateSscc', 'UnknownGtin', 'CaseQtyMismatch',
    'MixedCaseDeclaredAsCasePack', 'UnlabelledCarton', 'CartonOverLimit', 'MixedCartonContentMismatch',
    'LabelNonCompliant', 'WrongDestination', 'MissingContentGtin'));
ALTER TABLE receipt_lines DROP COLUMN dated;
DROP TABLE product_shelf_life;
