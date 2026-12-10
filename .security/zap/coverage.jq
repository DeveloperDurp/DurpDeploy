def fixture_origin: "https://durpdeploy-fixture.invalid";

def fixture_coverage:
  [
    ("admin", "viewer", "deployer", "maintainer") as $role
    | ([
        {method: "POST", route: "/login", auth: "login", status: 303},
        {method: "GET", route: "/projects", auth: "session", status: 200},
        {method: "GET", route: "/api/v1/users/me", auth: "bearer", status: 200},
        {method: "GET", route: "/api/v1/projects", auth: "bearer", status: 200}
      ] + if $role == "admin" then
        [{method: "GET", route: "/", auth: "session", status: 200}]
      else [] end)[]
    | . + {role: $role}
  ];

def fixture_url: fixture_origin + "/roles/" + .role + .route;
def control_url: fixture_origin + "/detection-fixture";

def fixture_requests:
  (fixture_coverage | map([.method, fixture_url, .status])) +
  [["GET", control_url, 200]];

def valid_fixture_requests:
  [.log.entries[] | [.request.method, .request.url, .response.status]] == fixture_requests;
