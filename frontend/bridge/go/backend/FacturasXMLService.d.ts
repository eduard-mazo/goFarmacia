import { backend } from "../models";

export interface CalidadProveedor {
  proveedorNit: string;
  proveedorNombre: string;
  facturas: number;
  conXml: number;
  reprocesadas: number;
  lineas: number;
  lineasSinPar: number;
  codigosCorregidos: number;
  sinCodigo: number;
  conEan: number;
  eanEnCatalogo: number;
  conCum: number;
  conLote: number;
  conVencimiento: number;
  bonificaciones: number;
  precioNetoDistinto: number;
  ultimaFactura: string;
}

export interface ReporteCalidadXML {
  proveedores: CalidadProveedor[];
  totales: CalidadProveedor;
  xmlBytes: number;
  xmlVersion: number;
}

export function Progreso(): Promise<backend.GmailSyncProgress>;
export function Reporte(): Promise<ReporteCalidadXML>;
export function Cancelar(): Promise<{ cancelada: boolean }>;
export function Iniciar(): Promise<{ status: "iniciado" | "en_curso"; progress: backend.GmailSyncProgress; message?: string }>;
export function DescargarXML(uuid: string, nombre?: string): Promise<void>;
