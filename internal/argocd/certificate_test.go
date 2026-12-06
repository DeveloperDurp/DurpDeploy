package argocd

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
)

func TestCertificateProbeVerification(t *testing.T) {
	client, config := fixtureClient(
		t,
		func(http.ResponseWriter, *http.Request) {
			t.Error("certificate probe sent an HTTP request")
		},
	)
	transport := client.HTTP.Transport.(*http.Transport)
	trustedRoots := transport.TLSClientConfig.RootCAs
	dial := transport.DialContext
	block, _ := pem.Decode([]byte(config.CA))
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name         string
		roots        *x509.CertPool
		trustInvalid bool
		wantPin      string
		wantDials    int
		wantFailure  bool
	}{
		{name: "system policy", roots: trustedRoots, wantDials: 1},
		{
			name: "verified leaf enrollment", roots: trustedRoots,
			trustInvalid: true, wantPin: certificatePin(leaf), wantDials: 1,
		},
		{
			name: "untrusted leaf rejected", roots: x509.NewCertPool(),
			wantDials: 1, wantFailure: true,
		},
		{
			name: "untrusted leaf enrolled", roots: x509.NewCertPool(),
			trustInvalid: true, wantPin: certificatePin(leaf), wantDials: 2,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			transport.TLSClientConfig.RootCAs = test.roots
			dials := 0
			transport.DialContext = func(
				ctx context.Context, network, address string,
			) (net.Conn, error) {
				dials++
				return dial(ctx, network, address)
			}
			pin, err := probeTLSHandshake(t.Context(), transport, "tcp",
				strings.TrimPrefix(config.URL, "https://"), test.trustInvalid)
			var failure *tls.CertificateVerificationError
			if test.wantFailure {
				if !errors.As(err, &failure) {
					t.Fatalf("wanted verification error, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if pin != test.wantPin || dials != test.wantDials {
				t.Fatalf("pin = %q, dials = %d", pin, dials)
			}
		})
	}
}
