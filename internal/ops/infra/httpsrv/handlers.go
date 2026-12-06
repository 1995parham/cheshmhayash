package httpsrv

import (
	"net/http"

	"github.com/labstack/echo/v5"
	"gopkg.in/yaml.v3"

	"github.com/1995parham/cheshmhayash/internal/ops/approval"
)

func (s *Server) health(c *echo.Context) error {
	return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

// getManifest serves a stored manifest as YAML. It needs a viewer token
// (the link in the schedule's chat message) or an approval token for the
// same manifest; both are bound to the manifest's content and expire. An
// applied manifest stays viewable.
func (s *Server) getManifest(c *echo.Context) error {
	ctx := c.Request().Context()
	id := c.Param("id")
	token := c.QueryParam("token")

	m, r := s.loadSigned(ctx, id, token, approval.View)
	if r != nil && r.status == http.StatusUnauthorized {
		if am, ar := s.loadSigned(ctx, id, token, approval.Approve); ar == nil {
			m, r = am, nil
		}
	}

	if r != nil {
		return s.refuse(c, "manifest.view", id, r)
	}

	body, err := yaml.Marshal(m)
	if err != nil {
		return c.JSON(http.StatusInternalServerError, map[string]string{"error": "marshal: " + err.Error()})
	}

	c.Response().Header().Set(echo.HeaderContentType, "application/yaml")
	c.Response().WriteHeader(http.StatusOK)
	_, err = c.Response().Write(body)

	return err
}
