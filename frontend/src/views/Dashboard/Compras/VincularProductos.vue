<script setup lang="ts">
import { ref, computed, onMounted, watch } from "vue";
import { Card, CardContent, CardHeader, CardTitle, CardDescription } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Input } from "@/components/ui/input";
import {
  Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle,
} from "@/components/ui/dialog";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { toast } from "vue-sonner";
import {
  Link2, Loader2, RefreshCw, Search, Plus, Ban, Check, CheckCheck, ChevronLeft, ChevronRight, PackageSearch, Truck,
} from "lucide-vue-next";
import {
  Resumen, Pendientes, Confirmar, Ignorar, CrearProducto, Recalcular, ComprasDeProducto,
  type VinculacionResumen, type PendienteVinculo, type SugerenciaProducto, type ComprasProducto,
} from "@/../bridge/go/backend/VinculacionService";
import { ObtenerProductosPaginado } from "@/../bridge/go/backend/Db";

// ── Formatting ────────────────────────────────────────────────────────────────

const nf = new Intl.NumberFormat("es-CO", { maximumFractionDigits: 1 });
const cop = new Intl.NumberFormat("es-CO", { style: "currency", currency: "COP", maximumFractionDigits: 0 });
const fmt = (n?: number | null) => nf.format(n ?? 0);
const money = (n?: number | null) => (n ? cop.format(n) : "—");
const pct = (a: number, b: number) => (b > 0 ? Math.round((100 * a) / b) : 0);
const errMsg = (e: unknown) => String((e as Error)?.message ?? e);

const confianzaClass: Record<string, string> = {
  alta: "bg-green-100 text-green-800 border-green-200",
  media: "bg-amber-100 text-amber-800 border-amber-200",
  baja: "bg-slate-100 text-slate-700 border-slate-200",
  ninguna: "bg-slate-50 text-slate-500 border-slate-200",
};

// ── Summary ───────────────────────────────────────────────────────────────────

const meses = ref(12);
const resumen = ref<VinculacionResumen | null>(null);
const recalculando = ref(false);

async function cargarResumen() {
  try {
    resumen.value = await Resumen(meses.value);
  } catch (e) {
    toast.error("No se pudo cargar el resumen", { description: errMsg(e) });
  }
}

const proveedoresConPendientes = computed(() =>
  (resumen.value?.proveedores ?? []).filter((p) => p.pendientes > 0),
);

async function recalcular() {
  recalculando.value = true;
  try {
    const r = await Recalcular();
    toast.success("Vínculos recalculados", {
      description: `${fmt(r.directas)} directos, ${fmt(r.porPar)} por código aprendido y ${fmt(r.porCum)} por CUM actualizados.`,
    });
    await Promise.all([cargarResumen(), cargarPendientes()]);
  } catch (e) {
    toast.error("No se pudo recalcular", { description: errMsg(e) });
  } finally {
    recalculando.value = false;
  }
}

// ── Review queue ──────────────────────────────────────────────────────────────

const POR_PAGINA = 25;
const proveedor = ref("");
const buscar = ref("");
const pagina = ref(0);
const total = ref(0);
const items = ref<PendienteVinculo[]>([]);
const cargando = ref(false);

// Per-item choice: the suggestion picked (or a searched product) and factor.
interface Eleccion { producto: SugerenciaProducto | null; factor: number; origen: "nombre" | "manual" }
const elecciones = ref<Record<string, Eleccion>>({});
const ocupado = ref<Record<string, boolean>>({});
const key = (p: PendienteVinculo) => `${p.proveedorNit}|${p.clave}`;

function eleccionInicial(p: PendienteVinculo): Eleccion {
  const s = p.sugerencias?.[0];
  // Pre-select only when the match is likely right; a person still confirms.
  const pre = s && (s.confianza === "alta" || s.confianza === "media") ? s : null;
  return { producto: pre, factor: p.factorSugerido || 1, origen: "nombre" };
}

