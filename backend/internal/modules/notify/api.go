package notify

import (
	"context"
	"strings"

	"chaimir/internal/contracts"
	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/auth"
	"chaimir/internal/platform/httpx"
	"chaimir/internal/platform/response"
	"chaimir/internal/platform/tenant"
	"chaimir/internal/platform/ws"

	"github.com/gin-gonic/gin"
)

// RegisterRoutes 注册通知模块 HTTP API。
func RegisterRoutes(r gin.IRouter, svc *Service, authn *auth.Manager, roles contracts.AccountRoleReader, logins contracts.RealtimeLoginReader, hub *ws.Hub) error {
	if r == nil || svc == nil || roles == nil || logins == nil || hub == nil || authn == nil {
		return apperr.ErrHTTPServiceMissing
	}
	api := notifyAPI{hub: hub, logins: logins, svc: svc}
	g := r.Group("/api/v1/notify")
	user := g.Group("", authn.Middleware(), auth.RequireTenantAnyRole(roles, contracts.RoleStudent, contracts.RoleTeacher, contracts.RoleSchoolAdmin))
	announcementReader := g.Group("", authn.Middleware(), auth.RequirePlatformOrAnyRole(roles, contracts.RoleStudent, contracts.RoleTeacher, contracts.RoleSchoolAdmin))
	admin := g.Group("", authn.Middleware(), auth.RequirePlatformOrAnyRole(roles, contracts.RoleSchoolAdmin))
	internal := g.Group("/internal", authn.ServiceMiddleware())
	user.GET("/inbox", api.inbox)
	user.GET("/inbox/unread-count", api.unread)
	user.POST("/inbox/:id/read", api.markRead)
	user.POST("/inbox/read-all", api.markAllRead)
	user.DELETE("/inbox/:id", api.deleteNotification)
	user.GET("/preferences", api.listPreferences)
	user.PUT("/preferences", api.upsertPreference)
	announcementReader.GET("/announcements", api.listAnnouncements)
	user.POST("/announcements/:id/read", api.markAnnouncementRead)
	r.GET("/api/ws", authn.WebSocketMiddleware(), auth.RequireTenantAnyRole(roles, contracts.RoleStudent, contracts.RoleTeacher, contracts.RoleSchoolAdmin), api.websocket)
	admin.POST("/announcements", api.createAnnouncement)
	internal.POST("/send", api.send)
	return nil
}

type notifyAPI struct {
	logins contracts.RealtimeLoginReader
	hub    *ws.Hub
	svc    *Service
}

func (a notifyAPI) inbox(c *gin.Context) {
	page, size, ok := httpx.Page(c)
	if !ok {
		return
	}
	isRead, ok := httpx.QueryBool(c, "is_read")
	if !ok {
		return
	}
	items, total, facets, err := a.svc.Inbox(c.Request.Context(), isRead, c.Query("type"), page, size)
	httpx.WritePageWithFacets(c, items, total, page, size, facets, err)
}

func (a notifyAPI) unread(c *gin.Context) {
	out, err := a.svc.Unread(c.Request.Context())
	httpx.Write(c, out, err)
}

func (a notifyAPI) markRead(c *gin.Context) {
	id, ok := httpx.PathID(c, "id")
	if ok {
		out, err := a.svc.MarkRead(c.Request.Context(), id)
		httpx.Write(c, out, err)
	}
}

func (a notifyAPI) markAllRead(c *gin.Context) {
	httpx.Write(c, struct{}{}, a.svc.MarkAllRead(c.Request.Context()))
}

func (a notifyAPI) deleteNotification(c *gin.Context) {
	id, ok := httpx.PathID(c, "id")
	if ok {
		out, err := a.svc.DeleteNotification(c.Request.Context(), id)
		httpx.Write(c, out, err)
	}
}

func (a notifyAPI) listPreferences(c *gin.Context) {
	out, err := a.svc.ListPreferences(c.Request.Context())
	httpx.Write(c, out, err)
}

func (a notifyAPI) upsertPreference(c *gin.Context) {
	var req PreferenceRequest
	if !httpx.BindJSONWithError(c, &req, apperr.ErrNotifyRequestInvalid) {
		return
	}
	out, err := a.svc.UpsertPreference(c.Request.Context(), req)
	httpx.Write(c, out, err)
}

