//go:build e2e && transportsecurity

package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var transportZapMemberRoles = []string{"viewer", "deployer", "maintainer"}

const (
	transportZapMemberProject = "Transport ZAP Member Project"
	transportZapAdminProject  = "Transport ZAP Admin Project"
)

type transportZapProjects struct {
	Member int64 `json:"member"`
	Admin  int64 `json:"admin"`
}

func TestTransportZapProvisionRoles(t *testing.T) {
	path := os.Getenv("HTTPS_SECURITY_ZAP_PROVISION")
	if path == "" {
		t.Skip("ZAP fixture provisioning is inactive")
	}
	f := loadTransportFixture(t)
	client := f.client(t)
	projects := transportZapProjects{
		Member: createTransportZapResource(t, f, client, "/projects",
			map[string]string{"name": transportZapMemberProject}),
		Admin: createTransportZapResource(t, f, client, "/projects",
			map[string]string{"name": transportZapAdminProject}),
	}
	for _, role := range transportZapMemberRoles {
		email := role + "@transport.test"
		user := createTransportZapResource(t, f, client, "/admin/users",
			map[string]string{
				"email": email, "name": email,
				"password": f.Password, "role": role,
			})
		postTransportZapFixture(t, f, client,
			fmt.Sprintf("/projects/%d/members", projects.Member),
			map[string]any{"user_id": user, "role": role})
	}
	data, err := json.Marshal(projects)
	if err != nil || os.WriteFile(path, data, 0o600) != nil {
		t.Fatal("could not write private ZAP project IDs")
	}
}

func createTransportZapResource(
	t *testing.T, f transportFixture, client *http.Client,
	path string, body any,
) int64 {
	t.Helper()
	result := postTransportZapFixture(t, f, client, path, body)
	var created struct {
		ID int64 `json:"id"`
	}
	if json.Unmarshal(result, &created) != nil || created.ID <= 0 {
		t.Fatal("ZAP fixture setup did not return a resource ID")
	}
	return created.ID
}

func postTransportZapFixture(
	t *testing.T, f transportFixture, client *http.Client,
	path string, body any,
) []byte {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal("could not encode ZAP fixture setup request")
	}
	req := transportRequest(t, "POST", f.URL+"/api/v1"+path, string(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+f.Token)
	_, result := transportResponse(t, client, req, http.StatusCreated)
	return result
}

func TestTransportZapRoleCoverage(t *testing.T) {
	path := os.Getenv("HTTPS_SECURITY_ZAP_HAR")
	if path == "" {
		t.Skip("ZAP fixture capture is inactive")
	}
	f := loadTransportFixture(t)
	private := filepath.Dir(path)
	data, err := os.ReadFile(filepath.Join(private, "zap-projects.json"))
	var projects transportZapProjects
	if err != nil || json.Unmarshal(data, &projects) != nil ||
		projects.Member <= 0 || projects.Admin <= 0 ||
		projects.Member == projects.Admin {
		t.Fatal("private ZAP project IDs are missing or invalid")
	}
	verifyTransportZapOperations(t, f)
	var entries []map[string]any
	for _, role := range append([]string{"admin"}, transportZapMemberRoles...) {
		t.Run(role, func(t *testing.T) {
			actor := f
			if role != "admin" {
				actor.Email = role + "@transport.test"
				token, err := os.ReadFile(
					filepath.Join(private, "zap-"+role+".token"),
				)
				actor.Token = strings.TrimSpace(string(token))
				if err != nil || actor.Token == "" {
					t.Fatal("private ZAP actor token is missing")
				}
			}
			entries = append(entries,
				captureTransportZapActor(t, actor, role, projects)...)
		})
	}
	if !t.Failed() {
		writeTransportZapHAR(t, path, entries)
	}
}

func verifyTransportZapOperations(t *testing.T, f transportFixture) {
	t.Helper()
	request := transportRequest(t, "GET", f.URL+"/api/swagger/spec", "")
	_, body := transportResponse(t, f.client(t), request, http.StatusOK)
	var spec struct {
		BasePath string                                `json:"basePath"`
		Paths    map[string]map[string]json.RawMessage `json:"paths"`
	}
	if json.Unmarshal(body, &spec) != nil || spec.BasePath != "/api/v1" {
		t.Fatal("ZAP fixture API specification is invalid")
	}
	for _, path := range []string{"/users/me", "/projects"} {
		var operation struct {
			Responses map[string]struct {
				Description string `json:"description"`
			} `json:"responses"`
		}
		if json.Unmarshal(spec.Paths[path]["get"], &operation) != nil ||
			operation.Responses["200"].Description == "" {
			t.Fatalf(
				"fixture API specification lacks a read operation for %s",
				path,
			)
		}
	}
}

func captureTransportZapActor(
	t *testing.T,
	f transportFixture,
	role string,
	projects transportZapProjects,
) []map[string]any {
	t.Helper()
	web := f.client(t)
	login := transportLogin(t, f, web)
	page, html := transportResponse(t, web, transportRequest(t, "GET",
		f.URL+"/projects", ""), http.StatusOK)
	pageText := string(html)
	account := fmt.Sprintf(`aria-label="%s (%s)"`, f.Email, role)
	if !strings.Contains(pageText, account) {
		t.Fatal("web session did not match the fixture user and role")
	}
	admin := role == "admin"
	if !strings.Contains(pageText, transportZapMemberProject) ||
		strings.Contains(pageText, transportZapAdminProject) != admin {
		t.Fatal("web project visibility did not match fixture membership")
	}
	identity := checkTransportBearerIdentity(t, f, role)
	apiRequest := transportRequest(t, "GET", f.URL+"/api/v1/projects", "")
	apiRequest.Header.Set("Authorization", "Bearer "+f.Token)
	catalog, body := transportResponse(
		t,
		f.client(t),
		apiRequest,
		http.StatusOK,
	)
	var listed struct {
		Items []struct{ ID int64 } `json:"items"`
	}
	if json.Unmarshal(body, &listed) != nil {
		t.Fatal("API project catalog is invalid")
	}
	visible := make(map[int64]bool, len(listed.Items))
	for _, item := range listed.Items {
		visible[item.ID] = true
	}
	if !visible[projects.Member] || visible[projects.Admin] != admin {
		t.Fatal("API project visibility did not match fixture membership")
	}
	prefix := "/roles/" + role
	entries := []map[string]any{
		transportZapEntry(t, "POST", prefix+"/login", login),
		transportZapEntry(t, "GET", prefix+"/projects", page),
		transportZapEntry(t, "GET", prefix+"/api/v1/users/me", identity),
		transportZapEntry(t, "GET", prefix+"/api/v1/projects", catalog),
	}
	if admin {
		home, _ := transportResponse(t, web, transportRequest(t, "GET",
			f.URL+"/", ""), http.StatusOK)
		entries = append(entries, transportZapEntry(t, "GET", prefix+"/", home))
	}
	return entries
}
