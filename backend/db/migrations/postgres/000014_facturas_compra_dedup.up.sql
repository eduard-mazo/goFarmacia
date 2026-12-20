-- Fix purchase-invoice deduplication (Gmail/Outlook import).
--
-- 1. One email can carry a ZIP with several DIAN documents (invoice + credit
--    note…). They all share the message ID, so UNIQUE(email_message_id)
--    rejected every document after the first. CUFE is the real document key.
-- 2. A missing CUFE used to be stored as the row's own UUID, which made the
--    "no CUFE → match by message" duplicate check never fire. Store NULL.
-- 3. Gmail IDs were stored bare before the "gmail:" prefix existed, so
--    CUFE-less documents imported before and after that change were saved
--    twice. Normalise the IDs and drop the extra copies (the copy whose estado
--    was changed by the user, else the oldest, is kept).
BEGIN;

ALTER TABLE facturas_compra DROP CONSTRAINT IF EXISTS facturas_compra_email_unique;

UPDATE facturas_compra
   SET email_message_id = 'gmail:' || email_message_id
 WHERE email_message_id IS NOT NULL
   AND email_message_id <> ''
   AND position(':' IN email_message_id) = 0;

UPDATE facturas_compra
   SET cufe = NULL
 WHERE cufe = uuid::text OR btrim(cufe) = '';

DELETE FROM facturas_compra f
 USING (
    SELECT uuid,
           ROW_NUMBER() OVER (
               PARTITION BY email_message_id, numero_factura, proveedor_nit, tipo_documento
               ORDER BY (estado <> 'PENDIENTE') DESC, created_at ASC, uuid
           ) AS rn
      FROM facturas_compra
     WHERE cufe IS NULL
       AND email_message_id IS NOT NULL
 ) d
 WHERE f.uuid = d.uuid
   AND d.rn > 1;

CREATE INDEX IF NOT EXISTS idx_fc_email_message_id ON facturas_compra (email_message_id);

-- Race-safe dedup for documents without CUFE (CUFE rows are covered by
-- facturas_compra_cufe_unique).
CREATE UNIQUE INDEX IF NOT EXISTS facturas_compra_sin_cufe_unique
    ON facturas_compra (email_message_id, numero_factura, proveedor_nit, tipo_documento)
 WHERE cufe IS NULL;

COMMIT;