func (a notifyAPI) createAnnouncement(c *gin.Context) {
	var req AnnouncementRequest
	if !httpx.BindJSONWithError(c, &req, apperr.ErrNotifyAnnouncementInvalid) {
		return
	}
	out, err := a.svc.CreateAnnouncement(c.Request.Context(), req)
	httpx.Write(c, out, err)
}

func (a notifyAPI) listAnnouncements(c *gin.Context) {
	page, size, ok := httpx.Page(c)
	if !ok {
		return
	}
	items, total, p, s, facets, err := a.svc.ListAnnouncements(c.Request.Context(), page, size)
	httpx.WritePageWithFacets(c, items, total, p, s, facets, err)
}

func (a notifyAPI) markAnnouncementRead(c *gin.Context) {
	id, ok := httpx.PathID(c, "id")
	if ok {
		httpx.Write(c, struct{}{}, a.svc.MarkAnnouncementRead(c.Request.Context(), id))
	}
}

func (a notifyAPI) send(c *gin.Context) {
	var req SendRequest
	if !httpx.BindJSONWithError(c, &req, apperr.ErrNotifyRequestInvalid) {
		return
	}
	if !serviceTenantMatches(c, req.TenantID.Int64()) {
		return
	}
	receivers := make([]int64, len(req.Receivers))
	for i, id := range req.Receivers {
		receivers[i] = id.Int64()
	}
	httpx.Write(c, struct{}{}, a.svc.Send(c.Request.Context(), contracts.NotifySendRequest{RequestID: req.RequestID, TenantID: req.TenantID.Int64(), Type: req.Type, Receivers: receivers, Params: req.Params, Link: req.Link}))
}

// serviceTenantMatches 确保内部通知请求正文的租户与已验签服务租户一致。
func serviceTenantMatches(c *gin.Context, bodyTenantID int64) bool {
	tenantID, err := tenant.RequireServiceTenant(c.Request.Context())
	if err != nil || bodyTenantID != tenantID {
		response.Fail(c, apperr.ErrServiceUnauthorized)
		return false
	}
	return true
}

func (a notifyAPI) websocket(c *gin.Context) {
	sessionID := auth.AccessSessionID(c)
	err := a.hub.ServeInteractive(c.Writer, c.Request, func(conn *ws.Conn) error {
		return a.subscribe(conn, sessionID)
	})
	if err != nil {
		httpx.Write(c, struct{}{}, apperr.ErrNotifyChannelUnavailable.WithCause(err))
	}
}

func (a notifyAPI) subscribe(conn *ws.Conn, sessionID int64) error {
	ctx := conn.Context()
	id, err := tenant.RequireTenantUser(ctx)
	if err != nil {
		return err
	}
	loginID, err := a.logins.ResolveRealtimeLogin(ctx, id.TenantID, id.AccountID, sessionID)
	if err != nil {
		return err
	}
	if err := conn.BindAuthorizedSession(ws.SessionKey{TenantID: id.TenantID, AccountID: id.AccountID, LoginID: loginID}, func(ctx context.Context) error {
		return a.logins.ValidateRealtimeLogin(ctx, id.TenantID, id.AccountID, loginID)
	}); err != nil {
		return apperr.ErrNotifyChannelUnavailable.WithCause(err)
	}
	inbox := personalNotifyTopic(id.TenantID, id.AccountID)
	if err := conn.Subscribe([]string{inbox}, map[string]string{"type": "ready", "inbox_topic": inbox}); err != nil {
		return apperr.ErrNotifyChannelUnavailable.WithCause(err)
	}
	for {
		var msg SubscribeMessage
		if err := conn.ReadJSON(&msg); err != nil {
			return err
		}
		if strings.TrimSpace(msg.Action) != "subscribe" || len(msg.Topics) == 0 {
			return apperr.ErrNotifySubscribeInvalid
		}
		for _, topic := range msg.Topics {
			if err := a.svc.authorizeTopic(ctx, id, topic); err != nil {
				return err
			}
		}
		if err := conn.Subscribe(msg.Topics, map[string]any{"type": "subscribed", "topics": msg.Topics}); err != nil {
			return apperr.ErrNotifyChannelUnavailable.WithCause(err)
		}
	}
}
