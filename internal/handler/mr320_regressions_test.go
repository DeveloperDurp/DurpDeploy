package handler

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"durpdeploy/internal/auth"
	"durpdeploy/internal/db"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/testutil/sqlitefixture"
	"github.com/go-chi/chi/v5"
	"golang.org/x/crypto/ssh"
)

type mr320WebFixture struct {
	repo   *repository.Repository
	router *chi.Mux
}

func newMR320WebFixture(t *testing.T) mr320WebFixture {
	t.Helper()
	repo := repository.New(sqlitefixture.Memory(t))
	envH := NewEnvironmentHandler(repo)
	lcH := NewLifecycleHandler(repo)
	tplH := NewStepTemplateHandler(repo)
	userH := NewUsersHandler(repo)

	r := chi.NewRouter()
	r.Get("/environments/{id}/edit", envH.EditEnvironment)
	r.Put("/environments/{id}", envH.UpdateEnvironment)
	r.Post("/lifecycles/{id}", lcH.SaveLifecycle)
	r.Get("/templates/{id}/edit", tplH.EditTemplateForm)
	r.Put("/templates/{id}", tplH.UpdateTemplate)
	r.Post(
		"/projects/{id}/steps/from-template/{templateId}",
		tplH.InsertTemplate,
	)
	r.Post("/admin/users", userH.CreateUser)
	return mr320WebFixture{repo: repo, router: r}
}

func (f mr320WebFixture) do(
	method, target string,
	form url.Values,
) *httptest.ResponseRecorder {
	body := strings.NewReader(form.Encode())
	req := httptest.NewRequest(method, target, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req = auth.SetUser(req, &db.User{ID: 1, Role: "admin"})
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func TestMR320WebMissingRoutesReturn404(t *testing.T) {
	f := newMR320WebFixture(t)
	for _, tc := range []struct {
		name   string
		method string
		path   string
		form   url.Values
	}{
		{"edit missing env", http.MethodGet, "/environments/999/edit", nil},
		{"update missing env", http.MethodPut, "/environments/999",
			url.Values{"name": {"env"}}},
		{"update missing lifecycle", http.MethodPost, "/lifecycles/999",
			url.Values{"name": {"lc"}, "_method": {"put"}}},
		{"edit missing template", http.MethodGet, "/templates/999/edit", nil},
		{"update missing template", http.MethodPut, "/templates/999",
			url.Values{"name": {"tpl"}}},
		{"insert missing template", http.MethodPost,
			"/projects/1/steps/from-template/999", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.do(tc.method, tc.path, tc.form)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d body=%q, want 404",
					rec.Code, rec.Body.String())
			}
		})
	}
}

func TestMR320WebDeploymentFilterShowsCleanupUnconfirmed(t *testing.T) {
	f := newMR320WebFixture(t)
	if _, ok := allowedStatuses["cleanup_unconfirmed"]; !ok {
		t.Fatal("allowedStatuses missing cleanup_unconfirmed")
	}
	depH := NewDeploymentHandler(f.repo, nil)
	dr := chi.NewRouter()
	dr.Get("/deployments", depH.ListDeployments)
	req := httptest.NewRequest(
		http.MethodGet, "/deployments?status=cleanup_unconfirmed", nil,
	)
	req = auth.SetUser(req, &db.User{ID: 1, Role: "admin"})
	rec := httptest.NewRecorder()
	dr.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%q", rec.Code, rec.Body.String())
	}
	if !strings.Contains(
		rec.Body.String(),
		`<option value="cleanup_unconfirmed" selected>`,
	) {
		t.Fatalf("missing selected cleanup_unconfirmed option in %s",
			rec.Body.String())
	}
}

