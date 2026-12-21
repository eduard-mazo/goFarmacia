package handlers

import (
	"errors"
	"net/http"
	"strconv"

	apimw "goFarmacia/api/middleware"
	"goFarmacia/backend"

	"github.com/labstack/echo/v4"
)

func vinculoErr(err error) error {
	if errors.Is(err, backend.ErrVinculoInvalido) {
		return echo.NewHTTPError(http.StatusBadRequest, err.Error())
	}
	return err
}

func mesesParam(c echo.Context, def int) int {
	if v, err := strconv.Atoi(c.QueryParam("meses")); err == nil && v >= 0 && v <= 120 {
		return v
	}
	return def
}

func usuarioUUID(c echo.Context) string {
	if cl := apimw.GetClaims(c); cl != nil {
		return cl.UserUUID
	}
	return ""
}

// VinculacionResumen: coverage of purchase lines linked to catalog products.
func VinculacionResumen(db *backend.Db) echo.HandlerFunc {
	return func(c echo.Context) error {
		r, err := db.ResumenVinculacion(c.Request().Context(), mesesParam(c, 12))
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, r)
	}
}

// VinculacionPendientes: the review queue, with suggestions.
func VinculacionPendientes(db *backend.Db) echo.HandlerFunc {
	return func(c echo.Context) error {
		var f backend.PendientesFiltro
		if err := (&echo.DefaultBinder{}).BindQueryParams(c, &f); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		if c.QueryParam("meses") == "" {
			f.Meses = 12
		}
		p, err := db.ObtenerPendientesVinculo(c.Request().Context(), f)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, p)
	}
}

// VinculacionConfirmar saves one or more links chosen by the user.
func VinculacionConfirmar(db *backend.Db) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req struct {
			Vinculos []backend.VinculoDecision `json:"vinculos"`
		}
		if err := c.Bind(&req); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		if len(req.Vinculos) == 0 || len(req.Vinculos) > 500 {
			return echo.NewHTTPError(http.StatusBadRequest, "envía entre 1 y 500 vínculos")
		}
		n, err := db.ConfirmarVinculos(c.Request().Context(), req.Vinculos, usuarioUUID(c))
		if err != nil {
			return vinculoErr(err)
		}
		return c.JSON(http.StatusOK, echo.Map{"lineas": n})
	}
}

// VinculacionIgnorar marks a supplier key as "not a product".
func VinculacionIgnorar(db *backend.Db) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req backend.VinculoDecision
		if err := c.Bind(&req); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		n, err := db.IgnorarVinculo(c.Request().Context(), req, usuarioUUID(c))
		if err != nil {
			return vinculoErr(err)
		}
		return c.JSON(http.StatusOK, echo.Map{"lineas": n})
	}
}

// VinculacionDesvincular undoes a decision for a supplier key.
func VinculacionDesvincular(db *backend.Db) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req backend.VinculoDecision
		if err := c.Bind(&req); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		n, err := db.DesvincularClave(c.Request().Context(), req)
		if err != nil {
			return vinculoErr(err)
		}
		return c.JSON(http.StatusOK, echo.Map{"lineas": n})
	}
}

// VinculacionCrearProducto creates a catalog product from a supplier line.
func VinculacionCrearProducto(db *backend.Db) echo.HandlerFunc {
	return func(c echo.Context) error {
		var req backend.NuevoProductoDesdeCompra
		if err := c.Bind(&req); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		p, n, err := db.CrearProductoDesdeCompra(c.Request().Context(), req, usuarioUUID(c))
		if err != nil {
			if errors.Is(err, backend.ErrVinculoInvalido) {
				return vinculoErr(err)
			}
			return echo.NewHTTPError(http.StatusBadRequest, err.Error())
		}
		return c.JSON(http.StatusCreated, echo.Map{"producto": p, "lineas": n})
	}
}

// VinculacionRecalcular runs the automatic engine over every line.
func VinculacionRecalcular(db *backend.Db) echo.HandlerFunc {
	return func(c echo.Context) error {
		st, err := db.AutoVincular(c.Request().Context(), "")
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, st)
	}
}

// ComprasDeProducto: who a product was bought from, how much and at what cost.
func ComprasDeProducto(db *backend.Db) echo.HandlerFunc {
	return func(c echo.Context) error {
		r, err := db.ObtenerComprasDeProducto(c.Request().Context(), c.Param("uuid"), mesesParam(c, 12))
		if err != nil {
			return vinculoErr(err)
		}
		return c.JSON(http.StatusOK, r)
	}
}
