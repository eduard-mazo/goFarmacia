// HTTP fetch bridge — archivo XML de compras (recuperación, reproceso, reporte)

function token() { return localStorage.getItem("authToken") || ""; }
function authHeaders() {
  const t = token();
  return t ? { Authorization: "Bearer " + t } : {};
}

async function api(method, path) {
  const res = await fetch(path, { method, headers: { "Content-Type": "application/json", ...authHeaders() } });
  if (!res.ok) {
    let msg = res.statusText;
    try { const j = await res.json(); msg = j.message || j.error || msg; } catch {}
    throw new Error(msg);
  }
  if (res.status === 204) return null;
  const text = await res.text();
  return text ? JSON.parse(text) : null;
}

export function Progreso() { return api("GET", "/api/facturas-xml/progreso"); }
export function Reporte() { return api("GET", "/api/facturas-xml/reporte"); }
export function Cancelar() { return api("POST", "/api/facturas-xml/cancelar"); }

// Iniciar returns { status: "iniciado" | "en_curso", progress }. 409 means the
// job is already running on the server: the caller attaches to it.
export async function Iniciar() {
  const res = await fetch("/api/facturas-xml/recuperar", {
    method: "POST",
    headers: { "Content-Type": "application/json", ...authHeaders() },
    body: "{}",
  });
  let j = {};
  try { j = await res.json(); } catch {}
  if (res.status === 409) return { status: "en_curso", progress: j.progress, message: j.message };
  if (!res.ok) throw new Error(j.message || j.error || res.statusText);
  return j;
}

// DescargarXML downloads the archived XML of one purchase document.
export async function DescargarXML(uuid, nombre) {
  const res = await fetch(`/api/facturas-compra/${encodeURIComponent(uuid)}/xml`, { headers: authHeaders() });
  if (!res.ok) {
    let msg = res.statusText;
    try { const j = await res.json(); msg = j.message || msg; } catch {}
    throw new Error(msg);
  }
  const blob = await res.blob();
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = (nombre || uuid) + ".xml";
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}
