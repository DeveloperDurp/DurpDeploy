def check($condition; $message):
  if $condition then . else error($message) end;

def route:
  if .method == "POST" and .uri == "https://durpdeploy-fixture.invalid/login" then "/login"
  elif .method == "GET" and .uri == "https://durpdeploy-fixture.invalid/" then "/"
  elif .method == "GET" and .uri == "https://durpdeploy-fixture.invalid/api/v1/users/me" then "/api/v1/users/me"
  elif .method == "GET" and .uri == "https://durpdeploy-fixture.invalid/detection-fixture" then "/detection-fixture"
  else error("unexpected passive finding location")
  end;

check(length == 1; "expected one passive report") | .[0]
| check(."@version" == "2.17.1" and (.site | type == "array");
    "unexpected passive report format")
| [
    .site[]
    | check((.alerts | type) == "array"; "invalid passive alert list")
    | .alerts[]
    | check(
        (.pluginid | IN("10010", "10011", "10020", "10021", "10035", "10036", "10037", "10054"))
        and (.riskcode | IN("0", "1", "2", "3"))
        and (.confidence | IN("0", "1", "2", "3", "4"))
        and (.instances | type == "array" and length > 0);
        "invalid passive alert")
    | { id: .pluginid, risk: (.riskcode | tonumber), confidence: (.confidence | tonumber) } as $alert
    | .instances[]
    | $alert + {route: route}
  ] as $alerts
| $alerts
| check(all(("10010", "10011", "10021", "10054");
    . as $rule | any($alerts[]; .id == $rule and .route == "/detection-fixture"
      and .risk == 1 and .confidence >= 2)); "passive detection control did not alert")
| map(select(.route != "/detection-fixture"))
| {
    version: "2.17.1",
    commit: $commit,
    coverage: [
      {auth: "admin-login", route: "/login"},
      {auth: "admin-web", route: "/"},
      {auth: "admin-api", route: "/api/v1/users/me"}
    ],
    detection_control: true,
    findings: (sort_by(.id, .route, .risk, .confidence)
      | group_by(.id, .route, .risk, .confidence)
      | map(.[0] + {count: length})),
    passed: all(.[]; .risk < 2 or .confidence < 2)
  }
