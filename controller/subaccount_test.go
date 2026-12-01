package controller

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSubaccountManagementAuthorization(t *testing.T) {
	db := setupManageUserTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.Token{}))
	// Initialize the dialect-specific column quoting used by API key lookups.
	t.Setenv("LOG_SQL_DSN", "")
	logDB := model.LOG_DB
	require.NoError(t, model.InitLogDB())
	model.LOG_DB = logDB
	oldNewUser, oldInviter, oldInvitee := common.QuotaForNewUser, common.QuotaForInviter, common.QuotaForInvitee
	redisServer := miniredis.RunT(t)
	previousRedisEnabled, previousRDB := common.RedisEnabled, common.RDB
	common.RedisEnabled = true
	common.RDB = redis.NewClient(&redis.Options{Addr: redisServer.Addr(), MaxRetries: -1})
	t.Cleanup(func() {
		_ = common.RDB.Close()
		common.RedisEnabled, common.RDB = previousRedisEnabled, previousRDB
	})
	common.QuotaForNewUser, common.QuotaForInviter, common.QuotaForInvitee = 5000, 1000, 2000
	t.Cleanup(func() {
		common.QuotaForNewUser, common.QuotaForInviter, common.QuotaForInvitee = oldNewUser, oldInviter, oldInvitee
	})

	parent := model.User{Username: "subaccount-parent", AffCode: "parent-test", Quota: 1200}
	other := model.User{Username: "subaccount-other", AffCode: "other-test"}
	require.NoError(t, db.Create(&parent).Error)
	require.NoError(t, db.Create(&other).Error)

	login := func(userID int) *service.AuthBundle {
		bundle, err := service.CreateLoginSession(userID, "password", "127.0.0.1", "subaccount-test")
		require.NoError(t, err)
		return bundle
	}
	parentSession, otherSession := login(parent.Id), login(other.Id)
	oldSession := login(parent.Id)
	oldIdentity, err := service.ParseAccessToken(oldSession.AccessToken)
	require.NoError(t, err)
	require.NoError(t, db.Model(&model.UserSession{}).Where("sid = ?", oldIdentity.SessionID).
		Update("created_at", time.Now().Add(-time.Hour).Unix()).Error)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	const path = "/api/user/self/subaccounts"
	r.GET(path, middleware.UserAuth(), ListSubaccounts)
	r.POST(path, middleware.UserAuth(), CreateSubaccount)
	r.PUT(path+"/:id/quota-limit", middleware.UserAuth(), SetSubaccountQuotaLimit)
	const balancePath = "/api/usage/subaccount/balance"
	r.GET(balancePath, middleware.TokenAuth(), GetSubaccountBalance)
	r.POST(path+"/:id/disable", middleware.UserAuth(), DisableSubaccount)
	r.GET("/api/user/self", middleware.UserAuth(), GetSelf)
	accepted := func(c *gin.Context) { c.Status(http.StatusNoContent) }
	r.GET("/relay", middleware.TokenAuth(), accepted)
	r.GET("/relay-usage", middleware.TokenAuthReadOnly(), accepted)
	request := func(method, url, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		return res
	}

	assert.Equal(t, http.StatusUnauthorized, request(http.MethodGet, path, "", "").Code)
	assert.Contains(t, request(http.MethodGet, path, parentSession.AccessToken, "").Body.String(), `"data":[]`)
	body := `{"username":"child-test","password":"child-password","parent_id":` + strconv.Itoa(other.Id) + `,"role":100,"quota":1000,"inviter_id":` + strconv.Itoa(other.Id) + `}`
	assert.Contains(t, request(http.MethodPost, path, oldSession.AccessToken, body).Body.String(), `"code":"RECENT_LOGIN_REQUIRED"`)
	created := request(http.MethodPost, path, parentSession.AccessToken, body)
	require.Equal(t, http.StatusOK, created.Code, created.Body.String())
	assert.NotContains(t, created.Body.String(), "child-password")
	var child model.User
	require.NoError(t, db.Where("username = ?", "child-test").First(&child).Error)
	assert.Equal(t, parent.Id, child.ParentId)
	assert.Zero(t, child.InviterId)
	assert.Zero(t, child.Quota)
	assert.Nil(t, child.SubaccountQuotaLimit)
	for _, limit := range []string{"-1", "0.5", "9007199254740992"} {
		invalid := request(http.MethodPost, path, parentSession.AccessToken, `{"username":"child-limited","password":"child-password","quota_limit":`+limit+`}`)
		assert.Equal(t, http.StatusBadRequest, invalid.Code, invalid.Body.String())
	}
	limited := request(http.MethodPost, path, parentSession.AccessToken, `{"username":"child-limited","password":"child-password","quota_limit":0}`)
	require.Equal(t, http.StatusOK, limited.Code, limited.Body.String())
	var limitedChild model.User
	require.NoError(t, db.Where("username = ?", "child-limited").First(&limitedChild).Error)
	require.NotNil(t, limitedChild.SubaccountQuotaLimit)
	assert.Zero(t, *limitedChild.SubaccountQuotaLimit)
	childCacheKey := "user:" + strconv.Itoa(child.Id)
	assert.Equal(t, strconv.Itoa(parent.Id), redisServer.HGet(childCacheKey, "ParentId"))
	redisServer.HSet(childCacheKey, "ParentId", strconv.Itoa(other.Id))
	cachedChild, err := model.GetUserCache(child.Id)
	require.NoError(t, err)
	assert.Equal(t, parent.Id, cachedChild.ParentId)
	assert.Equal(t, strconv.Itoa(parent.Id), redisServer.HGet(childCacheKey, "ParentId"))
	assert.Equal(t, common.RoleCommonUser, child.Role)
	assert.NotEqual(t, "child-password", child.Password)
	childSession := login(child.Id)
	assert.Contains(t, request(http.MethodGet, "/api/user/self", childSession.AccessToken, "").Body.String(), `"is_subaccount":true`)
	assert.Contains(t, request(http.MethodGet, "/api/user/self", childSession.AccessToken, "").Body.String(), `"quota":1200`)
	assert.Equal(t, http.StatusForbidden, request(http.MethodGet, path, childSession.AccessToken, "").Code)
	assert.Equal(t, http.StatusForbidden, request(http.MethodPost, path, childSession.AccessToken, `{"username":"grandchild","password":"child-password"}`).Code)

	list := request(http.MethodGet, path, parentSession.AccessToken, "")
	require.Equal(t, http.StatusOK, list.Code)
	assert.Contains(t, list.Body.String(), `"username":"child-test"`)
	assert.Contains(t, list.Body.String(), `"request_count":0`)
	assert.Contains(t, list.Body.String(), `"used_quota":0`)
	var listed struct {
		Data []model.SubaccountSummary `json:"data"`
	}
	require.NoError(t, common.Unmarshal(list.Body.Bytes(), &listed))
	require.Len(t, listed.Data, 2)
	assert.Equal(t, limitedChild.Id, listed.Data[0].Id)
	assert.Zero(t, listed.Data[0].AvailableQuota)
	assert.Equal(t, child.Id, listed.Data[1].Id)
	assert.Equal(t, 1200, listed.Data[1].AvailableQuota)
	assert.Contains(t, request(http.MethodGet, path, otherSession.AccessToken, "").Body.String(), `"data":[]`)
	disable := path + "/" + strconv.Itoa(child.Id) + "/disable"
	foreign := request(http.MethodPost, disable, otherSession.AccessToken, "")
	missing := request(http.MethodPost, path+"/999999999/disable", otherSession.AccessToken, "")
	assert.Equal(t, http.StatusForbidden, foreign.Code)
	assert.Equal(t, missing.Body.String(), foreign.Body.String())
	assert.Equal(t, http.StatusForbidden, request(http.MethodPost, disable, oldSession.AccessToken, "").Code)

	key, err := common.GenerateKey()
	require.NoError(t, err)
	token := model.Token{UserId: child.Id, Key: key, Status: common.TokenStatusEnabled, UnlimitedQuota: true, ExpiredTime: -1}
	require.NoError(t, token.Insert())
	limitPath := path + "/" + strconv.Itoa(child.Id) + "/quota-limit"
	for _, body := range []string{`{}`, `{"quota_limit":-1}`, `{"quota_limit":0.5}`, `{"quota_limit":9007199254740992}`} {
		assert.Equal(t, http.StatusBadRequest, request(http.MethodPut, limitPath, parentSession.AccessToken, body).Code, body)
	}
	for _, session := range []*service.AuthBundle{oldSession, childSession, otherSession} {
		assert.Equal(t, http.StatusForbidden, request(http.MethodPut, limitPath, session.AccessToken, `{"quota_limit":0}`).Code)
	}
	assert.Equal(t, http.StatusUnauthorized, request(http.MethodGet, balancePath, "", "").Code)
	assert.Equal(t, http.StatusUnauthorized, request(http.MethodGet, balancePath, childSession.AccessToken, "").Code)
	for _, tc := range []struct {
		userID  int
		expires int64
		status  int
	}{{parent.Id, -1, http.StatusForbidden}, {child.Id, time.Now().Add(-time.Hour).Unix(), http.StatusUnauthorized}} {
		key, err := common.GenerateKey()
		require.NoError(t, err)
		credential := model.Token{UserId: tc.userID, Key: key, Status: common.TokenStatusEnabled, UnlimitedQuota: true, ExpiredTime: tc.expires}
		require.NoError(t, credential.Insert())
		assert.Equal(t, tc.status, request(http.MethodGet, balancePath, "sk-"+key, "").Code)
	}
	for _, tc := range []struct {
		limit     string
		available int
	}{{"1500", 1200}, {"90", 90}, {"0", 0}, {"null", 1200}} {
		res := request(http.MethodPut, limitPath, parentSession.AccessToken, `{"quota_limit":`+tc.limit+`}`)
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
		assert.Contains(t, request(http.MethodGet, path, parentSession.AccessToken, "").Body.String(), `"quota_limit":`+tc.limit)
		res = request(http.MethodGet, balancePath+"?user_id="+strconv.Itoa(other.Id), "sk-"+key, "")
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
		var balanceResponse struct {
			Success bool                    `json:"success"`
			Data    model.SubaccountBalance `json:"data"`
		}
		require.NoError(t, common.Unmarshal(res.Body.Bytes(), &balanceResponse))
		require.True(t, balanceResponse.Success)
		var expectedLimit *int
		require.NoError(t, common.UnmarshalJsonStr(tc.limit, &expectedLimit))
		assert.Equal(t, expectedLimit, balanceResponse.Data.QuotaLimit)
		assert.Equal(t, tc.available, balanceResponse.Data.AvailableQuota)
		self := request(http.MethodGet, "/api/user/self", childSession.AccessToken, "")
		var selfResponse struct {
			Data struct {
				Quota   int                      `json:"quota"`
				Balance *model.SubaccountBalance `json:"subaccount_balance"`
			} `json:"data"`
		}
		require.NoError(t, common.Unmarshal(self.Body.Bytes(), &selfResponse))
		assert.Equal(t, tc.available, selfResponse.Data.Quota)
		assert.Equal(t, &balanceResponse.Data, selfResponse.Data.Balance)
	}
	for _, route := range []string{"/relay", "/relay-usage"} {
		assert.Equal(t, http.StatusNoContent, request(http.MethodGet, route, "sk-"+key, "").Code)
	}
	assert.Equal(t, http.StatusOK, request(http.MethodPost, disable, parentSession.AccessToken, "").Code)
	assert.Equal(t, http.StatusOK, request(http.MethodPost, disable, parentSession.AccessToken, "").Code)
	assert.Equal(t, http.StatusUnauthorized, request(http.MethodGet, "/api/user/self", childSession.AccessToken, "").Code)
	for _, route := range []string{"/relay", "/relay-usage"} {
		assert.Equal(t, http.StatusForbidden, request(http.MethodGet, route, "sk-"+key, "").Code)
	}
	assert.Equal(t, http.StatusForbidden, request(http.MethodGet, balancePath, "sk-"+key, "").Code)
	disabledChild, err := model.GetUserById(child.Id, false)
	require.NoError(t, err)
	assert.Equal(t, common.UserStatusDisabled, disabledChild.Status)
	assert.Equal(t, child.AuthVersion+1, disabledChild.AuthVersion)
	list = request(http.MethodGet, path, parentSession.AccessToken, "")
	require.NoError(t, common.Unmarshal(list.Body.Bytes(), &listed))
	require.Len(t, listed.Data, 2)
	assert.Equal(t, child.Id, listed.Data[1].Id)
	assert.Zero(t, listed.Data[1].AvailableQuota)
}

