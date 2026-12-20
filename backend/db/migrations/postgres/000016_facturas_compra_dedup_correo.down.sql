-- The duplicate rows dropped by the up migration are not restored.
DROP INDEX IF EXISTS facturas_compra_doc_correo_unique;
