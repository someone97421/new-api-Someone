package controller

import (
	"net/http"
	"net/url"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

func GetProjectLogStat(c *gin.Context) {
	getProjectLogStat(c, nil)
}

func GetSelfProjectLogStat(c *gin.Context) {
	userId := c.GetInt("id")
	getProjectLogStat(c, &userId)
}

func getProjectLogStat(c *gin.Context, userId *int) {
	query, err := url.ParseQuery(c.Request.URL.RawQuery)
	projectIds := query["project_id"]
	if err != nil || len(projectIds) != 1 || !common.ValidProjectID(projectIds[0]) {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	projectId := projectIds[0]

	var timestamps [2]int64
	for i, name := range [...]string{"start_timestamp", "end_timestamp"} {
		values := query[name]
		if len(values) == 0 {
			continue
		}
		timestamps[i], err = strconv.ParseInt(values[0], 10, 64)
		if len(values) != 1 || err != nil || timestamps[i] < 0 {
			common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
			return
		}
	}
	startTimestamp, endTimestamp := timestamps[0], timestamps[1]
	if endTimestamp != 0 && startTimestamp > endTimestamp {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	if userId != nil && c.GetInt("role") < common.RoleAdminUser {
		startTimestamp, err = limitLogTimeRange(startTimestamp, endTimestamp)
		if err != nil {
			common.ApiError(c, err)
			return
		}
	}

	quota, err := model.SumProjectLogQuota(c.Request.Context(), projectId, userId, startTimestamp, endTimestamp)
	if err != nil {
		common.SysError(common.LogText("failed to query log stat: %s", err.Error()))
		common.ApiErrorT(c, "Failed to query statistics")
		return
	}
	common.ApiSuccess(c, gin.H{"project_id": projectId, "quota": quota})
}