// The item's choice (created on first use; cargarPendientes fills them all).
function el(p: PendienteVinculo): Eleccion {
  const k = key(p);
  return elecciones.value[k] ?? (elecciones.value[k] = eleccionInicial(p));
}

async function cargarPendientes() {
  cargando.value = true;
  try {
    const r = await Pendientes({
      meses: meses.value, proveedor: proveedor.value, q: buscar.value.trim(),
      limite: POR_PAGINA, desde: pagina.value * POR_PAGINA,
    });
    total.value = r.total;
    items.value = r.items;
    const e: Record<string, Eleccion> = {};
    for (const p of r.items) e[key(p)] = eleccionInicial(p);
    elecciones.value = e;
  } catch (err) {
    toast.error("No se pudieron cargar los pendientes", { description: errMsg(err) });
  } finally {
    cargando.value = false;
  }
}

let buscarTimer: ReturnType<typeof setTimeout> | null = null;
watch(buscar, () => {
  if (buscarTimer) clearTimeout(buscarTimer);
  buscarTimer = setTimeout(() => { pagina.value = 0; cargarPendientes(); }, 350);
});
watch([proveedor, meses], () => { pagina.value = 0; cargarPendientes(); cargarResumen(); });

function quitar(p: PendienteVinculo) {
  items.value = items.value.filter((x) => key(x) !== key(p));
  total.value = Math.max(0, total.value - 1);
  if (items.value.length === 0 && total.value > 0) cargarPendientes();
}

async function vincular(p: PendienteVinculo) {
  const e = el(p);
  if (!e.producto) return;
  if (!(e.factor > 0)) { toast.error("El factor debe ser mayor que 0"); return; }
  ocupado.value[key(p)] = true;
  try {
    const r = await Confirmar([{ proveedorNit: p.proveedorNit, clave: p.clave, productoUuid: e.producto.productoUuid, factor: e.factor, origen: e.origen }]);
    toast.success(`Vinculado a ${e.producto.nombre}`, { description: `${fmt(r.lineas)} líneas de compra` });
    quitar(p);
    cargarResumen();
  } catch (err) {
    toast.error("No se pudo vincular", { description: errMsg(err) });
  } finally {
    ocupado.value[key(p)] = false;
  }
}

async function ignorar(p: PendienteVinculo) {
  ocupado.value[key(p)] = true;
  try {
    await Ignorar(p.proveedorNit, p.clave);
    toast.info("Marcado como «no es producto»");
    quitar(p);
    cargarResumen();
  } catch (err) {
    toast.error("No se pudo marcar", { description: errMsg(err) });
  } finally {
    ocupado.value[key(p)] = false;
  }
}

const altasEnPagina = computed(() =>
  items.value.filter((p) => {
    const e = el(p);
    return e.producto && e.producto.confianza === "alta" && e.producto.productoUuid === p.sugerencias?.[0]?.productoUuid;
  }),
);
const aceptandoLote = ref(false);

async function aceptarAltas() {
  const lote = altasEnPagina.value;
  if (!lote.length) return;
  aceptandoLote.value = true;
  try {
    const r = await Confirmar(lote.map((p) => {
      const e = el(p);
      return { proveedorNit: p.proveedorNit, clave: p.clave, productoUuid: e.producto!.productoUuid, factor: e.factor, origen: "nombre" as const };
    }));
    toast.success(`${fmt(lote.length)} artículos vinculados`, { description: `${fmt(r.lineas)} líneas de compra` });
    await Promise.all([cargarPendientes(), cargarResumen()]);
  } catch (err) {
    toast.error("No se pudieron vincular", { description: errMsg(err) });
  } finally {
    aceptandoLote.value = false;
  }
}

// ── Search another catalog product ───────────────────────────────────────────

const busquedaPara = ref<string | null>(null);
const busquedaTexto = ref("");
const busquedaRes = ref<SugerenciaProducto[]>([]);
const buscandoProd = ref(false);
let busqTimer: ReturnType<typeof setTimeout> | null = null;

