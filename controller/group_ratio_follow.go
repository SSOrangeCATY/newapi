package controller

import (
	"errors"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func followError(c *gin.Context, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = errors.New("Group ratio follow rule does not exist")
	}
	common.ApiErrorT(c, err.Error())
}

func GroupRatioFollowList(c *gin.Context) {
	rows, err := service.ListGroupRatioFollow(c.Request.Context())
	if err != nil {
		common.ApiErrorT(c, "Could not load group ratio sync rules")
		return
	}
	connections, err := service.GroupRatioConnections()
	connectionError := ""
	if err != nil {
		connectionError = err.Error()
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": gin.H{"rules": rows, "groups": ratio_setting.GetGroupRatioCopy(), "connections": connections, "connection_error": connectionError}})
}

func GroupRatioFollowPreview(c *gin.Context) {
	var input service.GroupRatioFollowInput
	if c.ShouldBindJSON(&input) != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	group := c.Param("group")
	if !ratio_setting.ContainsGroupRatio(group) || group == "auto" {
		common.ApiErrorT(c, "Local group does not exist")
		return
	}
	upstream, computed, err := service.PreviewGroupRatioFollow(c.Request.Context(), input)
	if err != nil {
		followError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": gin.H{"upstream": upstream, "computed": computed}})
}

func GroupRatioFollowSave(c *gin.Context) {
	var input service.GroupRatioFollowInput
	if c.ShouldBindJSON(&input) != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	row, err := service.SaveGroupRatioFollow(c.Request.Context(), c.Param("group"), input)
	if err == nil {
		recordManageAudit(c, "option.group_ratio_follow_save", map[string]any{"group": row.GroupName, "mode": row.Mode, "effective": row.Effective, "paused": row.Paused, "revision": row.Revision})
	}
	groupRatioFollowWrite(c, row, err)
}

func GroupRatioFollowSync(c *gin.Context) {
	row, err := service.SyncGroupRatioFollow(c.Request.Context(), c.Param("group"), false)
	if err == nil {
		recordManageAudit(c, "option.group_ratio_follow_sync", map[string]any{"group": row.GroupName, "effective": row.Effective, "upstream_ok": row.LastError == "", "revision": row.Revision})
	}
	groupRatioFollowWrite(c, row, err)
}

func groupRatioFollowWrite(c *gin.Context, row model.GroupRatioFollow, err error) {
	if err != nil {
		// Never return SQL diagnostics. Validation errors are restricted to the
		// explicit group-ratio service contract.
		if errors.Is(err, service.ErrStaleGroupRatioFollow) || errors.Is(err, gorm.ErrRecordNotFound) {
			followError(c, err)
			return
		}
		switch err.Error() {
		case "Local group does not exist", "Invalid group ratio", "Invalid group ratio mode", "Sync interval must be between 30 and 86400 seconds",
			"Group ratio below supported precision", "Upstream group ratio must be positive", "Upstream connection configuration unavailable", "Invalid upstream connection configuration",
			"Upstream group does not match connection", "Upstream URL blocked by fetch policy", "Unexpected upstream billing response",
			"Upstream request failed or timed out", "Upstream authentication failed or group unavailable", "Upstream returned an unsuccessful response", "Pause requires an unchanged saved follow rule":
			followError(c, err)
		default:
			common.ApiErrorT(c, "Could not update group ratio rule")
		}
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "data": row})
}
