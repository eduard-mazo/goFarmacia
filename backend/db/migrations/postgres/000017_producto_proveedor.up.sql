-- Link purchase lines to catalog products.
--
-- A supplier names an article with its own code (or only a description), and
-- several suppliers sell the same article. producto_proveedor is the
-- crosswalk: one row per (supplier, supplier key) pointing to a catalog
-- product, with the conversion factor from the supplier's unit to the
-- product's sale unit (a box of 30 tablets sold per tablet has factor 30).
--
--   estado automatico: learned from exact data (EAN, code equal to the
--                      barcode, CUM); may be recomputed.
--          confirmado: chosen by a person; never overwritten by the engine.
--          ignorado:   not a product (fees, freight); producto_uuid is NULL.
--
-- Each purchase line gets clave_vinculo, the supplier key it is looked up by,
-- and producto_uuid / vinculo once linked.
BEGIN;

-- Supplier key of a purchase line: its seller code, else its stored code,
-- else its normalized description.
CREATE OR REPLACE FUNCTION fc_clave_vinculo(cod_vendedor text, cod_producto text, descripcion text)
RETURNS text LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT CASE
        WHEN NULLIF(btrim(cod_vendedor), '') IS NOT NULL THEN 'c:' || btrim(cod_vendedor)
        WHEN NULLIF(btrim(cod_producto), '') IS NOT NULL THEN 'c:' || btrim(cod_producto)
        ELSE 'd:' || upper(regexp_replace(btrim(coalesce(descripcion, '')), '\s+', ' ', 'g'))
    END
$$;

ALTER TABLE facturas_compra_detalles
    ADD COLUMN clave_vinculo text GENERATED ALWAYS AS (fc_clave_vinculo(codigo_vendedor, codigo_producto, descripcion)) STORED,
    ADD COLUMN producto_uuid uuid REFERENCES productos(uuid) ON DELETE SET NULL,
    ADD COLUMN vinculo text;

CREATE INDEX IF NOT EXISTS idx_fcd_clave_vinculo ON facturas_compra_detalles (clave_vinculo);
CREATE INDEX IF NOT EXISTS idx_fcd_producto_uuid ON facturas_compra_detalles (producto_uuid) WHERE producto_uuid IS NOT NULL;

CREATE TABLE IF NOT EXISTS producto_proveedor (
    uuid            uuid PRIMARY KEY,
    proveedor_nit   text NOT NULL,
    clave           text NOT NULL,
    producto_uuid   uuid REFERENCES productos(uuid) ON DELETE CASCADE,
    estado          text NOT NULL CHECK (estado IN ('automatico', 'confirmado', 'ignorado')),
    origen          text NOT NULL,
    factor          numeric(12,4) NOT NULL DEFAULT 1 CHECK (factor > 0),
    descripcion     text,
    confirmado_por  uuid,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT producto_proveedor_clave_unique UNIQUE (proveedor_nit, clave),
    CONSTRAINT producto_proveedor_producto_check CHECK (estado = 'ignorado' OR producto_uuid IS NOT NULL)
);

CREATE INDEX IF NOT EXISTS idx_pp_producto ON producto_proveedor (producto_uuid);

COMMIT;
