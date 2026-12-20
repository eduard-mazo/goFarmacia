<script setup lang="ts">
import type { ColumnDef, PaginationState, SortingState } from "@tanstack/vue-table";
import { FlexRender, getCoreRowModel, useVueTable } from "@tanstack/vue-table";
import { h, ref, onMounted, onUnmounted, watch, computed, nextTick } from "vue";
import { valueUpdater } from "@/utils";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  Select, SelectContent, SelectItem, SelectTrigger, SelectValue,
} from "@/components/ui/select";
import {
  Dialog, DialogContent, DialogHeader, DialogTitle,
} from "@/components/ui/dialog";
import {
  Popover, PopoverContent, PopoverTrigger,
} from "@/components/ui/popover";
import {
  Alert, AlertDescription, AlertTitle,
} from "@/components/ui/alert";
import {
  Pagination, PaginationContent, PaginationEllipsis,
  PaginationItem, PaginationNext, PaginationPrevious,
} from "@/components/ui/pagination";
import {
  Mail, RefreshCw, ShieldCheck, ShieldOff, Eye,
  Search, Loader2, CheckCircle2, AlertCircle, FolderOpen,
  CalendarDays, ChevronDown, FileSearch, ArrowUpDown, ArrowUp, ArrowDown, Terminal,
  XCircle, Square, History, FileDown,
} from "lucide-vue-next";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { toast } from "vue-sonner";
import { DescargarXML } from "@/../bridge/go/backend/FacturasXMLService";
import { EventsOn, EventsOff } from "@/../bridge/runtime/runtime";
import { backend } from "@/../bridge/go/models";
import {
  EstadoAuth as GmailEstadoAuth, IniciarOAuth2 as GmailIniciarOAuth2,
  RevocarAuth as GmailRevocarAuth,
  SincronizarConOpciones as GmailSincronizarConOpciones,
  EnriquecerDescripciones,
  ObtenerFacturasCompra, ObtenerDetalleFacturaCompra,
  ActualizarEstadoFacturaCompra,
  GetGmailSyncProgress,
  CancelarSync as GmailCancelarSync,
} from "@/../bridge/go/backend/GmailService";
import {
  EstadoAuth as OutlookEstadoAuth, IniciarOAuth2 as OutlookIniciarOAuth2,
  RevocarAuth as OutlookRevocarAuth,
  SincronizarConOpciones as OutlookSincronizarConOpciones,
  GetOutlookSyncProgress,
  CancelarSync as OutlookCancelarSync,
} from "@/../bridge/go/backend/OutlookService";

// ─── Types ───────────────────────────────────────────────────────────────────

interface AuthStatus { authenticated: boolean; credPresent: boolean; configDir: string; tokenPresent?: boolean; authError?: string; }
interface SyncLogEntry { nivel: string; mensaje: string; ts: string; }
// State of the current — or, when running is false, the last — sync run.
// It lives on the server, so the page can be closed/reopened at any time.
interface SyncProgreso {
  proveedor: string; runId: string;
  running: boolean;
  estado: "" | "en_curso" | "completado" | "error" | "cancelado" | "interrumpido";
  fase: string; modo: string; desde: string; hasta: string; origen: string;
  inicio: string; fin: string;
  total: number; procesados: number; nuevas: number; duplicadas: number; errores: number;
  ultimoNro: string; error: string; reauth: boolean; ultimaExitosa: string;
  log: SyncLogEntry[];
}

type SyncModo = "hoy" | "semana" | "mes" | "rango" | "completo";

const MODO_LABELS: Record<SyncModo, string> = {
  hoy:      "Hoy",
  semana:   "Últimos 7 días",
  mes:      "Último mes",
  rango:    "Rango personalizado",
  completo: "Historial completo",
};

// ─── State ───────────────────────────────────────────────────────────────────

type Provider = "gmail" | "outlook";
const activeProvider = ref<Provider>("gmail");

const authGmail   = ref<AuthStatus>({ authenticated: false, credPresent: false, configDir: "" });
const authOutlook = ref<AuthStatus>({ authenticated: false, credPresent: false, configDir: "" });
const auth = computed(() => activeProvider.value === "gmail" ? authGmail.value : authOutlook.value);

// Sync — the run itself happens on the server; this page only mirrors it.
const enriqueciendo = ref(false);
const syncPopoverOpen = ref(false);
const syncModo = ref<SyncModo>("semana");
const syncDesde = ref("");
const syncHasta = ref("");
const syncProgreso = ref<SyncProgreso | null>(null);
const iniciandoSync = ref(false);
const cancelandoSync = ref(false);
const logRef = ref<HTMLElement | null>(null);

const syncing = computed(() => iniciandoSync.value || !!syncProgreso.value?.running);
const syncLog = computed<SyncLogEntry[]>(() => syncProgreso.value?.log ?? []);

const progressFetcher = (p: Provider) => (p === "gmail" ? GetGmailSyncProgress : GetOutlookSyncProgress);

// Progress polling (recursive setTimeout — never accumulates concurrent calls).
// Runs only while a sync is in progress for the provider being shown.
let progressPollTimer: ReturnType<typeof setTimeout> | null = null;
let pollProvider: Provider | null = null;

/** Fetches the server-side state for the active provider and reacts to it. */
async function refreshProgress() {
  const provider = activeProvider.value;
  let p: SyncProgreso;
  try {
    p = (await progressFetcher(provider)()) as unknown as SyncProgreso;
  } catch {
    return;
  }
  if (provider !== activeProvider.value) return; // user switched provider meanwhile
  const prev = syncProgreso.value;
  syncProgreso.value = p;
  if (p.running) {
    showConsole.value = true;
    ensurePolling();
  } else {
    stopProgressPoll();
    // A run we were watching just finished (it may have finished while the
    // tab was hidden — the state comes from the server, nothing is lost).
    if (prev?.running && prev.runId === p.runId) onSyncFinished(p);
  }
  scrollLog();
}

