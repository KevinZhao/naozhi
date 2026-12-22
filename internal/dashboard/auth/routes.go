package auth

import (
	"log/slog"
	"net/http"

	"github.com/naozhi/naozhi/internal/dashboard/auth/devices"
	"github.com/naozhi/naozhi/internal/dashboard/httputil"
)

// deviceRow is a login session in the list; Current marks the caller's own.
type deviceRow struct {
	devices.Device
	Current bool `json:"current"`
}

// Routes returns the login-session endpoints; the login itself is mounted
// outside the API chain by the server.
func (a *Handlers) Routes() []httputil.Route {
	return []httputil.Route{
		{Pattern: "GET /api/auth/devices", Handler: a.HandleDevices},
		{Pattern: "DELETE /api/auth/devices/{id}", Handler: a.HandleRevokeDevice},
		{Pattern: "POST /api/auth/devices/revoke-others", Handler: a.HandleRevokeOthers},
	}
}

// HandleDevices lists the login sessions. enabled is false without a dashboard
// token: nobody signs in then.
func (a *Handlers) HandleDevices(w http.ResponseWriter, r *http.Request) {
	own, _ := a.Session(r)
	rows := []deviceRow{}
	for _, d := range a.Devices.List() {
		rows = append(rows, deviceRow{Device: d, Current: d.ID == own.ID})
	}
	httputil.WriteJSON(w, map[string]any{"enabled": a.DashboardToken != "", "devices": rows})
}

// HandleRevokeDevice signs one device out, the caller's own included.
func (a *Handlers) HandleRevokeDevice(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	own, _ := a.Session(r)
	found, err := a.Devices.Revoke(id)
	if !found {
		httputil.WriteJSONStatus(w, http.StatusNotFound, map[string]string{"error": "no such device"})
		return
	}
	if id == own.ID {
		a.writeAuthCookie(w, "", 0, own.Secure || a.IsSecure(r))
	}
	revoked(w, err)
}

// HandleRevokeOthers signs out every device but the caller's.
func (a *Handlers) HandleRevokeOthers(w http.ResponseWriter, r *http.Request) {
	own, _ := a.Session(r)
	_, err := a.Devices.RevokeOthers(own.ID)
	revoked(w, err)
}

// revoked answers a sign-out. It holds from here on even when it was not
// saved, but a restart before the retry would undo it, so that is an error.
func revoked(w http.ResponseWriter, err error) {
	if err != nil {
		slog.Error("sign-out not saved", "err", err)
		httputil.WriteJSONStatus(w, http.StatusInternalServerError,
			map[string]string{"error": "已登出，但没能写入磁盘；马上重启的话可能恢复登录"})
		return
	}
	httputil.WriteOK(w)
}
