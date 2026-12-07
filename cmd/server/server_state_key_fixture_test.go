package main

import (
	"database/sql"
	"durpdeploy/internal/testutil"
	"encoding/json"
	"path/filepath"
	"testing"

	"durpdeploy/internal/db"
	"durpdeploy/internal/migrate"
	"durpdeploy/internal/repository"
	"durpdeploy/internal/secret"
	"durpdeploy/internal/testutil/sqlitefixture"
)

type serverStateKeyFixture struct {
	repo     *repository.Repository
	rotation secretKeyRotation
}

func newServerStateKeyFixture(t *testing.T) serverStateKeyFixture {
	t.Helper()
	return newServerStateKeyFixtureDSN(
		t,
		sqlitefixture.DSN(t, filepath.Join(t.TempDir(), "rotation.db"), ""),
	)
}

func newServerStateKeyFixtureDSN(
	t *testing.T,
	dsn string,
) serverStateKeyFixture {
	t.Helper()
	conn, err := migrate.Run(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	oldBox, err := secret.NewBox(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 32)
	key[0] = 1
	newBox, err := secret.NewBox(key)
	if err != nil {
		t.Fatal(err)
	}
	f := serverStateKeyFixture{
		repository.New(conn),
		secretKeyRotation{oldBox: oldBox, newBox: newBox},
	}
	statements := []string{
		"INSERT INTO users(email,password_hash,name,role) VALUES('rotation@example.test','unused','rotation','admin')",
		"INSERT INTO projects(name) VALUES('server-state')",
		"INSERT INTO environments(name) VALUES('server-state')",
		"INSERT INTO releases(project_id,version,steps_json) VALUES(1,'1','[]')",
		"INSERT INTO deployments(release_id,environment_id,status) VALUES(1,1,'pending')",
		"INSERT INTO deployment_steps(deployment_id,step_index,name,script_body) VALUES(1,0,'rotation','echo test')",
		"INSERT INTO agents(id,name,endpoint,created_at,updated_at) VALUES('agent','rotation','https://agent.test',100,200)",
	}
	for _, statement := range statements {
		if _, err := conn.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f serverStateKeyFixture) rotate(t *testing.T, plaintext bool) error {
	t.Helper()
	rotation := f.rotation
	rotation.plaintext = plaintext
	return f.repo.WithTx(t.Context(), func(q *db.Queries) error {
		return rotateStoredCredentials(t.Context(), q, rotation)
	})
}

type serverStateStore struct {
	name, insert, read, metadata string
	enrollment                   bool
	notNull                      bool
	setup                        []string
}

var serverStateStores = []serverStateStore{
	{
		name:     "totp",
		insert:   "INSERT INTO mfa_totp(user_id,encrypted_seed,last_accepted_step,created_at,updated_at) VALUES(1,?,123,100,200)",
		read:     "SELECT encrypted_seed FROM mfa_totp",
		metadata: "SELECT user_id,last_accepted_step,created_at,updated_at FROM mfa_totp",
	},
	{
		name:       "enrollment",
		enrollment: true,
		insert:     "INSERT INTO mfa_challenges(token_hash,user_id,purpose,csrf_hash,ceremony_json,attempts,expires_at,created_at) VALUES(zeroblob(32),1,'totp_enroll',zeroblob(32),?,3,123456,100)",
		read:       "SELECT ceremony_json FROM mfa_challenges",
		metadata:   "SELECT token_hash,user_id,session_id,purpose,csrf_hash,attempts,expires_at,created_at FROM mfa_challenges",
	},
	{
		name:     "project-template",
		insert:   "INSERT INTO project_templates(source_project_id,created_by,name,description,snapshot_json,created_at) VALUES(1,1,'rotation','template',?,100)",
		read:     "SELECT snapshot_json FROM project_templates",
		metadata: "SELECT id,source_project_id,created_by,name,description,created_at FROM project_templates",
	},
	{
		name:     "agent",
		insert:   "UPDATE agents SET encrypted_identity = ?",
		read:     "SELECT encrypted_identity FROM agents",
		metadata: "SELECT id,status,certificate_pem,certificate_fingerprint,last_heartbeat_at,revoked_at,created_at,updated_at FROM agents",
	},
	{
		name:     "pairing",
		insert:   "INSERT INTO agent_pairings(agent_id,pairing_code_hash,agent_public_identity,agent_pin,encrypted_identity,expires_at,created_at,updated_at) VALUES('agent',zeroblob(32),'identity',printf('%064d',1),?,123456,100,200)",
		read:     "SELECT encrypted_identity FROM agent_pairings",
		metadata: "SELECT agent_id,pairing_code_hash,agent_public_identity,agent_pin,server_public_identity,server_pin,state,expires_at,paired_at,created_at,updated_at,server_pull_endpoint FROM agent_pairings",
	},
	{
		name:     "claim",
		insert:   "INSERT INTO remote_deployment_claims(deployment_id,agent_id,state,claim_token_hash,ciphertext,claim_expires_at,last_heartbeat_at,log_buffer_ciphertext,created_at,updated_at) VALUES(1,'agent','claimed',zeroblob(32),'agent-sealed-payload',123456,123,?,100,200)",
		read:     "SELECT log_buffer_ciphertext FROM remote_deployment_claims",
		metadata: "SELECT deployment_id,agent_id,state,reason,claim_token_hash,ciphertext,claim_expires_at,last_heartbeat_at,started_at,finished_at,cancel_requested_at,cleanup_confirmed_at,created_at,updated_at FROM remote_deployment_claims",
	},
	{
		name:     "step",
		insert:   "INSERT INTO remote_step_runs(deployment_id,step_index,agent_id,state,claim_token_hash,ciphertext,claim_expires_at,last_heartbeat_at,log_buffer_ciphertext,created_at,updated_at) VALUES(1,0,'agent','claimed',zeroblob(32),'agent-sealed-payload',123456,123,?,100,200)",
		read:     "SELECT log_buffer_ciphertext FROM remote_step_runs",
		metadata: "SELECT deployment_id,step_index,agent_id,state,claim_token_hash,ciphertext,claim_expires_at,last_heartbeat_at,started_at,finished_at,cancel_requested_at,cleanup_confirmed_at,recovery_cancelled,created_at,updated_at FROM remote_step_runs",
	},
	{
		name: "argocd-connection", notNull: true,
		insert:   "INSERT INTO argocd_connections(project_id,environment_id,config_ciphertext,identity_json,revision,updated_at) VALUES(1,1,?,'{}',2,100)",
		read:     "SELECT config_ciphertext FROM argocd_connections",
		metadata: "SELECT project_id,environment_id,identity_json,revision,updated_at FROM argocd_connections",
	},
	{
		name: "argocd-sync", notNull: true,
		insert:   "INSERT INTO argocd_sync_requests(deployment_id,config_ciphertext,config_key,snapshot_json,operation_key,actor_id,created_at) VALUES(1,?,'key','{}','operation',1,100)",
		read:     "SELECT config_ciphertext FROM argocd_sync_requests",
		metadata: "SELECT deployment_id,config_key,snapshot_json,operation_key,actor_id,state,phase,cancel_requested,last_checked_at,created_at FROM argocd_sync_requests",
	},
	{
		name: "argocd-package-source", notNull: true,
		insert:   "INSERT INTO argocd_package_sources(project_id,environment_id,source_key,source_url,credential_ciphertext,credential_hash) VALUES(1,1,'source','https://deploy.example/source',?,'hash')",
		read:     "SELECT credential_ciphertext FROM argocd_package_sources",
		metadata: "SELECT project_id,source_key,source_url,credential_hash FROM argocd_package_sources",
	},
	{
		name: "argocd-instance-credential", notNull: true,
		setup: []string{
			"INSERT INTO argocd_instances(id,name,endpoint,ca) VALUES('instance','rotation','https://argocd.example','')",
		},
		insert:   "INSERT INTO argocd_instance_credentials(id,instance_id,name,token_ciphertext) VALUES('credential','instance','rotation',?)",
		read:     "SELECT token_ciphertext FROM argocd_instance_credentials",
		metadata: "SELECT id,instance_id,name FROM argocd_instance_credentials",
	},
	{
		name: "argocd-package-bundle", notNull: true,
		setup: []string{
			"INSERT INTO argocd_package_sources(project_id,environment_id,source_key,source_url,credential_ciphertext,credential_hash) SELECT 1,1,'source','https://deploy.example/source','','hash' WHERE NOT EXISTS (SELECT 1 FROM argocd_package_sources WHERE project_id=1)",
			"INSERT INTO package_repositories(project_id,name,url_template,auth_type,username,credential) SELECT 1,'rotation-package','https://packages.example/{version}.zip','noauth','','' WHERE NOT EXISTS (SELECT 1 FROM package_repositories WHERE project_id=1)",
		},
		insert:   "INSERT INTO argocd_package_bundles(id,project_id,release_id,connection_revision,environment_id,environment_name,config_key,settings_key,owner_key,source_key,artifact_repository_id,artifact_key,artifact_url,artifact_version,artifact_sha256,artifact_size,chart_name,chart_version,chart_sha256,chart_ciphertext,inventory_json,before_json,definition_json,fingerprint,created_at) VALUES('bundle',1,1,1,1,'dev','key','settings','owner','source',1,'generation','https://packages.example/1.zip','1','sha',1,'chart','1','chart-sha',?,'[]','{}','{}','fingerprint',100)",
		read:     "SELECT chart_ciphertext FROM argocd_package_bundles",
		metadata: "SELECT id,project_id,release_id,source_key,chart_sha256,inventory_json,published FROM argocd_package_bundles",
	},
}

func (s serverStateStore) prepare(
	t *testing.T,
	f serverStateKeyFixture,
) {
	t.Helper()
	for _, statement := range s.setup {
		if _, err := f.repo.DB.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func (s serverStateStore) seed(
	t *testing.T,
	f serverStateKeyFixture,
	value string,
) {
	t.Helper()
	s.prepare(t, f)
	if s.enrollment {
		encoded, err := json.Marshal(
			map[string]string{"encrypted_seed": value, "extra": "retained"},
		)
		if err != nil {
			t.Fatal(err)
		}
		value = string(encoded)
	}
	if _, err := f.repo.DB.ExecContext(
		t.Context(),
		s.insert,
		value,
	); err != nil {
		t.Fatal(err)
	}
}

func (s serverStateStore) ciphertext(
	t *testing.T,
	f serverStateKeyFixture,
) string {
	t.Helper()
	var value string
	if err := f.repo.DB.QueryRowContext(t.Context(), s.read).
		Scan(&value); err != nil {
		t.Fatal(err)
	}
	if s.enrollment {
		var ceremony map[string]string
		if err := json.Unmarshal([]byte(value), &ceremony); err != nil {
			t.Fatal(err)
		}
		if ceremony["extra"] != "retained" {
			t.Fatal("ceremony metadata changed")
		}
		value = ceremony["encrypted_seed"]
	}
	return value
}

func rotationMetadata(t *testing.T, conn *sql.DB, query string) []any {
	t.Helper()
	rows, err := conn.QueryContext(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer testutil.Close(t, rows)
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	values := make([]any, len(columns))
	pointers := make([]any, len(columns))
	for i := range values {
		pointers[i] = &values[i]
	}
	if !rows.Next() {
		t.Fatal("missing metadata row")
	}
	if err := rows.Scan(pointers...); err != nil {
		t.Fatal(err)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return values
}