function ensurePolling() {
  if (progressPollTimer !== null && pollProvider === activeProvider.value) return;
  stopProgressPoll();
  pollProvider = activeProvider.value;
  const loop = async () => {
    progressPollTimer = null;
    await refreshProgress();
    if (syncProgreso.value?.running && pollProvider === activeProvider.value && progressPollTimer === null) {
      progressPollTimer = setTimeout(loop, document.hidden ? 5000 : 1000);
    }
  };
  progressPollTimer = setTimeout(loop, 1000);
}

function stopProgressPoll() {
  if (progressPollTimer !== null) {
    clearTimeout(progressPollTimer);
    progressPollTimer = null;
  }
  pollProvider = null;
}

function onSyncFinished(p: SyncProgreso) {
  switch (p.estado) {
    case "completado":
      if (p.nuevas > 0) toast.success(`${p.nuevas} factura(s) nueva(s) importada(s)`);
      else toast.info("Sincronización completada", { description: "Sin facturas nuevas" });
      break;
    case "cancelado":
      toast.info("Sincronización cancelada", { description: `${p.nuevas} nueva(s) importada(s) antes de cancelar` });
      break;
    case "error":
      toast.error("La sincronización falló", { description: p.error });
      if (p.reauth) cargarEstadoAuth();
      break;
  }
  if (p.nuevas > 0) cargarFacturas();
}

const progressPct = computed(() => {
  const p = syncProgreso.value;
  if (!p || p.total === 0) return 0;
  if (p.fase !== "procesando") return 5; // indeterminate-ish while connecting/collecting
  return Math.round((p.procesados / p.total) * 100);
});

// Table
const listaFacturas = ref<backend.FacturaCompra[]>([]);
const totalFacturas = ref(0);
const busqueda = ref("");
const pagination = ref<PaginationState>({ pageIndex: 0, pageSize: 10 });
const sorting = ref<SortingState>([]);

// Console
const showConsole = ref(false);

// Detail dialog
const isDetailOpen = ref(false);
const detailFactura = ref<backend.FacturaCompra | null>(null);
const loadingDetailId = ref<string | null>(null);

// ─── Auth ─────────────────────────────────────────────────────────────────────

const cargarEstadoAuth = async () => {
  const [g, o] = await Promise.all([
    GmailEstadoAuth().catch(() => ({ authenticated: false, credPresent: false, configDir: "" })),
    OutlookEstadoAuth().catch(() => ({ authenticated: false, credPresent: false, configDir: "" })),
  ]);
  authGmail.value = g as AuthStatus;
  authOutlook.value = o as AuthStatus;
};

const providerLabel = computed(() => activeProvider.value === "gmail" ? "Gmail" : "Microsoft");

const conectarProveedor = async () => {
  try {
    const url = activeProvider.value === "gmail"
      ? await GmailIniciarOAuth2()
      : await OutlookIniciarOAuth2();
    if (url) window.open(url, "_blank");
    toast.info("Navegador abierto", {
      description: "Autentica en el navegador. La app detectará el token automáticamente.",
    });
    const poll = setInterval(async () => {
      await cargarEstadoAuth();
      if (auth.value.authenticated) {
        clearInterval(poll);
        toast.success(`${providerLabel.value} conectado correctamente`);
        cargarFacturas();
      }
    }, 2000);
    setTimeout(() => clearInterval(poll), 120_000);
  } catch (e) {
    toast.error("Error al iniciar OAuth2", { description: `${e}` });
  }
};

const desconectarProveedor = async () => {
  if (activeProvider.value === "gmail") {
    await GmailRevocarAuth();
  } else {
    await OutlookRevocarAuth();
  }
  await cargarEstadoAuth();
  toast.info(`Desconectado de ${providerLabel.value}`);
};

// ─── Sync ─────────────────────────────────────────────────────────────────────

const scrollLog = () => {
  nextTick(() => {
    if (logRef.value) logRef.value.scrollTop = logRef.value.scrollHeight;
  });
};

const iniciarSync = async () => {
  if (syncing.value) return;
  syncPopoverOpen.value = false;
  showConsole.value = true;
  iniciandoSync.value = true;
  const provider = activeProvider.value;
  const sincronizar = provider === "gmail" ? GmailSincronizarConOpciones : OutlookSincronizarConOpciones;
  try {
    const resp = await sincronizar({
      modo: syncModo.value,
      desde: syncModo.value === "rango" ? syncDesde.value : "",
      hasta: syncModo.value === "rango" ? syncHasta.value : "",
    });
    if (resp?.status === "en_curso") {
      toast.info("Ya hay una sincronización en curso", { description: "Mostrando su progreso." });
    }
    if (provider === activeProvider.value && resp?.progress) {
      syncProgreso.value = resp.progress as unknown as SyncProgreso;
    }
    // The run continues on the server even if this page is closed.
    ensurePolling();
  } catch (e) {
    toast.error("No se pudo iniciar la sincronización", { description: e instanceof Error ? e.message : String(e) });
    await cargarEstadoAuth();
  } finally {
    iniciandoSync.value = false;
  }
};

const cancelarSync = async () => {
  if (!syncProgreso.value?.running || cancelandoSync.value) return;
  cancelandoSync.value = true;
  try {
    await (activeProvider.value === "gmail" ? GmailCancelarSync() : OutlookCancelarSync());
    await refreshProgress();
  } catch (e) {
    toast.error("No se pudo cancelar", { description: e instanceof Error ? e.message : String(e) });
  } finally {
    cancelandoSync.value = false;
  }
};

const ESTADO_LABEL: Record<string, string> = {
  completado: "Completado",
  error: "Error",
  cancelado: "Cancelado",
  interrumpido: "Interrumpido",
};

const fmtFechaHora = (iso: string) => {
  if (!iso) return "";
  const d = new Date(iso);
  return isNaN(d.getTime()) ? "" : d.toLocaleString("es-CO", { dateStyle: "short", timeStyle: "short" });
};

/** One-line summary of the last finished run, shown in the header. */
const ultimaSyncResumen = computed(() => {
  const p = syncProgreso.value;
  if (!p || p.running || !p.fin) return "";
  const origen = p.origen === "auto" ? "automática" : "manual";
  return `Última sincronización ${origen}: ${fmtFechaHora(p.fin)} · ${ESTADO_LABEL[p.estado] ?? p.estado} · ${p.nuevas} nuevas`;
});

