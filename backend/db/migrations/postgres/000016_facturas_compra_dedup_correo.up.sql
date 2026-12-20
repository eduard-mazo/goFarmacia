-- Drop purchase documents stored twice from the same email.
--
-- Earlier parsers read a different CUFE for some documents (mostly credit
-- notes), and the duplicate check matched documents that carry a CUFE only by
-- CUFE. So re-reading an email that was already imported stored the same
-- document again under its new CUFE: same email, number, supplier and type,
-- same total, two rows, counted twice in the supplier totals.
--
-- Kept per document: the copy with a CUFE, then the most recent one (it holds
-- the CUFE the current parser reads, so it is the one its archived XML is
-- matched to). If the user had changed the estado of a dropped copy and the
-- kept one is still PENDIENTE, that estado is carried over. Their lines go
-- with them (ON DELETE CASCADE).
--
-- The unique index then makes one document per email a database rule, whatever
-- CUFE a future parser reads (GuardarFacturaCompra inserts with ON CONFLICT DO
-- NOTHING, so a repeat is reported as a duplicate, not an error).
BEGIN;

CREATE TEMP TABLE fc_dedup ON COMMIT DROP AS
SELECT uuid,
       estado,
       FIRST_VALUE(uuid) OVER w AS keeper,
       ROW_NUMBER() OVER w AS rn
  FROM facturas_compra
 WHERE email_message_id IS NOT NULL AND email_message_id <> ''
WINDOW w AS (
    PARTITION BY email_message_id, numero_factura, proveedor_nit, COALESCE(tipo_documento, '01')
    ORDER BY (COALESCE(cufe, '') <> '') DESC, created_at DESC, uuid
);

UPDATE facturas_compra f
   SET estado = c.estado,
       updated_at = NOW()
  FROM (
    SELECT DISTINCT ON (keeper) keeper, estado
      FROM fc_dedup
     WHERE rn > 1 AND estado <> 'PENDIENTE'
     ORDER BY keeper, (estado = 'PROCESADA') DESC
  ) c
 WHERE f.uuid = c.keeper
   AND f.estado = 'PENDIENTE';

DELETE FROM facturas_compra f
 USING fc_dedup d
 WHERE f.uuid = d.uuid
   AND d.rn > 1;

CREATE UNIQUE INDEX IF NOT EXISTS facturas_compra_doc_correo_unique
    ON facturas_compra (email_message_id, numero_factura, proveedor_nit, COALESCE(tipo_documento, '01'))
 WHERE email_message_id IS NOT NULL AND email_message_id <> '';

COMMIT;
