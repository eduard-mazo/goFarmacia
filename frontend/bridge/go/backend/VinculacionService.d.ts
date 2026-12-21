export interface VinculacionProveedor { nit: string; nombre: string; lineas: number; vinculadas: number; ignoradas: number; pendientes: number }
export interface VinculacionResumen {
  meses: number; lineas: number; vinculadas: number; ignoradas: number;
  porOrigen: Record<string, number>; pares: number; confirmados: number; automaticos: number; productos: number;
  proveedores: VinculacionProveedor[];
}
export interface SugerenciaProducto { productoUuid: string; nombre: string; codigo: string; precioVenta: number; puntaje: number; confianza: "alta" | "media" | "baja" | "ninguna"; factor: number }
export interface PendienteVinculo {
  proveedorNit: string; proveedorNombre: string; clave: string; codigo: string; descripcion: string;
  ean: string; cum: string; unidadMedida: string; lineas: number; pedidos: number; unidades: number;
  ultimaCompra: string; ultimoCosto: number; sugerencias: SugerenciaProducto[]; factorSugerido: number;
}
export interface PendientesPagina { total: number; items: PendienteVinculo[] }
export interface VinculoDecision { proveedorNit: string; clave: string; productoUuid: string; factor: number; origen: "nombre" | "manual" | "nuevo" }
export interface CompraProveedor {
  nit: string; nombre: string; pedidos: number; unidades: number; unidadesProd: number;
  costoTipico: number; costoUnidad: number; ultimoCosto: number; ultimaCompra: string; codigos: string[] | null;
}
export interface ComprasProducto {
  productoUuid: string; nombre: string; codigo: string; precioVenta: number; meses: number;
  proveedores: CompraProveedor[]; mensual: { mes: string; unidades: number; pedidos: number }[];
}

export function Resumen(meses?: number): Promise<VinculacionResumen>;
export function Pendientes(f: { meses?: number; proveedor?: string; q?: string; limite?: number; desde?: number }): Promise<PendientesPagina>;
export function Confirmar(vinculos: VinculoDecision[]): Promise<{ lineas: number }>;
export function Ignorar(proveedorNit: string, clave: string): Promise<{ lineas: number }>;
export function Desvincular(proveedorNit: string, clave: string): Promise<{ lineas: number }>;
export function CrearProducto(req: { proveedorNit: string; clave: string; nombre: string; codigo: string; precioVenta: number; factor: number }): Promise<{ producto: { UUID: string; Nombre: string; Codigo: string }; lineas: number }>;
export function Recalcular(): Promise<{ directas: number; aprendidas: number; porPar: number; porCum: number; duracionMs: number }>;
export function ComprasDeProducto(uuid: string, meses?: number): Promise<ComprasProducto>;
