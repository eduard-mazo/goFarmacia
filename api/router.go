package api

import (
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/labstack/echo/v4"
	echomw "github.com/labstack/echo/v4/middleware"
	"goFarmacia/api/handlers"
	apimw "goFarmacia/api/middleware"
	"goFarmacia/backend"

	"golang.org/x/time/rate"
)

func NewRouter(
	db *backend.Db,
	gmail *backend.GmailService,
	bancolombia *backend.BancolombiaService,
	drive *backend.DriveBackupService,
	outlook *backend.OutlookService,
	facturasXML *backend.FacturasXMLService,
	assets embed.FS,
) *echo.Echo {
	e := echo.New()
	e.HideBanner = true

	// Mask internal (5xx) errors from clients: log the detail server-side and
	// return a generic message. Intentional 4xx messages (validation, auth) are
	// preserved so the UI can still show them.
	e.HTTPErrorHandler = func(err error, c echo.Context) {
		if c.Response().Committed {
			return
		}
		code := http.StatusInternalServerError
		msg := "Error interno del servidor"
		if he, ok := err.(*echo.HTTPError); ok {
			code = he.Code
			if code < http.StatusInternalServerError {
				msg = fmt.Sprintf("%v", he.Message)
			}
		}
		if code >= http.StatusInternalServerError {
			db.Log.Errorf("[HTTP %d] %s %s — %v", code, c.Request().Method, c.Request().URL.Path, err)
		}
		if c.Request().Method == http.MethodHead {
			_ = c.NoContent(code)
			return
		}
		_ = c.JSON(code, echo.Map{"message": msg})
	}

	e.Use(echomw.Recover())
	e.Use(echomw.GzipWithConfig(echomw.GzipConfig{Level: 5}))

	// CORS is OFF by default: the SPA is served same-origin by this server, so no
	// CORS headers are needed. Set ALLOWED_ORIGINS (comma-separated) only if the
	// API must be reached from a different origin (e.g. a separate dev server).
	if origins := strings.TrimSpace(os.Getenv("ALLOWED_ORIGINS")); origins != "" {
		e.Use(echomw.CORSWithConfig(echomw.CORSConfig{
			AllowOrigins: strings.Split(origins, ","),
			AllowMethods: []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions},
			AllowHeaders: []string{echo.HeaderContentType, echo.HeaderAuthorization},
		}))
	}

	// Brute-force throttle for authentication endpoints (per client IP):
	// ~5 quick attempts, then 1 every 2s.
	authLimiter := echomw.RateLimiterWithConfig(echomw.RateLimiterConfig{
		Store: echomw.NewRateLimiterMemoryStoreWithConfig(echomw.RateLimiterMemoryStoreConfig{
			Rate:      rate.Every(2 * time.Second),
			Burst:     5,
			ExpiresIn: 3 * time.Minute,
		}),
	})

	api := e.Group("/api")

	// ── public ──────────────────────────────────────────────────────────────
	pub := api.Group("")

	// auth (rate-limited to throttle credential/OTP brute-force)
	pub.POST("/auth/login", handlers.Login(db), authLimiter)
	pub.POST("/auth/verify-mfa", handlers.VerifyMFA(db), authLimiter)

	// db setup status (pre-login, read-only) — needed to render the setup screen.
	// The mutating endpoints (configurar-db / test-connection) live in the admin
	// group below: during genuine first-run they are reachable via the in-memory
	// setup-admin token; once configured they require a real admin.
	pub.GET("/config/db-status", handlers.GetDBStatus(db))
	pub.GET("/config/setup-mode", handlers.IsSetupMode(db))

	// SSE — authenticated inside the handler via ?token= (EventSource can't set headers)
	pub.GET("/events", handlers.SSEHandler(db))

	// ── protected (any authenticated user) ────────────────────────────────────
	priv := api.Group("", apimw.JWTAuth(db))

	// ── admin only (authenticated + role "admin") ─────────────────────────────
	admin := api.Group("", apimw.JWTAuth(db), apimw.RequireRole("admin"))

	// account creation — admin only. The first account is bootstrapped on first
	// run via the setup-admin token (role "admin"); RegistrarVendedor makes the
	// very first vendedor an admin and the rest cajeros.
	admin.POST("/auth/register", handlers.Register(db))

	// db setup mutations — admin only (bootstrap via setup-admin token on first run)
	admin.POST("/config/configurar-db", handlers.ConfigurarDB(db))
	admin.POST("/config/test-connection", handlers.TestDBConnection(db))

	// auth extras
	priv.POST("/auth/setup-mfa", handlers.SetupMFA(db))
	priv.POST("/auth/enable-mfa", handlers.EnableMFA(db))

	// productos
	// reads for any user; POS can create products inline; edits/deletes/bulk-stock admin-only
	priv.GET("/productos", handlers.ObtenerProductosPaginado(db))
	priv.GET("/productos/:uuid", handlers.ObtenerProductoPorUUID(db))
	priv.GET("/productos/:uuid/historial-stock", handlers.ObtenerHistorialStock(db))
	priv.POST("/productos", handlers.RegistrarProducto(db)) // POS inline create
	admin.PUT("/productos/:uuid", handlers.ActualizarProducto(db))
	admin.DELETE("/productos/:uuid", handlers.EliminarProducto(db))
	admin.PUT("/productos/stock/masivo", handlers.ActualizarStockMasivo(db))

	// clientes
	// read for any user (POS selects customers); mutations admin-only
	priv.GET("/clientes", handlers.ObtenerClientesPaginado(db))
	admin.POST("/clientes", handlers.RegistrarCliente(db))
	admin.PUT("/clientes/:uuid", handlers.ActualizarCliente(db))
	admin.DELETE("/clientes/:uuid", handlers.EliminarCliente(db))

	// vendedores
	priv.GET("/vendedores", handlers.ObtenerVendedoresPaginado(db))
	priv.PUT("/vendedores/:uuid/perfil", handlers.ActualizarPerfilVendedor(db)) // self profile (any user)
	admin.PUT("/vendedores/:uuid", handlers.ActualizarVendedor(db))             // changes roles → admin only
	admin.DELETE("/vendedores/:uuid", handlers.EliminarVendedor(db))            // admin only

	// proveedores
	// reads for any user; mutations admin-only
	priv.GET("/proveedores", handlers.ObtenerProveedoresPaginado(db))
	priv.GET("/proveedores/estadisticas", handlers.ObtenerProveedoresConEstadisticas(db))
	priv.GET("/proveedores/resumen-compras", handlers.ObtenerResumenCompras(db))
	priv.GET("/proveedores/:nit/top-productos", handlers.ObtenerTopProductosDeProveedor(db))
	admin.POST("/proveedores", handlers.CrearProveedor(db))
	admin.PUT("/proveedores/:uuid", handlers.ActualizarProveedor(db))
	admin.DELETE("/proveedores/:uuid", handlers.EliminarProveedor(db))
	admin.POST("/proveedores/sincronizar", handlers.SincronizarProveedoresDesdeFacturas(db))

	// facturas venta
	priv.GET("/facturas", handlers.ObtenerFacturasPaginado(db))
	priv.GET("/facturas/:uuid", handlers.ObtenerDetalleFactura(db))
	priv.POST("/facturas/venta", handlers.RegistrarVenta(db))

	// facturas compra
	priv.GET("/facturas-compra", handlers.ObtenerFacturasCompraPaginado(db))
	priv.GET("/facturas-compra/:uuid", handlers.ObtenerDetalleFacturaCompra(db))
	priv.PUT("/facturas-compra/:uuid/estado", handlers.ActualizarEstadoFacturaCompra(db))

	// transferencias
	priv.GET("/transferencias", handlers.ObtenerTransferenciasPaginado(db))
	priv.GET("/transferencias/buscar-facturas", handlers.BuscarFacturasVenta(db))

	// dashboard
	priv.GET("/dashboard", handlers.ObtenerDatosDashboard(db))
	priv.GET("/dashboard/fechas-ventas", handlers.ObtenerFechasConVentas(db))
	priv.GET("/dashboard/resumen-inventario", handlers.ObtenerResumenInventario(db))
	priv.GET("/dashboard/reporte-ventas", handlers.ObtenerReporteVentasRango(db))

	// admin (role "admin" enforced by the admin group)
	admin.GET("/admin/tablas", handlers.GetTablas(db))
	admin.GET("/admin/tablas/:name", handlers.GetDatosTabla(db))
	admin.GET("/admin/tablas/:name/esquema", handlers.GetEsquemaTabla(db))
	admin.GET("/admin/tablas/:name/export/csv", handlers.ExportarTablaCSV(db))
	admin.GET("/admin/tablas/:name/export/sql", handlers.ExportarTablaSQL(db))
	admin.GET("/admin/export/bd-sql", handlers.ExportarBDSQL(db))
	admin.POST("/admin/tablas/:name/import/csv", handlers.ImportarTablaCSV(db))
	admin.PUT("/admin/tablas/:name/rows/:pk", handlers.ActualizarFilaTabla(db))
	admin.DELETE("/admin/tablas/:name/rows/:pk", handlers.EliminarFilaTabla(db))
	admin.POST("/admin/tablas/:name/action", handlers.AdminTableAction(db))
	admin.POST("/admin/reset", handlers.ResetearTodaLaData(db))
	admin.POST("/admin/normalizar-stock", handlers.NormalizarStock(db))
	admin.GET("/admin/settings/:key", handlers.GetSetting(db))
	admin.PUT("/admin/settings/:key", handlers.SetSetting(db))

	// ── integrations (Gmail / Outlook / Bancolombia / Drive) ──────────────────
	// Admin only, matching the UI (every integration screen is role "admin").
	// These endpoints expose OAuth client secrets, delete data in bulk and can
	// restore (DROP + replace) the whole database, so cajeros must not reach them.

	// gmail
	admin.GET("/gmail/auth", handlers.GmailEstadoAuth(gmail))
	admin.POST("/gmail/auth/iniciar", handlers.GmailIniciarOAuth2(gmail))
	admin.DELETE("/gmail/auth", handlers.GmailRevocarAuth(gmail))
	admin.GET("/gmail/config-dir", handlers.GmailConfigDir(gmail))
	admin.GET("/gmail/credenciales", handlers.GmailObtenerCredenciales(gmail))
	admin.PUT("/gmail/credenciales", handlers.GmailGuardarCredenciales(gmail))
	admin.GET("/gmail/sync/progress", handlers.GmailGetSyncProgress(gmail))
	admin.POST("/gmail/sync", handlers.GmailSincronizarFacturas(gmail))
	admin.POST("/gmail/sync/opciones", handlers.GmailSincronizarConOpciones(gmail))
	admin.POST("/gmail/sync/cancelar", handlers.GmailCancelarSync(gmail))
	admin.GET("/gmail/facturas-compra", handlers.GmailObtenerFacturasCompra(gmail))
	admin.GET("/gmail/facturas-compra/:uuid", handlers.GmailObtenerDetalleFacturaCompra(gmail))
	admin.PUT("/gmail/facturas-compra/:uuid/estado", handlers.GmailActualizarEstadoFacturaCompra(gmail))
	admin.GET("/gmail/proveedores/estadisticas", handlers.GmailObtenerProveedoresConEstadisticas(gmail))
	admin.GET("/gmail/proveedores/:nit/top-productos", handlers.GmailObtenerTopProductosDeProveedor(gmail))
	admin.GET("/gmail/proveedores/resumen-compras", handlers.GmailObtenerResumenCompras(gmail))
	admin.POST("/gmail/proveedores/sincronizar", handlers.GmailSincronizarProveedoresDesdeFacturas(gmail))
	// archivo XML de compras: recuperación masiva, reproceso y reporte de calidad
	admin.GET("/facturas-xml/progreso", handlers.FacturasXMLProgreso(facturasXML))
	admin.POST("/facturas-xml/recuperar", handlers.FacturasXMLIniciar(facturasXML))
	admin.POST("/facturas-xml/cancelar", handlers.FacturasXMLCancelar(facturasXML))
	admin.GET("/facturas-xml/reporte", handlers.FacturasXMLReporte(facturasXML))
	admin.GET("/facturas-compra/:uuid/xml", handlers.FacturaCompraXML(db))

	// Vinculación de líneas de compra con productos del catálogo
	admin.GET("/vinculacion/resumen", handlers.VinculacionResumen(db))
	admin.GET("/vinculacion/pendientes", handlers.VinculacionPendientes(db))
	admin.POST("/vinculacion/confirmar", handlers.VinculacionConfirmar(db))
	admin.POST("/vinculacion/ignorar", handlers.VinculacionIgnorar(db))
	admin.POST("/vinculacion/desvincular", handlers.VinculacionDesvincular(db))
	admin.POST("/vinculacion/crear-producto", handlers.VinculacionCrearProducto(db))
	admin.POST("/vinculacion/recalcular", handlers.VinculacionRecalcular(db))
	admin.GET("/productos/:uuid/compras", handlers.ComprasDeProducto(db))

	admin.GET("/gmail/auto-sync", handlers.GmailGetAutoSync(gmail))
	admin.PUT("/gmail/auto-sync", handlers.GmailSetAutoSync(gmail))

	// outlook (Microsoft Graph)
	admin.GET("/outlook/auth", handlers.OutlookEstadoAuth(outlook))
	admin.POST("/outlook/auth/iniciar", handlers.OutlookIniciarOAuth2(outlook))
	admin.DELETE("/outlook/auth", handlers.OutlookRevocarAuth(outlook))
	admin.GET("/outlook/credenciales", handlers.OutlookObtenerCredenciales(outlook))
	admin.PUT("/outlook/credenciales", handlers.OutlookGuardarCredenciales(outlook))
	admin.GET("/outlook/sync/progress", handlers.OutlookGetSyncProgress(outlook))
	admin.POST("/outlook/sync/opciones", handlers.OutlookSincronizarConOpciones(outlook))
	admin.POST("/outlook/sync/cancelar", handlers.OutlookCancelarSync(outlook))
	admin.GET("/outlook/auto-sync", handlers.OutlookGetAutoSync(outlook))
	admin.PUT("/outlook/auto-sync", handlers.OutlookSetAutoSync(outlook))

	// unified sync dashboard
	admin.GET("/sync/status", handlers.SyncStatus(gmail, outlook, drive, bancolombia))
	admin.PUT("/sync/:id/enabled", handlers.SetSyncEnabled(gmail, outlook, drive, bancolombia))

	// bancolombia
	admin.GET("/bancolombia/auth", handlers.BancolombiaEstadoAuth(bancolombia))
	admin.POST("/bancolombia/auth/iniciar", handlers.BancolombiaIniciarOAuth2(bancolombia))
	admin.DELETE("/bancolombia/auth", handlers.BancolombiaRevocarAuth(bancolombia))
	admin.GET("/bancolombia/sync/progress", handlers.BancolombiaGetSyncProgress(bancolombia))
	admin.POST("/bancolombia/sync", handlers.BancolombiaVerificarAhora(bancolombia))
	admin.POST("/bancolombia/sync/periodo", handlers.BancolombiaSincronizarConPeriodo(bancolombia))
	admin.GET("/bancolombia/transferencias", handlers.BancolombiaObtenerTransferencias(bancolombia))
	admin.PUT("/bancolombia/transferencias/:uuid/leida", handlers.BancolombiaMarcarLeida(bancolombia))
	admin.PUT("/bancolombia/transferencias/todas-leidas", handlers.BancolombiaMarcarTodasLeidas(bancolombia))
	admin.GET("/bancolombia/transferencias/no-leidas", handlers.BancolombiaContarNoLeidas(bancolombia))
	admin.DELETE("/bancolombia/transferencias/:uuid", handlers.BancolombiaEliminarTransferencia(bancolombia))
	admin.DELETE("/bancolombia/transferencias", handlers.BancolombiaEliminarTransferencias(bancolombia))
	admin.PUT("/bancolombia/transferencias/:uuid/vincular", handlers.BancolombiaVincularFactura(bancolombia))
	admin.PUT("/bancolombia/transferencias/:uuid/desvincular", handlers.BancolombiaDesvincularFactura(bancolombia))
	admin.GET("/bancolombia/buscar-facturas", handlers.BancolombiaBuscarFacturasVenta(bancolombia))
	admin.GET("/bancolombia/auto-polling", handlers.BancolombiaGetAutoPolling(bancolombia))
	admin.PUT("/bancolombia/auto-polling", handlers.BancolombiaSetAutoPolling(bancolombia))

	// pos (thermal printer — server-side USB access)
	priv.GET("/pos/verificar", handlers.VerificarImpresora(db))
	priv.POST("/pos/imprimir", handlers.ImprimirRecibo(db))
	// Cap the upload: a receipt image is tiny, so an 8 MB ceiling is generous
	// while preventing an unbounded body from being buffered into memory.
	priv.POST("/pos/imprimir-imagen", handlers.ImprimirImagen(db), echomw.BodyLimit("8M"))

	// drive
	admin.GET("/drive/auth", handlers.DriveEstadoAuth(drive))
	admin.POST("/drive/auth/iniciar", handlers.DriveIniciarOAuth2(drive))
	admin.DELETE("/drive/auth", handlers.DriveRevocarAuth(drive))
	admin.GET("/drive/auto-backup", handlers.DriveGetAutoBackup(drive))
	admin.PUT("/drive/auto-backup", handlers.DriveSetAutoBackup(drive))
	admin.POST("/drive/backup", handlers.DriveEjecutarBackupAhora(drive))
	admin.GET("/drive/backups", handlers.DriveListarBackups(drive))
	admin.DELETE("/drive/backups/:fileID", handlers.DriveEliminarBackup(drive))
	admin.POST("/drive/backups/:fileID/restore", handlers.DriveRestaurarBackup(drive))

	// static frontend — embedded SPA (must be last)
	distFS, _ := fs.Sub(assets, "frontend/dist")
	fileServer := http.FileServer(http.FS(distFS))
	// Real static assets (hashed filenames in /assets/) served directly
	// HEAD is registered alongside GET because Echo does not map HEAD to GET
	// routes automatically (curl -I, uptime checks and link checkers use it).
	staticMethods := []string{http.MethodGet, http.MethodHead}
	e.Match(staticMethods, "/assets/*", echo.WrapHandler(fileServer))
	// All other paths: serve the embedded file when it exists (favicons,
	// manifest, robots.txt, …); otherwise fall back to index.html so Vue
	// Router can handle the client-side route.
	e.Match(staticMethods, "/*", func(c echo.Context) error {
		if reqPath := strings.TrimPrefix(c.Request().URL.Path, "/"); reqPath != "" {
			if f, err := distFS.Open(reqPath); err == nil {
				info, statErr := f.Stat()
				_ = f.Close()
				if statErr == nil && !info.IsDir() {
					fileServer.ServeHTTP(c.Response(), c.Request())
					return nil
				}
			}
		}
		idx, err := assets.ReadFile("frontend/dist/index.html")
		if err != nil {
			return echo.NewHTTPError(http.StatusNotFound, "frontend not built")
		}
		return c.HTMLBlob(http.StatusOK, idx)
	})

	return e
}
