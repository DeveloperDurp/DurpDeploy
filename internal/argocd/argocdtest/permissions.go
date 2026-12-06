package argocdtest

import (
	"encoding/json"
	"net/http"
	"strings"

	"durpdeploy/internal/argocd"
)

func (f *Fixture) DenyPermission(permission argocd.Permission) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deniedPermissions == nil {
		f.deniedPermissions = make(map[argocd.Permission]bool)
	}
	f.deniedPermissions[permission] = true
}

func (f *Fixture) AllowPermission(permission argocd.Permission) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.deniedPermissions, permission)
}

func (f *Fixture) servePermission(
	w http.ResponseWriter,
	r *http.Request,
	path string,
) {
	if r.Header.Get("Authorization") != "Bearer "+Token {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	parts := strings.SplitN(path, "/", 3)
	if r.Method != http.MethodGet || len(parts) != 3 {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	value := "yes"
	if f.permissionDenied(parts[0], parts[1], parts[2]) {
		value = "no"
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"value": value})
}

func (f *Fixture) permissionDenied(resource, action, object string) bool {
	return f.deniedPermissions[argocd.Permission{Resource: resource, Action: action, Object: object}]
}
