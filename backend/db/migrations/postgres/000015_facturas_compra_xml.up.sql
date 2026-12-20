-- Archivo del XML original de cada documento de compra + campos del lector v2.
-- Ningún dato existente se modifica aquí: las columnas nuevas quedan en NULL
-- hasta que el reproceso (desde el XML guardado) las llene.
BEGIN;

-- XML original (tal como llegó en el ZIP: AttachedDocument o documento directo),
-- comprimido con gzip. Permite volver a leer los documentos sin ir al correo.
CREATE TABLE IF NOT EXISTS facturas_compra_xml (
    factura_compra_uuid uuid PRIMARY KEY REFERENCES facturas_compra(uuid) ON DELETE CASCADE,
    xml_gz              bytea   NOT NULL,
    sha256              text    NOT NULL,
    tamano_bytes        integer NOT NULL,
    origen              text    NOT NULL DEFAULT 'sync', -- sync | backfill
    created_at          timestamptz NOT NULL DEFAULT NOW()
);

ALTER TABLE facturas_compra
    ADD COLUMN IF NOT EXISTS orden_compra           text,
    ADD COLUMN IF NOT EXISTS remision               text,
    ADD COLUMN IF NOT EXISTS fecha_vencimiento_pago date,
    ADD COLUMN IF NOT EXISTS forma_pago             text,     -- contado | credito
    ADD COLUMN IF NOT EXISTS parser_version         smallint NOT NULL DEFAULT 1;

ALTER TABLE facturas_compra_detalles
    ADD COLUMN IF NOT EXISTS linea              integer,       -- posición en el XML (NULL = sin reprocesar o sin par)
    ADD COLUMN IF NOT EXISTS codigo_original    text,          -- código guardado por el lector v1 cuando v2 lo corrige
    ADD COLUMN IF NOT EXISTS codigo_vendedor    text,          -- código propio del proveedor (llave para equivalencias)
    ADD COLUMN IF NOT EXISTS codigo_estandar    text,
    ADD COLUMN IF NOT EXISTS esquema_estandar   text,          -- schemeID: 010 GTIN, 001 UNSPSC, 999 propio
    ADD COLUMN IF NOT EXISTS ean                text,          -- GTIN válido (dígito de control GS1)
    ADD COLUMN IF NOT EXISTS cum                text,
    ADD COLUMN IF NOT EXISTS registro_sanitario text,
    ADD COLUMN IF NOT EXISTS lote               text,
    ADD COLUMN IF NOT EXISTS fecha_vencimiento  date,
    ADD COLUMN IF NOT EXISTS unidad_medida      text,          -- unitCode: 94, EA, BX, NIU…
    ADD COLUMN IF NOT EXISTS empaque            numeric(12,4), -- PackSizeNumeric (> 1)
    ADD COLUMN IF NOT EXISTS precio_neto        numeric(15,4), -- total de la línea / cantidad (después de descuentos)
    ADD COLUMN IF NOT EXISTS descuento_linea    numeric(15,2),
    ADD COLUMN IF NOT EXISTS bonificacion       boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS precio_referencia  numeric(15,4); -- precio de referencia de una bonificación

CREATE INDEX IF NOT EXISTS idx_fcd_ean             ON facturas_compra_detalles(ean) WHERE ean IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_fcd_cum             ON facturas_compra_detalles(cum) WHERE cum IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_fcd_codigo_vendedor ON facturas_compra_detalles(codigo_vendedor) WHERE codigo_vendedor IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_fc_parser_version   ON facturas_compra(parser_version);

COMMIT;
