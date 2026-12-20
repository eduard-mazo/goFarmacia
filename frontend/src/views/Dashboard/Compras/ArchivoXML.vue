<script setup lang="ts">
import { ref, computed, onMounted, onUnmounted } from "vue";
import { Card, CardContent, CardHeader, CardTitle, CardDescription } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { toast } from "vue-sonner";
import { EventsOn, EventsOff } from "@/../bridge/runtime/runtime";
import {
  FileCode2, Play, Square, Loader2, RefreshCw, CheckCircle2, AlertTriangle, ChevronDown, ChevronRight,
} from "lucide-vue-next";
import {
  Progreso, Reporte, Iniciar, Cancelar,
  type ReporteCalidadXML, type CalidadProveedor,
} from "@/../bridge/go/backend/FacturasXMLService";
import type { backend } from "@/../bridge/go/models";

type Progress = backend.GmailSyncProgress;

// ── State ─────────────────────────────────────────────────────────────────────

const progress = ref<Progress | null>(null);
const reporte = ref<ReporteCalidadXML | null>(null);
const loadingReporte = ref(false);
const starting = ref(false);
const showLog = ref(false);

const running = computed(() => !!progress.value?.running);

// ── Formatting ────────────────────────────────────────────────────────────────

const nf = new Intl.NumberFormat("es-CO");
const fmt = (n: number | undefined) => nf.format(n ?? 0);
const pct = (part: number, total: number) => (total > 0 ? Math.round((100 * part) / total) : 0);
const fmtDateTime = (s?: string) =>
  s ? new Date(s).toLocaleString("es-CO", { day: "2-digit", month: "short", hour: "2-digit", minute: "2-digit" }) : "—";
const fmtBytes = (b: number) =>
  b >= 1 << 20 ? `${(b / (1 << 20)).toFixed(1)} MB` : `${Math.max(1, Math.round(b / 1024))} KB`;

const estadoConfig: Record<string, { label: string; class: string }> = {
  en_curso: { label: "En curso", class: "bg-blue-100 text-blue-700 border-blue-200" },
  completado: { label: "Completado", class: "bg-green-100 text-green-700 border-green-200" },
  error: { label: "Con error", class: "bg-red-100 text-red-700 border-red-200" },
  cancelado: { label: "Cancelado", class: "bg-amber-100 text-amber-700 border-amber-200" },
  interrumpido: { label: "Interrumpido", class: "bg-amber-100 text-amber-700 border-amber-200" },
};

const estadoBadge = computed(() => estadoConfig[progress.value?.estado ?? ""] ?? null);

const progressPct = computed(() => {
  const p = progress.value;
  return p && p.total > 0 ? Math.min(100, Math.round((100 * p.procesados) / p.total)) : 0;
});

const pendientes = computed(() => {
  const t = reporte.value?.totales;
  // Documents not yet read by the current parser (with or without XML).
  return t ? Math.max(0, t.facturas - t.reprocesadas) : 0;
});

const logReciente = computed(() => (progress.value?.log ?? []).slice(-60).reverse());

// ── Data loading ──────────────────────────────────────────────────────────────

let pollTimer: ReturnType<typeof setTimeout> | null = null;
let wasRunning = false;

async function refreshProgress() {
  try {
    progress.value = (await Progreso()) as Progress;
  } catch {
    /* keep the last known state */
  }
  const now = running.value;
  if (wasRunning && !now) onFinished();
  wasRunning = now;
  schedulePoll();
}

function schedulePoll() {
  if (pollTimer) clearTimeout(pollTimer);
  pollTimer = null;
  if (!running.value) return;
  pollTimer = setTimeout(refreshProgress, document.hidden ? 5000 : 1000);
}

async function loadReporte() {
  loadingReporte.value = true;
  try {
    reporte.value = await Reporte();
  } catch (e) {
    toast.error("No se pudo cargar el reporte", { description: String((e as Error).message ?? e) });
  } finally {
    loadingReporte.value = false;
  }
}

function onFinished() {
  const p = progress.value;
  if (!p) return;
  if (p.estado === "completado") {
    toast.success("Recuperación terminada", {
      description: `${fmt(p.xmlArchivados)} XML archivados · ${fmt(p.reprocesadas)} reprocesados · ${fmt(p.errores)} errores`,
    });
  } else if (p.estado === "error") {
    toast.error("La recuperación se detuvo", { description: p.error });
  }
  loadReporte();
}

// ── Actions ───────────────────────────────────────────────────────────────────