const enriquecerDesdesPDF = async () => {
  if (enriqueciendo.value || syncing.value) return;
  enriqueciendo.value = true;
  try {
    const res = await EnriquecerDescripciones();
    if (res.Enriquecidas > 0) {
      toast.success(`${res.Enriquecidas} descripción(es) actualizadas desde PDF`);
      cargarFacturas();
    } else {
      toast.info("Sin descripciones pendientes de enriquecimiento");
    }
  } catch (e) {
    toast.error("Error al enriquecer desde PDF", { description: `${e}` });
  } finally {
    enriqueciendo.value = false;
  }
};

// ─── Table ────────────────────────────────────────────────────────────────────

const cargarFacturas = async () => {
  try {
    const s = sorting.value[0];
    const sortField = s?.id ?? "";
    const sortDir = s?.desc === false ? "asc" : "desc";
    const resp = await ObtenerFacturasCompra(pagination.value.pageIndex + 1, pagination.value.pageSize, busqueda.value, sortField, sortDir);
    listaFacturas.value = resp.Records ?? [];
    totalFacturas.value = resp.TotalRecords ?? 0;
  } catch (e) {
    toast.error("Error al cargar facturas", { description: `${e}` });
  }
};

const verDetalle = async (factura: backend.FacturaCompra) => {
  loadingDetailId.value = factura.UUID;
  try {
    detailFactura.value = await ObtenerDetalleFacturaCompra(factura.UUID);
    isDetailOpen.value = true;
  } catch (e) {
    toast.error("Error al cargar detalle", { description: `${e}` });
  } finally {
    loadingDetailId.value = null;
  }
};

const descargarXML = async (factura: backend.FacturaCompra) => {
  try {
    await DescargarXML(factura.UUID, `${factura.ProveedorNIT}_${factura.NumeroFactura}`);
  } catch (e) {
    toast.error("No se pudo descargar el XML", { description: String((e as Error).message ?? e) });
  }
};

const cambiarEstado = async (factura: backend.FacturaCompra, estado: string) => {
  await ActualizarEstadoFacturaCompra(factura.UUID, estado);
  cargarFacturas();
};

// ─── Formatting ───────────────────────────────────────────────────────────────

const formatCOP = (v: number) =>
  new Intl.NumberFormat("es-CO", { style: "currency", currency: "COP", maximumFractionDigits: 0 }).format(v);

const formatDate = (s: string) => {
  if (!s) return "—";
  const d = new Date(s);
  return isNaN(d.getTime()) ? s : d.toLocaleDateString("es-CO", { year: "numeric", month: "short", day: "numeric" });
};

const estadoClass: Record<string, string> = {
  PENDIENTE: "bg-yellow-100 text-yellow-800 border-yellow-200",
  PROCESADA: "bg-green-100 text-green-800 border-green-200",
  IGNORADA:  "bg-gray-100 text-gray-500 border-gray-200",
};

const logClass: Record<string, string> = {
  ok:    "text-green-400",
  info:  "text-slate-300",
  warn:  "text-yellow-400",
  error: "text-red-400",
};

// ─── Columns ──────────────────────────────────────────────────────────────────

// Document type metadata for DIAN UBL 2.1 classification
const tipoDocConfig: Record<string, { label: string; class: string }> = {
  "01": { label: "Factura",      class: "bg-blue-50 text-blue-700 border-blue-200" },
  "02": { label: "Fac. Export.", class: "bg-cyan-50 text-cyan-700 border-cyan-200" },
  "91": { label: "Nota Crédito", class: "bg-amber-50 text-amber-700 border-amber-200" },
  "92": { label: "Nota Débito",  class: "bg-orange-50 text-orange-700 border-orange-200" },
};

function sortHeader(label: string) {
  return ({ column }: { column: any }) => h("button", {
    class: "flex items-center gap-1 group/sort text-[10px] font-medium text-muted-foreground hover:text-foreground transition-colors select-none",
    onClick: () => column.toggleSorting(),
  }, [
    label,
    h(column.getIsSorted() === "asc" ? ArrowUp
      : column.getIsSorted() === "desc" ? ArrowDown
      : ArrowUpDown, {
      class: `h-3 w-3 ${column.getIsSorted() ? "text-primary" : "opacity-30 group-hover/sort:opacity-60"}`,
    }),
  ]);
}

const columns: ColumnDef<backend.FacturaCompra>[] = [
  {
    id: "TipoDocumento",
    accessorKey: "TipoDocumento",
    header: "Tipo",
    cell: ({ row }) => {
      const tipo: string = row.getValue("TipoDocumento") || "01";
      const cfg = tipoDocConfig[tipo] ?? { label: tipo, class: "bg-gray-100 text-gray-600 border-gray-200" };
      return h("span", {
        class: `inline-flex px-2 py-0.5 rounded text-[10px] font-medium border whitespace-nowrap ${cfg.class}`,
      }, cfg.label);
    },
  },
  { accessorKey: "NumeroFactura", header: sortHeader("N° Documento") },
  {
    accessorKey: "FechaEmision",
    header: sortHeader("Fecha"),
    cell: ({ row }) => formatDate(row.getValue("FechaEmision")),
  },
  { accessorKey: "ProveedorNombre", header: sortHeader("Proveedor") },
  { accessorKey: "ProveedorNIT", header: "NIT" },
  {
    accessorKey: "Total",
    header: sortHeader("Total"),
    cell: ({ row }) => {
      const tipo: string = row.original.TipoDocumento || "01";
      const isNote91 = tipo === "91";
      const val = row.getValue<number>("Total");
      return h("div", {
        class: `text-right font-medium ${isNote91 ? "text-amber-600" : ""}`,
        title: isNote91 ? "Nota crédito — reduce el total de compras" : "",
      }, isNote91 ? `(${formatCOP(val)})` : formatCOP(val));
    },
  },
  {
    accessorKey: "Estado",
    header: sortHeader("Estado"),
    cell: ({ row }) => {
      const e: string = row.getValue("Estado");
      return h("span", {
        class: `inline-flex px-2 py-0.5 rounded text-[10px] font-medium border ${estadoClass[e] ?? "bg-gray-100 text-gray-600"}`,
      }, e);
    },
  },
  {
    id: "actions",
    cell: ({ row }) => {
      const loading = loadingDetailId.value === row.original.UUID;
      return h(Button, {
        variant: "ghost", class: "h-7 w-7 p-0 opacity-0 group-hover:opacity-100 transition-opacity",
        title: "Ver detalle", disabled: loading,
        onClick: () => verDetalle(row.original),
      }, () => loading
        ? h(Loader2, { class: "w-3.5 h-3.5 animate-spin" })
        : h(Eye, { class: "w-3.5 h-3.5" }));
    },
  },
];

