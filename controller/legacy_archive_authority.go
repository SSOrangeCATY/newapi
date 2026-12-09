package controller

import (
	"errors"
	"net/http"
	"os"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

// LegacyArchiveAuthority is used only on the private target origin by the
// edge. Its middleware already verified the exact relay key, current user,
// IP restrictions and status. It never returns account or Key data.
func LegacyArchiveAuthority(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !common.FinancialPostgresAuthority() || os.Getenv("PTCRYS_RELAY_ADMISSION_MODE") != "required" {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	if c.GetInt("token_id") <= 0 {
		c.Status(http.StatusUnauthorized)
		return
	}
	release, err := service.AdmitRelayForTransfer(c, c.GetInt("id"))
	if errors.Is(err, service.ErrLegacyQQVerificationRequired) {
		c.Status(http.StatusForbidden)
		return
	}
	if err != nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	defer release()
	c.Status(http.StatusNoContent)
}