async function iniciar() {
  starting.value = true;
  try {
    const r = await Iniciar();
    progress.value = r.progress;
    if (r.status === "en_curso") toast.info("Ya estaba en curso — mostrando su progreso");
    wasRunning = true;
    schedulePoll();
  } catch (e) {
    toast.error("No se pudo iniciar", { description: String((e as Error).message ?? e) });
  } finally {
    starting.value = false;
  }
}

async function cancelar() {
  try {
    await Cancelar();
    toast.info("Cancelando… lo ya archivado se conserva");
    refreshProgress();
  } catch (e) {
    toast.error("No se pudo cancelar", { description: String((e as Error).message ?? e) });
  }
}

// ── Lifecycle ─────────────────────────────────────────────────────────────────

const onVisibility = () => {
  if (!document.hidden) refreshProgress();
};
const onServerEvent = () => refreshProgress();

onMounted(async () => {
  await Promise.all([refreshProgress(), loadReporte()]);
  document.addEventListener("visibilitychange", onVisibility);
  EventsOn("facturasxml:sync:start", onServerEvent);
  EventsOn("facturasxml:sync:result", onServerEvent);
});

onUnmounted(() => {
  if (pollTimer) clearTimeout(pollTimer);
  document.removeEventListener("visibilitychange", onVisibility);
  EventsOff("facturasxml:sync:start");
  EventsOff("facturasxml:sync:result");
});

// ── Table ─────────────────────────────────────────────────────────────────────

const columnas: { key: keyof CalidadProveedor; label: string; title: string; base?: "lineas" | "facturas" }[] = [
  { key: "conXml", label: "XML", title: "Documentos con XML archivado", base: "facturas" },
  { key: "codigosCorregidos", label: "Cód. corregido", title: "Líneas cuyo código guardado era un marcador (\"0\", N/A, categoría) y fue corregido", base: "lineas" },
  { key: "sinCodigo", label: "Sin código", title: "Líneas sin un código que identifique el producto", base: "lineas" },
  { key: "conEan", label: "EAN", title: "Líneas con código de barras válido (GS1)", base: "lineas" },
  { key: "eanEnCatalogo", label: "EAN en catálogo", title: "Líneas cuyo EAN existe en productos", base: "lineas" },
  { key: "conCum", label: "CUM", title: "Líneas con CUM", base: "lineas" },
  { key: "conLote", label: "Lote", title: "Líneas con número de lote", base: "lineas" },
  { key: "conVencimiento", label: "Vence", title: "Líneas con fecha de vencimiento", base: "lineas" },
  { key: "bonificaciones", label: "Bonif.", title: "Líneas de bonificación (sin costo)", base: "lineas" },
  { key: "precioNetoDistinto", label: "Neto ≠ lista", title: "Líneas con descuento: el costo real es distinto del precio de lista", base: "lineas" },
  { key: "lineasSinPar", label: "Sin par", title: "Líneas guardadas que no se encontraron en el XML (se dejan como estaban)", base: "lineas" },
];

const resumen = computed(() => {
  const t = reporte.value?.totales;
  if (!t) return [];
  return [
    { label: "Documentos con XML", value: `${fmt(t.conXml)} / ${fmt(t.facturas)}`, sub: `${pct(t.conXml, t.facturas)} %` },
    { label: "Al día (lector v" + (reporte.value?.xmlVersion ?? 2) + ")", value: fmt(t.reprocesadas), sub: `${pct(t.reprocesadas, t.facturas)} % de los documentos` },
    { label: "Códigos corregidos", value: fmt(t.codigosCorregidos), sub: `de ${fmt(t.lineas)} líneas` },
    { label: "Líneas con EAN", value: fmt(t.conEan), sub: `${fmt(t.eanEnCatalogo)} en el catálogo` },
    { label: "Líneas con CUM", value: fmt(t.conCum), sub: `${pct(t.conCum, t.lineas)} %` },
    { label: "Lote / vencimiento", value: `${fmt(t.conLote)} / ${fmt(t.conVencimiento)}`, sub: `${pct(t.conVencimiento, t.lineas)} % con vencimiento` },
    { label: "Bonificaciones", value: fmt(t.bonificaciones), sub: "líneas sin costo" },
    { label: "Precio neto ≠ lista", value: fmt(t.precioNetoDistinto), sub: `${pct(t.precioNetoDistinto, t.lineas)} % de las líneas` },
  ];
});
</script>

