package controller

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

func ListSubaccounts(c *gin.Context) {
	identity, ok := middleware.GetSessionAuthIdentity(c)
	if !ok {
		writeSubaccountError(c, model.ErrSubaccountForbidden)
		return
	}
	children, err := model.ListSubaccounts(identity.UserID)
	if err != nil {
		writeSubaccountError(c, err)
		return
	}
	common.ApiSuccess(c, children)
}

func CreateSubaccount(c *gin.Context) {
	identity, ok := middleware.GetSessionAuthIdentity(c)
	if !ok {
		writeSubaccountError(c, model.ErrSubaccountForbidden)
		return
	}
	params := map[string]any{"success": false}
	defer recordUserSecurityAudit(c, identity.UserID, "subaccount.create", params)
	var request struct {
		Username   string `json:"username"`
		Password   string `json:"password"`
		QuotaLimit *int   `json:"quota_limit"`
	}
	if err := common.DecodeJsonBody(c.Request.Body, &request); err != nil {
		writeSubaccountError(c, model.ErrInvalidSubaccountInput)
		return
	}
	child, err := model.CreateSubaccount(identity, request.Username, request.Password, request.QuotaLimit)
	if err != nil {
		writeSubaccountError(c, err)
		return
	}
	params["success"] = true
	params["target_user_id"] = child.Id
	params["quota_limit"] = request.QuotaLimit
	common.ApiSuccess(c, child)
}

func DisableSubaccount(c *gin.Context) {
	identity, ok := middleware.GetSessionAuthIdentity(c)
	if !ok {
		writeSubaccountError(c, model.ErrSubaccountForbidden)
		return
	}
	params := map[string]any{"success": false}
	defer recordUserSecurityAudit(c, identity.UserID, "subaccount.disable", params)
	childID, err := strconv.Atoi(c.Param("id"))
	if err != nil || childID <= 0 {
		writeSubaccountError(c, model.ErrInvalidSubaccountInput)
		return
	}
	params["target_user_id"] = childID
	if err := model.DisableSubaccount(identity, childID); err != nil {
		writeSubaccountError(c, err)
		return
	}
	params["success"] = true
	common.ApiSuccess(c, nil)
}

func SetSubaccountQuotaLimit(c *gin.Context) {
	identity, ok := middleware.GetSessionAuthIdentity(c)
	if !ok {
		writeSubaccountError(c, model.ErrSubaccountForbidden)
		return
	}
	params := map[string]any{"success": false}
	defer recordUserSecurityAudit(c, identity.UserID, "subaccount.quota_limit", params)
	childID, limit, err := readSubaccountQuotaLimit(c)
	if err != nil {
		writeSubaccountError(c, err)
		return
	}
	params["target_user_id"] = childID
	if err := model.SetSubaccountQuotaLimit(identity, childID, limit); err != nil {
		writeSubaccountError(c, err)
		return
	}
	params["success"] = true
	params["quota_limit"] = limit
	common.ApiSuccess(c, nil)
}

func AdminSetSubaccountQuotaLimit(c *gin.Context) {
	childID, limit, err := readSubaccountQuotaLimit(c)
	if err != nil {
		writeSubaccountError(c, err)
		return
	}
	if err := model.AdminSetSubaccountQuotaLimit(c.GetInt("id"), childID, limit); err != nil {
		writeSubaccountError(c, err)
		return
	}
	recordManageAuditFor(c, childID, "user.subaccount_quota_limit", map[string]any{"quota_limit": limit})
	common.ApiSuccess(c, nil)
}

func readSubaccountQuotaLimit(c *gin.Context) (int, *int, error) {
	childID, err := strconv.Atoi(c.Param("id"))
	var request struct {
		Limit common.RawMessage `json:"quota_limit"`
	}
	var limit *int
	if err != nil || childID <= 0 || common.DecodeJsonBody(c.Request.Body, &request) != nil || len(request.Limit) == 0 || common.Unmarshal(request.Limit, &limit) != nil {
		return 0, nil, model.ErrInvalidSubaccountInput
	}
	return childID, limit, nil
}

func GetSubaccountBalance(c *gin.Context) {
	balance, err := model.GetSubaccountBalance(c.GetInt("id"))
	if err != nil {
		writeSubaccountError(c, err)
		return
	}
	common.ApiSuccess(c, balance)
}

func writeSubaccountError(c *gin.Context, err error) {
	status, code, message := http.StatusInternalServerError, "SUBACCOUNT_OPERATION_FAILED", "Please try again later."
	switch {
	case errors.Is(err, model.ErrSubaccountForbidden):
		status, code, message = http.StatusForbidden, "SECURITY_ACTION_FORBIDDEN", "Unauthorized, insufficient privileges"
	case errors.Is(err, model.ErrSubaccountReauth):
		status, code, message = http.StatusForbidden, "RECENT_LOGIN_REQUIRED", "Please sign in again."
	case errors.Is(err, model.ErrInvalidSubaccountInput), errors.Is(err, common.ErrAccountPasswordLength), errors.Is(err, common.ErrPasswordLegacyLimit):
		status, code, message = http.StatusBadRequest, "INVALID_PARAMETERS", "Invalid parameters"
	}
	c.Set("security_error_code", code)
	common.ApiErrorStatus(c, status, common.NewMessage(message), gin.H{"code": code})
}
