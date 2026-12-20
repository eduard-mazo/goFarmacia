package backend

// ─────────────────────────────────────────────────────────────────────────────
// Recuperación masiva del XML de los documentos de compra importados antes de
// que el XML se archivara, y reproceso con el lector actual.
//
// Usa el mismo motor que la sincronización (mailSyncRunner): corre en el
// servidor, sobrevive a cerrar la pestaña, se puede cancelar y su último estado
// queda guardado (clave "facturasxml.sync.lastRun").
//
// Cada correo se descarga directamente por el ID guardado en
// facturas_compra.email_message_id (sin búsquedas). El procesamiento es el de
// la sincronización normal: un documento que ya existe recibe su XML y se
// reprocesa; uno que falta (p. ej. el segundo documento de un ZIP que el
// lector anterior no importaba) se importa.
// ─────────────────────────────────────────────────────────────────────────────

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"goFarmacia/internal/processor"
)

const (
	facturasXMLProvider = "facturasxml"
	facturasXMLWorkers  = 4

	refMensaje = "msg|" // msg|gmail:<id>  — download a message
	refFactura = "fac|" // fac|<uuid>      — reprocess an archived XML
)

// FacturasXMLService runs the XML recovery / reprocessing job.
type FacturasXMLService struct {
	db      *Db
	gmail   *GmailService
	outlook *OutlookService
	sync    *mailSyncRunner
}

func NewFacturasXMLService(db *Db, gmail *GmailService, outlook *OutlookService) *FacturasXMLService {
	return &FacturasXMLService{
		db:      db,
		gmail:   gmail,
		outlook: outlook,
		sync:    newMailSyncRunner(facturasXMLProvider, "Archivo XML", db, facturasXMLWorkers),
	}
}

// Startup restores the last run (a run cut by a restart shows as interrupted).
func (s *FacturasXMLService) Startup(_ context.Context) { s.sync.restore() }

// Shutdown cancels a running job (what was done is kept).
func (s *FacturasXMLService) Shutdown() { s.sync.Cancel() }

// Progreso returns the state of the current (or last) run.
func (s *FacturasXMLService) Progreso() GmailSyncProgress { return s.sync.Snapshot() }

// Cancelar stops the running job.
func (s *FacturasXMLService) Cancelar() bool { return s.sync.Cancel() }

// Reporte returns the per-supplier data-quality report.
func (s *FacturasXMLService) Reporte() (ReporteCalidadXML, error) {
	return s.db.ReporteCalidadFacturasXML()
}

// Iniciar starts the job in the background. ErrSyncEnCurso if it is already
// running; an error if a mailbox sync is running (both write the same rows and
// share the API quota).
func (s *FacturasXMLService) Iniciar() (GmailSyncProgress, error) {
	if s.gmail.sync.IsRunning() || s.outlook.sync.IsRunning() {
		return s.sync.Snapshot(), fmt.Errorf("hay una sincronización de correo en curso; espera a que termine")
	}
	return s.sync.Start(SyncOptions{Modo: "xml"}, "manual", s.newSource)
}

func (s *FacturasXMLService) newSource() (mailSource, error) {
	return &xmlBackfillSource{svc: s}, nil
}

// xmlBackfillSource lists the work and dispatches each item to the right
// mailbox. Mailbox connections are opened lazily, once per run.
type xmlBackfillSource struct {
	svc *FacturasXMLService

	mu        sync.Mutex
	gmailSrc  mailSource
	gmailErr  error
	gmailInit bool
	outSrc    mailSource
	outErr    error
	outInit   bool
}