async function buscarCatalogo(q: string): Promise<SugerenciaProducto[]> {
  const r = await ObtenerProductosPaginado(1, 10, q, "Nombre", "asc");
  return ((r?.Records ?? []) as { UUID: string; Nombre: string; Codigo: string; PrecioVenta: number }[]).map((x) => ({
    productoUuid: x.UUID, nombre: x.Nombre, codigo: x.Codigo, precioVenta: x.PrecioVenta, puntaje: 0, confianza: "ninguna" as const, factor: 0,
  }));
}

function abrirBusqueda(p: PendienteVinculo) {
  busquedaPara.value = busquedaPara.value === key(p) ? null : key(p);
  busquedaTexto.value = "";
  busquedaRes.value = [];
}
watch(busquedaTexto, (q) => {
  if (busqTimer) clearTimeout(busqTimer);
  if (q.trim().length < 2) { busquedaRes.value = []; return; }
  busqTimer = setTimeout(async () => {
    buscandoProd.value = true;
    try { busquedaRes.value = await buscarCatalogo(q.trim()); }
    catch (e) { toast.error("Búsqueda fallida", { description: errMsg(e) }); }
    finally { buscandoProd.value = false; }
  }, 300);
});
function elegirBuscado(p: PendienteVinculo, s: SugerenciaProducto) {
  elecciones.value[key(p)] = { ...el(p), producto: s, origen: "manual" };
  busquedaPara.value = null;
}
function elegirSugerencia(p: PendienteVinculo, s: SugerenciaProducto) {
  const e = el(p);
  const misma = e.producto?.productoUuid === s.productoUuid;
  elecciones.value[key(p)] = { factor: misma ? e.factor : (s.factor || e.factor), producto: misma ? null : s, origen: "nombre" };
}

// ── Create a product from the line ───────────────────────────────────────────

const crearPara = ref<PendienteVinculo | null>(null);
const crearForm = ref({ nombre: "", codigo: "", precioVenta: 0, factor: 1 });
const creando = ref(false);

function abrirCrear(p: PendienteVinculo) {
  crearPara.value = p;
  crearForm.value = {
    nombre: p.descripcion.replace(/\s+/g, " ").trim().toUpperCase(),
    codigo: p.ean || "",
    precioVenta: 0,
    factor: el(p).factor || p.factorSugerido || 1,
  };
}
async function crear() {
  const p = crearPara.value;
  if (!p) return;
  if (!crearForm.value.nombre.trim()) { toast.error("El nombre es obligatorio"); return; }
  creando.value = true;
  try {
    const r = await CrearProducto({ proveedorNit: p.proveedorNit, clave: p.clave, ...crearForm.value });
    toast.success(`Producto creado: ${r.producto.Nombre}`, { description: `Código ${r.producto.Codigo} · ${fmt(r.lineas)} líneas vinculadas` });
    crearPara.value = null;
    quitar(p);
    cargarResumen();
  } catch (e) {
    toast.error("No se pudo crear el producto", { description: errMsg(e) });
  } finally {
    creando.value = false;
  }
}

// ── Purchases of one product ─────────────────────────────────────────────────

const prodBusqueda = ref("");
const prodResultados = ref<SugerenciaProducto[]>([]);
const compras = ref<ComprasProducto | null>(null);
const cargandoCompras = ref(false);
let prodTimer: ReturnType<typeof setTimeout> | null = null;

watch(prodBusqueda, (q) => {
  if (prodTimer) clearTimeout(prodTimer);
  if (q.trim().length < 2) { prodResultados.value = []; return; }
  prodTimer = setTimeout(async () => {
    try { prodResultados.value = await buscarCatalogo(q.trim()); }
    catch (e) { toast.error("Búsqueda fallida", { description: errMsg(e) }); }
  }, 300);
});

async function verCompras(uuid: string) {
  cargandoCompras.value = true;
  prodResultados.value = [];
  try { compras.value = await ComprasDeProducto(uuid, meses.value); }
  catch (e) { toast.error("No se pudieron cargar las compras", { description: errMsg(e) }); }
  finally { cargandoCompras.value = false; }
}

