package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"

	"durpdeploy/internal/swagger"
)

func TestSwagger_ServesSpec(t *testing.T) {
	h := NewSwaggerHandler()

	rr := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/swagger/spec", nil)
	h.Spec(rr, r)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", rr.Code, rr.Body.String())
	}
	if ct := rr.Header().
		Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("expected json content-type, got %q", ct)
	}
	if rr.Body.Len() == 0 {
		t.Fatal("expected non-empty spec body")
	}
	if rr.Body.String()[0] != '{' {
		t.Fatal("expected spec to start with {")
	}
}

func TestSwagger_SearchQueryOnListEndpoints(t *testing.T) {
	raw, err := swagger.ReadSpec()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct{ Name, In, Type string }
		}
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/deployments", "/projects/{id}/deployments", "/environments"} {
		found := 0
		for _, param := range doc.Paths[path]["get"].Parameters {
			if param.In == "query" && param.Name == "q" &&
				param.Type == "string" {
				found++
			}
		}
		if found != 1 {
			t.Errorf("%s: found %d q parameters, want 1", path, found)
		}
	}
}

func TestSwagger_AdminUserPreferencesAndTokens(t *testing.T) {
	raw, err := swagger.ReadSpec()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name string
				In   string
			}
			Responses map[string]struct {
				Schema struct {
					Ref string `json:"$ref"`
				}
			}
		}
		Definitions map[string]struct {
			Type       string
			Properties map[string]json.RawMessage
		}
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	for path, methods := range map[string][]string{
		"/admin/users/{id}/preferences":      {"get", "put"},
		"/admin/users/{id}/tokens":           {"get", "post"},
		"/admin/users/{id}/tokens/{tokenId}": {"patch", "delete"},
	} {
		for _, method := range methods {
			if _, ok := doc.Paths[path][method]; !ok {
				t.Errorf("missing swagger operation %s %s", method, path)
			}
		}
	}
	listOp := doc.Paths["/admin/users/{id}/tokens"]["get"]
	if got := listOp.Responses["200"].Schema.Ref; got != "#/definitions/TokenPageResponse" {
		t.Fatalf("list 200 schema = %q, want TokenPageResponse", got)
	}
	wantParams := map[string]bool{"limit": false, "offset": false}
	for _, p := range listOp.Parameters {
		if p.In == "query" {
			if _, ok := wantParams[p.Name]; ok {
				wantParams[p.Name] = true
			}
		}
	}
	for name, seen := range wantParams {
		if !seen {
			t.Errorf(
				"missing query param %q on GET /admin/users/{id}/tokens",
				name,
			)
		}
	}
	pageDef, ok := doc.Definitions["TokenPageResponse"]
	if !ok || pageDef.Type != "object" {
		t.Fatalf("TokenPageResponse missing or not object: %+v", pageDef)
	}
	for _, prop := range []string{"items", "total", "limit", "offset"} {
		if _, ok := pageDef.Properties[prop]; !ok {
			t.Errorf("TokenPageResponse missing property %q", prop)
		}
	}
}

func TestSwagger_UIRenders(t *testing.T) {
	h := NewSwaggerHandler()

	rr := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/swagger/index.html", nil)
	h.UI(rr, r)

	if rr.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	if len(body) == 0 {
		t.Fatal("expected non-empty UI body")
	}
	if body[0] != '<' {
		t.Fatal("expected UI to start with <")
	}
	for _, expected := range []string{
		"/static/swagger-ui/swagger-ui.css",
		`x-data="apiDocs"`,
		"/static/js/app.bundle.js",
		"/static/css/tailwind.min.css",
		`id="app-navbar"`,
		`id="page-content"`,
		`href="/projects"`,
		`aria-label="Toggle theme"`,
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("Swagger UI omits %q", expected)
		}
	}
	if strings.Contains(body, "https://unpkg.com/") {
		t.Error("Swagger UI must use the bundled assets")
	}
	if strings.Contains(body, "api-theme-toggle") ||
		strings.Contains(body, "Back to application") {
		t.Error("Swagger retained its separate application header")
	}
}

