package argocd

import "crypto/tls"

func pinnedCertificateTLS(pin string) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		// VerifyConnection replaces CA and hostname verification with an exact
		// leaf pin and runs even when a TLS session resumes.
		InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			if len(state.PeerCertificates) == 0 ||
				certificatePin(state.PeerCertificates[0]) != pin {
				return ErrCertificate
			}
			return nil
		},
	}
}