func (x *xmlBackfillSource) ListMessages(ctx context.Context, _ SyncOptions, onFound func(int)) ([]mailMessageRef, error) {
	db := x.svc.db
	var refs []mailMessageRef

	// 1. Messages with at least one document without archived XML (newest first).
	rows, err := db.Query(ctx, `
		SELECT f.email_message_id, MIN(f.numero_factura), COUNT(*)
		FROM facturas_compra f
		WHERE COALESCE(f.email_message_id,'') <> ''
		  AND NOT EXISTS (SELECT 1 FROM facturas_compra_xml x WHERE x.factura_compra_uuid = f.uuid)
		GROUP BY f.email_message_id
		ORDER BY MAX(f.fecha_emision) DESC NULLS LAST`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, numero string
		var n int
		if err := rows.Scan(&id, &numero, &n); err != nil {
			rows.Close()
			return nil, err
		}
		subject := numero
		if n > 1 {
			subject = fmt.Sprintf("%s (+%d)", numero, n-1)
		}
		refs = append(refs, mailMessageRef{ID: refMensaje + id, Subject: subject})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 2. Documents with archived XML read by an older parser.
	rows, err = db.Query(ctx, `
		SELECT f.uuid::text, f.numero_factura
		FROM facturas_compra f
		JOIN facturas_compra_xml x ON x.factura_compra_uuid = f.uuid
		WHERE f.parser_version < $1
		ORDER BY f.fecha_emision DESC NULLS LAST`, processor.ParserVersion)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, numero string
		if err := rows.Scan(&id, &numero); err != nil {
			rows.Close()
			return nil, err
		}
		refs = append(refs, mailMessageRef{ID: refFactura + id, Subject: numero})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	onFound(len(refs))
	return refs, nil
}

func (x *xmlBackfillSource) ProcessMessage(ctx context.Context, ref mailMessageRef) (mr msgProcessResult) {
	switch {
	case strings.HasPrefix(ref.ID, refFactura):
		return x.reprocesar(strings.TrimPrefix(ref.ID, refFactura), ref.Subject)
	case strings.HasPrefix(ref.ID, refMensaje):
		return x.descargar(ctx, strings.TrimPrefix(ref.ID, refMensaje), ref.Subject)
	}
	mr.errMsg = "referencia desconocida: " + ref.ID
	return
}

func (x *xmlBackfillSource) reprocesar(facturaUUID, numero string) (mr msgProcessResult) {
	res, err := x.svc.db.ReprocesarFacturaCompra(facturaUUID)
	if err != nil {
		mr.errMsg = fmt.Sprintf("reprocesar %s: %v", numero, err)
		return
	}
	mr.reprocesadas = 1
	mr.logs = append(mr.logs, SyncLogEntry{Nivel: "info", Mensaje: fmt.Sprintf(
		"  ↻ %s — %d/%d líneas emparejadas, %d códigos corregidos",
		numero, res.Emparejadas, res.Lineas, res.CodigosCorregid)})
	return
}

func (x *xmlBackfillSource) descargar(ctx context.Context, messageID, subject string) msgProcessResult {
	provider, bare := "gmail", messageID
	if i := strings.IndexByte(messageID, ':'); i >= 0 {
		provider, bare = messageID[:i], messageID[i+1:]
	}
	src, err := x.source(provider)
	if err != nil {
		var mr msgProcessResult
		if isReauthError(err) {
			mr.fatal = err
		} else {
			mr.errMsg = fmt.Sprintf("%s (%s): %v", subject, provider, err)
		}
		return mr
	}
	mr := src.ProcessMessage(ctx, mailMessageRef{ID: bare, Subject: subject})
	if mr.fatal == nil && mr.errMsg == "" && mr.nuevas == 0 && mr.duplicadas == 0 && ctx.Err() == nil {
		// Deleted from the mailbox, or the ZIP is no longer attached.
		mr.errMsg = fmt.Sprintf("%s: el correo ya no está en el buzón o no tiene ZIP", subject)
	}
	return mr
}

// source returns the mailbox connection for a provider, opening it once.
func (x *xmlBackfillSource) source(provider string) (mailSource, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	switch provider {
	case "gmail":
		if !x.gmailInit {
			x.gmailInit = true
			if !x.svc.gmail.EstadoAuth().Authenticated {
				x.gmailErr = errors.New("Gmail no está conectado")
			} else {
				x.gmailSrc, x.gmailErr = x.svc.gmail.newSource()
			}
		}
		return x.gmailSrc, x.gmailErr
	case "outlook":
		if !x.outInit {
			x.outInit = true
			if !x.svc.outlook.EstadoAuth().Authenticated {
				x.outErr = errors.New("Microsoft no está conectado")
			} else {
				x.outSrc, x.outErr = x.svc.outlook.newSource()
			}
		}
		return x.outSrc, x.outErr
	}
	return nil, fmt.Errorf("proveedor de correo desconocido %q", provider)
}
