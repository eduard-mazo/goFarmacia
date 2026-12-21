// HTTP fetch bridge — vinculación de líneas de compra con productos del catálogo

function authHeaders() {
  const t = localStorage.getItem("authToken") || "";
  return t ? { Authorization: "Bearer " + t } : {};
}

async function api(method, path, body) {
  const res = await fetch(path, {
    method,
    headers: { "Content-Type": "application/json", ...authHeaders() },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!res.ok) {
    let msg = res.statusText;
    try { const j = await res.json(); msg = j.message || j.error || msg; } catch {}
    throw new Error(msg);
  }
  if (res.status === 204) return null;
  const text = await res.text();
  return text ? JSON.parse(text) : null;
}

const qs = (o) => new URLSearchParams(Object.entries(o).filter(([, v]) => v !== undefined && v !== null && v !== "")).toString();

export function Resumen(meses) { return api("GET", `/api/vinculacion/resumen?${qs({ meses })}`); }
export function Pendientes(f) {
  return api("GET", `/api/vinculacion/pendientes?${qs({ meses: f.meses, proveedor: f.proveedor, q: f.q, limite: f.limite, desde: f.desde })}`);
}
export function Confirmar(vinculos) { return api("POST", "/api/vinculacion/confirmar", { vinculos }); }
export function Ignorar(proveedorNit, clave) { return api("POST", "/api/vinculacion/ignorar", { proveedorNit, clave }); }
export function Desvincular(proveedorNit, clave) { return api("POST", "/api/vinculacion/desvincular", { proveedorNit, clave }); }
export function CrearProducto(req) { return api("POST", "/api/vinculacion/crear-producto", req); }
export function Recalcular() { return api("POST", "/api/vinculacion/recalcular"); }
export function ComprasDeProducto(uuid, meses) { return api("GET", `/api/productos/${encodeURIComponent(uuid)}/compras?${qs({ meses })}`); }
