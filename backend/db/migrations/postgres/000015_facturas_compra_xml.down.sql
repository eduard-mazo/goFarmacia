BEGIN;

DROP INDEX IF EXISTS idx_fc_parser_version;
DROP INDEX IF EXISTS idx_fcd_codigo_vendedor;
DROP INDEX IF EXISTS idx_fcd_cum;
DROP INDEX IF EXISTS idx_fcd_ean;

-- Devuelve el código que había guardado el lector v1.
UPDATE facturas_compra_detalles SET codigo_producto = codigo_original WHERE codigo_original IS NOT NULL;

ALTER TABLE facturas_compra_detalles
    DROP COLUMN IF EXISTS precio_referencia,
    DROP COLUMN IF EXISTS bonificacion,
    DROP COLUMN IF EXISTS descuento_linea,
    DROP COLUMN IF EXISTS precio_neto,
    DROP COLUMN IF EXISTS empaque,
    DROP COLUMN IF EXISTS unidad_medida,
    DROP COLUMN IF EXISTS fecha_vencimiento,
    DROP COLUMN IF EXISTS lote,
    DROP COLUMN IF EXISTS registro_sanitario,
    DROP COLUMN IF EXISTS cum,
    DROP COLUMN IF EXISTS ean,
    DROP COLUMN IF EXISTS esquema_estandar,
    DROP COLUMN IF EXISTS codigo_estandar,
    DROP COLUMN IF EXISTS codigo_vendedor,
    DROP COLUMN IF EXISTS codigo_original,
    DROP COLUMN IF EXISTS linea;

ALTER TABLE facturas_compra
    DROP COLUMN IF EXISTS parser_version,
    DROP COLUMN IF EXISTS forma_pago,
    DROP COLUMN IF EXISTS fecha_vencimiento_pago,
    DROP COLUMN IF EXISTS remision,
    DROP COLUMN IF EXISTS orden_compra;

DROP TABLE IF EXISTS facturas_compra_xml;

COMMIT;
