package argocd

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"strings"
)

// ProbeCertificate reads the peer through a TLS handshake before registration.
// When the operator accepts invalid certificates, it returns the peer's pin.
func ProbeCertificate(
	ctx context.Context,
	config Config,
	trustInvalid bool,
) (string, error) {
	if config.CertificatePin != "" || (trustInvalid && config.CA != "") {
		return "", ErrInvalid
	}
	client, err := NewClient(config)
	if err != nil {
		return "", err
	}
	defer client.Close()
	transport := client.HTTP.Transport.(*http.Transport)
	var observed string
	read := errors.New("ArgoCD certificate read")
	// The runtime transport selects the canonical address and TLS protocols.
	// Always return an error from the dial so it never sends an HTTP request.
	transport.DialTLSContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		pin, err := probeTLSHandshake(
			ctx,
			transport,
			network,
			address,
			trustInvalid,
		)
		if err != nil {
			return nil, err
		}
		observed = pin
		return nil, read
	}
	request, err := http.NewRequestWithContext(
		ctx,
		http.MethodHead,
		config.URL,
		nil,
	)
	if err != nil {
		return "", ErrInvalid
	}
	response, err := client.HTTP.Do(request)
	if response != nil {
		_ = response.Body.Close()
	}
	if errors.Is(err, read) {
		return observed, nil
	}
	var failure *tls.CertificateVerificationError
	if errors.As(err, &failure) || errors.Is(err, ErrCertificate) {
		return "", ErrCertificate
	}
	return "", ErrUnavailable
}

func probeTLSHandshake(
	ctx context.Context,
	transport *http.Transport,
	network, address string,
	trustInvalid bool,
) (string, error) {
	settings := transport.TLSClientConfig.Clone()
	serverName, _, err := net.SplitHostPort(address)
	if err != nil {
		return "", err
	}
	settings.ServerName = serverName

	peer, err := handshakePeer(ctx, transport, network, address, settings)
	if !trustInvalid {
		return "", err
	}
	if err == nil {
		return certificatePin(peer), nil
	}
	var failure *tls.CertificateVerificationError
	if !errors.As(err, &failure) || len(failure.UnverifiedCertificates) == 0 {
		return "", err
	}
	// Finish a handshake with this exact leaf to confirm the peer holds its key.
	pin := certificatePin(failure.UnverifiedCertificates[0])
	pinned := pinnedCertificateTLS(pin)
	pinned.ServerName = serverName
	pinned.NextProtos = settings.NextProtos
	_, err = handshakePeer(ctx, transport, network, address, pinned)
	if err != nil {
		return "", err
	}
	return pin, nil
}

func handshakePeer(
	ctx context.Context,
	transport *http.Transport,
	network, address string,
	settings *tls.Config,
) (*x509.Certificate, error) {
	conn, err := transport.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithTimeout(ctx, transport.TLSHandshakeTimeout)
	defer cancel()
	peer := tls.Client(conn, settings)
	if err := peer.HandshakeContext(ctx); err != nil {
		return nil, err
	}
	certificates := peer.ConnectionState().PeerCertificates
	if len(certificates) == 0 {
		return nil, ErrCertificate
	}
	return certificates[0], nil
}

func validCertificatePin(pin string) bool {
	if len(pin) != 2*sha256.Size || pin != strings.ToLower(pin) {
		return false
	}
	_, err := hex.DecodeString(pin)
	return err == nil
}

func certificatePin(leaf *x509.Certificate) string {
	fingerprint := sha256.Sum256(leaf.Raw)
	return hex.EncodeToString(fingerprint[:])
}
