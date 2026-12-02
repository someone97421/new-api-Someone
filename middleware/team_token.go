package middleware

import (
	"errors"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func tryTeamToken(c *gin.Context, header string, readOnly bool) bool {
	raw, _ := authorizationToken(header)
	delegated := strings.HasPrefix(raw, model.TeamDelegatePrefix)
	if !delegated && !strings.HasPrefix(raw, model.TeamMemberPrefix) {
		return false
	}
	route := c.Request.Method + " " + c.FullPath()
	settlement := readOnly && route == "GET /api/usage/token/settlement"
	taskID := ""
	switch {
	case settlement || readOnly && route == "GET /api/usage/token/":
	case !readOnly:
		switch route {
		case "POST /v1/chat/completions", "POST /v1/completions", "POST /v1/responses", "POST /v1/messages", "POST /v1/images/generations", "POST /v1/images/edits", "POST /v1/videos":
		case "GET /v1/videos/:task_id", "GET /v1/videos/:task_id/content", "HEAD /v1/videos/:task_id/content":
			taskID = c.Param("task_id")
			if taskID == "" {
				abortWithOpenAiMessage(c, http.StatusNotFound, "team_task_unavailable", types.ErrorCode("team_task_unavailable"))
				return true
			}
		case "GET /v1/responses/:response_id":
			if suffix, ok := strings.CutPrefix(c.Param("response_id"), "resp_"); ok && suffix != "" {
				taskID = "task_" + suffix
			}
			if taskID == "" {
				abortWithOpenAiMessage(c, http.StatusNotFound, "team_task_unavailable", types.ErrorCode("team_task_unavailable"))
				return true
			}
		default:
			pinned, ok := common.GetContextKeyType[jsplugin.PinnedRoute](c, jsplugin.ContextKeyPinnedRoute)
			if ok && !delegated && (c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead) && (pinned.Route.Type == jsplugin.RouteTypeContent || pinned.Route.Type == jsplugin.RouteTypeQuery) {
				taskID = c.Param(pinned.Route.TaskIDParam)
			}
			if taskID == "" && (!ok || c.Request.Method != http.MethodPost || pinned.Route.Type != jsplugin.RouteTypeSubmit || pinned.Route.TaskIDParam != "") {
				abortWithOpenAiMessage(c, http.StatusForbidden, "team_route_forbidden", types.ErrorCode("team_route_forbidden"))
				return true
			}
		}
	default:
		abortWithOpenAiMessage(c, http.StatusForbidden, "team_route_forbidden", types.ErrorCode("team_route_forbidden"))
		return true
	}
	var grant model.TeamGrant
	var err error
	if settlement && delegated {
		grant, err = model.FindTeamSettlementGrant(c.Request.Context(), raw)
	} else {
		grant, err = model.FindTeamGrant(c.Request.Context(), raw)
	}
	allowInactive := readOnly || taskID != ""
	if err != nil && !(allowInactive && errors.Is(err, model.ErrTeamInactive)) {
		status, code := http.StatusUnauthorized, model.ErrTeamCredential.Error()
		if errors.Is(err, model.ErrTeamInactive) {
			status, code = http.StatusForbidden, err.Error()
		} else if !errors.Is(err, model.ErrTeamCredential) && !errors.Is(err, gorm.ErrRecordNotFound) {
			status, code = http.StatusServiceUnavailable, "team_credentials_unavailable"
		}
		abortWithOpenAiMessage(c, status, code, types.ErrorCode(code))
		return true
	}
	projectID := common.RequestProjectID(c.Request)
	if projectID != "" && projectID != grant.Project.ProjectID {
		abortWithOpenAiMessage(c, http.StatusForbidden, "team_project_mismatch", types.ErrorCode("team_project_mismatch"))
		return true
	}
	if taskID != "" && delegated {
		abortWithOpenAiMessage(c, http.StatusForbidden, "team_route_forbidden", types.ErrorCode("team_route_forbidden"))
		return true
	}
	if taskID != "" {
		if _, err = model.FindTeamCall(c.Request.Context(), grant, taskID, ""); err != nil {
			status := http.StatusNotFound
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				status = http.StatusServiceUnavailable
			}
			abortWithOpenAiMessage(c, status, "team_task_unavailable", types.ErrorCode("team_task_unavailable"))
			return true
		}
	}
	c.Set(model.TeamGrantContextKey, grant)
	if !readOnly {
		user, err := model.GetUserCache(grant.Binding.PayerUserID)
		if err != nil || user.Status != common.UserStatusEnabled {
			abortWithOpenAiMessage(c, http.StatusForbidden, "team_payer_unavailable", types.ErrorCode("team_payer_unavailable"))
			return true
		}
		user.WriteContext(c)
		common.SetContextKey(c, constant.ContextKeyUsingGroup, user.Group)
		// Team token IDs occupy their own namespace. Never give legacy quota
		// helpers an ID that could identify an unrelated ordinary token.
		if err = SetupContextForToken(c, &model.Token{Id: -grant.Member.ID, UserId: user.Id, Name: "Team model grant", UnlimitedQuota: true}); err != nil {
			c.Abort()
			return true
		}
	}
	c.Next()
	return true
}