const table = useVueTable({
  get data() { return listaFacturas.value; },
  columns,
  manualPagination: true,
  manualSorting: true,
  getCoreRowModel: getCoreRowModel(),
  get pageCount() { return Math.ceil(totalFacturas.value / pagination.value.pageSize); },
  state: {
    get pagination() { return pagination.value; },
    get sorting() { return sorting.value; },
  },
  onPaginationChange: (u) => valueUpdater(u, pagination),
  onSortingChange: (u) => { valueUpdater(u, sorting); pagination.value.pageIndex = 0; },
  enableMultiSort: false,
});

const pageCount = computed(() => table.getPageCount());
const currentPage = computed({
  get: () => pagination.value.pageIndex + 1,
  set: (p) => table.setPageIndex(p - 1),
});

// ─── Lifecycle ────────────────────────────────────────────────────────────────

// SSE notifications only trigger a re-read of the server state: if an event is
// missed (tab asleep, SSE reconnecting) the polling / visibility refresh still
// shows the real outcome.
const onSyncEvent = (provider: Provider) => () => {
  if (provider === activeProvider.value) refreshProgress();
};

const onVisibilityChange = () => {
  if (!document.hidden) {
    cargarEstadoAuth();
    refreshProgress();
  }
};

onMounted(async () => {
  await cargarEstadoAuth();
  // Load invoices if any provider is authenticated
  if (authGmail.value.authenticated || authOutlook.value.authenticated) cargarFacturas();
  // Re-attach to a sync started earlier (this or another window, or the auto-sync).
  await refreshProgress();

  EventsOn("gmail:sync:start", onSyncEvent("gmail"));
  EventsOn("gmail:sync:result", onSyncEvent("gmail"));
  EventsOn("outlook:sync:start", onSyncEvent("outlook"));
  EventsOn("outlook:sync:result", onSyncEvent("outlook"));
  EventsOn("gmail:auth:error", cargarEstadoAuth);
  EventsOn("outlook:auth:error", cargarEstadoAuth);
  document.addEventListener("visibilitychange", onVisibilityChange);
});

onUnmounted(() => {
  // Only the UI stops listening — the sync keeps running on the server.
  stopProgressPoll();
  EventsOff("gmail:sync:start");
  EventsOff("gmail:sync:result");
  EventsOff("outlook:sync:start");
  EventsOff("outlook:sync:result");
  EventsOff("gmail:auth:error");
  EventsOff("outlook:auth:error");
  document.removeEventListener("visibilitychange", onVisibilityChange);
});

watch(activeProvider, () => {
  stopProgressPoll();
  syncProgreso.value = null;
  refreshProgress();
});

watch(pagination, cargarFacturas, { deep: true });
watch(sorting, cargarFacturas, { deep: true });
let debounce: number;
watch(busqueda, () => {
  clearTimeout(debounce);
  debounce = setTimeout(() => { pagination.value.pageIndex = 0; cargarFacturas(); }, 300);
});
</script>

