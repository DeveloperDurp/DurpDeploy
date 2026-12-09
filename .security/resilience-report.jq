def required($pattern):
  [split("\n")[] | match($pattern).captures[0].string | fromjson];

($app | required("^[ \\t]+log_lifecycle_e2e_test\\.go:[0-9]+: RESILIENCE_RESOURCE (\\{\"phase\":\"(?:warm|live|recovered|settled)\",\"fds\":[0-9]+,\"rss_kib\":[0-9]+,\"cpu_ticks\":[0-9]+,\"health_p95_us\":[0-9]+\\})$")) as $samples |
($app | required("^[ \\t]+login_resilience_e2e_test\\.go:[0-9]+: RESILIENCE_LOGIN (\\{\"attempts\":[0-9]+,\"throttled\":[0-9]+,\"health_us\":[0-9]+,\"elapsed_us\":[0-9]+\\})$")) as $login |
($app | [split("\n")[] | match("^--- PASS: (Test[A-Za-z0-9]+) \\(").captures[0].string] | sort) as $passed |
if ($samples | map(.phase)) == ["warm", "live", "recovered", "settled"]
   and ($login | length) == 1
   and $login[0].attempts == 14 and $login[0].throttled == 4
   and $passed == ["TestBoundedConcurrentLoginResilienceAPIWebE2E",
                   "TestBoundedRequestRecoveryAPIWebE2E",
                   "TestConcurrentLogDisconnectAPIWebE2E",
                   "TestConfiguredRequestBodyAPIWebE2E"]
   and ($probes | length) == 1
   and ($probes[0] | .requests == 10 and .status_codes == {"200": 10}
        and .success == 1 and (.latencies["95th"] | type == "number"))
then {attempt:$attempt, resources:$samples, login:$login[0],
      health_stream:{requests:10, http_200:10, p95_us:($probes[0].latencies["95th"] / 1000 | floor)}}
else error("controlled resilience checks or measurements were incomplete")
end
