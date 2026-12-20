-- Not restoring UNIQUE(email_message_id): it rejects valid multi-document ZIPs
-- and would fail on data imported after the up migration.
BEGIN;
DROP INDEX IF EXISTS facturas_compra_sin_cufe_unique;
DROP INDEX IF EXISTS idx_fc_email_message_id;
UPDATE facturas_compra SET cufe = uuid::text WHERE cufe IS NULL;
COMMIT;