func TestSwaggerBuildInfoContract(t *testing.T) {
	spec, err := swagger.ReadSpec()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Security []map[string][]string `json:"security"`
		} `json:"paths"`
		Definitions map[string]struct {
			Properties map[string]struct {
				Type string `json:"type"`
			} `json:"properties"`
		} `json:"definitions"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatal(err)
	}
	security := doc.Paths["/version"]["get"].Security
	if len(security) != 1 || security[0]["bearer"] == nil {
		t.Fatal("version API must document bearer authentication")
	}
	for field, kind := range map[string]string{
		"version": "string", "build_number": "string",
		"commit": "string", "modified": "boolean",
	} {
		if doc.Definitions["BuildInfo"].Properties[field].Type != kind {
			t.Fatalf("build information schema omitted %s (%s)", field, kind)
		}
	}
}

func TestSwagger_VerificationAndRollbackRequireBearerAuth(t *testing.T) {
	// Given: the publicly served API contract.
	rr := httptest.NewRecorder()
	NewSwaggerHandler().Spec(rr,
		httptest.NewRequest(http.MethodGet, "/api/swagger/spec", nil))
	var doc struct {
		Paths map[string]map[string]struct {
			Security []map[string][]string `json:"security"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	// When: a client reads each protected verification/rollback operation.
	for _, route := range []struct{ path, method string }{
		{"/deployments/{id}/verification", "get"},
		{"/deployments/{id}/rollback", "get"},
		{"/deployments/{id}/rollback", "post"},
	} {
		security := doc.Paths[route.path][route.method].Security
		// Then: bearer authentication is required.
		if len(security) != 1 {
			t.Fatalf("%s %s auth=%v", route.method, route.path, security)
		}
		if _, ok := security[0]["bearer"]; !ok {
			t.Fatalf("%s %s omits bearer auth", route.method, route.path)
		}
	}
}

func TestSwagger_DeploymentRetryDocumentsCreatedResponse(t *testing.T) {
	// Given
	spec, err := swagger.ReadSpec()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]json.RawMessage `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatal(err)
	}

	// When
	responses := doc.Paths["/deployments/{id}/retry"]["post"].Responses

	// Then
	if _, ok := responses["201"]; !ok {
		t.Fatalf("retry responses = %v, want 201", responses)
	}
}

func TestSwagger_EnvironmentVerificationResponses(t *testing.T) {
	// Given: the publicly served API contract.
	rr := httptest.NewRecorder()
	NewSwaggerHandler().Spec(rr,
		httptest.NewRequest(http.MethodGet, "/api/swagger/spec", nil))
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]json.RawMessage `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	// When: clients read environment creation and update outcomes.
	for _, route := range []struct{ path, method string }{
		{"/environments", "post"}, {"/environments/{id}", "put"},
	} {
		// Then: verification authorization and validation errors are declared.
		for _, status := range []string{"403", "422"} {
			if _, ok := doc.Paths[route.path][route.method].Responses[status]; !ok {
				t.Fatalf("%s %s omits %s", route.method, route.path, status)
			}
		}
	}
}

func TestSwagger_DocumentsAgentEndpoints(t *testing.T) {
	spec, err := swagger.ReadSpec()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatal(err)
	}
	for _, route := range []struct {
		path   string
		method string
	}{
		{"/admin/agents", "get"},
		{"/admin/agents/pair", "post"},
		{"/admin/agents/{id}", "get"},
		{"/admin/agents/{id}/retry-pair", "post"},
		{"/admin/agents/{id}/revoke", "post"},
		{"/admin/agents/{id}/labels", "post"},
		{"/admin/agents/{id}/labels", "delete"},
	} {
		if _, ok := doc.Paths[route.path][route.method]; !ok {
			t.Errorf("missing %s %s", route.method, route.path)
		}
	}
}

// TestSwagger_AllPathParamsDeclared is a regression guard: every {name}
// placeholder in every path must be declared as an "in": "path" parameter on
// every operation under that path, and no path parameter may be declared for
// a name that doesn't appear in the path. The Swagger UI only surfaces
// declared parameters as injectable inputs, so a missing declaration makes
// the route un-callable from the UI.
func TestSwagger_AllPathParamsDeclared(t *testing.T) {
	spec, err := swagger.ReadSpec()
	if err != nil {
		t.Fatalf("failed to read embedded spec: %v", err)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatalf("failed to parse spec: %v", err)
	}

	placeholderRE := regexp.MustCompile(`\{([^}]+)\}`)
	var missing, over []string

	for path, methods := range doc.Paths {
		expected := map[string]struct{}{}
		for _, name := range placeholderRE.FindAllStringSubmatch(path, -1) {
			expected[name[1]] = struct{}{}
		}
		for method, raw := range methods {
			if method == "parameters" {
				continue
			}
			pathMissing, pathOver := compareSwaggerPathParameters(
				t,
				path,
				method,
				raw,
				expected,
			)
			missing = append(missing, pathMissing...)
			over = append(over, pathOver...)
		}
	}

	if len(missing) > 0 {
		sort.Strings(missing)
		t.Errorf("missing path parameter declarations (%d):\n  %s",
			len(missing), strings.Join(missing, "\n  "))
	}
	if len(over) > 0 {
		sort.Strings(over)
		t.Errorf("over-declared path parameters (%d):\n  %s",
			len(over), strings.Join(over, "\n  "))
	}
}

