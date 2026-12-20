package handlers

import (
	"net/http"

	"goFarmacia/backend"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
)

// FacturasXMLProgreso returns the state of the current (or last) recovery run.
func FacturasXMLProgreso(s *backend.FacturasXMLService) echo.HandlerFunc {
	return func(c echo.Context) error {
		return c.JSON(http.StatusOK, s.Progreso())
	}
}

// FacturasXMLIniciar starts the recovery / reprocessing job (202, 409 if it is
// already running, 400 if it cannot start).
func FacturasXMLIniciar(s *backend.FacturasXMLService) echo.HandlerFunc {
	return func(c echo.Context) error {
		st, err := s.Iniciar()
		return syncStartResponse(c, st, err)
	}
}

func FacturasXMLCancelar(s *backend.FacturasXMLService) echo.HandlerFunc {
	return func(c echo.Context) error {
		return c.JSON(http.StatusOK, echo.Map{"cancelada": s.Cancelar()})
	}
}

func FacturasXMLReporte(s *backend.FacturasXMLService) echo.HandlerFunc {
	return func(c echo.Context) error {
		rep, err := s.Reporte()
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, rep)
	}
}

// FacturaCompraXML downloads the archived XML of one purchase document.
func FacturaCompraXML(db *backend.Db) echo.HandlerFunc {
	return func(c echo.Context) error {
		if _, err := uuid.Parse(c.Param("uuid")); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, "UUID inválido")
		}
		raw, err := db.ObtenerXMLFactura(c.Param("uuid"))
		if err != nil {
			return err
		}
		if raw == nil {
			return echo.NewHTTPError(http.StatusNotFound, "El documento no tiene XML archivado")
		}
		c.Response().Header().Set("Content-Disposition", `attachment; filename="`+c.Param("uuid")+`.xml"`)
		c.Response().Header().Set("X-Content-Type-Options", "nosniff")
		return c.Blob(http.StatusOK, "application/xml; charset=utf-8", raw)
	}
}