<template>
  <!-- Detail dialog -->
  <Dialog v-model:open="isDetailOpen">
    <DialogContent class="sm:max-w-[680px] max-h-[80vh] overflow-y-auto">
      <DialogHeader>
        <DialogTitle class="flex items-center gap-2">
          <Mail class="h-4 w-4" />
          {{ tipoDocConfig[detailFactura?.TipoDocumento || '01']?.label ?? 'Documento' }}
          {{ detailFactura?.NumeroFactura }}
        </DialogTitle>
      </DialogHeader>
      <template v-if="detailFactura">
        <!-- Document type banner for notes -->
        <div
          v-if="detailFactura.TipoDocumento === '91' || detailFactura.TipoDocumento === '92'"
          class="flex items-center gap-2 rounded-md px-3 py-2 text-xs"
          :class="detailFactura.TipoDocumento === '91'
            ? 'bg-amber-50 text-amber-700 border border-amber-200'
            : 'bg-orange-50 text-orange-700 border border-orange-200'"
        >
          <span class="font-semibold">
            {{ tipoDocConfig[detailFactura.TipoDocumento]?.label }}
          </span>
          <span v-if="detailFactura.ReferenciaDocumento">
            — referencia a factura: <span class="font-mono font-medium">{{ detailFactura.ReferenciaDocumento }}</span>
          </span>
        </div>

        <div class="grid grid-cols-2 gap-3 text-xs border rounded-lg p-3 bg-muted/30">
          <div>
            <p class="text-muted-foreground">Proveedor</p>
            <p class="font-medium">{{ detailFactura.ProveedorNombre }}</p>
            <p class="text-muted-foreground font-mono">NIT: {{ detailFactura.ProveedorNIT }}</p>
          </div>
          <div>
            <p class="text-muted-foreground">Fecha</p>
            <p class="font-medium">{{ formatDate(detailFactura.FechaEmision) }}</p>
            <p class="text-muted-foreground">Moneda: {{ detailFactura.Moneda }}</p>
          </div>
          <div>
            <p class="text-muted-foreground">Subtotal</p>
            <p class="font-medium">{{ formatCOP(detailFactura.Subtotal) }}</p>
          </div>
          <div>
            <p class="text-muted-foreground">IVA</p>
            <p class="font-medium">{{ formatCOP(detailFactura.IVA) }}</p>
          </div>
          <div class="col-span-2 border-t pt-2">
            <p class="text-muted-foreground text-[10px]">
              {{ detailFactura.TipoDocumento === '91' ? 'TOTAL NOTA CRÉDITO' : detailFactura.TipoDocumento === '92' ? 'TOTAL NOTA DÉBITO' : 'TOTAL FACTURA' }}
            </p>
            <p class="text-lg font-bold"
               :class="detailFactura.TipoDocumento === '91' ? 'text-amber-600' : ''">
              {{ detailFactura.TipoDocumento === '91' ? `(${formatCOP(detailFactura.Total)})` : formatCOP(detailFactura.Total) }}
            </p>
          </div>
        </div>

        <!-- Datos de pedido / pago (lector v2) -->
        <div v-if="detailFactura.OrdenCompra || detailFactura.Remision || detailFactura.FechaVencimientoPago || detailFactura.FormaPago"
             class="flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground">
          <span v-if="detailFactura.FormaPago">Pago: <span class="text-foreground">{{ detailFactura.FormaPago === 'credito' ? 'Crédito' : 'Contado' }}</span></span>
          <span v-if="detailFactura.FechaVencimientoPago">Vence: <span class="text-foreground">{{ detailFactura.FechaVencimientoPago }}</span></span>
          <span v-if="detailFactura.OrdenCompra">Pedido: <span class="text-foreground font-mono">{{ detailFactura.OrdenCompra }}</span></span>
          <span v-if="detailFactura.Remision">Remisión: <span class="text-foreground font-mono">{{ detailFactura.Remision }}</span></span>
        </div>

        <!-- Estado selector -->
        <div class="flex items-center gap-2 mt-1">
          <span class="text-xs text-muted-foreground">Estado:</span>
          <Select
            :model-value="detailFactura.Estado"
            @update:model-value="(v) => { cambiarEstado(detailFactura!, v); detailFactura!.Estado = v; }">
            <SelectTrigger class="h-7 w-36 text-xs"><SelectValue /></SelectTrigger>
            <SelectContent>
              <SelectItem value="PENDIENTE" class="text-xs">Pendiente</SelectItem>
              <SelectItem value="PROCESADA" class="text-xs">Procesada</SelectItem>
              <SelectItem value="IGNORADA"  class="text-xs">Ignorada</SelectItem>
            </SelectContent>
          </Select>
          <Button v-if="detailFactura.TieneXML" variant="outline" size="sm" class="h-7 text-xs ml-auto"
            @click="descargarXML(detailFactura!)">
            <FileDown class="h-3.5 w-3.5 mr-1" />XML
          </Button>
        </div>

        <!-- Line items -->
        <div class="mt-2">
          <p class="text-xs font-medium text-muted-foreground mb-1.5">
            Productos ({{ detailFactura.Detalles?.length ?? 0 }})
          </p>
          <div class="border rounded-lg overflow-hidden">
            <table class="w-full text-xs">
              <thead class="bg-muted border-b">
                <tr>
                  <th class="h-7 px-3 text-left font-medium text-muted-foreground">Descripción</th>
                  <th class="h-7 px-3 text-left font-medium text-muted-foreground">Código</th>
                  <th class="h-7 px-3 text-right font-medium text-muted-foreground">Cant.</th>
                  <th class="h-7 px-3 text-right font-medium text-muted-foreground">P. Unit.</th>
                  <th class="h-7 px-3 text-right font-medium text-muted-foreground">Total</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="det in detailFactura.Detalles" :key="det.UUID"
                  class="border-b last:border-b-0 hover:bg-muted/30">
                  <td class="py-1.5 px-3 max-w-[240px]">
                    <p class="truncate uppercase" :title="det.Descripcion">{{ det.Descripcion }}</p>
                    <p v-if="det.EAN || det.Lote || det.FechaVencimiento || det.CUM || det.Bonificacion"
                       class="flex flex-wrap gap-x-2 text-[10px] text-muted-foreground mt-0.5">
                      <span v-if="det.Bonificacion" class="text-emerald-700 font-medium">Bonificación</span>
                      <span v-if="det.EAN" class="font-mono" title="Código de barras (EAN)">EAN {{ det.EAN }}</span>
                      <span v-if="det.CUM" class="font-mono">CUM {{ det.CUM }}</span>
                      <span v-if="det.Lote">Lote {{ det.Lote }}</span>
                      <span v-if="det.FechaVencimiento">Vence {{ det.FechaVencimiento }}</span>
                    </p>
                  </td>
                  <td class="py-1.5 px-3 font-mono text-muted-foreground">
                    {{ det.CodigoProducto || "—" }}
                    <p v-if="det.CodigoOriginal" class="text-[10px] line-through text-muted-foreground/60"
                       title="Código que tenía antes de la corrección">{{ det.CodigoOriginal }}</p>
                  </td>
                  <td class="py-1.5 px-3 text-right">{{ det.Cantidad }}<span v-if="det.UnidadMedida" class="text-[10px] text-muted-foreground"> {{ det.UnidadMedida }}</span></td>
                  <td class="py-1.5 px-3 text-right">
                    {{ formatCOP(det.PrecioUnitario) }}
                    <p v-if="det.PrecioNeto && Math.abs(det.PrecioNeto - det.PrecioUnitario) > Math.max(1, 0.02 * det.PrecioUnitario)"
                       class="text-[10px] text-emerald-700" title="Costo real por unidad después de descuentos">
                      neto {{ formatCOP(det.PrecioNeto) }}
                    </p>
                  </td>
                  <td class="py-1.5 px-3 text-right font-medium">{{ formatCOP(det.TotalLinea) }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </template>
    </DialogContent>
  </Dialog>

  <div class="flex flex-col h-full">
    <!-- Header -->
    <div class="shrink-0 border-b px-4 py-3 flex items-center justify-between bg-background">
      <div>
        <p class="text-sm font-semibold flex items-center gap-2">
          <Mail class="h-4 w-4" />
          Facturas Electrónicas (DIAN)
        </p>
        <p class="text-xs text-muted-foreground mt-0.5 flex items-center gap-1.5">
          Importadas desde {{ providerLabel }}
          <template v-if="ultimaSyncResumen">
            <span class="text-muted-foreground/40">·</span>
            <button type="button" class="inline-flex items-center gap-1 hover:text-foreground"
              title="Ver el registro de la última sincronización" @click="showConsole = true">
              <History class="h-3 w-3" />{{ ultimaSyncResumen }}
            </button>
          </template>
        </p>
      </div>
      <div class="flex items-center gap-2">
        <!-- Provider selector -->
        <div class="flex items-center rounded-md border bg-muted/40 p-0.5">
          <button
            type="button"
            class="px-2.5 h-6 text-xs rounded transition-colors flex items-center gap-1.5"
            :class="activeProvider === 'gmail' ? 'bg-background shadow-sm text-foreground' : 'text-muted-foreground hover:text-foreground'"
            @click="activeProvider = 'gmail'"
          >
            Gmail
            <span v-if="authGmail.authenticated" class="h-1.5 w-1.5 rounded-full bg-emerald-500" />
          </button>
          <button
            type="button"
            class="px-2.5 h-6 text-xs rounded transition-colors flex items-center gap-1.5"
            :class="activeProvider === 'outlook' ? 'bg-background shadow-sm text-foreground' : 'text-muted-foreground hover:text-foreground'"
            @click="activeProvider = 'outlook'"
          >
            Microsoft
            <span v-if="authOutlook.authenticated" class="h-1.5 w-1.5 rounded-full bg-emerald-500" />
          </button>
        </div>

        <!-- Auth chip -->
        <span class="flex items-center gap-1.5 text-xs px-2.5 py-1 rounded-full border"
          :class="auth.authenticated
            ? 'bg-green-50 text-green-700 border-green-200'
            : 'bg-gray-50 text-gray-500 border-gray-200'">
          <component :is="auth.authenticated ? ShieldCheck : ShieldOff" class="h-3.5 w-3.5" />
          {{ auth.authenticated ? `${providerLabel} conectado` : auth.authError ? "Sesión expirada" : "Sin conexión" }}
        </span>

        <Button v-if="!auth.authenticated" size="sm" class="h-7 text-xs gap-1.5" @click="conectarProveedor">
          <Mail class="h-3.5 w-3.5" />{{ auth.authError ? "Reconectar" : "Conectar" }} {{ providerLabel }}
        </Button>

        <Button v-else variant="ghost" size="sm" class="h-7 text-xs gap-1" :disabled="syncing" @click="desconectarProveedor">
          <ShieldOff class="h-3.5 w-3.5" />Desconectar
        </Button>

        <!-- Sync popover -->
        <Popover v-if="auth.authenticated" v-model:open="syncPopoverOpen">
          <PopoverTrigger as-child>
            <Button size="sm" class="h-7 text-xs gap-1.5" :disabled="syncing">
              <Loader2 v-if="syncing" class="h-3.5 w-3.5 animate-spin" />
              <RefreshCw v-else class="h-3.5 w-3.5" />
              {{ syncing ? "Sincronizando…" : "Sincronizar" }}
              <ChevronDown v-if="!syncing" class="h-3 w-3 opacity-60" />
            </Button>
          </PopoverTrigger>
          <PopoverContent align="end" class="w-72 p-0">
            <div class="border-b px-3 py-2">
              <p class="text-xs font-medium">Opciones de sincronización</p>
              <p class="text-[10px] text-muted-foreground mt-0.5">Elige el rango de correos a revisar</p>
            </div>
            <div class="p-3 space-y-2">
              <!-- Mode selector -->
              <div class="space-y-1">
                <label class="text-[10px] text-muted-foreground font-medium uppercase tracking-wide">Período</label>
                <div class="grid grid-cols-1 gap-1">
                  <button
                    v-for="(label, modo) in MODO_LABELS" :key="modo"
                    @click="syncModo = modo as SyncModo"
                    class="flex items-center gap-2 px-2.5 py-1.5 rounded text-xs transition-colors text-left"
                    :class="syncModo === modo
                      ? 'bg-primary text-primary-foreground'
                      : 'hover:bg-muted text-foreground'">
                    <CalendarDays class="h-3.5 w-3.5 shrink-0" />
                    {{ label }}
                  </button>
                </div>
              </div>

              <!-- Custom range inputs -->
              <template v-if="syncModo === 'rango'">
                <div class="grid grid-cols-2 gap-2">
                  <div class="space-y-1">
                    <label class="text-[10px] text-muted-foreground">Desde</label>
                    <Input v-model="syncDesde" type="date" class="h-7 text-xs" />
                  </div>
                  <div class="space-y-1">
                    <label class="text-[10px] text-muted-foreground">Hasta</label>
                    <Input v-model="syncHasta" type="date" class="h-7 text-xs" />
                  </div>
                </div>
              </template>

              <!-- Warning for completo -->
              <div v-if="syncModo === 'completo'"
                class="flex items-start gap-1.5 text-[10px] text-amber-700 bg-amber-50 border border-amber-200 rounded px-2 py-1.5">
                <AlertCircle class="h-3 w-3 shrink-0 mt-px" />
                Revisará todo el historial de {{ providerLabel }}. Puede tardar varios minutos.
              </div>

              <Button class="w-full h-7 text-xs" @click="iniciarSync">
                <RefreshCw class="h-3.5 w-3.5 mr-1.5" />
                Iniciar — {{ MODO_LABELS[syncModo] }}
              </Button>
            </div>
          </PopoverContent>
        </Popover>

        <!-- Enrich from PDF -->
        <Button
          v-if="auth.authenticated"
          size="sm"
          variant="outline"
          class="h-7 text-xs gap-1.5"
          :disabled="enriqueciendo || syncing"
          @click="enriquecerDesdesPDF"
        >
          <Loader2 v-if="enriqueciendo" class="h-3.5 w-3.5 animate-spin" />
          <FileSearch v-else class="h-3.5 w-3.5" />
          {{ enriqueciendo ? "Enriqueciendo…" : "Enriquecer PDF" }}
        </Button>

        <!-- Terminal / console toggle -->
        <Button
          v-if="auth.authenticated"
          variant="ghost"
          size="sm"
          class="h-7 w-7 p-0"
          :class="showConsole ? 'text-primary' : ''"
          @click="showConsole = !showConsole"
          title="Consola de sincronización"
        >
          <Terminal class="h-3.5 w-3.5" />
        </Button>
      </div>
    </div>

    <!-- Credentials alert — Gmail -->
    <div v-if="activeProvider === 'gmail' && !authGmail.credPresent" class="shrink-0 m-4">
      <Alert>
        <FolderOpen class="h-4 w-4" />
        <AlertTitle>Configura las credenciales de Gmail</AlertTitle>
        <AlertDescription class="text-xs space-y-1">
          <p>Coloca <code class="font-mono bg-muted px-1 rounded">credentials.json</code> en:</p>
          <p class="font-mono bg-muted px-2 py-1 rounded break-all select-all">{{ authGmail.configDir }}</p>
          <p class="text-muted-foreground">Tipo de app: <strong>Desktop</strong>. URI de redirección:
            <code class="font-mono">http://localhost:8094/gmail/oauth2/callback</code></p>
        </AlertDescription>
      </Alert>
    </div>

    <!-- Refresh token rejected: the account must be connected again -->
    <div v-if="auth.authError" class="shrink-0 m-4 mb-0">
      <Alert variant="destructive">
        <AlertCircle class="h-4 w-4" />
        <AlertTitle>Reconecta tu cuenta de {{ providerLabel }}</AlertTitle>
        <AlertDescription class="text-xs space-y-2">
          <p>{{ auth.authError }}</p>
          <p>La sincronización automática está en pausa hasta que vuelvas a conectar la cuenta.</p>
          <Button size="sm" variant="outline" class="h-7 text-xs gap-1.5" @click="conectarProveedor">
            <RefreshCw class="h-3.5 w-3.5" />Reconectar {{ providerLabel }}
          </Button>
        </AlertDescription>
      </Alert>
    </div>

    <!-- Credentials alert — Outlook -->
    <div v-if="activeProvider === 'outlook' && !authOutlook.credPresent" class="shrink-0 m-4">
      <Alert>
        <FolderOpen class="h-4 w-4" />
        <AlertTitle>Configura las credenciales de Microsoft</AlertTitle>
        <AlertDescription class="text-xs space-y-1">
          <p>Coloca <code class="font-mono bg-muted px-1 rounded">outlook_credentials.json</code> en:</p>
          <p class="font-mono bg-muted px-2 py-1 rounded break-all select-all">{{ authOutlook.configDir }}</p>
          <p class="text-muted-foreground">
            Registra una app en <strong>Azure AD</strong> (Microsoft Entra) con permisos
            <code class="font-mono">Mail.Read</code>. URI de redirección:
            <code class="font-mono">http://localhost:8097/outlook/oauth2/callback</code>
          </p>
        </AlertDescription>
      </Alert>
    </div>

    <!-- Real-time sync console -->
    <div v-if="showConsole" class="shrink-0 border-b bg-slate-950 text-slate-200">

      <!-- Progress bar -->
      <div class="h-1 bg-slate-800 relative overflow-hidden">
        <div
          v-if="syncing"
          class="h-full bg-blue-500 transition-all duration-700"
          :class="syncProgreso?.fase !== 'procesando' ? 'animate-pulse' : ''"
          :style="{ width: progressPct + '%' }"
        />
        <div v-else-if="syncProgreso?.estado" class="h-full w-full"
          :class="syncProgreso.estado === 'completado' ? 'bg-green-500'
            : syncProgreso.estado === 'error' ? 'bg-red-500' : 'bg-amber-500'" />
      </div>

      <!-- Status row -->
      <div class="flex items-center gap-3 px-3 py-1.5 border-b border-slate-800 text-xs">
        <Loader2 v-if="syncing || enriqueciendo" class="h-3 w-3 animate-spin text-blue-400 shrink-0" />
        <XCircle v-else-if="syncProgreso?.estado === 'error'" class="h-3 w-3 text-red-400 shrink-0" />
        <AlertCircle v-else-if="syncProgreso?.estado === 'cancelado' || syncProgreso?.estado === 'interrumpido'"
          class="h-3 w-3 text-amber-400 shrink-0" />
        <CheckCircle2 v-else class="h-3 w-3 text-green-400 shrink-0" />

        <template v-if="syncing && syncProgreso">
          <span v-if="syncProgreso.origen === 'auto'" class="font-mono text-slate-500">[auto]</span>
          <!-- Phase: collecting IDs -->
          <template v-if="syncProgreso.fase === 'recolectando'">
            <span class="text-slate-400 font-mono">Recolectando mensajes…</span>
            <span class="font-mono text-blue-400">{{ syncProgreso.total }} encontrados</span>
          </template>
          <!-- Phase: processing -->
          <template v-else-if="syncProgreso.fase === 'procesando'">
            <span class="font-mono text-blue-300">
              {{ syncProgreso.procesados }}<span class="text-slate-600">/</span>{{ syncProgreso.total }}
            </span>
            <span class="font-mono text-green-400">✓ {{ syncProgreso.nuevas }} nuevas</span>
            <span class="font-mono text-slate-500">= {{ syncProgreso.duplicadas }} dup.</span>
            <span v-if="syncProgreso.errores" class="font-mono text-red-400">✗ {{ syncProgreso.errores }}</span>
            <span v-if="syncProgreso.ultimoNro" class="font-mono text-slate-500 truncate max-w-[160px]">
              {{ syncProgreso.ultimoNro }}
            </span>
          </template>
          <!-- Waiting for first poll result -->
          <template v-else>
            <span class="text-slate-400 font-mono">Iniciando sincronización…</span>
          </template>
        </template>

        <!-- Finished (state comes from the server, also after closing the page) or enriching -->
        <template v-else-if="!syncing">
          <span class="text-slate-400 font-mono">
            {{ enriqueciendo ? "Enriqueciendo desde PDF…" : (ESTADO_LABEL[syncProgreso?.estado ?? ""] ?? "Sin sincronizaciones") }}
          </span>
          <span v-if="syncProgreso?.fin && !enriqueciendo" class="font-mono text-slate-500">{{ fmtFechaHora(syncProgreso.fin) }}</span>
          <template v-if="syncProgreso?.estado && !enriqueciendo">
            <span class="font-mono text-slate-300">{{ syncProgreso.total }} revisados</span>
            <span class="font-mono text-green-400">✓ {{ syncProgreso.nuevas }} nuevas</span>
            <span class="font-mono text-slate-500">= {{ syncProgreso.duplicadas }} dup.</span>
            <span v-if="syncProgreso.errores" class="font-mono text-red-400">✗ {{ syncProgreso.errores }} errores</span>
          </template>
        </template>

        <span v-if="!syncing && syncProgreso?.error && syncProgreso.estado !== 'cancelado'"
          class="font-mono text-red-400 truncate" :title="syncProgreso.error">{{ syncProgreso.error }}</span>

        <button v-if="syncProgreso?.running" type="button"
          class="ml-auto inline-flex items-center gap-1 text-slate-400 hover:text-red-300 text-[10px] disabled:opacity-50"
          :disabled="cancelandoSync" @click="cancelarSync">
          <Square class="h-2.5 w-2.5" />{{ cancelandoSync ? "Cancelando…" : "Cancelar" }}
        </button>
        <button v-else-if="!syncing && !enriqueciendo" class="ml-auto text-slate-500 hover:text-slate-300 text-[10px]"
          @click="showConsole = false">Cerrar</button>
      </div>

      <!-- Log lines (live from the server; kept after the run ends) -->
      <div ref="logRef" class="overflow-y-auto max-h-36 px-3 py-1.5 font-mono text-[10px] leading-5 space-y-px">
        <div v-if="syncing && !syncLog.length" class="flex gap-2">
          <span class="text-slate-600 shrink-0 invisible">00:00:00</span>
          <span class="text-slate-500 animate-pulse">▋</span>
        </div>
        <div v-for="(entry, i) in syncLog" :key="i" class="flex gap-2">
          <span class="text-slate-600 shrink-0">{{ entry.ts }}</span>
          <span :class="logClass[entry.nivel] ?? 'text-slate-300'">{{ entry.mensaje }}</span>
        </div>
      </div>
    </div>

    <!-- Toolbar -->
    <div class="shrink-0 border-b px-3 py-2 flex items-center gap-2 bg-muted/10">
      <div class="relative">
        <Search class="absolute left-2 top-1/2 -translate-y-1/2 h-3.5 w-3.5 text-muted-foreground/50 pointer-events-none" />
        <Input v-model="busqueda" class="pl-7 h-7 text-xs w-64"
          placeholder="Buscar por proveedor, NIT o N° factura…" />
      </div>
    </div>

    <!-- Table -->
    <div class="flex-1 overflow-auto">
      <table data-supabase-table class="w-full text-xs border-collapse">
        <thead class="sticky top-0 z-10">
          <tr class="bg-muted border-b">
            <th class="h-9 w-10 px-3 text-[10px] font-normal text-muted-foreground/40 text-center border-r">#</th>
            <th v-for="header in table.getHeaderGroups()[0]?.headers" :key="header.id"
              class="h-9 px-3 text-[10px] font-medium text-muted-foreground text-left border-r last:border-r-0 whitespace-nowrap">
              <FlexRender v-if="!header.isPlaceholder"
                :render="header.column.columnDef.header" :props="header.getContext()" />
            </th>
          </tr>
        </thead>
        <tbody>
          <template v-if="table.getRowModel().rows?.length">
            <tr v-for="(row, idx) in table.getRowModel().rows" :key="row.id"
              class="border-b hover:bg-muted/40 transition-colors group">
              <td class="h-9 px-3 text-center text-[10px] font-mono text-muted-foreground/40 border-r w-10 select-none">
                {{ pagination.pageIndex * pagination.pageSize + idx + 1 }}
              </td>
              <td v-for="cell in row.getVisibleCells()" :key="cell.id"
                class="h-9 px-3 border-r last:border-r-0">
                <FlexRender :render="cell.column.columnDef.cell" :props="cell.getContext()" />
              </td>
            </tr>
          </template>
          <tr v-else>
            <td :colspan="columns.length + 1"
              class="h-32 text-center text-sm text-muted-foreground">
              {{ authGmail.authenticated || authOutlook.authenticated
                ? "No se encontraron facturas de compra."
                : "Conecta Gmail o Microsoft para ver las facturas." }}
            </td>
          </tr>
        </tbody>
      </table>
    </div>

    <!-- Footer -->
    <div class="shrink-0 border-t px-3 py-1.5 flex items-center justify-between bg-background">
      <span class="text-xs text-muted-foreground">{{ totalFacturas }} factura(s) de compra</span>
      <div class="flex items-center gap-3">
        <div class="flex items-center gap-1.5">
          <span class="text-xs text-muted-foreground">Filas</span>
          <Select :model-value="`${table.getState().pagination.pageSize}`"
            @update:model-value="(v) => table.setPageSize(Number(v))">
            <SelectTrigger class="h-7 w-16 text-xs"><SelectValue /></SelectTrigger>
            <SelectContent side="top">
              <SelectItem v-for="s in [10, 25, 50]" :key="s" :value="`${s}`" class="text-xs">{{ s }}</SelectItem>
            </SelectContent>
          </Select>
        </div>
        <Pagination v-if="pageCount > 1" v-model:page="currentPage"
          :total="totalFacturas" :items-per-page="pagination.pageSize" :sibling-count="1" show-edges>
          <PaginationContent v-slot="{ items }">
            <PaginationPrevious class="h-7 w-7" />
            <template v-for="(item, index) in items">
              <PaginationItem v-if="item.type === 'page'" :key="index" :value="item.value" as-child>
                <Button class="w-7 h-7 p-0 text-xs"
                  :variant="item.value === currentPage ? 'default' : 'outline'">
                  {{ item.value }}
                </Button>
              </PaginationItem>
              <PaginationEllipsis v-else :key="item.type" :index="index" />
            </template>
            <PaginationNext class="h-7 w-7" />
          </PaginationContent>
        </Pagination>
      </div>
    </div>
  </div>
</template>