<template>
  <div class="p-6 space-y-6 max-w-[1400px] mx-auto">
    <!-- Header -->
    <div class="flex items-start justify-between gap-4">
      <div>
        <h1 class="text-lg font-semibold flex items-center gap-2">
          <FileCode2 class="h-5 w-5" />
          Archivo XML de compras
        </h1>
        <p class="text-sm text-muted-foreground mt-0.5 max-w-3xl">
          Guarda el XML original de cada factura de proveedor y vuelve a leerlo con el lector actual:
          códigos corregidos, EAN, CUM, lote, vencimiento, precio neto y bonificaciones.
          Cantidades, totales, descripciones y estados no se modifican.
        </p>
      </div>
      <Button variant="outline" size="sm" :disabled="loadingReporte" @click="loadReporte">
        <RefreshCw class="h-3.5 w-3.5 mr-1.5" :class="loadingReporte ? 'animate-spin' : ''" />
        Actualizar
      </Button>
    </div>

    <!-- Job card -->
    <Card>
      <CardHeader class="pb-3">
        <div class="flex items-start justify-between gap-4">
          <div>
            <CardTitle class="text-sm font-medium flex items-center gap-2">
              Recuperar XML faltantes y reprocesar
              <Badge v-if="estadoBadge" variant="outline" :class="estadoBadge.class" class="text-[10px] font-medium">
                {{ estadoBadge.label }}
              </Badge>
            </CardTitle>
            <CardDescription class="text-xs mt-1">
              Descarga de Gmail / Microsoft cada correo por su ID guardado. Corre en el servidor:
              puedes cerrar esta ventana y volver; el progreso se conserva.
              <template v-if="!running && reporte && pendientes > 0">
                · <span class="font-medium text-foreground">{{ fmt(pendientes) }}</span> documentos pendientes.
              </template>
            </CardDescription>
          </div>
          <div class="flex gap-2 shrink-0">
            <Button v-if="!running" size="sm" :disabled="starting" @click="iniciar">
              <Loader2 v-if="starting" class="h-3.5 w-3.5 mr-1.5 animate-spin" />
              <Play v-else class="h-3.5 w-3.5 mr-1.5" />
              Iniciar
            </Button>
            <Button v-else size="sm" variant="outline" @click="cancelar">
              <Square class="h-3.5 w-3.5 mr-1.5" />
              Cancelar
            </Button>
          </div>
        </div>
      </CardHeader>
      <CardContent class="space-y-4">
        <template v-if="progress && progress.estado">
          <div v-if="running || progress.total > 0" class="space-y-1.5">
            <div class="flex justify-between text-xs text-muted-foreground">
              <span>
                <Loader2 v-if="running" class="inline h-3 w-3 mr-1 animate-spin" />
                {{ fmt(progress.procesados) }} de {{ fmt(progress.total) }}
              </span>
              <span>{{ progressPct }} %</span>
            </div>
            <div class="h-2 rounded-full bg-muted overflow-hidden">
              <div class="h-full bg-primary transition-all duration-500" :style="{ width: progressPct + '%' }" />
            </div>
          </div>

          <div class="grid grid-cols-2 sm:grid-cols-5 gap-3 text-center">
            <div class="rounded-md border p-2">
              <p class="text-lg font-semibold tabular-nums">{{ fmt(progress.xmlArchivados) }}</p>
              <p class="text-[11px] text-muted-foreground">XML archivados</p>
            </div>
            <div class="rounded-md border p-2">
              <p class="text-lg font-semibold tabular-nums">{{ fmt(progress.reprocesadas) }}</p>
              <p class="text-[11px] text-muted-foreground">Reprocesados</p>
            </div>
            <div class="rounded-md border p-2">
              <p class="text-lg font-semibold tabular-nums">{{ fmt(progress.nuevas) }}</p>
              <p class="text-[11px] text-muted-foreground">Documentos nuevos</p>
            </div>
            <div class="rounded-md border p-2">
              <p class="text-lg font-semibold tabular-nums" :class="progress.errores ? 'text-red-600' : ''">
                {{ fmt(progress.errores) }}
              </p>
              <p class="text-[11px] text-muted-foreground">Errores</p>
            </div>
            <div class="rounded-md border p-2 text-xs flex flex-col justify-center">
              <p><span class="text-muted-foreground">Inicio:</span> {{ fmtDateTime(progress.inicio) }}</p>
              <p><span class="text-muted-foreground">Fin:</span> {{ running ? "—" : fmtDateTime(progress.fin) }}</p>
            </div>
          </div>

          <Alert v-if="progress.error && !running" :variant="progress.estado === 'error' ? 'destructive' : 'default'">
            <AlertTriangle class="h-4 w-4" />
            <AlertTitle class="text-sm">{{ estadoBadge?.label ?? progress.estado }}</AlertTitle>
            <AlertDescription class="text-xs">
              {{ progress.error }}
              <span v-if="progress.reauth"> — reconecta la cuenta en Compras › Facturas Electrónicas.</span>
            </AlertDescription>
          </Alert>

          <div>
            <button class="text-xs text-muted-foreground flex items-center gap-1 hover:text-foreground"
                    @click="showLog = !showLog">
              <component :is="showLog ? ChevronDown : ChevronRight" class="h-3.5 w-3.5" />
              Registro ({{ progress.log?.length ?? 0 }})
            </button>
            <div v-if="showLog" class="mt-2 max-h-72 overflow-y-auto rounded-md border bg-muted/30 p-2 font-mono text-[11px] space-y-0.5">
              <p v-for="(l, i) in logReciente" :key="i"
                 :class="{ 'text-red-600': l.nivel === 'error', 'text-amber-700': l.nivel === 'warn', 'text-green-700': l.nivel === 'ok' }">
                <span class="text-muted-foreground">{{ l.ts }}</span> {{ l.mensaje }}
              </p>
            </div>
          </div>
        </template>
        <p v-else class="text-xs text-muted-foreground">Aún no se ha ejecutado.</p>
      </CardContent>
    </Card>

    <!-- Summary -->
    <div v-if="reporte" class="grid grid-cols-2 lg:grid-cols-4 gap-3">
      <Card v-for="r in resumen" :key="r.label" class="py-0">
        <CardContent class="p-3">
          <p class="text-[11px] text-muted-foreground">{{ r.label }}</p>
          <p class="text-lg font-semibold tabular-nums">{{ r.value }}</p>
          <p class="text-[11px] text-muted-foreground">{{ r.sub }}</p>
        </CardContent>
      </Card>
    </div>

    <!-- Per supplier -->
    <Card v-if="reporte">
      <CardHeader class="pb-3">
        <CardTitle class="text-sm font-medium flex items-center gap-2">
          <CheckCircle2 class="h-4 w-4 text-muted-foreground" />
          Calidad por proveedor
        </CardTitle>
        <CardDescription class="text-xs">
          Líneas de compra por proveedor y qué se pudo identificar. Pasa el cursor sobre cada columna para ver qué cuenta.
          XML archivado: {{ fmtBytes(reporte.xmlBytes) }}.
        </CardDescription>
      </CardHeader>
      <CardContent class="p-0">
        <div class="overflow-x-auto">
          <table class="w-full text-xs">
            <thead class="bg-muted border-y">
              <tr>
                <th class="h-8 px-3 text-left font-medium text-muted-foreground">Proveedor</th>
                <th class="h-8 px-2 text-right font-medium text-muted-foreground">Docs</th>
                <th class="h-8 px-2 text-right font-medium text-muted-foreground">Líneas</th>
                <th v-for="c in columnas" :key="c.key" :title="c.title"
                    class="h-8 px-2 text-right font-medium text-muted-foreground whitespace-nowrap cursor-help">
                  {{ c.label }}
                </th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="p in reporte.proveedores" :key="p.proveedorNit" class="border-b hover:bg-muted/30">
                <td class="px-3 py-1.5">
                  <p class="font-medium truncate max-w-[260px]" :title="p.proveedorNombre">{{ p.proveedorNombre }}</p>
                  <p class="text-[10px] text-muted-foreground font-mono">{{ p.proveedorNit }} · última {{ p.ultimaFactura || "—" }}</p>
                </td>
                <td class="px-2 text-right tabular-nums">{{ fmt(p.facturas) }}</td>
                <td class="px-2 text-right tabular-nums">{{ fmt(p.lineas) }}</td>
                <td v-for="c in columnas" :key="c.key" class="px-2 text-right tabular-nums whitespace-nowrap"
                    :class="{ 'text-muted-foreground/50': !(p[c.key] as number) }">
                  {{ fmt(p[c.key] as number) }}
                  <span v-if="(p[c.key] as number) && c.base" class="text-[10px] text-muted-foreground">
                    {{ pct(p[c.key] as number, p[c.base]) }}%
                  </span>
                </td>
              </tr>
            </tbody>
            <tfoot class="bg-muted/50 font-medium">
              <tr>
                <td class="px-3 py-2">Total</td>
                <td class="px-2 text-right tabular-nums">{{ fmt(reporte.totales.facturas) }}</td>
                <td class="px-2 text-right tabular-nums">{{ fmt(reporte.totales.lineas) }}</td>
                <td v-for="c in columnas" :key="c.key" class="px-2 text-right tabular-nums whitespace-nowrap">
                  {{ fmt(reporte.totales[c.key] as number) }}
                  <span v-if="c.base" class="text-[10px] text-muted-foreground">
                    {{ pct(reporte.totales[c.key] as number, reporte.totales[c.base]) }}%
                  </span>
                </td>
              </tr>
            </tfoot>
          </table>
        </div>
      </CardContent>
    </Card>
  </div>
</template>