func TestAdminUserSubaccountHierarchy(t *testing.T) {
	db := setupManageUserTestDB(t)
	require.NoError(t, db.AutoMigrate(&model.SystemTask{}))
	require.NoError(t, authz.Init(db))
	parent := model.User{Username: "family-parent", AffCode: "family-parent", Role: common.RoleAdminUser, Quota: 100}
	other := model.User{Username: "other-parent", AffCode: "other-parent"}
	require.NoError(t, db.Create(&parent).Error)
	require.NoError(t, db.Create(&other).Error)
	limit, occupied := int64(75), int64(20)
	child := model.User{Username: "family-child", AffCode: "family-child", ParentId: parent.Id, UsedQuota: 5, SubaccountQuotaLimit: &limit, SubaccountQuotaUsed: &occupied}
	otherChild := model.User{Username: "other-child", AffCode: "other-child", ParentId: other.Id}
	require.NoError(t, db.Create(&child).Error)
	require.NoError(t, db.Create(&otherChild).Error)
	adminSession, err := service.CreateLoginSession(parent.Id, "password", "127.0.0.1", "admin-list-test")
	require.NoError(t, err)
	childSession, err := service.CreateLoginSession(child.Id, "password", "127.0.0.1", "admin-list-test")
	require.NoError(t, err)

	r := gin.New()
	r.GET("/api/user/", middleware.AdminAuth(), GetAllUsers)
	r.GET("/api/user/search", middleware.AdminAuth(), SearchUsers)
	r.GET("/api/user/:id", middleware.AdminAuth(), GetUser)
	r.PUT("/api/user/:id/subaccount-quota-limit", middleware.RootAuth(), AdminSetSubaccountQuotaLimit)
	r.POST("/api/user/manage", middleware.AdminAuth(), ManageUser)
	r.PUT("/api/user/", middleware.AdminAuth(), UpdateUser)
	r.POST("/api/user/topup/complete", middleware.AdminAuth(), AdminCompleteTopUp)
	send := func(method, path, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		res := httptest.NewRecorder()
		r.ServeHTTP(res, req)
		return res
	}
	request := func(path, token string) *httptest.ResponseRecorder {
		return send(http.MethodGet, path, token, "")
	}
	getPage := func(path string) (int, []model.AdminUserRow) {
		t.Helper()
		res := request(path, adminSession.AccessToken)
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
		var response struct {
			Success bool `json:"success"`
			Data    struct {
				Total int                  `json:"total"`
				Items []model.AdminUserRow `json:"items"`
			} `json:"data"`
		}
		require.NoError(t, common.Unmarshal(res.Body.Bytes(), &response))
		require.True(t, response.Success, res.Body.String())
		return response.Data.Total, response.Data.Items
	}
	total, rows := getPage("/api/user/?p=1&page_size=1&sort_by=id&sort_order=asc")
	assert.Equal(t, 4, total)
	require.Len(t, rows, 1)
	assert.Equal(t, parent.Id, rows[0].Id)
	assert.Equal(t, 1, rows[0].SubaccountCount)

	path := "/api/user/search?keyword=child&parent_id=" + strconv.Itoa(parent.Id)
	total, rows = getPage(path)
	assert.Equal(t, 1, total)
	require.Len(t, rows, 1)
	assert.Equal(t, child.Id, rows[0].Id)
	assert.Equal(t, parent.Id, rows[0].ParentID)
	assert.Equal(t, parent.Username, rows[0].ParentUsername)
	require.NotNil(t, rows[0].SubaccountBalance)
	limitValue := int(limit)
	want := model.SubaccountBalance{QuotaLimit: &limitValue, AvailableQuota: 55, UsedQuota: 5, OccupiedQuota: 20}
	assert.Equal(t, want, *rows[0].SubaccountBalance)
	_, rows = getPage("/api/user/?p=1&page_size=1&sort_by=id&sort_order=desc")
	require.Len(t, rows, 1)
	assert.Equal(t, otherChild.Id, rows[0].Id)
	require.NotNil(t, rows[0].SubaccountBalance)
	assert.Zero(t, rows[0].SubaccountBalance.AvailableQuota)
	assert.Equal(t, http.StatusForbidden, request(path, childSession.AccessToken).Code)
	assert.Equal(t, http.StatusBadRequest, request("/api/user/search?parent_id=-1", adminSession.AccessToken).Code)

	detailPath := "/api/user/" + strconv.Itoa(child.Id)
	getDetail := func(want model.SubaccountBalance) {
		t.Helper()
		res := request(detailPath, adminSession.AccessToken)
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
		var response struct {
			Data model.AdminUserRow `json:"data"`
		}
		require.NoError(t, common.Unmarshal(res.Body.Bytes(), &response))
		assert.Equal(t, parent.Id, response.Data.ParentID)
		assert.Equal(t, &want, response.Data.SubaccountBalance)
	}
	getDetail(want)
	require.NoError(t, db.Model(&child).Update("status", common.UserStatusDisabled).Error)
	want.AvailableQuota = 0
	getDetail(want)
	require.NoError(t, db.Model(&child).Update("status", common.UserStatusEnabled).Error)
	require.NoError(t, db.Model(&other).Updates(map[string]any{"status": common.UserStatusDisabled, "quota": 500}).Error)
	otherPath := "/api/user/search?parent_id=" + strconv.Itoa(other.Id)
	_, rows = getPage(otherPath)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].SubaccountBalance)
	assert.Zero(t, rows[0].SubaccountBalance.AvailableQuota)
	require.NoError(t, db.Model(&other).Update("status", common.UserStatusEnabled).Error)
	require.NoError(t, db.Delete(&other).Error)
	_, rows = getPage(otherPath)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].SubaccountBalance)
	assert.Zero(t, rows[0].SubaccountBalance.AvailableQuota)
	assert.Equal(t, other.Id, rows[0].ParentID)

	root := model.User{Username: "family-root", AffCode: "family-root", Role: common.RoleRootUser}
	require.NoError(t, db.Create(&root).Error)
	rootSession, err := service.CreateLoginSession(root.Id, "password", "127.0.0.1", "admin-list-test")
	require.NoError(t, err)
	setLimitPath := detailPath + "/subaccount-quota-limit"
	assert.Equal(t, http.StatusForbidden, send(http.MethodPut, setLimitPath, adminSession.AccessToken, `{"quota_limit":1}`).Code)
	assert.Equal(t, http.StatusForbidden, send(http.MethodPut, "/api/user/"+strconv.Itoa(parent.Id)+"/subaccount-quota-limit", rootSession.AccessToken, `{"quota_limit":1}`).Code)
	assert.Equal(t, http.StatusBadRequest, send(http.MethodPut, setLimitPath, rootSession.AccessToken, `{}`).Code)
	res := send(http.MethodPut, setLimitPath, rootSession.AccessToken, `{"quota_limit":1}`)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	rootLimit := 1
	want.QuotaLimit = &rootLimit
	getDetail(want)
	res = send(http.MethodPut, setLimitPath, rootSession.AccessToken, `{"quota_limit":null}`)
	require.Equal(t, http.StatusOK, res.Code, res.Body.String())
	want.QuotaLimit, want.AvailableQuota = nil, 100
	getDetail(want)
	var audits []model.AuditLog
	require.NoError(t, model.LOG_DB.Where("action = ?", "user.subaccount_quota_limit").Order("id ASC").Find(&audits).Error)
	require.Len(t, audits, 2)
	for i, audit := range audits {
		assert.Equal(t, root.Id, audit.UserId)
		assert.True(t, audit.Success)
		require.NotNil(t, audit.Other.Op)
		params, err := common.Marshal(audit.Other.Op.Params)
		require.NoError(t, err)
		auditedLimit := []string{"1", "null"}[i]
		assert.JSONEq(t, `{"target_user_id":`+strconv.Itoa(child.Id)+`,"quota_limit":`+auditedLimit+`}`, string(params))
	}

	for _, mode := range []string{"add", "subtract", "override"} {
		res := send(http.MethodPost, "/api/user/manage", rootSession.AccessToken, `{"id":`+strconv.Itoa(child.Id)+`,"action":"add_quota","mode":"`+mode+`","value":10}`)
		assert.Contains(t, res.Body.String(), model.ErrSubaccountIndependentWallet.Key)
	}
	res = send(http.MethodPut, "/api/user/", rootSession.AccessToken, `{"id":`+strconv.Itoa(child.Id)+`,"username":"family-child","quota":0}`)
	assert.Contains(t, res.Body.String(), model.ErrSubaccountIndependentWallet.Key)
	res = send(http.MethodPut, "/api/user/", rootSession.AccessToken, `{"id":`+strconv.Itoa(child.Id)+`,"username":"family-child","display_name":"Updated child"}`)
	assert.Contains(t, res.Body.String(), `"success":true`)

	require.NoError(t, db.AutoMigrate(&model.TopUp{}))
	order := model.TopUp{UserId: child.Id, TradeNo: "legacy-child-topup", Amount: 1, Status: common.TopUpStatusPending}
	require.NoError(t, db.Create(&order).Error)
	res = send(http.MethodPost, "/api/user/topup/complete", rootSession.AccessToken, `{"trade_no":"legacy-child-topup"}`)
	assert.Contains(t, res.Body.String(), model.ErrSubaccountIndependentWallet.Key)
	require.NoError(t, db.First(&order, order.Id).Error)
	assert.Equal(t, common.TopUpStatusPending, order.Status)
	require.NoError(t, db.First(&child, child.Id).Error)
	assert.Zero(t, child.Quota)

	secondChild := model.User{Username: "family-second-child", AffCode: "family-second-child", ParentId: parent.Id}
	require.NoError(t, db.Create(&secondChild).Error)
	redisServer := miniredis.RunT(t)
	previousRedisEnabled, previousRDB := common.RedisEnabled, common.RDB
	common.RedisEnabled = true
	common.RDB = redis.NewClient(&redis.Options{Addr: redisServer.Addr(), MaxRetries: -1})
	t.Cleanup(func() {
		_ = common.RDB.Close()
		common.RedisEnabled, common.RDB = previousRedisEnabled, previousRDB
	})
	storedQuota, err := model.GetUserQuota(parent.Id, false)
	require.NoError(t, err)
	require.Equal(t, 100, storedQuota)
	redisServer.HSet("user:"+strconv.Itoa(parent.Id), "Quota", "32")
	_, rows = getPage(path)
	require.Len(t, rows, 2)
	for _, row := range rows {
		require.NotNil(t, row.SubaccountBalance)
		assert.Equal(t, 32, row.SubaccountBalance.AvailableQuota)
	}
	want.AvailableQuota = 32
	getDetail(want)

	res = request("/api/user/"+strconv.Itoa(parent.Id), rootSession.AccessToken)
	var walletResponse struct {
		Success bool `json:"success"`
		Data    struct {
			Quota int `json:"quota"`
		} `json:"data"`
	}
	require.NoError(t, common.Unmarshal(res.Body.Bytes(), &walletResponse))
	require.True(t, walletResponse.Success, res.Body.String())
	assert.Equal(t, 32, walletResponse.Data.Quota)
}
