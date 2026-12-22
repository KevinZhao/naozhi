// Package push hosts the endpoints a browser registers for Web Push with
// (docs/rfc/web-push.md §3.3).
//
//	GET    /api/push               the key to subscribe with, and whether this login may
//	PUT    /api/push/subscription  register this browser's subscription
//	DELETE /api/push/subscription  remove it
//	POST   /api/push/test          send this browser a test notification
//
// All sit behind the /api/* auth middleware. The caller's login session says
// which subscription is meant; without a dashboard token, where there are
// none, the endpoint in the body does.
package push

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/naozhi/naozhi/internal/dashboard/auth"
	"github.com/naozhi/naozhi/internal/dashboard/httputil"
	"github.com/naozhi/naozhi/internal/webpush"
)

const maxBody = 4 << 10

// Handler serves the push endpoints.
type Handler struct {
	svc  *webpush.Service
	auth *auth.Handlers
}

// New returns a Handler over svc; nil answers 503.
func New(svc *webpush.Service, a *auth.Handlers) *Handler { return &Handler{svc: svc, auth: a} }

// device is the login session a subscription of this request hangs off, ""
// without a dashboard token. ok is false for a caller that may not have one: a
// session not kept signed in is over an hour after the phone is put away,
// and a Bearer caller has none.
func (h *Handler) device(r *http.Request) (id string, ok bool) {
	if h.auth.DashboardToken == "" {
		return "", true
	}
	s, in := h.auth.Session(r)
	return s.ID, in && s.Remember
}

func fail(w http.ResponseWriter, status int, why string) {
	httputil.WriteJSONStatus(w, status, map[string]string{"error": why})
}

// HandleStatus serves GET /api/push.
func (h *Handler) HandleStatus(w http.ResponseWriter, r *http.Request) {
	if h.svc == nil {
		fail(w, http.StatusServiceUnavailable, "推送未启用")
		return
	}
	key, err := h.svc.Key()
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "推送密钥文件不可用，详见服务日志")
		return
	}
	_, eligible := h.device(r)
	httputil.WriteJSON(w, map[string]any{"key": key, "eligible": eligible})
}

// request reads the body and the caller's device, answering itself when
// either will not do.
func (h *Handler) request(w http.ResponseWriter, r *http.Request) (device string, sub webpush.Subscription, ok bool) {
	if h.svc == nil {
		fail(w, http.StatusServiceUnavailable, "推送未启用")
		return "", sub, false
	}
	if device, ok = h.device(r); !ok {
		fail(w, http.StatusForbidden, "推送需要保持登录：登出后重新登录并勾选“保持登录”")
		return "", sub, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := httputil.DecodeJSONBody(r, &sub); err != nil {
		fail(w, http.StatusBadRequest, "bad request")
		return "", sub, false
	}
	return device, sub, true
}

// HandleSubscribe serves PUT /api/push/subscription.
func (h *Handler) HandleSubscribe(w http.ResponseWriter, r *http.Request) {
	device, sub, ok := h.request(w, r)
	if !ok {
		return
	}
	switch err := h.svc.Subscribe(device, sub); {
	case errors.Is(err, webpush.ErrSubscription):
		fail(w, http.StatusBadRequest, "这个浏览器的推送服务不受支持")
	case err != nil: // signed out meanwhile
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	default:
		httputil.WriteOK(w)
	}
}

// HandleUnsubscribe serves DELETE /api/push/subscription; removing none is
// fine.
func (h *Handler) HandleUnsubscribe(w http.ResponseWriter, r *http.Request) {
	device, sub, ok := h.request(w, r)
	if !ok {
		return
	}
	h.svc.Unsubscribe(device, sub.Endpoint)
	httputil.WriteOK(w)
}

// HandleTest serves POST /api/push/test.
func (h *Handler) HandleTest(w http.ResponseWriter, r *http.Request) {
	device, sub, ok := h.request(w, r)
	if !ok {
		return
	}
	err := h.svc.Test(device, sub.Endpoint)
	var (
		rej *webpush.Rejected
		un  *webpush.Unreachable
	)
	switch {
	case err == nil:
		httputil.WriteOK(w)
	case errors.Is(err, webpush.ErrTooSoon):
		fail(w, http.StatusTooManyRequests, "刚发过一条，请过几秒再试")
	case errors.Is(err, webpush.ErrNotSubscribed), errors.As(err, &rej) && rej.Gone:
		fail(w, http.StatusConflict, "订阅已失效，请重新开启")
	case errors.As(err, &rej) && (rej.Status == http.StatusNotFound || rej.Status == http.StatusGone):
		fail(w, http.StatusBadGateway, "刚开启的推送还没有生效，请过几秒再试")
	case errors.As(err, &rej):
		fail(w, http.StatusBadGateway, fmt.Sprintf("%s 拒绝了推送（%d %s）", rej.Host, rej.Status, rej.Reason))
	case errors.As(err, &un):
		fail(w, http.StatusBadGateway, "服务器连不上 "+un.Host)
	default:
		fail(w, http.StatusInternalServerError, "发送失败，详见服务日志")
	}
}