func compareSwaggerPathParameters(
	t *testing.T,
	path, method string,
	raw json.RawMessage,
	expected map[string]struct{},
) ([]string, []string) {
	t.Helper()
	var missing, over []string
	var op struct {
		Parameters []struct {
			Name string `json:"name"`
			In   string `json:"in"`
		} `json:"parameters"`
	}
	if err := json.Unmarshal(raw, &op); err != nil {
		t.Fatalf("failed to parse %s %s: %v", method, path, err)
	}
	declared := map[string]struct{}{}
	for _, p := range op.Parameters {
		if p.In == "path" {
			declared[p.Name] = struct{}{}
		}
	}
	for name := range expected {
		if _, ok := declared[name]; !ok {
			missing = append(missing,
				method+" "+path+" missing path param {"+name+"}")
		}
	}
	for name := range declared {
		if _, ok := expected[name]; !ok {
			over = append(over,
				method+" "+path+" declares path param "+name+
					" but path placeholders are ["+
					strings.Join(sortedKeys(expected), ",")+"]")
		}
	}
	return missing, over
}

func sortedKeys(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestSwagger_RunbookWritesDocumentBodiesAndResponses(t *testing.T) {
	spec, err := swagger.ReadSpec()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name   string `json:"name"`
				Schema struct {
					Ref string `json:"$ref"`
				} `json:"schema"`
			} `json:"parameters"`
			Responses map[string]struct {
				Schema struct {
					Ref string `json:"$ref"`
				} `json:"schema"`
			} `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatal(err)
	}
	for _, route := range []struct {
		path, method, request, response string
	}{
		{"/projects/{id}/runbooks", "post", "RunbookSaveRequest", "RunbookSaveResponse"},
		{"/projects/{id}/runbooks/{runbookId}", "put", "RunbookSaveRequest", "RunbookSaveResponse"},
		{"/projects/{id}/runbooks/{runbookId}/executions", "post", "RunbookExecuteRequest", "RunbookExecution"},
		{"/projects/{id}/runbooks/{runbookId}/schedules", "post", "RunbookScheduleRequest", "RunbookSchedule"},
	} {
		operation := doc.Paths[route.path][route.method]
		foundBody := false
		for _, parameter := range operation.Parameters {
			if parameter.Name == "body" && parameter.Schema.Ref ==
				"#/definitions/"+route.request {
				foundBody = true
			}
		}
		if !foundBody || operation.Responses["201"].Schema.Ref !=
			"#/definitions/"+route.response {
			t.Fatalf("%s %s missing %s body or %s response",
				route.method, route.path, route.request, route.response)
		}
	}
}

func TestSwagger_ListAndGlobalNotificationsContracts(t *testing.T) {
	spec, err := swagger.ReadSpec()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Parameters []struct {
				Name   string `json:"name"`
				In     string `json:"in"`
				Schema struct {
					Ref string `json:"$ref"`
				} `json:"schema"`
			} `json:"parameters"`
			Responses map[string]struct {
				Schema struct {
					Ref string `json:"$ref"`
				} `json:"schema"`
			} `json:"responses"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatal(err)
	}
	for path, model := range map[string]string{
		"/projects/{id}/steps":            "PaginatedResponse",
		"/templates":                      "PaginatedResponse",
		"/projects/{id}/templates-picker": "StepTemplateListResponse",
	} {
		got := doc.Paths[path]["get"].Responses["200"].Schema.Ref
		if got != "#/definitions/"+model {
			t.Errorf("GET %s 200 schema = %q, want %s", path, got, model)
		}
	}
	foundBody := false
	for _, p := range doc.Paths["/admin/notifications/settings"]["put"].
		Parameters {
		if p.In == "body" && p.Name == "body" &&
			p.Schema.Ref == "#/definitions/GlobalNotificationRequest" {
			foundBody = true
		}
	}
	if !foundBody {
		t.Fatal(
			"updateNotificationSettings missing GlobalNotificationRequest body",
		)
	}
}

func TestSwagger_UserListEnvelope(t *testing.T) {
	spec, err := swagger.ReadSpec()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			Responses map[string]struct {
				Schema struct {
					Ref string `json:"$ref"`
				} `json:"schema"`
			} `json:"responses"`
		} `json:"paths"`
		Definitions map[string]struct {
			Type       string `json:"type"`
			Properties map[string]struct {
				Type  string `json:"type"`
				Items struct {
					Ref string `json:"$ref"`
				} `json:"items"`
			} `json:"properties"`
		} `json:"definitions"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatal(err)
	}
	gotRef := doc.Paths["/admin/users"]["get"].Responses["200"].Schema.Ref
	if gotRef != "#/definitions/UserListResponse" {
		t.Fatalf("GET /admin/users 200 schema = %q, want UserListResponse",
			gotRef)
	}
	def, ok := doc.Definitions["UserListResponse"]
	if !ok || def.Type != "object" {
		t.Fatalf("UserListResponse missing or not object: %+v", def)
	}
	if got := def.Properties["items"].Items.Ref; got !=
		"#/definitions/UserResponse" {
		t.Fatalf("UserListResponse items.$ref = %q, want UserResponse", got)
	}
	for _, prop := range []string{"items", "total", "limit", "offset"} {
		if _, exists := def.Properties[prop]; !exists {
			t.Errorf("UserListResponse missing property %q", prop)
		}
	}
}