const mejorCostoUnidad = computed(() => {
  const xs = (compras.value?.proveedores ?? []).filter((p) => p.costoUnidad > 0 && p.pedidos >= 2).map((p) => p.costoUnidad);
  return xs.length >= 2 ? Math.min(...xs) : null;
});
const maxMensual = computed(() => Math.max(1, ...(compras.value?.mensual ?? []).map((m) => m.unidades)));
const totalProd = computed(() => (compras.value?.proveedores ?? []).reduce((a, p) => a + p.unidadesProd, 0));

onMounted(() => { cargarResumen(); cargarPendientes(); });
</script>

<template>
  <div class="p-6 space-y-5 max-w-[1400px] mx-auto">
    <!-- Header -->
    <div class="flex items-start justify-between gap-4">
      <div>
        <h1 class="text-lg font-semibold flex items-center gap-2"><Link2 class="h-5 w-5" />Vincular productos</h1>
        <p class="text-sm text-muted-foreground mt-0.5 max-w-3xl">
          Relaciona lo que facturan los proveedores con los productos del catálogo. Lo que se puede probar con datos exactos
          (código de barras, código del proveedor, CUM) se vincula solo; el resto se confirma aquí una vez y queda aprendido
          para las facturas siguientes de ese proveedor.
        </p>
      </div>
      <div class="flex items-center gap-2 shrink-0">
        <select v-model.number="meses" class="h-8 rounded-md border bg-background px-2 text-xs" aria-label="Período">
          <option :value="3">Últimos 3 meses</option>
          <option :value="6">Últimos 6 meses</option>
          <option :value="12">Últimos 12 meses</option>
          <option :value="24">Últimos 24 meses</option>
          <option :value="0">Todo el histórico</option>
        </select>
        <Button variant="outline" size="sm" :disabled="recalculando" @click="recalcular">
          <Loader2 v-if="recalculando" class="h-3.5 w-3.5 mr-1.5 animate-spin" />
          <RefreshCw v-else class="h-3.5 w-3.5 mr-1.5" />
          Recalcular
        </Button>
      </div>
    </div>

    <!-- KPIs -->
    <div v-if="resumen" class="grid grid-cols-2 lg:grid-cols-4 gap-3">
      <Card class="py-0"><CardContent class="p-3">
        <p class="text-[11px] text-muted-foreground">Líneas de compra vinculadas</p>
        <p class="text-lg font-semibold tabular-nums">{{ pct(resumen.vinculadas, resumen.lineas) }} %</p>
        <p class="text-[11px] text-muted-foreground">{{ fmt(resumen.vinculadas) }} de {{ fmt(resumen.lineas) }}</p>
        <div class="h-1.5 rounded-full bg-muted mt-1.5 overflow-hidden">
          <div class="h-full bg-primary" :style="{ width: pct(resumen.vinculadas, resumen.lineas) + '%' }" />
        </div>
      </CardContent></Card>
      <Card class="py-0"><CardContent class="p-3">
        <p class="text-[11px] text-muted-foreground">Artículos por revisar</p>
        <p class="text-lg font-semibold tabular-nums">{{ fmt(resumen.pares) }}</p>
        <p class="text-[11px] text-muted-foreground">pares proveedor + código sin producto</p>
      </CardContent></Card>
      <Card class="py-0"><CardContent class="p-3">
        <p class="text-[11px] text-muted-foreground">Decisiones guardadas</p>
        <p class="text-lg font-semibold tabular-nums">{{ fmt(resumen.confirmados) }}</p>
        <p class="text-[11px] text-muted-foreground">{{ fmt(resumen.automaticos) }} códigos aprendidos solos</p>
      </CardContent></Card>
      <Card class="py-0"><CardContent class="p-3">
        <p class="text-[11px] text-muted-foreground">Productos con compras identificadas</p>
        <p class="text-lg font-semibold tabular-nums">{{ fmt(resumen.productos) }}</p>
        <p class="text-[11px] text-muted-foreground">en todo el histórico</p>
      </CardContent></Card>
    </div>

    <Tabs default-value="pendientes">
      <TabsList>
        <TabsTrigger value="pendientes" class="text-xs"><Link2 class="h-3.5 w-3.5 mr-1" />Por vincular</TabsTrigger>
        <TabsTrigger value="producto" class="text-xs"><PackageSearch class="h-3.5 w-3.5 mr-1" />Compras por producto</TabsTrigger>
      </TabsList>

      <!-- ── Review queue ─────────────────────────────────────────────────── -->
      <TabsContent value="pendientes" class="space-y-3 mt-3">
        <div class="flex flex-wrap items-center gap-2">
          <select v-model="proveedor" class="h-8 rounded-md border bg-background px-2 text-xs max-w-[320px]" aria-label="Proveedor">
            <option value="">Todos los proveedores</option>
            <option v-for="p in proveedoresConPendientes" :key="p.nit" :value="p.nit">
              {{ p.nombre }} ({{ fmt(p.pendientes) }} por revisar · {{ pct(p.vinculadas, p.lineas) }} % vinculado)
            </option>
          </select>
          <div class="relative">
            <Search class="h-3.5 w-3.5 absolute left-2 top-2.5 text-muted-foreground" />
            <Input v-model="buscar" placeholder="Buscar descripción o código" class="h-8 pl-7 text-xs w-64" />
          </div>
          <div class="ml-auto flex items-center gap-2">
            <Button size="sm" variant="outline" :disabled="!altasEnPagina.length || aceptandoLote" @click="aceptarAltas"
              title="Vincula de una vez los artículos de esta página cuya primera sugerencia tiene confianza alta">
              <Loader2 v-if="aceptandoLote" class="h-3.5 w-3.5 mr-1.5 animate-spin" />
              <CheckCheck v-else class="h-3.5 w-3.5 mr-1.5" />
              Aceptar {{ altasEnPagina.length }} de confianza alta
            </Button>
          </div>
        </div>

        <p class="text-xs text-muted-foreground">
          Ordenados por número de líneas de compra: los primeros son los que más pesan. El <b>factor</b> es cuántas unidades del
          producto del catálogo trae una unidad de compra (una caja de 30 tabletas que se vende por tableta = 30).
        </p>

        <div v-if="cargando && !items.length" class="flex items-center gap-2 text-sm text-muted-foreground py-8 justify-center">
          <Loader2 class="h-4 w-4 animate-spin" />Cargando…
        </div>
        <p v-else-if="!items.length" class="text-sm text-muted-foreground py-8 text-center">
          No hay artículos por vincular con estos filtros.
        </p>

        <Card v-for="p in items" :key="key(p)" class="py-0" :class="cargando ? 'opacity-60' : ''">
          <CardContent class="p-3 grid gap-3 lg:grid-cols-[minmax(0,1.1fr)_minmax(0,1.3fr)_auto]">
            <!-- Supplier line -->
            <div class="min-w-0">
              <p class="text-sm font-medium uppercase leading-snug">{{ p.descripcion }}</p>
              <p class="text-[11px] text-muted-foreground mt-0.5 flex flex-wrap gap-x-2">
                <span class="flex items-center gap-1"><Truck class="h-3 w-3" />{{ p.proveedorNombre }}</span>
                <span v-if="p.codigo" class="font-mono">cód. {{ p.codigo }}</span>
                <span v-if="p.ean" class="font-mono">EAN {{ p.ean }}</span>
                <span v-if="p.cum" class="font-mono">CUM {{ p.cum }}</span>
              </p>
              <p class="text-[11px] mt-1 flex flex-wrap gap-x-3 tabular-nums">
                <span><b>{{ fmt(p.lineas) }}</b> líneas</span>
                <span><b>{{ fmt(p.pedidos) }}</b> facturas</span>
                <span><b>{{ fmt(p.unidades) }}</b> {{ p.unidadMedida || "unid." }}</span>
                <span>última {{ p.ultimaCompra }}</span>
                <span>costo {{ money(p.ultimoCosto) }}</span>
              </p>
            </div>

            <!-- Suggestions -->
            <div class="min-w-0 space-y-1">
              <button v-for="s in p.sugerencias" :key="s.productoUuid" type="button"
                class="w-full text-left rounded-md border px-2 py-1.5 text-xs flex items-center gap-2 transition-colors"
                :class="el(p).producto?.productoUuid === s.productoUuid ? 'border-primary bg-primary/5 ring-1 ring-primary' : 'hover:bg-muted/50'"
                @click="elegirSugerencia(p, s)">
                <span class="flex-1 min-w-0">
                  <span class="block truncate font-medium" :title="s.nombre">{{ s.nombre }}</span>
                  <span class="block text-[10px] text-muted-foreground font-mono">{{ s.codigo }} · {{ money(s.precioVenta) }}</span>
                </span>
                <Badge variant="outline" class="text-[10px] shrink-0" :class="confianzaClass[s.confianza]">{{ s.confianza }}</Badge>
              </button>
              <div v-if="el(p).producto && el(p).origen === 'manual'"
                class="rounded-md border border-primary bg-primary/5 ring-1 ring-primary px-2 py-1.5 text-xs">
                <span class="font-medium">{{ el(p).producto?.nombre }}</span>
                <span class="block text-[10px] text-muted-foreground font-mono">{{ el(p).producto?.codigo }} · elegido en la búsqueda</span>
              </div>
              <p v-if="!p.sugerencias?.length" class="text-xs text-muted-foreground">Sin coincidencias en el catálogo.</p>
              <button type="button" class="text-[11px] text-primary hover:underline flex items-center gap-1" @click="abrirBusqueda(p)">
                <Search class="h-3 w-3" />Buscar otro producto
              </button>
              <div v-if="busquedaPara === key(p)" class="rounded-md border p-2 space-y-1 bg-background">
                <Input v-model="busquedaTexto" placeholder="Nombre o código del catálogo" class="h-7 text-xs" autofocus />
                <p v-if="buscandoProd" class="text-[11px] text-muted-foreground">Buscando…</p>
                <button v-for="s in busquedaRes" :key="s.productoUuid" type="button"
                  class="w-full text-left text-xs px-1.5 py-1 rounded hover:bg-muted" @click="elegirBuscado(p, s)">
                  {{ s.nombre }} <span class="text-[10px] text-muted-foreground font-mono">{{ s.codigo }}</span>
                </button>
              </div>
            </div>

            <!-- Actions -->
            <div class="flex lg:flex-col gap-2 lg:w-44 items-stretch">
              <label class="text-[11px] text-muted-foreground flex items-center gap-1.5" title="Unidades del producto del catálogo por cada unidad que factura el proveedor">
                Factor
                <Input v-model.number="el(p).factor" type="number" min="0.0001" step="any" class="h-7 w-20 text-xs" />
              </label>
              <Button size="sm" class="h-8" :disabled="!el(p).producto || ocupado[key(p)]" @click="vincular(p)">
                <Loader2 v-if="ocupado[key(p)]" class="h-3.5 w-3.5 mr-1 animate-spin" />
                <Check v-else class="h-3.5 w-3.5 mr-1" />Vincular
              </Button>
              <Button size="sm" variant="outline" class="h-8" :disabled="ocupado[key(p)]" @click="abrirCrear(p)">
                <Plus class="h-3.5 w-3.5 mr-1" />Crear producto
              </Button>
              <Button size="sm" variant="ghost" class="h-8 text-muted-foreground" :disabled="ocupado[key(p)]" @click="ignorar(p)"
                title="Cuotas, fletes u otros cobros que no son productos">
                <Ban class="h-3.5 w-3.5 mr-1" />No es producto
              </Button>
            </div>
          </CardContent>
        </Card>

        <div v-if="total > POR_PAGINA" class="flex items-center justify-between text-xs text-muted-foreground">
          <span>{{ fmt(pagina * POR_PAGINA + 1) }}–{{ fmt(Math.min(total, (pagina + 1) * POR_PAGINA)) }} de {{ fmt(total) }}</span>
          <div class="flex gap-2">
            <Button size="sm" variant="outline" :disabled="pagina === 0 || cargando" @click="pagina--; cargarPendientes()">
              <ChevronLeft class="h-3.5 w-3.5" />Anterior
            </Button>
            <Button size="sm" variant="outline" :disabled="(pagina + 1) * POR_PAGINA >= total || cargando" @click="pagina++; cargarPendientes()">
              Siguiente<ChevronRight class="h-3.5 w-3.5" />
            </Button>
          </div>
        </div>
      </TabsContent>

      <!-- ── Purchases of one product ─────────────────────────────────────── -->
      <TabsContent value="producto" class="space-y-3 mt-3">
        <div class="relative max-w-md">
          <Search class="h-3.5 w-3.5 absolute left-2 top-2.5 text-muted-foreground" />
          <Input v-model="prodBusqueda" placeholder="Buscar producto del catálogo" class="h-8 pl-7 text-xs" />
          <div v-if="prodResultados.length" class="absolute z-10 mt-1 w-full rounded-md border bg-background shadow-md p-1">
            <button v-for="s in prodResultados" :key="s.productoUuid" type="button"
              class="w-full text-left text-xs px-2 py-1.5 rounded hover:bg-muted" @click="verCompras(s.productoUuid)">
              {{ s.nombre }} <span class="text-[10px] text-muted-foreground font-mono">{{ s.codigo }}</span>
            </button>
          </div>
        </div>

        <div v-if="cargandoCompras" class="flex items-center gap-2 text-sm text-muted-foreground py-6">
          <Loader2 class="h-4 w-4 animate-spin" />Cargando…
        </div>
        <Card v-else-if="compras">
          <CardHeader class="pb-2">
            <CardTitle class="text-sm">{{ compras.nombre }}</CardTitle>
            <CardDescription class="text-xs">
              Código {{ compras.codigo }} · precio de venta {{ money(compras.precioVenta) }} ·
              {{ fmt(totalProd) }} unidades compradas a {{ compras.proveedores.length }} proveedor(es)
              {{ compras.meses ? `en los últimos ${compras.meses} meses` : "en todo el histórico" }}
            </CardDescription>
          </CardHeader>
          <CardContent class="space-y-4">
            <p v-if="!compras.proveedores.length" class="text-sm text-muted-foreground">
              No hay compras vinculadas a este producto en el período.
            </p>
            <div v-else class="overflow-x-auto">
              <table class="w-full text-xs tabular-nums">
                <thead class="bg-muted border-y">
                  <tr>
                    <th class="h-8 px-3 text-left font-medium text-muted-foreground">Proveedor</th>
                    <th class="h-8 px-2 text-right font-medium text-muted-foreground">Facturas</th>
                    <th class="h-8 px-2 text-right font-medium text-muted-foreground" title="En la unidad que factura el proveedor">Unid. proveedor</th>
                    <th class="h-8 px-2 text-right font-medium text-muted-foreground" title="Convertidas con el factor">Unid. catálogo</th>
                    <th class="h-8 px-2 text-right font-medium text-muted-foreground" title="Mediana del costo neto, últimos 6 meses">Costo típico</th>
                    <th class="h-8 px-2 text-right font-medium text-muted-foreground">Costo por unid. catálogo</th>
                    <th class="h-8 px-2 text-right font-medium text-muted-foreground">Último costo</th>
                    <th class="h-8 px-2 text-left font-medium text-muted-foreground">Última compra</th>
                    <th class="h-8 px-2 text-left font-medium text-muted-foreground">Códigos del proveedor</th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="pv in compras.proveedores" :key="pv.nit" class="border-b">
                    <td class="px-3 py-1.5 font-medium">{{ pv.nombre }}</td>
                    <td class="px-2 text-right">{{ fmt(pv.pedidos) }}</td>
                    <td class="px-2 text-right">{{ fmt(pv.unidades) }}</td>
                    <td class="px-2 text-right">{{ fmt(pv.unidadesProd) }}</td>
                    <td class="px-2 text-right">{{ money(pv.costoTipico) }}</td>
                    <td class="px-2 text-right" :class="mejorCostoUnidad && pv.costoUnidad === mejorCostoUnidad ? 'text-green-700 font-semibold' : ''">
                      {{ money(pv.costoUnidad) }}<span v-if="mejorCostoUnidad && pv.costoUnidad === mejorCostoUnidad"> · mejor</span>
                    </td>
                    <td class="px-2 text-right">{{ money(pv.ultimoCosto) }}</td>
                    <td class="px-2">{{ pv.ultimaCompra }}</td>
                    <td class="px-2 font-mono text-[10px] text-muted-foreground">{{ (pv.codigos ?? []).join(", ") || "—" }}</td>
                  </tr>
                </tbody>
              </table>
            </div>

            <div v-if="compras.mensual.length">
              <p class="text-xs font-medium mb-1.5">Unidades compradas por mes (unidad del catálogo)</p>
              <div class="flex items-end gap-1 h-24">
                <div v-for="m in compras.mensual" :key="m.mes" class="flex-1 flex flex-col items-center justify-end h-full min-w-0"
                  :title="`${m.mes}: ${fmt(m.unidades)} unidades en ${m.pedidos} facturas`">
                  <span class="text-[9px] text-muted-foreground tabular-nums">{{ fmt(m.unidades) }}</span>
                  <div class="w-full bg-primary/70 rounded-t" :style="{ height: Math.max(2, (m.unidades / maxMensual) * 70) + 'px' }" />
                  <span class="text-[9px] text-muted-foreground">{{ m.mes.slice(2) }}</span>
                </div>
              </div>
            </div>
          </CardContent>
        </Card>
        <p v-else class="text-sm text-muted-foreground">
          Busca un producto para ver a quién se le compró, cuánto y a qué costo.
        </p>
      </TabsContent>
    </Tabs>

    <!-- Create product dialog -->
    <Dialog :open="!!crearPara" @update:open="(v: boolean) => { if (!v) crearPara = null; }">
      <DialogContent class="max-w-lg">
        <DialogHeader>
          <DialogTitle>Crear producto en el catálogo</DialogTitle>
          <DialogDescription class="text-xs">
            Se crea con stock 0 y queda vinculado a {{ crearPara?.proveedorNombre }}
            <span v-if="crearPara?.codigo">(código {{ crearPara?.codigo }})</span>.
          </DialogDescription>
        </DialogHeader>
        <div class="space-y-3 text-sm">
          <label class="block space-y-1">
            <span class="text-xs text-muted-foreground">Nombre</span>
            <Input v-model="crearForm.nombre" class="h-8 text-xs" />
          </label>
          <div class="grid grid-cols-2 gap-3">
            <label class="block space-y-1">
              <span class="text-xs text-muted-foreground">Código de barras</span>
              <Input v-model="crearForm.codigo" placeholder="Vacío: se genera uno interno" class="h-8 text-xs font-mono" />
            </label>
            <label class="block space-y-1">
              <span class="text-xs text-muted-foreground">Precio de venta</span>
              <Input v-model.number="crearForm.precioVenta" type="number" min="0" step="50" class="h-8 text-xs" />
            </label>
          </div>
          <label class="block space-y-1">
            <span class="text-xs text-muted-foreground">Factor: unidades que se venden por cada unidad que factura el proveedor</span>
            <Input v-model.number="crearForm.factor" type="number" min="0.0001" step="any" class="h-8 text-xs w-32" />
          </label>
          <p class="text-[11px] text-muted-foreground">
            Si vas a vender por unidad o sobre, crea el producto con esa unidad (nombre y precio por unidad) y pon en el factor
            cuántas trae la caja del proveedor.
          </p>
        </div>
        <DialogFooter>
          <Button variant="outline" size="sm" @click="crearPara = null">Cancelar</Button>
          <Button size="sm" :disabled="creando" @click="crear">
            <Loader2 v-if="creando" class="h-3.5 w-3.5 mr-1.5 animate-spin" />Crear y vincular
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  </div>
</template>
