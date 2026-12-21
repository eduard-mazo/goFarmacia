BEGIN;
DROP TABLE IF EXISTS producto_proveedor;
ALTER TABLE facturas_compra_detalles
    DROP COLUMN IF EXISTS vinculo,
    DROP COLUMN IF EXISTS producto_uuid,
    DROP COLUMN IF EXISTS clave_vinculo;
DROP FUNCTION IF EXISTS fc_clave_vinculo(text, text, text);
COMMIT;
