package verification_test

import (
	"errors"
	"strings"
	"testing"

	"durpdeploy/internal/verification"
)

func TestParseHTTPURLAcceptsPermittedDestinations(t *testing.T) {
	for _, target := range []string{
		"https://example.com/health",
		"http://service.example:8080/ready?probe=1",
		"  HTTPS://EXAMPLE.COM:1/health  ",
		"https://example.com:65535/health",
		"https://example.com./health", "https://EXAMPLE.COM./health",
		"https://2130706433.example/health", "https://0x7f.example/health",
		"https://example.123/health", "http://host.containers.internal/health",
		"http://8.8.8.8/health", "http://8.8.8.8./health",
		"http://10.0.0.1/health", "http://10.0.0.1./health",
		"http://172.16.0.1:8443/health", "http://192.168.1.1/health",
		"http://100.64.0.1/health", "http://100.100.100.199/health",
		"http://100.100.100.201/health",
		"https://[2001:4860:4860::8888]/health",
		"http://[2001:4860:4860::8888]:8080/health",
		"http://[fd00::1]/health", "http://[fd00:ec2::253]/health",
		"http://[fd00:ec2::255]/health",
	} {
		t.Run(target, func(t *testing.T) {
			got, err := verification.Parse("http", target, 0)
			if err != nil {
				t.Fatalf("Parse(%q) returned error: %v", target, err)
			}
			if got.Kind != verification.HTTP ||
				got.Target != strings.TrimSpace(target) ||
				got.TimeoutSeconds != verification.DefaultTimeout {
				t.Fatalf("unexpected settings: %+v", got)
			}
		})
	}
}

func TestParseHTTPURLRejectsBlockedAndMalformedTargets(t *testing.T) {
	for _, target := range []string{
		"", "   ", "http:///health", "https://:8080/health",
		"http://./health", "http://[::invalid]/health", "http://[::1/health",
		"ftp://example.com/health", "file:///etc/passwd",
		"https://user:pass@example.com/health",
		"https://user@example.com/health", "https://example.com/health#frag",
		"http:example.com/health", "https://example.com:0/health",
		"https://example.com:65536/health", "https://example.com:abc/health",
		"http://localhost/health", "http://LOCALHOST./health",
		"http://service.localhost/health", "http://service.localhost./health",
		"http://127.0.0.1/health", "http://127.0.0.1./health",
		"http://[::1]/health", "http://[::1.]/health",
		"http://[::ffff:127.0.0.1]/health",
		"http://[::ffff:127.0.0.1.]/health",
		"http://2130706433/health", "http://0x7f000001/health",
		"http://0X7F.0.0.1/health", "http://0x7f.0.0.1./health",
		"http://0177.0.0.1/health", "http://127.1/health",
		"http://127.0.1/health", "http://127.000.0.1/health",
		"http://2852039166/health", "http://0xa9.0xfe.0xa9.0xfe/health",
		"http://0251.0376.0251.0376/health", "http://134744072/health",
		"http://999.999.999.999/health",
		"http://169.254.169.254/latest/meta-data/",
		"http://169.254.169.254./latest/meta-data/",
		"http://100.100.100.200/latest/meta-data/",
		"http://100.100.100.200./latest/meta-data/",
		"http://[::ffff:100.100.100.200]/latest/meta-data/",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://[fd00:0ec2:0:0:0:0:0:0254]/latest/meta-data/",
		"http://[fe80::1]/health", "http://0.0.0.0/health",
		"http://[::]/health", "http://224.0.0.1/health",
		"http://[ff02::1]/health", "http://255.255.255.255/health",
		"http://[fe80::1%25eth0]/health", "http://[fd00::1%25eth0]/health",
		"http://[2001:4860:4860::8888%25eth0]/health",
		"http://example.com%25eth0/health",
	} {
		t.Run(target, func(t *testing.T) {
			if _, err := verification.Parse(
				"http", target, 10,
			); !errors.Is(err, verification.ErrInvalid) {
				t.Fatalf(
					"Parse(%q) err = %v, want %v",
					target, err, verification.ErrInvalid,
				)
			}
		})
	}
}