func TestMR320WebCreateUserDBErrorReturns500(t *testing.T) {
	f := newMR320WebFixture(t)
	if _, err := f.repo.DB.ExecContext(t.Context(), `
CREATE TRIGGER reject_user_insert BEFORE INSERT ON users
BEGIN SELECT RAISE(FAIL, 'disk unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	rec := f.do(http.MethodPost, "/admin/users", url.Values{
		"email":                 {"nonunique@example.com"},
		"name":                  {"User"},
		"password":              {"StrongPassword123!"},
		"password_confirmation": {"StrongPassword123!"},
		"role":                  {"viewer"},
	})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d body=%q, want 500", rec.Code, rec.Body.String())
	}
}

func TestMR320WebTimeoutOnlyEnvUpdatePreservesCheck(t *testing.T) {
	f := newMR320WebFixture(t)
	env, err := f.repo.Queries.CreateEnvironment(
		t.Context(),
		db.CreateEnvironmentParams{Name: "verify-env"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.UpdateEnvironment(
		t.Context(),
		db.UpdateEnvironmentParams{
			ID:                         env.ID,
			Name:                       env.Name,
			VerificationType:           "http",
			VerificationTarget:         "https://example.invalid/health",
			VerificationTimeoutSeconds: 15,
			ConfigureVerification:      1,
		},
	); err != nil {
		t.Fatal(err)
	}
	rec := f.do(
		http.MethodPut,
		"/environments/"+strconv.FormatInt(env.ID, 10),
		url.Values{
			"name":                         {env.Name},
			"verification_timeout_seconds": {"45"},
		},
	)
	if rec.Code != http.StatusSeeOther && rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%q", rec.Code, rec.Body.String())
	}
	stored, err := f.repo.GetEnvironment(t.Context(), env.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.VerificationType != "http" ||
		stored.VerificationTarget != "https://example.invalid/health" ||
		stored.VerificationTimeoutSeconds != 45 {
		t.Fatalf("verification fields clobbered: %+v", stored)
	}
}

func TestMR320WebRunbookAnsibleValidation(t *testing.T) {
	f := newMR320WebFixture(t)
	proj, err := f.repo.Queries.CreateProject(
		t.Context(),
		db.CreateProjectParams{Name: "rb-ansible"},
	)
	if err != nil {
		t.Fatal(err)
	}
	rbH := NewRunbookHandler(f.repo, nil)
	rr := chi.NewRouter()
	rr.Post("/projects/{id}/runbooks", rbH.Save)
	form := mr320AnsibleRunbookForm(t)

	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(
			http.MethodPost,
			"/projects/"+strconv.FormatInt(proj.ID, 10)+"/runbooks",
			strings.NewReader(form.Encode()),
		)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req = auth.SetUser(req, &db.User{ID: 1, Role: "admin"})
		rec := httptest.NewRecorder()
		rr.ServeHTTP(rec, req)
		return rec
	}

	missing := post()
	if missing.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(missing.Body.String(), "credential") {
		t.Fatalf("missing ref status = %d body=%q, want 422 credential error",
			missing.Code, missing.Body.String())
	}
	if _, err := f.repo.DB.ExecContext(
		t.Context(), `DROP TABLE variables`,
	); err != nil {
		t.Fatal(err)
	}
	broken := post()
	if broken.Code != http.StatusInternalServerError ||
		!strings.Contains(broken.Body.String(),
			"Failed to validate runbook step") ||
		strings.Contains(broken.Body.String(), "no such table") {
		t.Fatalf("lookup err status=%d body=%q, want generic 500",
			broken.Code, broken.Body.String())
	}
}

func mr320AnsibleRunbookForm(t *testing.T) url.Values {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{
		"connection":       "ssh",
		"ssh_key_variable": "MISSING_KEY",
		"known_hosts":      "h " + string(ssh.MarshalAuthorizedKey(key)),
		"playbook":         "- hosts: all\n  tasks: []\n",
		"inventory":        "all: {hosts: {h: {}}}\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	return url.Values{
		"name":             {"rb"},
		"step_name":        {"ans"},
		"step_kind":        {"ansible"},
		"step_script":      {""},
		"step_interpreter": {"bash"},
		"step_timeout":     {"60"},
		"step_retries":     {"0"},
		"step_target":      {"local"},
		"step_network":     {"bridge"},
		"step_selectors":   {""},
		"step_image":       {"alpine:3.20"},
		"step_ansible":     {string(raw)},
	}
}
